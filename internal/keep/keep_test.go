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
	"bytes"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer

	frames := []struct {
		t byte
		p []byte
	}{{frameInput, []byte("hi")}, {frameResize, resizePayload(180, 50)}, {frameExit, []byte{3}}, {frameOutput, nil}}

	for _, f := range frames {
		if err := writeFrame(&buf, f.t, f.p); err != nil {
			t.Fatal(err)
		}
	}

	for _, f := range frames {
		typ, p, err := readFrame(&buf)
		if err != nil || typ != f.t || !bytes.Equal(p, f.p) && len(f.p) > 0 {
			t.Fatalf("read %d %q %v, want %d %q", typ, p, err, f.t, f.p)
		}
	}

	if _, _, err := readFrame(&buf); !errors.Is(err, io.EOF) {
		t.Errorf("after the last frame: %v", err)
	}

	if writeFrame(&buf, frameOutput, make([]byte, maxFrame+1)) == nil {
		t.Error("a frame over 1 MiB was written")
	}

	if _, _, err := readFrame(bytes.NewReader([]byte{2, 0xff, 0xff, 0xff, 0xff})); err == nil {
		t.Error("a frame over 1 MiB was read")
	}
}

// A second client is told the first has the screen, takes it over when it
// asks, and gets the child's exit status.
func TestHolderBusyTakeover(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "k.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	h := &holder{argv: []string{"cat"}, logger: log.New(io.Discard, "", 0)}
	done := make(chan int, 1)

	go func() { done <- h.serve(ln) }()

	dial := func(takeover bool) (*peer, *bufio.Reader, error) {
		c, dialErr := net.Dial("unix", sock)
		if dialErr != nil {
			t.Fatal(dialErr)
		}

		return hand(c, hello{V: Version, Op: "attach", Cols: 80, Rows: 24, TTY: "pts/9", From: "test", Takeover: takeover})
	}

	first, firstR, err := dial(false)
	if err != nil {
		t.Fatal(err)
	}

	var b busy
	if _, _, err = dial(false); !errors.As(err, &b) || !strings.Contains(b.by, "pts/9 on test") {
		t.Fatalf("second attach: %v", err)
	}

	second, secondR, err := dial(true)
	if err != nil {
		t.Fatal(err)
	}

	if typ, p, readErr := readFrame(firstR); readErr != nil || typ != frameDetach || !bytes.Equal(p, []byte{detachTakeover}) {
		t.Fatalf("first client got %d %v %v, want a detach", typ, p, readErr)
	}

	_ = first.Close()

	if err = second.send(frameInput, []byte("ping\n")); err != nil {
		t.Fatal(err)
	}

	var out []byte

	for !bytes.Contains(out, []byte("ping")) {
		typ, p, readErr := readFrame(secondR)
		if readErr != nil || typ != frameOutput {
			t.Fatalf("second client got %d %v, want the echo", typ, readErr)
		}

		out = append(out, p...)
	}

	_ = second.send(frameInput, []byte{4}) // ctrl+d ends cat

	for {
		typ, p, readErr := readFrame(secondR)
		if readErr != nil {
			t.Fatal(readErr)
		}

		if typ == frameExit {
			if !bytes.Equal(p, []byte{0}) {
				t.Errorf("exit status %v", p)
			}

			break
		}
	}

	select {
	case status := <-done:
		if status != 0 {
			t.Errorf("serve returned %d", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the holder did not end with its child")
	}
}

func TestModes(t *testing.T) {
	var m modes

	// Split inside sequences, several parameters, set then reset, the
	// keyboard protocol pushed twice and popped once, modifyOtherKeys.
	for _, chunk := range []string{
		"hello\x1b[?1049h\x1b[?10", "00;1006;1004h text \x1b", "[?1006l\x1b[>1u\x1b[>3u\x1b[<u",
		"\x1b[?2026h\x1b[2J\x1b]0;title\a\x1b[?25l\x1b[>4;2m\x1b[1m",
	} {
		m.scan([]byte(chunk))
	}

	want := "\x1b[?25l\x1b[?1000h\x1b[?1004h\x1b[?1006l\x1b[?1049h\x1b[>4;2m\x1b[>1u"
	if got := string(m.replay()); got != want {
		t.Errorf("replay = %q, want %q", got, want)
	}

	if !m.on[focusMode] || !m.on[syncMode] {
		t.Errorf("modes on = %v", m.on)
	}

	m.scan([]byte("\x1b[?1004;1049;1000l\x1b[<2u\x1b[>4m\x1b[?25h"))

	want = "\x1b[?25h\x1b[?1000l\x1b[?1004l\x1b[?1006l\x1b[?1049l\x1b[>4m"
	if got := string(m.replay()); got != want {
		t.Errorf("after reset, replay = %q, want %q", got, want)
	}

	// CSI = flags ; mode u changes the top of the stack, pushing nothing.
	m.scan([]byte("\x1b[>1u\x1b[=8u\x1b[=3;2u\x1b[=1;3u"))

	if want := []string{"10"}; !slices.Equal(m.kitty, want) {
		t.Errorf("kitty stack = %v, want %v", m.kitty, want)
	}
}

// A client that does not read is dropped once more than 4 MiB wait for it,
// besides the frames being written.
func TestSinkDropsSlowClient(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()

	s := newSink(&peer{Conn: a})
	chunk := make([]byte, maxFrame)

	for i := range 3 * maxQueued / maxFrame {
		if s.queue(frameOutput, chunk); s.reason() != "" {
			if i < maxQueued/maxFrame-1 { // frame heads take a little room
				t.Fatalf("dropped after %d MiB", i)
			}

			return
		}
	}

	t.Fatal("a client that never reads was not dropped")
}

// A terminal that attaches later is told the modes on first, and the child
// hears that focus came back.
func TestHolderReplaysModes(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "k.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	h := &holder{argv: []string{"sh", "-c", `printf '\033[?1004h\033[?1049hready\n'; exec cat`}, logger: log.New(io.Discard, "", 0)}

	go h.serve(ln)

	attach := func() (*peer, *bufio.Reader) {
		c, dialErr := net.Dial("unix", sock)
		if dialErr != nil {
			t.Fatal(dialErr)
		}

		p, r, helloErr := hand(c, hello{V: Version, Op: opAttach, Cols: 80, Rows: 24})
		if helloErr != nil {
			t.Fatal(helloErr)
		}

		return p, r
	}

	until := func(r *bufio.Reader, want string) string {
		var out []byte

		for !bytes.Contains(out, []byte(want)) {
			typ, p, readErr := readFrame(r)
			if readErr != nil || typ != frameOutput {
				t.Fatalf("got %d %v before %q, after %q", typ, readErr, want, out)
			}

			out = append(out, p...)
		}

		return string(out)
	}

	first, r := attach()
	until(r, "ready")

	_ = first.Close()

	time.Sleep(100 * time.Millisecond) // the holder sees the first one go

	second, r := attach()
	defer func() { _ = second.send(frameInput, []byte{4}) }()

	if out := until(r, "[I"); !strings.HasPrefix(out, "\x1b[?1004h\x1b[?1049h") {
		t.Errorf("a new terminal got %q, want the modes first", out)
	}
}

// Output long after the reply still reaches the client: the reply's write
// deadline does not stay on the connection.
func TestHolderOutputAfterWriteTimeout(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "k.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	h := &holder{
		argv: []string{"sh", "-c", "sleep 0.5; echo late"}, logger: log.New(io.Discard, "", 0),
		timeout: 100 * time.Millisecond,
	}

	go h.serve(ln)

	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	_, r, err := hand(c, hello{V: Version, Op: opAttach, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}

	var out []byte

	for {
		typ, p, readErr := readFrame(r)
		if readErr != nil {
			t.Fatalf("lost the holder after %q: %v", out, readErr)
		}

		if typ == frameExit {
			break
		}

		out = append(out, p...)
	}

	if !bytes.Contains(out, []byte("late")) {
		t.Errorf("got %q, want the late output", out)
	}
}

// With no client for stopAfter the child is stopped and serve returns; a
// client attaching meanwhile cancels the timer.
func TestHolderStopAfter(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "k.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	const stopAfter = 300 * time.Millisecond

	h := &holder{argv: []string{"cat"}, logger: log.New(io.Discard, "", 0), stopAfter: stopAfter}
	done := make(chan int, 1)

	go func() { done <- h.serve(ln) }()

	attach := func() *peer {
		c, dialErr := net.Dial("unix", sock)
		if dialErr != nil {
			t.Fatal(dialErr)
		}

		p, _, handErr := hand(c, hello{V: Version, Op: opAttach, Cols: 80, Rows: 24})
		if handErr != nil {
			t.Fatal(handErr)
		}

		return p
	}

	_ = attach().Close()

	time.Sleep(stopAfter / 3)

	second := attach()

	select {
	case <-done:
		t.Fatal("stopped with a client attached")
	case <-time.After(2 * stopAfter):
	}

	_ = second.Close()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the holder did not stop with no client")
	}
}

// A detach asked by anyone but the child is refused, and the client stays.
func TestHolderDetachOnlyFromChild(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "k.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	h := &holder{argv: []string{"cat"}, logger: log.New(io.Discard, "", 0)}

	go h.serve(ln)

	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	p, _, err := hand(c, hello{V: Version, Op: opAttach, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = p.Close() }()

	if err = Detach(sock); err != nil {
		t.Fatal(err)
	}

	time.Sleep(100 * time.Millisecond)

	h.mu.Lock()
	still := h.client != nil
	h.mu.Unlock()

	if _, known := peerPID(p.Conn); known && !still {
		t.Error("a detach from outside cicoria let the client go")
	}

	// As the child would ask it.
	h.detachAsked(0)

	h.mu.Lock()
	still = h.client != nil
	h.mu.Unlock()

	if still {
		t.Error("the client stayed after a detach")
	}
}

// An info hello says the dir and who is attached, and does not attach.
func TestHolderInfo(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "k.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	h := &holder{dir: "/work/proj", argv: []string{"cat"}, logger: log.New(io.Discard, "", 0)}
	start := time.Now()

	go h.serve(ln)

	in, err := askInfo(sock)
	if err != nil || in.Dir != "/work/proj" || in.Attached || in.Since.Before(start.Add(-time.Second)) {
		t.Fatalf("before attach: %+v %v", in, err)
	}

	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	p, _, err := hand(c, hello{V: Version, Op: opAttach, Cols: 80, Rows: 24, TTY: "pts/9", From: "test"})
	if err != nil {
		t.Fatal(err)
	}

	in, err = askInfo(sock)
	if err != nil || !in.Attached || in.TTY != "pts/9" || in.From != "test" {
		t.Fatalf("attached: %+v %v", in, err)
	}

	attachedAt := in.Since

	h.detachAsked(0)

	_ = p.Close()

	in, err = askInfo(sock)
	if err != nil || in.Attached || in.TTY != "" || in.Since.Before(attachedAt) {
		t.Fatalf("detached: %+v %v", in, err)
	}

	// The info hellos did not count as clients: the next attach is not busy.
	c, err = net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	if p, _, err = hand(c, hello{V: Version, Op: opAttach, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}

	_ = p.Close()
}

// Kept skips a socket nobody listens on, and lists a holder of another
// version, which refuses the hello, by its state dir.
func TestKeptStaleAndOtherVersion(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", root)

	stale := filepath.Join(root, "cicoria", "aaaa", "keep.sock")
	other := filepath.Join(root, "cicoria", "bbbb", "keep.sock")

	for _, sock := range []string{stale, other} {
		if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	ln, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}

	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()

	if kept := Kept(); len(kept) != 0 {
		t.Fatalf("a stale socket was listed: %+v", kept)
	}

	ln, err = net.Listen("unix", other)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = ln.Close() }()

	go func() {
		c, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}

		_, _ = bufio.NewReader(c).ReadSlice('\n')
		_, _ = c.Write([]byte(`{"v":2,"ok":false,"why":"version"}` + "\n"))
		_ = c.Close()
	}()

	if kept := Kept(); len(kept) != 1 || kept[0].OK || kept[0].Dir != filepath.Dir(other) {
		t.Fatalf("another version: %+v", kept)
	}
}
