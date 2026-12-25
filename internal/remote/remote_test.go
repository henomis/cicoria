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
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/session"
)

// The test binary stands in for "cicoria server connect".
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "connect" {
		if err := Connect(os.Args[2], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		return
	}

	os.Exit(m.Run())
}

const work = "/work"

// serve listens as the server of a workspace of its own.
func serve(t *testing.T) *Server {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	release, _ := session.Lock(work)
	t.Cleanup(release)

	return again(t)
}

func (s *Server) connected() *peer {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.client
}

func again(t *testing.T) *Server {
	t.Helper()

	s, err := listen(work, 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	s.Start()
	t.Cleanup(func() { _ = s.Close() })

	return s
}

func open(t *testing.T, id string, timeout time.Duration, argv ...string) *Link {
	t.Helper()

	l := &Link{argv: argv, id: id, ping: 20 * time.Millisecond, timeout: timeout, delay: 10 * time.Millisecond}
	l.start()
	t.Cleanup(l.Close)

	return l
}

func connect(t *testing.T, id string) *Link {
	t.Helper()
	return open(t, id, 5*time.Second, os.Args[0], "connect", work)
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never came: " + what)
		}
	}
}

func (l *Link) wait(t *testing.T, state State, why string) {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		st := l.Status()
		if st.State == state && strings.Contains(st.Why, why) {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("the link is %+v, want %d %q", st, state, why)
		}
	}
}

// dial speaks to the server by hand.
func dial(t *testing.T, s *Server, first string) (net.Conn, *bufio.Reader) {
	t.Helper()

	c, err := net.Dial("unix", s.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = c.Close() })

	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, first)

	return c, bufio.NewReader(c)
}

func hi(id string, takeover bool) string {
	return string(jsonLine(hello{V: Version, ID: id, From: "pc-" + id, Takeover: takeover}))
}

func answer(t *testing.T, r *bufio.Reader) reply {
	t.Helper()

	var rep reply

	line, err := r.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &rep)
	}

	if err != nil {
		t.Fatal(err)
	}

	return rep
}

func TestTakeover(t *testing.T) {
	s := serve(t)

	if st, err := os.Stat(s.ln.Addr().String()); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the socket: %v, %v", st, err)
	}

	first := connect(t, "a")
	first.wait(t, Connected, "")

	second := connect(t, "b")
	second.wait(t, Busy, hostname()+" since "+time.Now().Format("15:"))
	first.wait(t, Connected, "")

	second.TakeOver()
	second.wait(t, Connected, "")
	first.wait(t, Taken, hostname())

	// Many times the delay of a reconnection later, it has not come back.
	time.Sleep(200 * time.Millisecond)
	first.wait(t, Taken, "")
	second.wait(t, Connected, "")

	// By hand it comes back, but to a place that is free.
	first.Retry()
	first.wait(t, Busy, "")
	second.Close()
	until(t, "the place free", func() bool { return s.connected() == nil })
	first.Retry()
	first.wait(t, Connected, "")
}

// What a PC sent before it heard that it was taken over is not answered.
func TestTakenOverIsNotHeard(t *testing.T) {
	s := serve(t)

	old, oldR := dial(t, s, hi("a", false))
	answer(t, oldR)

	_, r := dial(t, s, hi("b", true))
	if !answer(t, r).OK {
		t.Fatal("the takeover was refused")
	}

	_, _ = old.Write(keep.AppendFrame(nil, framePing, nil))

	if typ, name, err := keep.ReadFrame(oldR); err != nil || typ != frameTaken || string(name) != "pc-b" {
		t.Fatalf("the old PC got %d %q, %v", typ, name, err)
	}

	if _, _, err := keep.ReadFrame(oldR); err == nil {
		t.Error("the old PC was answered after the takeover")
	}
}

// The same cicoria replaces its own connection, which the server has not
// missed yet, without a question.
func TestSameIDReplaces(t *testing.T) {
	s := serve(t)

	_, oldR := dial(t, s, hi("a", false))
	answer(t, oldR)

	c, r := dial(t, s, hi("a", false))
	if !answer(t, r).OK {
		t.Fatal("it was refused its own place")
	}

	if _, err := oldR.ReadByte(); err == nil {
		t.Error("the old connection was told something")
	}

	_, _ = c.Write(keep.AppendFrame(nil, framePing, nil))

	if typ, _, err := keep.ReadFrame(r); err != nil || typ != framePong {
		t.Errorf("the new connection got %d, %v", typ, err)
	}
}

func TestReconnect(t *testing.T) {
	s := serve(t)

	l := connect(t, "a")
	l.wait(t, Connected, "")

	_ = s.Close()

	l.wait(t, Offline, "no cicoria server runs on "+work)

	// Left by a server that was killed.
	if err := os.WriteFile(s.ln.Addr().String(), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	again(t)
	l.wait(t, Connected, "")
}

// Without the lock of the workspace, the socket there may be a live one's.
func TestListenNeedsTheLock(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	if s, err := Listen(work); err == nil {
		_ = s.Close()

		t.Error("it listened without the lock")
	}
}

// Whatever a peer sends, the server drops it and serves the next one.
func TestServerSurvivesBadInput(t *testing.T) {
	s := serve(t)

	for name, sent := range map[string]string{
		"no hello":        "",
		"half a hello":    `{"v":1,`,
		"no JSON":         "GET / HTTP/1.1\n",
		"endless line":    strings.Repeat("x", 100_000),
		"no id":           `{"v":1}` + "\n",
		"oversized frame": hi("a", false) + "\x01\xff\xff\xff\xff",
		"half a frame":    hi("a", false) + "\x01\x00\x00\x00\x09abc",
		"unknown frame":   hi("a", false) + "\x63\x00\x00\x00\x00",
		"frame of ours":   hi("a", false) + "\x03\x00\x00\x00\x00",
		"ping that talks": hi("a", false) + "\x01\x00\x00\x00\x01x",
	} {
		_, r := dial(t, s, sent)

		if _, err := io.Copy(io.Discard, r); err != nil && strings.Contains(err.Error(), "timeout") {
			t.Errorf("%s: the connection was left open", name)
		}
	}

	_, r := dial(t, s, `{"v":2,"id":"a"}`+"\n")
	if rep := answer(t, r); rep.OK || rep.V != Version || rep.Why != whyVersion {
		t.Errorf("a PC of another version got %+v", rep)
	}

	until(t, "the place free again", func() bool { return s.connected() == nil })

	_, r = dial(t, s, hi("b", false))
	if !answer(t, r).OK {
		t.Error("the next PC was refused")
	}
}

// A script stands in for the command, and for the server behind it.
func script(t *testing.T, timeout time.Duration, body string) *Link {
	t.Helper()
	return open(t, "a", timeout, "sh", "-c", "read -r hello; "+body)
}

func TestLinkToBadServer(t *testing.T) {
	const ok = `printf '{"v":1,"ok":true}\n'; `

	for name, c := range map[string]struct{ body, why string }{
		"says why":      {`printf 'first\r\n\033[31mno \007way\033[0m\r\n\n' >&2; exit 3`, "no way"},
		"just fails":    {`exit 3`, "exit status 3"},
		"just ends":     {`exit 0`, "the connection ended"},
		"no JSON":       {`echo Welcome; sleep 30`, "not a cicoria server"},
		"endless line":  {`head -c 9000 /dev/zero; sleep 30`, "not a cicoria server"},
		"unknown frame": {ok + `printf '\143\000\000\000\000'; sleep 30`, "does not understand"},
		"huge frame":    {ok + `printf '\002\377\377\377\377'; sleep 30`, "too long"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script(t, 5*time.Second, c.body).wait(t, Offline, c.why)
		})
	}

	t.Run("silent", func(t *testing.T) {
		t.Parallel()
		script(t, 200*time.Millisecond, ok+"sleep 30").wait(t, Offline, "no answer for 200ms")
	})

	t.Run("not there", func(t *testing.T) {
		t.Parallel()
		open(t, "a", time.Second, "/no/such/command").wait(t, Offline, "no such file")
	})
}

// A server of another version is not asked again.
func TestVersionMismatch(t *testing.T) {
	for v, why := range map[string]string{"0": "another version", "99": "on this PC is older", "-1": "another version"} {
		runs := filepath.Join(t.TempDir(), "runs")

		l := script(t, 5*time.Second, `echo x >> `+runs+`; echo '{"v":`+v+`,"why":"version"}'`)
		l.wait(t, Refused, why)
		time.Sleep(100 * time.Millisecond)

		if data, _ := os.ReadFile(runs); string(data) != "x\n" {
			t.Errorf("version %s: it ran %d times", v, len(data)/2)
		}
	}
}

// Sending never waits: a peer that does not read is dropped once too far behind.
func TestSlowPeerIsDropped(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()

	p := newPeer(a)

	part := make([]byte, maxQueued/4)
	for range 10 {
		p.queue(part)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.closed || p.buf != nil {
		t.Errorf("closed %v with %d bytes queued", p.closed, len(p.buf))
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		" a\tb\x1b]0;title\x07\u202ec\x00 ": "a bc",
		"\xff\xfe":                          "",
		strings.Repeat("é", 300):            strings.Repeat("é", maxWhy-1) + "…",
	} {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClock(t *testing.T) {
	now := time.Date(2026, 5, 4, 12, 0, 0, 0, time.Local)
	if got := clock(now.Add(-time.Hour), now) + " " + clock(now.AddDate(0, 0, -1), now); got != "11:00 2026-05-03" {
		t.Error(got)
	}
}
