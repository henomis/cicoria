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

package remote

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/term"
)

// State is how a link is doing.
type State int

// The states of a link. It tries again by itself only when Offline.
const (
	Connecting State = iota // for the first time, or to take over
	Connected
	Offline
	Busy    // another PC is connected: TakeOver takes its place
	Taken   // another PC took over
	Refused // the two sides do not understand each other
)

// Status is the state of a link, and why: the reason when Offline or Refused,
// the other PC when Busy or Taken. Why holds no control characters.
type Status struct {
	State State
	Why   string
}

const (
	firstDelay = time.Second // before connecting again; it doubles up to maxDelay
	maxDelay   = 30 * time.Second
	// stopWait is how long the command has to end by itself, then after SIGTERM.
	stopWait = time.Second

	maxStderr = 2000 // bytes kept of the end of what the command says
	maxWhy    = 200  // characters shown of what the other side says

	maxCleaned = 8 << 10 // bytes looked at for them
)

// runID tells this run of cicoria from any other.
var runID = rand.Text()

// Link keeps cicoria connected to one server.
type Link struct {
	argv []string
	id   string
	// ping, timeout and delay are pingEvery, deadAfter and firstDelay; tests
	// shorten them.
	ping, timeout, delay time.Duration

	stop  context.CancelFunc
	done  chan struct{}
	again chan bool     // gets a value to connect now: true to take over
	news  chan struct{} // signalled when the status or the sessions change

	mu     sync.Mutex
	status Status
	// peer is the server while connected, else nil. The terminals of views
	// are offline without it, and until the first screen it sends of each.
	peer  *peer
	views map[uint32]*mirror
	last  uint32 // the number of the last of them, or of asked or queries
	// snap is the sessions of the server as last heard, fresh once this
	// connection brought them, and known those it was sent, by ID.
	snap  Snapshot
	fresh bool
	known map[string]Session
	// asked are the actions sent and not answered yet.
	asked map[uint32]chan<- Result
	// queries are those sent and not answered in full yet.
	queries map[uint32]*waiting
	// tooLarge says a paste was not sent: see TakeTooLarge.
	tooLarge bool
}

// mirror is a terminal of the server that this side shows.
type mirror struct {
	id     string
	t      *term.Terminal
	screen term.Screen // as the server last sent it
}

// Open starts connecting to the server that argv reaches. name tells the
// links of one cicoria apart.
func Open(name string, argv []string) *Link {
	l := &Link{argv: argv, id: runID + "/" + name, ping: pingEvery, timeout: deadAfter, delay: firstDelay}
	l.start()

	return l
}

func (l *Link) start() {
	ctx, stop := context.WithCancel(context.Background())
	l.stop, l.done, l.again, l.news = stop, make(chan struct{}), make(chan bool, 1), make(chan struct{}, 1)

	go l.run(ctx)
}

// Status returns how the link is doing now.
func (l *Link) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.status
}

func (l *Link) set(st Status) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.status = st
	l.changed()
}

// changed has Wait return.
func (l *Link) changed() {
	select {
	case l.news <- struct{}{}:
	default:
	}
}

// Wait waits until Status or Snapshot may have changed since the last call. It
// reports false once the link is closed.
func (l *Link) Wait() bool {
	select {
	case <-l.news:
		return true
	case <-l.done:
		return false
	}
}

// Terminal returns a terminal that shows that of a session of the server, and
// goes on when a lost connection comes back. The caller closes it.
func (l *Link) Terminal(session string, width, height int) *term.Terminal {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.last++
	n := l.last
	v := &mirror{id: session}
	v.t = term.NewRemote(width, height, func(in term.Input) { l.input(n, in) }, func() { l.leave(n) })

	if l.views == nil {
		l.views = map[uint32]*mirror{}
	}

	l.views[n] = v
	l.subscribe(n, v)

	return v.t
}

// send sends a message if connected, with l.mu held. It never waits.
func (l *Link) send(t byte, msg any) {
	if l.peer == nil {
		return
	}

	data, _ := json.Marshal(msg) //nolint:errchkjson // the messages always encode
	// shortcut: a paste that takes more than a frame, 170 KB of "<" at worst, is
	// refused whole; send it in parts when someone needs it.
	if len(data) > maxFrame {
		l.tooLarge = true
		return
	}

	l.peer.frame(t, data)
}

// TakeTooLarge reports whether a paste was too large to be sent since the last
// call.
func (l *Link) TakeTooLarge() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	was := l.tooLarge
	l.tooLarge = false

	return was
}

func (l *Link) subscribe(n uint32, v *mirror) {
	w, h := v.t.Size()
	l.send(frameSubscribe, subscribeMsg{N: n, ID: v.id, W: w, H: h})
}

// input sends what the user did at a terminal. What they do at one that is
// offline is refused, and not kept for later: they do not see what it is for.
// Only its size counts, which goes with the next subscription too.
func (l *Link) input(n uint32, in term.Input) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if v := l.views[n]; v != nil && (in.Kind == term.InputResize || !v.t.Offline()) {
		l.send(frameInput, inputMsg{N: n, Input: in})
	}
}

func (l *Link) leave(n uint32) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.views[n] != nil {
		delete(l.views, n)
		l.send(frameLeave, leaveMsg{N: n})
	}
}

// attach makes p the server, and subscribes to every terminal there is.
func (l *Link) attach(p *peer) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.status, l.peer = Status{State: Connected}, p
	l.known, l.asked = map[string]Session{}, map[uint32]chan<- Result{}
	l.queries = map[uint32]*waiting{}

	for n, v := range l.views {
		l.subscribe(n, v)
	}
}

// detach puts every terminal and the sessions offline. What came of the actions
// not answered yet is not known.
func (l *Link) detach() {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.peer, l.fresh = nil, false
	l.changed()

	for n, done := range l.asked {
		delete(l.asked, n)

		done <- Result{Err: ErrUnknown}
	}

	for n, q := range l.queries {
		delete(l.queries, n)

		q.done <- received{err: errLost}
	}

	for _, v := range l.views {
		v.t.Disconnect()
	}
}

// show draws a screen of the server.
func (l *Link) show(payload []byte) error {
	var msg screenMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	// One that was closed here may have a screen on its way.
	if v := l.views[msg.N]; v != nil {
		s, err := decodeScreen(&msg, v.screen)
		if err != nil {
			return err
		}

		v.screen = s
		v.t.Show(s, msg.Bell)
	}

	if l.peer != nil {
		l.peer.frame(frameAck, nil)
	}

	return nil
}

// end ends a terminal, as the server says.
func (l *Link) end(payload []byte) error {
	var msg endMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	v, why := l.views[msg.N], clean(msg.Why)
	delete(l.views, msg.N)

	switch {
	case v == nil:
	case !msg.Exited:
		v.t.End(cmp.Or(why, "the server ended it"))
	case why != "":
		v.t.Exit(errors.New(why))
	default:
		v.t.Exit(nil)
	}

	return nil
}

// TakeOver takes the place of the PC a Busy link found connected.
func (l *Link) TakeOver() { l.wake(true) }

// Retry connects now if the link waits, whatever for. It takes the place of
// nobody: the link is Busy again if another PC is connected.
func (l *Link) Retry() { l.wake(false) }

func (l *Link) wake(takeover bool) {
	select {
	case l.again <- takeover:
	default:
	}
}

// Close ends the connection and its command, and waits for that.
func (l *Link) Close() {
	l.stop()
	<-l.done
}

func (l *Link) run(ctx context.Context) {
	defer close(l.done)

	delay, takeover := l.delay, false

	for {
		st, lasted := l.connect(ctx, takeover)
		if ctx.Err() != nil {
			return
		}

		l.set(st)

		// The user agreed to one takeover, not to those after it.
		takeover = false

		if st.State != Offline {
			select {
			case <-ctx.Done():
				return
			case takeover = <-l.again:
				l.set(Status{State: Connecting})
			}

			continue
		}

		// One that keeps failing soon after it connects is slowed down too.
		if lasted > maxDelay {
			delay = l.delay
		}

		select {
		case <-ctx.Done():
			return
		case takeover = <-l.again:
		case <-time.After(delay):
		}

		delay = min(delay*2, maxDelay) //nolint:mnd // it doubles
	}
}

// connect runs the command and talks to the server through it until that
// ends. It returns what came of it, and how long it was connected.
func (l *Link) connect(ctx context.Context, takeover bool) (Status, time.Duration) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var said tail

	cmd := exec.CommandContext(ctx, l.argv[0], l.argv[1:]...)
	// In a session of its own it has no terminal: ssh cannot ask for a
	// password over the screen.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = stopWait
	cmd.Stderr = &said

	in, inErr := cmd.StdinPipe()
	out, outErr := cmd.StdoutPipe()

	if err := errors.Join(inErr, outErr); err != nil {
		return Status{Offline, clean(err.Error())}, 0
	}

	if err := cmd.Start(); err != nil {
		return Status{Offline, clean(err.Error())}, 0
	}

	p := newPeer(in)

	// A process the command left behind may hold the other ends.
	context.AfterFunc(ctx, func() {
		p.close()

		_ = out.Close()
	})

	var silent atomic.Bool

	quiet := time.AfterFunc(l.timeout, func() {
		silent.Store(true)
		cancel()
	})

	p.queue(jsonLine(hello{V: Version, ID: l.id, From: hostname(), Takeover: takeover}))

	st, since := l.talk(ctx, p, out, quiet)

	quiet.Stop()

	var lasted time.Duration
	if !since.IsZero() {
		lasted = time.Since(since)
	}

	// The command ends when its input does. One that failed is left to say so.
	p.close()

	hurry := time.AfterFunc(stopWait, cancel)
	err := cmd.Wait()

	hurry.Stop()

	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what it left behind

	if st.State == Offline && st.Why == "" {
		switch {
		case silent.Load():
			st.Why = fmt.Sprintf("no answer for %s", l.timeout)
		case said.last() != "":
			st.Why = said.last()
		case err != nil:
			st.Why = clean(err.Error())
		default:
			st.Why = "the connection ended"
		}
	}

	return st, lasted
}

// talk reads the server's reply and its frames until the connection ends, and
// returns what that leads to, with no reason when the connection just broke,
// and since when it was connected.
func (l *Link) talk(ctx context.Context, p *peer, out io.Reader, quiet *time.Timer) (Status, time.Time) {
	var since time.Time

	r := bufio.NewReader(out)

	line, err := r.ReadSlice('\n')
	if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
		return Status{State: Offline}, since
	}

	var rep reply
	if err != nil || json.Unmarshal(line, &rep) != nil {
		return Status{Offline, "what answers is not a cicoria server"}, since
	}

	switch {
	case rep.V > Version:
		return Status{Refused, "cicoria on this PC is older than the server: update it here"}, since
	case rep.V < Version && rep.V > 0:
		return Status{Refused, "cicoria on the server is older than on this PC: update it there"}, since
	case rep.V != Version:
		return Status{Refused, "the server runs another version of cicoria"}, since
	case rep.Why == whyBusy:
		return Status{Busy, clean(cmp.Or(rep.By, "another PC")) + " since " + clock(rep.Since, time.Now())}, since
	case !rep.OK:
		return Status{Refused, clean(cmp.Or(rep.Why, "the server refused"))}, since
	}

	quiet.Reset(l.timeout)

	l.attach(p)
	defer l.detach()

	since = time.Now()

	go func() {
		tick := time.NewTicker(l.ping)
		defer tick.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				p.frame(framePing, nil)
			}
		}
	}()

	for {
		t, payload, readErr := keep.ReadFrame(r)

		switch {
		case errors.Is(readErr, io.EOF), errors.Is(readErr, io.ErrUnexpectedEOF), errors.Is(readErr, os.ErrClosed):
			return Status{State: Offline}, since
		case readErr != nil:
			return Status{Offline, clean(readErr.Error())}, since
		case t == frameTaken:
			return Status{Taken, clean(cmp.Or(string(payload), "another PC"))}, since
		case t == frameScreen && l.show(payload) == nil, t == frameEnd && l.end(payload) == nil,
			t == frameState && l.learn(payload) == nil, t == frameReply && l.replied(payload) == nil,
			t == framePart && l.take(payload) == nil:
		case t != framePong || len(payload) > 0:
			return Status{Offline, "the server sent what this cicoria does not understand"}, since
		}

		quiet.Reset(l.timeout)
	}
}

func hostname() string {
	name, _ := os.Hostname()
	return name
}

// clock is the time of t, or its day when that is not today.
func clock(t, now time.Time) string {
	t = t.Local()
	if t.Format(time.DateOnly) != now.Format(time.DateOnly) {
		return t.Format(time.DateOnly)
	}

	return t.Format("15:04")
}

// tail keeps the end of what is written to it.
type tail struct{ buf []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	t.buf = t.buf[max(len(t.buf)-maxStderr, 0):]

	return len(p), nil
}

// last returns the last line that says something.
func (t *tail) last() string {
	text := ""

	for line := range strings.Lines(string(t.buf)) {
		text = cmp.Or(clean(line), text)
	}

	return text
}

// clean makes text from the other side fit to show: one line, no control
// characters, not too long.
func clean(s string) string {
	// Not all of a huge text is looked at.
	s = s[:min(len(s), maxCleaned)]
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsPrint(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}

		return -1
	}, ansi.Strip(strings.ToValidUTF8(s, "")))

	return ansi.Truncate(strings.TrimSpace(s), maxWhy, "…")
}
