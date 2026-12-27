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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/term"
)

const sockName = "server.sock"

// acceptRetry is the pause after a failed accept, as with no file left to open.
const acceptRetry = 100 * time.Millisecond

// Server lets one PC at a time connect to a "cicoria server".
type Server struct {
	ln      net.Listener
	timeout time.Duration // how long a PC may say nothing

	mu     sync.Mutex
	closed bool
	client *peer // the PC connected, or nil
	hi     hello // its hello
	since  time.Time

	// terms are the terminals of the sessions that run, by session, and wake
	// is signalled when one of them changes.
	terms map[string]*term.Terminal
	wake  chan struct{}
	stop  chan struct{} // closed by Close
	// views are the terminals the PC connected is subscribed to, and unacked
	// the sizes of the screens and states on their way to it.
	views   map[uint32]*view
	unacked []int

	// state is the sessions as last published to this PC, all in Changed. sent and
	// sentOrder are what the PC connected has: sentOrder is nil before the first.
	state     *stateMsg
	sent      map[string]json.RawMessage
	sentOrder []string

	// asked are the actions not begun, and begun how many are being done; idle
	// is signalled when one of those ends, and by Close.
	asked chan *Ask
	begun int
	idle  *sync.Cond

	// queries are those not begun, wanted all those the PC connected waits for,
	// by number, answers what is left to send it, and parts how many it did not
	// say it took.
	queries chan *Lookup
	wanted  map[uint32]*Lookup
	answers []outgoing
	parts   int
}

// Listen opens the socket of the server on dir. The caller holds the lock of
// the workspace until after Close: so a socket found there is a dead one's.
func Listen(dir string) (*Server, error) { return listen(dir, deadAfter) }

func listen(dir string, timeout time.Duration) (*Server, error) {
	sock, err := session.SocketPath(dir, sockName)
	if err != nil {
		return nil, err
	}

	// session.Lock goes on without a lock when it cannot open its file.
	if !session.InUse(dir) {
		return nil, fmt.Errorf("could not lock the workspace of %s", dir)
	}

	if err = os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}

	if err = os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}

	s := &Server{
		ln: ln, timeout: timeout, asked: make(chan *Ask, maxAsked), queries: make(chan *Lookup, maxAsked),
		terms: map[string]*term.Terminal{}, wake: make(chan struct{}, 1), stop: make(chan struct{}),
	}
	s.idle = sync.NewCond(&s.mu)

	return s, nil
}

// Start lets PCs in. Those that came since Listen have waited: before the
// sessions are there, they would be told that there is none.
func (s *Server) Start() {
	go s.accept()
	go s.sendScreens()
}

// Close stops listening, removes the socket and drops the PC connected.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.closed {
		s.closed = true
		close(s.stop)
		s.idle.Broadcast()
	}

	if s.client != nil {
		// Why it is gone is known here, not in leave.
		s.left(slog.LevelInfo, "the server stops")
		s.client.close()
	}

	return s.ln.Close()
}

var errNonsense = errors.New("it sent what the server does not understand")

// left logs that the PC connected is gone, with s.mu held.
func (s *Server) left(level slog.Level, why string) {
	slog.Log(context.Background(), level, "PC disconnected", append(s.hi.who(), "why", why)...)
}

func (s *Server) accept() {
	for {
		c, err := s.ln.Accept()

		switch {
		case err == nil:
			go s.handle(c)
		case errors.Is(err, net.ErrClosed):
			return
		default:
			time.Sleep(acceptRetry)
		}
	}
}

// handle serves one connection until either side ends it, or sends what the
// other does not understand.
func (s *Server) handle(c net.Conn) {
	p := newPeer(c)
	defer p.finish()

	_ = c.SetReadDeadline(time.Now().Add(s.timeout))
	r := bufio.NewReader(c)

	// ReadSlice gives up on a line longer than its buffer.
	line, err := r.ReadSlice('\n')

	var addr string

	if from, ok := strings.CutPrefix(string(line), connectLine); ok && err == nil {
		if ip, ipErr := netip.ParseAddr(strings.TrimSpace(from)); ipErr == nil {
			addr = ip.String()
		}

		line, err = r.ReadSlice('\n')
	}

	if err != nil {
		slog.Debug("a connection said nothing, as a health check does")
		return
	}

	var hi hello
	if json.Unmarshal(line, &hi) != nil {
		slog.Warn("a connection is not from cicoria")
		return
	}

	hi.addr = addr

	if hi.V != Version {
		slog.Warn("PC refused: the two sides need the same version of cicoria",
			append(hi.who(), "protocol", hi.V, "protocol_here", Version)...)
		p.queue(jsonLine(reply{V: Version, Why: whyVersion}))

		return
	}

	if hi.ID == "" || !s.take(p, hi) {
		return
	}

	var why error
	defer func() { s.leave(p, why) }()

	for {
		_ = c.SetReadDeadline(time.Now().Add(s.timeout))

		t, payload, readErr := keep.ReadFrame(r)
		if readErr != nil {
			why = readErr
			return
		}

		if !s.obey(p, t, payload) {
			why = errNonsense
			return
		}
	}
}

// obey does what a frame of p asks for. It reports false when p is no longer
// the PC connected, or the frame makes no sense. The lock is held from that
// check to the end of what it leads to, and take needs the same lock: nothing
// that a PC sent is done after another took its place. An action is only handed
// over here: Ask.Begin checks again, and take waits for those that have begun.
func (s *Server) obey(p *peer, t byte, payload []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.client != p {
		return false
	}

	switch t {
	case framePing:
		p.frame(framePong, nil)
		return len(payload) == 0
	case frameAck:
		if len(payload) > 0 || len(s.unacked) == 0 {
			return false
		}

		s.unacked = s.unacked[1:]
		s.poke()

		return true
	case frameSubscribe:
		var msg subscribeMsg
		return json.Unmarshal(payload, &msg) == nil && s.subscribe(msg)
	case frameInput:
		var msg inputMsg
		if json.Unmarshal(payload, &msg) != nil {
			return false
		}

		// The view may have ended with this on its way.
		v := s.views[msg.N]
		if v == nil {
			return true
		}

		// A key or a scroll can move the screen with no output.
		v.stale = true

		// The PC guessed where a scroll ends: it is told even if nothing moved.
		if msg.Kind == term.InputScroll {
			v.head.Back = -1
		}

		s.poke()

		return v.t.Apply(msg.Input) == nil
	case frameLeave:
		var msg leaveMsg
		if json.Unmarshal(payload, &msg) != nil {
			return false
		}

		delete(s.views, msg.N)

		return true
	case frameAsk:
		var msg askMsg
		if json.Unmarshal(payload, &msg) != nil {
			return false
		}

		s.ask(p, msg)

		return true
	}

	return s.obeyQuery(t, payload)
}

// subscribe starts a view, with s.mu held. It reports false when the PC uses
// a number again.
func (s *Server) subscribe(msg subscribeMsg) bool {
	if s.views[msg.N] != nil {
		return false
	}

	t := s.terms[msg.ID]

	switch {
	case t == nil:
		s.end(endMsg{N: msg.N, Why: "no agent runs in that session"})
	case len(s.views) >= maxViews:
		s.end(endMsg{N: msg.N, Why: "too many terminals are open"})
	default:
		// The size is the PC's, and it starts at the end of the history.
		_ = t.Apply(term.Input{Kind: term.InputResize, X: msg.W, Y: msg.H})
		t.Scroll(-t.Scrolled())

		s.views[msg.N] = &view{n: msg.N, id: msg.ID, t: t, stale: true, bells: t.Screen().Bells}
		s.poke()
	}

	return true
}

// end tells the PC connected that a view is over, with s.mu held.
func (s *Server) end(msg endMsg) {
	delete(s.views, msg.N)

	data, _ := json.Marshal(msg) //nolint:errchkjson // it always encodes
	s.client.frame(frameEnd, data)
}

// Share makes t the terminal of a session, in place of the one it had. A nil
// one says the session has none.
func (s *Server) Share(id string, t *term.Terminal) {
	s.mu.Lock()
	defer s.mu.Unlock()

	why := "the session was closed"

	if t == nil {
		delete(s.terms, id)
	} else {
		why = "the agent was started again"
		s.terms[id] = t
		t.Watch(s.wake)
	}

	for _, v := range s.views {
		if v.id == id && v.t != t {
			s.end(endMsg{N: v.n, Why: why})
		}
	}
}

func (s *Server) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// sendScreens sends the PC connected what changed of the sessions, and on the
// terminals it is subscribed to, until the server is closed.
func (s *Server) sendScreens() {
	for {
		select {
		case <-s.stop:
			return
		case <-s.wake:
		}

		time.Sleep(gather)

		s.mu.Lock()
		s.sendState()
		// The order of a map is random: no view always comes last.
		views := slices.Collect(maps.Values(s.views))
		s.mu.Unlock()

		// An agent that floods its terminal makes each look at it wait: a PC
		// that takes over does not wait for all of them.
		for _, v := range views {
			s.mu.Lock()
			if s.views[v.n] == v {
				s.send(v)
			}
			s.mu.Unlock()
		}

		s.mu.Lock()
		s.sendParts()
		s.mu.Unlock()
	}
}

// behind reports whether too much is on its way to the PC, with s.mu held.
func (s *Server) behind() bool {
	sum := 0
	for _, n := range s.unacked {
		sum += n
	}

	return sum >= maxUnacked
}

// send sends the PC the screen of a view if it changed, with s.mu held. While
// too much is on its way it does nothing: the next ack wakes sendScreens.
func (s *Server) send(v *view) {
	if s.behind() {
		return
	}

	// Before the screen is looked at: after the exit it does not change.
	exited := false

	select {
	case <-v.t.Done():
		exited = true
	default:
	}

	if data := v.next(); data != nil {
		s.unacked = append(s.unacked, len(data))
		s.client.frame(frameScreen, data)
	}

	switch {
	case v.stale:
		s.poke()
	case exited:
		msg := endMsg{N: v.n, Exited: true}
		if err := v.t.Err(); err != nil {
			msg.Why = err.Error()
		}

		s.end(msg)
	}
}

// take makes p the PC connected, or tells it who is. The one before is cut off
// first; then p waits for the actions that one had begun, if any, so that
// nothing it asked is done once p is in.
func (s *Server) take(p *peer, hi hello) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for {
		if s.closed {
			return false
		}

		if s.client != nil {
			switch {
			case hi.ID == s.hi.ID:
				// The same cicoria is back before its lost connection was missed.
				s.left(slog.LevelWarn, "its link was lost: it connects again")
				s.client.close()
			case !hi.Takeover:
				slog.Info("PC kept out: another one is connected", append(hi.who(), "connected", s.hi.From)...)
				p.queue(jsonLine(reply{V: Version, Why: whyBusy, By: s.hi.From, Since: s.since}))

				return false
			default:
				s.left(slog.LevelInfo, "taken over by "+hi.From)
				s.client.frame(frameTaken, []byte(hi.From))
				s.client.finish()
			}

			s.client, s.views, s.unacked = nil, nil, nil
			s.dropAll()
		}

		if s.begun == 0 {
			break
		}

		// Another PC may get in meanwhile: all is looked at again.
		s.idle.Wait()
	}

	s.client, s.hi, s.since = p, hi, time.Now()
	s.views, s.unacked = map[uint32]*view{}, nil
	s.wanted, s.answers, s.parts = map[uint32]*Lookup{}, nil, 0
	s.state, s.sent, s.sentOrder = nil, map[string]json.RawMessage{}, nil

	p.queue(jsonLine(reply{V: Version, OK: true}))
	slog.Info("PC connected", hi.who()...)

	return true
}

// Connected reports whether a PC is connected.
func (s *Server) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.client != nil
}

func (s *Server) leave(p *peer, why error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.client == p {
		switch {
		case s.closed:
		case errors.Is(why, io.EOF):
			s.left(slog.LevelInfo, "the connection ended")
		case errors.Is(why, os.ErrDeadlineExceeded):
			s.left(slog.LevelWarn, "no answer for "+s.timeout.String())
		case errors.Is(why, net.ErrClosed):
			s.left(slog.LevelWarn, "it did not take what was sent")
		default:
			s.left(slog.LevelWarn, why.Error())
		}

		s.client, s.views, s.unacked = nil, nil, nil
		s.dropAll()
	}
}

func jsonLine(v any) []byte {
	data, _ := json.Marshal(v) //nolint:errchkjson // a hello or a reply always encodes

	return append(data, '\n')
}

// connectLine starts the line that Connect sends before all that the PC says, with
// the address of the PC after it. It is always sent, so that a PC cannot send it.
const connectLine = "cicoria-connect "

// clientAddr returns where the SSH connection that this runs in comes from.
func clientAddr() string {
	addr, _, _ := strings.Cut(os.Getenv("SSH_CONNECTION"), " ")
	return addr
}

// Connect is "cicoria server connect": it joins in and out to the server on
// dir until either side ends.
func Connect(dir string, in io.Reader, out io.Writer) error {
	sock, err := session.SocketPath(dir, sockName)
	if err != nil {
		return err
	}

	conn, err := net.Dial("unix", sock)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("no cicoria server runs on %s: start one there with \"cicoria server\"", dir)
	}

	if err != nil {
		return err
	}

	defer func() { _ = conn.Close() }()

	if _, err = io.WriteString(conn, connectLine+clientAddr()+"\n"); err != nil {
		return err
	}

	done := make(chan error, 2) //nolint:mnd // one for each direction

	go func() {
		// A server that hung up may have said why: that is still to be read,
		// so only the end of in ends this.
		if _, inErr := io.Copy(conn, in); inErr == nil {
			done <- nil
		}
	}()

	go func() {
		_, outErr := io.Copy(out, conn)
		done <- outErr
	}()

	return <-done
}
