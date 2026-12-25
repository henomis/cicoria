// Copyright 2026 Simone Vellei
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package keep

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// Hold is "cicoria keep": it listens on the workspace's socket and, at the
// first attach, starts cicoria with args on a terminal of its own. It
// returns cicoria's exit status once cicoria ends. With stopAfter above
// zero it stops cicoria after that long with no client.
func Hold(dir string, args []string, stopAfter time.Duration) (int, error) {
	sock, err := SocketPath(dir)
	if err != nil {
		return 1, err
	}

	if err = os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		return 1, err
	}

	logFile, err := os.OpenFile(logPath(sock), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 1, err
	}
	defer func() { _ = logFile.Close() }()

	logger := log.New(logFile, fmt.Sprintf("keep[%d] ", os.Getpid()), log.LstdFlags)

	// The lock, held for the holder's life, keeps a second holder from
	// removing the first one's socket. The client started the holder with
	// setsid, so no terminal's hangup reaches it.
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(sock), "keep.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 1, err
	}
	defer func() { _ = lock.Close() }()

	// A holder that is stopping still has the lock for a moment: wait for it.
	for deadline := time.Now().Add(startWait); ; time.Sleep(startPoll) {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // fds fit in int
		if err == nil || time.Now().After(deadline) {
			break
		}
	}

	if err != nil {
		err = fmt.Errorf("a holder already runs for %s", dir)
		logger.Print(err)

		return 1, err
	}

	_ = os.Remove(sock) // left by a holder that did not end cleanly

	ln, err := net.Listen("unix", sock)
	if err != nil {
		logger.Print(err)
		return 1, err
	}
	defer func() { _ = os.Remove(sock) }()

	if err = os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return 1, err
	}

	exe, err := os.Executable()
	if err != nil {
		_ = ln.Close()
		return 1, err
	}

	logger.Printf("listening on %s for %s", sock, dir)

	h := &holder{
		dir:       dir,
		argv:      append([]string{exe}, args...),
		env:       append(os.Environ(), EnvSocket+"="+sock),
		logger:    logger,
		stopAfter: stopAfter,
	}

	return h.serve(ln), nil
}

// holder runs one child on a PTY and lends it to one client at a time.
type holder struct {
	dir     string // the workspace, as info tells it
	argv    []string
	env     []string
	logger  *log.Logger
	timeout time.Duration // of its peers; writeTimeout when 0
	// stopAfter, above zero, is how long the child runs with no client.
	stopAfter time.Duration

	focusMu    sync.Mutex // see attach
	mu         sync.Mutex
	client     *sink
	clientBy   string
	clientHi   hello     // the client's hello, for info
	since      time.Time // see Info
	modes      modes
	ptmx       *os.File
	child      *os.Process
	idle       *time.Timer // runs while no client is attached, with stopAfter
	cols, rows int
	exited     chan int // gets the child's status once it ends
	stopped    bool     // serve gave up waiting for a first client
}

// serve accepts clients on ln until the child ends, and returns its status.
func (h *holder) serve(ln net.Listener) int {
	h.exited = make(chan int, 1)

	h.mu.Lock()
	h.since = time.Now()
	h.mu.Unlock()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}

			go h.attach(&peer{Conn: c, timeout: h.timeout})
		}
	}()

	// A holder whose child never starts must not live on.
	status := 1

	select {
	case status = <-h.exited:
	case <-time.After(firstAttachWait):
		h.mu.Lock()
		h.stopped = h.ptmx == nil
		h.mu.Unlock()

		if !h.stopped {
			status = <-h.exited
		} else {
			h.logger.Print("no client started cicoria; stopping")
		}
	}

	_ = ln.Close()

	return status
}

// attach answers a client's hello and, if it is let in, relays its frames
// to the PTY until it goes.
func (h *holder) attach(p *peer) {
	defer func() { _ = p.Close() }()

	_ = p.SetReadDeadline(p.deadline())
	r := bufio.NewReader(p)

	line, err := r.ReadSlice('\n')
	if err != nil {
		return
	}

	_ = p.SetReadDeadline(time.Time{})

	var hi hello

	err = json.Unmarshal(line, &hi)

	// Info is answered whatever the version, so that any cicoria ls lists this one.
	if err == nil && hi.Op == opInfo {
		_ = writeJSON(p, h.info())
		return
	}

	if err != nil || hi.V != Version || hi.Op != opAttach && hi.Op != opDetach {
		_ = writeJSON(p, reply{V: Version, Why: "version"})
		return
	}

	pid, ok := h.admit(p, hi)
	if !ok {
		return
	}

	by := fmt.Sprintf("%s on %s, since %s", hi.TTY, hi.From, time.Now().Format("15:04"))

	// Focus reports are written outside h.mu, so that a child not reading
	// its input cannot stop the relay of its output; focusMu keeps a
	// leaving client's focus-lost before the next one's focus-gained.
	h.focusMu.Lock()

	ok, focus := h.take(p, hi, by)
	if focus != "" {
		_, _ = h.ptmx.Write([]byte(focus))
	}

	h.focusMu.Unlock()

	if !ok {
		return
	}

	h.logger.Printf("attached: %s, pid %d", by, pid)

	defer h.leave(p, fmt.Sprintf("%s, pid %d", by, pid))

	for {
		t, payload, readErr := ReadFrame(r)
		if readErr != nil {
			return
		}

		switch t {
		case frameInput:
			// After a takeover the old client's buffered frames are dropped.
			h.mu.Lock()
			mine := h.is(p)
			h.mu.Unlock()

			if mine {
				_, _ = h.ptmx.Write(payload)
			}
		case frameResize:
			if len(payload) == resizeLen {
				h.mu.Lock()
				if h.is(p) {
					h.resize(int(binary.BigEndian.Uint16(payload)), int(binary.BigEndian.Uint16(payload[2:])))
				}
				h.mu.Unlock()
			}
		}
	}
}

// leave forgets p, a client that went, and tells the child focus was lost.
func (h *holder) leave(p *peer, by string) {
	h.focusMu.Lock()
	defer h.focusMu.Unlock()

	h.mu.Lock()

	why := "gone"

	gone := h.is(p)
	if gone {
		if r := h.client.reason(); r != "" {
			why = r
		}

		h.client.finish()
		h.client, h.since = nil, time.Now()
		h.unwatched()
	}

	lost := gone && h.modes.on[focusMode]
	h.mu.Unlock()

	if lost {
		_, _ = h.ptmx.Write([]byte(focusOut))
	}

	h.logger.Printf("detached: %s (%s)", by, why)
}

// admit asks the kernel who the caller is, and says whether it may attach.
// A detach, which only the child may ask for, is done here.
func (h *holder) admit(p *peer, hi hello) (int, bool) {
	pid, known := peerPID(p.Conn)

	h.mu.Lock()

	child := 0
	if h.child != nil {
		child = h.child.Pid
	}

	h.mu.Unlock()

	switch {
	case hi.Op == opDetach && known && pid != child:
		h.logger.Printf("refused a detach from pid %d: not cicoria", pid)
	case hi.Op == opDetach:
		h.detachAsked(pid)
	case known && child != 0 && insideChild(pid, child):
		h.logger.Printf("refused an attach from pid %d: it runs under cicoria", pid)

		_ = writeJSON(p, reply{V: Version, Why: "cicoria does not attach from inside itself"})
	default:
		return pid, true
	}

	return pid, false
}

// detachAsked lets the client go, as cicoria asked, and tells the child
// focus was lost.
func (h *holder) detachAsked(pid int) {
	h.focusMu.Lock()
	defer h.focusMu.Unlock()

	h.mu.Lock()

	c := h.client
	if c != nil {
		c.queue(frameDetach, []byte{detachAsked})
		c.finish()

		h.client, h.since = nil, time.Now()
		h.unwatched()
	}

	lost := c != nil && h.modes.on[focusMode]
	h.mu.Unlock()

	if lost {
		_, _ = h.ptmx.Write([]byte(focusOut))
	}

	h.logger.Printf("detach asked by cicoria, pid %d", pid)
}

// info says what the holder holds and who watches it.
func (h *holder) info() Info {
	h.mu.Lock()
	defer h.mu.Unlock()

	in := Info{V: Version, OK: true, Dir: h.dir, Attached: h.client != nil, Since: h.since}
	if in.Attached {
		in.TTY, in.From = h.clientHi.TTY, h.clientHi.From
	}

	return in
}

// unwatched starts the stop-after timer: with no client for stopAfter, the
// child is stopped as SIGTERM stops it, and serve returns once it exits.
// Called with h.mu held, once the client is gone.
func (h *holder) unwatched() {
	if h.stopAfter <= 0 || h.child == nil {
		return
	}

	var t *time.Timer

	t = time.AfterFunc(h.stopAfter, func() {
		h.mu.Lock()
		defer h.mu.Unlock()

		if h.idle != t || h.client != nil {
			return // a client came back meanwhile
		}

		h.logger.Printf("no terminal for %s; stopping cicoria", h.stopAfter)
		_ = h.child.Signal(syscall.SIGTERM)
		// Bubble Tea ignores SIGTERM while $EDITOR runs: ask again each period.
		t.Reset(h.stopAfter)
	})
	h.idle = t
}

// is says whether p is the client. Called with h.mu held.
func (h *holder) is(p *peer) bool { return h.client != nil && h.client.p == p }

// take makes p the client, or tells it why not, and returns the focus
// report the child is to hear, if any. The reply and the modes on are
// written under the lock, so they go out before any output frame.
func (h *holder) take(p *peer, hi hello, by string) (bool, string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	kicked := false

	if old := h.client; old != nil {
		if !hi.Takeover {
			_ = writeJSON(p, reply{V: Version, Why: "busy", By: h.clientBy})
			return false, ""
		}

		old.queue(frameDetach, []byte{detachTakeover})
		old.finish()

		h.client, h.since, kicked = nil, time.Now(), true
		h.logger.Printf("taken over from %s", h.clientBy)
	}

	// With no client left, nobody watches: the stop-after timer runs.
	failed := func() string {
		h.unwatched()

		if !kicked {
			return ""
		}

		if h.modes.on[focusMode] {
			return focusOut
		}

		return ""
	}

	if h.stopped {
		_ = writeJSON(p, reply{V: Version, Why: whyStopping})
		return false, failed()
	}

	if h.ptmx == nil {
		if err := h.start(hi); err != nil {
			h.logger.Printf("cannot start cicoria: %v", err)
			_ = writeJSON(p, reply{V: Version, Why: err.Error()})

			h.stopped = true
			h.exited <- 1

			return false, ""
		}
	} else {
		h.resize(hi.Cols, hi.Rows)
	}

	if writeJSON(p, reply{V: Version, OK: true}) != nil {
		return false, failed()
	}

	h.client, h.clientBy, h.clientHi, h.since = newSink(p), by, hi, time.Now()

	if h.idle != nil {
		h.idle.Stop()
		h.idle = nil
	}

	if replay := h.modes.replay(); len(replay) > 0 {
		h.client.queue(frameOutput, replay)
	}

	if h.modes.on[focusMode] {
		return true, focusIn
	}

	return true, ""
}

// start runs the child on a new PTY with the first client's size and
// terminal variables, and copies its output to whoever is attached.
func (h *holder) start(hi hello) error {
	env := slices.DeleteFunc(slices.Clone(h.env), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		_, ok := hi.Env[k]

		return ok
	})

	for _, k := range helloEnv {
		if v := hi.Env[k]; v != "" {
			env = append(env, k+"="+v)
		}
	}

	cmd := exec.Command(h.argv[0], h.argv[1:]...) //nolint:gosec // our own binary
	cmd.Env = env

	ptmx, err := pty.StartWithSize(cmd, size(hi.Cols, hi.Rows))
	if err != nil {
		return err
	}

	h.ptmx, h.child, h.cols, h.rows = ptmx, cmd.Process, hi.Cols, hi.Rows
	h.logger.Printf("started cicoria, pid %d, %dx%d", cmd.Process.Pid, hi.Cols, hi.Rows)

	go h.relay(cmd)

	return nil
}

// relay copies the PTY to the client, or throws it away with none, so the
// child never blocks on a full terminal. When the child ends it tells the
// client and hands the status to serve.
func (h *holder) relay(cmd *exec.Cmd) {
	buf := make([]byte, bufSize)

	for {
		n, err := h.ptmx.Read(buf)
		if n > 0 {
			h.mu.Lock()
			h.modes.scan(buf[:n])

			if c := h.client; c != nil {
				c.queue(frameOutput, buf[:n]) // a client dropped is logged as it detaches
			}
			h.mu.Unlock()
		}

		if err != nil {
			break
		}
	}

	status := 0

	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if status = 1; errors.As(err, &exit) && exit.ExitCode() > 0 {
			status = exit.ExitCode()
		}
	}

	h.logger.Printf("cicoria exited with status %d", status)

	h.mu.Lock()

	c := h.client
	if c != nil {
		c.queue(frameExit, []byte{byte(status)}) //nolint:gosec // exit statuses fit
		c.finish()

		h.client = nil
	}

	h.stopped = true // a client that comes now is told to start another holder
	h.mu.Unlock()

	// Hold exits as soon as it hears the status: let the client read it first.
	if c != nil {
		select {
		case <-c.gone:
		case <-time.After(writeTimeout + time.Second):
		}
	}

	h.exited <- status
}

// resize sets the PTY's size, which signals the child to redraw. The same
// size sends no signal, so the holder sets one row fewer first. Called
// with h.mu held.
func (h *holder) resize(cols, rows int) {
	if cols <= 0 || rows <= 0 {
		return
	}

	if cols == h.cols && rows == h.rows && rows > 1 {
		_ = pty.Setsize(h.ptmx, size(cols, rows-1))
	}

	_ = pty.Setsize(h.ptmx, size(cols, rows))
	h.cols, h.rows = cols, rows
}

func size(cols, rows int) *pty.Winsize {
	return &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)} //nolint:gosec // terminal sizes fit
}

func writeJSON(p *peer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	_ = p.SetWriteDeadline(p.deadline())
	_, err = p.Write(append(data, '\n'))

	return err
}

// Focus reports, written to the child when a terminal comes and goes.
const (
	focusIn  = "\x1b[I"
	focusOut = "\x1b[O"
)

// maxQueued is how far behind a client may be before it is dropped as dead.
const maxQueued = 4 << 20

// sink writes frames to one client from a goroutine of its own, so that a
// slow client never stops the relay of the child's output.
type sink struct {
	p *peer

	mu   sync.Mutex
	buf  []byte // frames not written yet
	dead bool   // dropped: too far behind, or a write failed
	why  string // why it was dropped
	done bool   // to be closed once buf is written
	wake chan struct{}
	gone chan struct{} // closed once the connection is
}

func newSink(p *peer) *sink {
	_ = p.SetWriteDeadline(time.Time{}) // left by the reply
	s := &sink{p: p, wake: make(chan struct{}, 1), gone: make(chan struct{})}

	go s.run()

	return s
}

// queue adds a frame. A client more than maxQueued behind is closed.
func (s *sink) queue(t byte, payload []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.dead {
		return
	}

	if len(s.buf)+headLen+len(payload) > maxQueued {
		s.dead, s.why = true, fmt.Sprintf("more than %d bytes behind", maxQueued)
		_ = s.p.Close()
		s.poke()

		return
	}

	s.buf = AppendFrame(s.buf, t, payload)
	s.poke()
}

// finish closes the connection once the frames queued are written, or
// after writeTimeout to a client that does not read them.
func (s *sink) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.done = true
	_ = s.p.SetWriteDeadline(s.p.deadline())
	s.poke()
}

func (s *sink) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *sink) run() {
	var err error

	defer func() {
		_ = s.p.Close()
		defer close(s.gone)

		s.mu.Lock()
		if err != nil && s.why == "" {
			s.why = err.Error()
		}

		s.dead, s.buf = true, nil
		s.mu.Unlock()
	}()

	for range s.wake {
		s.mu.Lock()
		b, done := s.buf, s.done
		s.buf = nil
		s.mu.Unlock()

		if _, err = s.p.Write(b); err != nil || done && s.empty() {
			return
		}
	}
}

// reason is why the client was dropped, or "".
func (s *sink) reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.why
}

func (s *sink) empty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.buf) == 0
}
