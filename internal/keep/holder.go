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
// returns cicoria's exit status once cicoria ends.
func Hold(dir string, args []string) (int, error) {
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

	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // fds fit in int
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
		argv:   append([]string{exe}, args...),
		env:    append(os.Environ(), "CICORIA_KEEP="+sock),
		logger: logger,
	}

	return h.serve(ln), nil
}

// holder runs one child on a PTY and lends it to one client at a time.
type holder struct {
	argv   []string
	env    []string
	logger *log.Logger

	mu         sync.Mutex
	client     *peer
	clientBy   string
	ptmx       *os.File
	cols, rows int
	exited     chan int // gets the child's status once it ends
	stopped    bool     // serve gave up waiting for a first client
}

// serve accepts clients on ln until the child ends, and returns its status.
func (h *holder) serve(ln net.Listener) int {
	h.exited = make(chan int, 1)

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}

			go h.attach(&peer{Conn: c})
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

	_ = p.SetReadDeadline(time.Now().Add(writeTimeout))
	r := bufio.NewReader(p)

	line, err := r.ReadSlice('\n')
	if err != nil {
		return
	}

	_ = p.SetReadDeadline(time.Time{})

	var hi hello
	if err = json.Unmarshal(line, &hi); err != nil || hi.V != Version || hi.Op != opAttach {
		_ = writeJSON(p, reply{V: Version, Why: "version"})
		return
	}

	by := fmt.Sprintf("%s on %s, since %s", hi.TTY, hi.From, time.Now().Format("15:04"))

	if !h.take(p, hi, by) {
		return
	}

	h.logger.Printf("attached: %s", by)

	defer func() {
		h.mu.Lock()
		if h.client == p {
			h.client = nil
		}
		h.mu.Unlock()
		h.logger.Printf("detached: %s", by)
	}()

	for {
		t, payload, readErr := readFrame(r)
		if readErr != nil {
			return
		}

		switch t {
		case frameInput:
			// After a takeover the old client's buffered frames are dropped.
			h.mu.Lock()
			mine := h.client == p
			h.mu.Unlock()

			if !mine {
				return
			}

			_, _ = h.ptmx.Write(payload)
		case frameResize:
			if len(payload) == resizeLen {
				h.mu.Lock()
				if h.client != p {
					h.mu.Unlock()
					return
				}

				h.resize(int(binary.BigEndian.Uint16(payload)), int(binary.BigEndian.Uint16(payload[2:])))
				h.mu.Unlock()
			}
		case frameDetach:
			return
		}
	}
}

// take makes p the client, or tells it why not. The reply is written under
// the lock, so no output frame goes out before it.
func (h *holder) take(p *peer, hi hello, by string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if old := h.client; old != nil {
		if !hi.Takeover {
			_ = writeJSON(p, reply{V: Version, Why: "busy", By: h.clientBy})
			return false
		}

		_ = old.send(frameDetach, []byte{detachTakeover})
		_ = old.Close()

		h.logger.Printf("taken over from %s", h.clientBy)
	}

	if h.stopped {
		return false
	}

	if h.ptmx == nil {
		if err := h.start(hi); err != nil {
			h.logger.Printf("cannot start cicoria: %v", err)
			_ = writeJSON(p, reply{V: Version, Why: err.Error()})

			h.stopped = true
			h.exited <- 1

			return false
		}
	} else {
		h.resize(hi.Cols, hi.Rows)
	}

	if writeJSON(p, reply{V: Version, OK: true}) != nil {
		return false
	}

	h.client, h.clientBy = p, by

	return true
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

	h.ptmx, h.cols, h.rows = ptmx, hi.Cols, hi.Rows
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
			if c := h.client; c != nil && c.send(frameOutput, buf[:n]) != nil {
				_ = c.Close()
				h.client = nil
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
	if c := h.client; c != nil {
		_ = c.send(frameExit, []byte{byte(status)}) //nolint:gosec // exit statuses fit
		_ = c.Close()
		h.client = nil
	}
	h.mu.Unlock()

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

	_ = p.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = p.Write(append(data, '\n'))

	return err
}
