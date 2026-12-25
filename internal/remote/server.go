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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/session"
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

	s := &Server{ln: ln, timeout: timeout}

	go s.accept()

	return s, nil
}

// Close stops listening, removes the socket and drops the PC connected.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.closed = true
	if s.client != nil {
		s.client.close()
	}

	return s.ln.Close()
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
	if err != nil {
		return
	}

	var hi hello
	if json.Unmarshal(line, &hi) != nil {
		return
	}

	if hi.V != Version {
		p.queue(jsonLine(reply{V: Version, Why: whyVersion}))
		return
	}

	if hi.ID == "" || !s.take(p, hi) {
		return
	}
	defer s.leave(p)

	for {
		_ = c.SetReadDeadline(time.Now().Add(s.timeout))

		t, payload, readErr := keep.ReadFrame(r)
		// What a PC that was taken over had sent does not count.
		if readErr != nil || !s.is(p) || t != framePing || len(payload) > 0 {
			return
		}

		p.frame(framePong, nil)
	}
}

// take makes p the PC connected, or tells it who is.
func (s *Server) take(p *peer, hi hello) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return false
	}

	if s.client != nil {
		switch {
		case hi.ID == s.hi.ID:
			// The same cicoria is back before its lost connection was missed.
			s.client.close()
		case !hi.Takeover:
			p.queue(jsonLine(reply{V: Version, Why: whyBusy, By: s.hi.From, Since: s.since}))
			return false
		default:
			s.client.frame(frameTaken, []byte(hi.From))
			s.client.finish()
		}
	}

	s.client, s.hi, s.since = p, hi, time.Now()
	p.queue(jsonLine(reply{V: Version, OK: true}))

	return true
}

func (s *Server) is(p *peer) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.client == p
}

func (s *Server) leave(p *peer) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.client == p {
		s.client = nil
	}
}

func jsonLine(v any) []byte {
	data, _ := json.Marshal(v) //nolint:errchkjson // a hello or a reply always encodes

	return append(data, '\n')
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
