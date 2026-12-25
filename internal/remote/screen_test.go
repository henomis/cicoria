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
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"

	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/term"
)

// run shares a session whose agent is a shell script.
func (s *Server) run(t *testing.T, id, script string) *term.Terminal {
	t.Helper()

	tm, err := term.Start(exec.Command("sh", "-c", script), 80, 24)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tm.Close() })
	s.Share(id, tm)

	return tm
}

// differs tells how what two terminals show differs, to the cell.
func differs(a, b *term.Terminal) string {
	la, lb := a.Snapshot(), b.Snapshot()
	if len(la) != len(lb) {
		return fmt.Sprintf("%d and %d lines", len(la), len(lb))
	}

	for y := range la {
		if len(la[y]) != len(lb[y]) {
			return fmt.Sprintf("line %d: %d and %d cells", y, len(la[y]), len(lb[y]))
		}

		for x := range la[y] {
			if !la[y][x].Equal(&lb[y][x]) {
				return fmt.Sprintf("%d,%d: %+v and %+v", x, y, la[y][x], lb[y][x])
			}
		}
	}

	ax, ay, av := a.Cursor()
	bx, by, bv := b.Cursor()

	state := func(t *term.Terminal, x, y int, visible bool) string {
		return fmt.Sprintf("%d,%d %v %v %d %q", x, y, visible, t.OwnsScrolling(), t.Scrolled(), t.Title())
	}
	if sa, sb := state(a, ax, ay, av), state(b, bx, by, bv); sa != sb {
		return sa + " and " + sb
	}

	if a.Render() != b.Render() || a.String() != b.String() {
		return "Render or String"
	}

	return ""
}

func same(t *testing.T, here, there *term.Terminal) {
	t.Helper()

	diff := ""

	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if diff = differs(there, here); diff == "" && !here.Offline() {
			return
		}
	}

	t.Fatalf("the server and the PC differ (offline: %v): %s", here.Offline(), diff)
}

func shows(t *testing.T, tm *term.Terminal, text string) {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(tm.String(), text); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never came: %q; offline: %v, ended: %q, screen:\n%s", text, tm.Offline(), tm.Ended(), tm.String())
		}
	}
}

var enter = uv.Key{Code: uv.KeyEnter}

// What a program draws comes over cell by cell, through every change of
// screen, mode and size.
func TestScreenIsTheSame(t *testing.T) {
	s := serve(t)
	there := s.run(t, "a", `
stty -echo
printf '\033]0;the è title\007plain \033[1;3;31mbold\033[0m \033[38;5;200;48;2;1;2;3mcolors\033[0m \033[4:3;58;5;9mcurly\033[0m \033[7;9mrev\033[0m\n'
printf 'wide 日本語 e\314\201 👩‍👩‍👧 \342\270\273 <&>\n'
printf '\033]8;id=1;https://example.com/?a=1&b=2\007link\033]8;;\007 \033[44mto the end\033[K\033[0m\none'
read x; printf '\033[?1049h\033[?25l\033[5;10Halt 日\033[?1000h two'
read x; printf '\033[?1000l\033[?1049l\033[?25h back three'
read x; seq 1 60; printf 'four'
read x; printf '\033[2J\033[Hfive\a'; exec cat`)

	l := connect(t, "a")
	here := l.Terminal("a", 80, 24)

	for _, step := range []string{"one", "two", "three", "four", "five"} {
		shows(t, here, step)
		same(t, here, there)

		for _, size := range [][2]int{{41, 9}, {120, 30}, {80, 24}} {
			here.Resize(size[0], size[1])
			until(t, "the new size", func() bool { sc := there.Screen(); return sc.Width == size[0] && sc.Height == size[1] })
			same(t, here, there)
		}

		here.SendKey(enter)
	}

	until(t, "the bell", here.TakeBell)

	if here.TakeBell() {
		t.Error("the bell rang twice")
	}

	here.Resize(100_000, -3)
	until(t, "a sane size", func() bool { sc := there.Screen(); return sc.Width == term.MaxWidth && sc.Height == 1 })
}

func TestFullScreenProgram(t *testing.T) {
	vim, err := exec.LookPath("vim")
	if err != nil {
		t.Skip("vim is not installed")
	}

	s := serve(t)
	there := s.run(t, "a", "exec "+vim+" -u NONE -i NONE -n -c 'syntax on' -c 'set number hlsearch' server.go")

	// While it starts, vim can miss that its terminal is resized.
	shows(t, there, "Licensed under")
	time.Sleep(200 * time.Millisecond)

	here := connect(t, "a").Terminal("a", 90, 30)
	shows(t, here, "Licensed under")

	for _, keys := range []string{"/func\r", "\x04", "\x04", ":vsplit\r", "Goadded 日本\x1b", "gg", ":set nonumber\r"} {
		here.Type(keys)
		time.Sleep(50 * time.Millisecond)
		same(t, here, there)
	}

	here.Type(":q!\r:q!\r")
	until(t, "vim to exit", func() bool {
		select {
		case <-here.Done():
			return true
		default:
			return false
		}
	})
}

// Scrolled back, the older lines come from the server; a key goes to the end.
func TestScrollBack(t *testing.T) {
	s := serve(t)
	there := s.run(t, "a", `stty -echo; echo ready; read x; for i in $(seq 1 200); do printf 'line \033[3%dm%d\033[0m\n' $((i%8)) $i; done; echo end; exec cat`)
	here := connect(t, "a").Terminal("a", 40, 10)

	shows(t, here, "ready")
	here.SendKey(enter)
	shows(t, here, "end")

	for _, lines := range []int{4, 3, 50, 1000, -20, 7} {
		here.Scroll(lines)
		until(t, "the scroll", func() bool { return there.Scrolled() == here.Scrolled() })
		same(t, here, there)
	}

	// What an agent asks is read from the screen itself.
	if !strings.Contains(here.String(), "end") || strings.Contains(here.Render(), "end") {
		t.Errorf("scrolled back: String %q, Render %q", here.String(), here.Render())
	}

	here.SendKey(uv.Key{Code: 'x', Text: "x"})
	until(t, "the end", func() bool { return here.Scrolled() == 0 })
	same(t, here, there)
}

// The server encodes the input, in the modes its agent is in, and answers its
// queries: neither happens on the PC again.
func TestInputIsEncodedOnce(t *testing.T) {
	s := serve(t)
	there := s.run(t, "a", `stty raw -echo; printf '\033[?1h\033[?2004h\033[?1002h\033[?1006h\033[cready\r\n'; exec cat -v`)
	here := connect(t, "a").Terminal("a", 80, 24)
	shows(t, here, "ready")

	here.SendKey(uv.Key{Code: uv.KeyUp})
	here.SendKey(uv.Key{Code: uv.KeyEnd, Mod: uv.ModCtrl})
	here.Paste("a\tb")
	here.SendMouse(uv.MouseClickEvent{X: 4, Y: 2, Button: uv.MouseLeft})
	here.SendMouse(uv.MouseMotionEvent{X: 5, Y: 2, Button: uv.MouseLeft})
	here.SendMouse(uv.MouseWheelEvent{X: 5, Y: 2, Button: uv.MouseWheelUp})
	here.SendMouse(uv.MouseReleaseEvent{X: 5, Y: 2, Button: uv.MouseLeft})
	here.Type("è.")

	shows(t, here, "M-CM-(.")

	want := `^[OA^[[1;5F^[[200~a` + "\tb" + `^[[201~^[[<0;5;3M^[[<32;6;3M^[[<64;6;3M^[[<0;6;3mM-CM-(.`

	got := strings.ReplaceAll(strings.SplitN(there.String(), "ready", 2)[1], "\n", "")
	if i := strings.Index(got, "c^[OA"); i < 0 || strings.Count(got[:i+1], "^[[?") != 1 {
		t.Errorf("the query was not answered once: %q", got)
	} else if got = got[i+1:]; strings.Join(strings.Fields(got), "") != strings.Join(strings.Fields(want), "") {
		t.Errorf("the agent read\n%q, want\n%q", got, want)
	}
}

// A link that breaks leaves the last screen and refuses input; back, it shows
// what is there now. Another PC of another size gets the same screen.
func TestReconnectAndTakeover(t *testing.T) {
	s := serve(t)
	there := s.run(t, "a", `stty -echo; printf '\033[32mfirst\033[0m\n'; while read -r x; do echo "got $x"; done`)

	l := connect(t, "a")
	here := l.Terminal("a", 60, 12)
	shows(t, here, "first")

	_ = s.Close()

	until(t, "offline", here.Offline)
	here.Type("lost\n")
	here.Scroll(3)
	here.Resize(50, 11)
	there.Type("meanwhile\n")
	shows(t, there, "got meanwhile")

	if got := here.String(); !strings.Contains(got, "first") || strings.Contains(got, "got") {
		t.Errorf("offline it shows %q", got)
	}

	s = again(t)
	s.Share("a", there)

	shows(t, here, "got meanwhile")
	same(t, here, there)

	other := connect(t, "b")
	second := other.Terminal("a", 100, 20)
	other.wait(t, Busy, "")

	if !second.Offline() {
		t.Error("it is online with no connection")
	}

	other.TakeOver()
	shows(t, second, "got meanwhile")
	same(t, second, there)
	l.wait(t, Taken, "")

	here.Type("evicted\n")
	second.Type("mine\n")
	shows(t, second, "got mine")
	same(t, second, there)

	if got := there.String(); !here.Offline() || strings.Contains(got, "lost") || strings.Contains(got, "evicted") {
		t.Errorf("offline: %v, and the agent shows %q", here.Offline(), got)
	}

	select {
	case <-here.Done():
		t.Error("the agent is said to have exited")
	default:
	}
}

// The end of the agent, of the session and of the connection are told apart.
func TestEnds(t *testing.T) {
	s := serve(t)
	s.run(t, "fails", `echo last words; read x; exit 3`)
	s.run(t, "closed", `echo here; exec cat`)
	s.run(t, "again", `echo here; exec cat`)

	l := connect(t, "a")
	fails, closed, restarted, none := l.Terminal("fails", 80, 24), l.Terminal("closed", 80, 24), l.Terminal("again", 80, 24), l.Terminal("no", 80, 24)

	until(t, "unknown", func() bool { return none.Ended() == "no agent runs in that session" })
	shows(t, fails, "last words")
	shows(t, closed, "here")
	shows(t, restarted, "here")

	fails.SendKey(enter)
	<-fails.Done()

	if err := fails.Err(); err == nil || err.Error() != "exit status 3" || fails.Ended() != "" || fails.Offline() {
		t.Errorf("after the exit: %v, ended %q, offline %v", err, fails.Ended(), fails.Offline())
	}

	if !strings.Contains(fails.String(), "last words") {
		t.Errorf("the last screen is gone: %q", fails.String())
	}

	s.Share("closed", nil)
	s.run(t, "again", `echo new; exec cat`)
	until(t, "closed", func() bool { return closed.Ended() == "the session was closed" })
	until(t, "restarted", func() bool { return restarted.Ended() == "the agent was started again" })

	select {
	case <-closed.Done():
		t.Error("the end of a session is taken for that of its agent")
	default:
	}

	// One closed here leaves the agent alone, and no view behind.
	late := l.Terminal("again", 80, 24)
	shows(t, late, "new")

	_ = late.Close()
	<-late.Done()

	until(t, "no views", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.views) == 0 })

	// An agent that had ended before still shows what it left.
	after := l.Terminal("fails", 80, 24)
	<-after.Done()

	if !strings.Contains(after.String(), "last words") || after.Err() == nil {
		t.Errorf("an agent that had ended shows %q, %v", after.String(), after.Err())
	}
}

func frame(t byte, v any) []byte {
	var data []byte
	if v != nil {
		data, _ = json.Marshal(v) //nolint:errchkjson // the messages always encode
	}

	return keep.AppendFrame(nil, t, data)
}

// next reads up to the next screen and draws it on s.
func next(t *testing.T, r *bufio.Reader, s *term.Screen) int {
	t.Helper()

	typ, payload, err := keep.ReadFrame(r)
	if err != nil || typ != frameScreen {
		t.Fatalf("got frame %d %q, %v", typ, payload, err)
	}

	var msg screenMsg
	if err = json.Unmarshal(payload, &msg); err == nil {
		*s, err = decodeScreen(&msg, *s)
	}

	if err != nil {
		t.Fatal(err)
	}

	return len(payload)
}

// A PC that does not keep up is sent no more than maxUnacked and a screen;
// once it does it gets the newest one, and none of those between.
func TestSlowClientSkips(t *testing.T) {
	s := serve(t)
	there := s.run(t, "a", `read x; i=0; while [ $i -lt 150 ]; do i=$((i+1)); seq $i $((i+40)); sleep 0.005; done; echo; echo the end; exec cat`)
	c, r := dial(t, s, hi("a", false))
	answer(t, r)

	_, _ = c.Write(frame(frameSubscribe, subscribeMsg{N: 1, ID: "a", W: 200, H: 50}))

	there.SendKey(enter)

	_ = c.SetDeadline(time.Now().Add(30 * time.Second))

	// It is alive, but acks nothing.
	drawn := make(chan struct{})
	pings := time.NewTicker(50 * time.Millisecond)

	go func() {
		defer close(drawn)

		for !strings.Contains(there.String(), "the end") {
			time.Sleep(20 * time.Millisecond)
		}
	}()

	for ended := false; !ended; {
		select {
		case <-pings.C:
			_, _ = c.Write(frame(framePing, nil))
		case <-drawn:
			ended = true
		}
	}

	if s.connected() == nil {
		t.Fatal("it was dropped for being slow")
	}

	s.mu.Lock()

	sum, queued := 0, 0
	for _, n := range s.unacked {
		sum += n
	}

	waiting := len(s.unacked)

	s.client.mu.Lock()
	queued = len(s.client.buf)
	s.client.mu.Unlock()
	s.mu.Unlock()

	if sum > 2*maxUnacked || queued > 2*maxUnacked || waiting == 0 {
		t.Fatalf("%d bytes in %d screens on their way, %d queued", sum, waiting, queued)
	}

	var screen term.Screen

	after := 0

	for {
		typ, _ := r.Peek(1)
		if typ[0] == framePong {
			_, _, _ = keep.ReadFrame(r)
			continue
		}

		next(t, r, &screen)

		_, _ = c.Write(frame(frameAck, nil))

		if waiting--; waiting < 0 {
			after++
		}

		if strings.Contains(uv.Lines(screen.Lines).String(), "the end") {
			break
		}
	}

	if after > 2 {
		t.Errorf("it took %d screens more to get to the newest", after)
	}
}

// An agent that does not read keeps nobody waiting: not the PC, not one that
// takes over, not the other sessions, not who looks at its screen.
func TestAgentThatDoesNotRead(t *testing.T) {
	s := serve(t)
	there := s.run(t, "deaf", `stty raw -echo; echo ready; sleep 1000`)
	s.run(t, "other", `exec cat`)

	first := connect(t, "a")
	deaf := first.Terminal("deaf", 80, 24)
	shows(t, deaf, "ready")

	big := strings.Repeat("x", maxFrame/2)

	began := time.Now()

	for range 6 {
		deaf.Paste(big)
		time.Sleep(20 * time.Millisecond)
	}

	deaf.Resize(70, 20)
	there.Paste(big) // as the server itself does from its queue

	second := connect(t, "b")
	second.wait(t, Busy, "")
	second.TakeOver()
	second.wait(t, Connected, "")

	other := second.Terminal("other", 80, 24)

	until(t, "the other session", func() bool { return !other.Offline() })
	other.Type("hello\n")
	shows(t, other, "hello")
	shows(t, second.Terminal("deaf", 75, 21), "ready")

	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("it took %v", took)
	}

	began = time.Now()
	_ = there.Close()

	if took := time.Since(began); took > time.Second {
		t.Errorf("closing it took %v", took)
	}
}

// However fast the PC that was connected sends, nothing of it gets to the
// agent once another one took its place.
func TestNothingAfterTakeover(t *testing.T) {
	s := serve(t)
	got := filepath.Join(t.TempDir(), "got")
	there := s.run(t, "a", `stty raw -echo; echo ready; exec cat > `+got)
	shows(t, there, "ready")

	old, oldR := dial(t, s, hi("a", false))
	answer(t, oldR)

	_, _ = old.Write(frame(frameSubscribe, subscribeMsg{N: 1, ID: "a", W: 80, H: 24}))

	go func() {
		for {
			if _, err := old.Write(frame(frameInput, inputMsg{N: 1, Input: term.Input{Kind: term.InputType, Text: "o"}})); err != nil {
				return
			}
		}
	}()

	until(t, "input", func() bool { st, _ := os.Stat(got); return st != nil && st.Size() > 1000 })

	c, r := dial(t, s, hi("b", true))
	answer(t, r)

	_, _ = c.Write(slices.Concat(
		frame(frameSubscribe, subscribeMsg{N: 1, ID: "a", W: 80, H: 24}),
		frame(frameInput, inputMsg{N: 1, Input: term.Input{Kind: term.InputType, Text: "N"}}),
	))

	var data []byte

	until(t, "the new input", func() bool { data, _ = os.ReadFile(got); return strings.Contains(string(data), "N") })
	time.Sleep(200 * time.Millisecond)

	if data, _ = os.ReadFile(got); !strings.HasSuffix(string(data), "N") {
		t.Error("the agent got input of the PC that was taken over")
	}
}

// What only looks wrong does not cost the connection: a cursor put back where
// it was before a shrink, a click beside the largest screen, a paste too large
// to send. A scroll that ends elsewhere than the PC guessed is put right.
func TestOddButFine(t *testing.T) {
	s := serve(t)
	there := s.run(t, "a", `stty -echo; printf '\033[1;70H\0337ready'; read x; printf '\0338'; read x; seq 1 50; exec cat`)
	l := connect(t, "a")
	here := l.Terminal("a", 80, 24)
	shows(t, here, "ready")

	here.Resize(40, 10)
	until(t, "the new size", func() bool { return there.Screen().Width == 40 })
	here.SendKey(enter)
	until(t, "the cursor off the screen", func() bool { x, _, _ := there.Cursor(); return x >= 40 })
	until(t, "the cursor at the edge", func() bool { x, _, _ := here.Cursor(); return x == 39 })

	here.SendKey(enter)
	shows(t, here, "50")

	here.Paste(strings.Repeat("<", 200_000))

	if !l.TakeTooLarge() || l.TakeTooLarge() {
		t.Error("a paste too large is not told once")
	}

	if err := there.Apply(term.Input{Kind: term.InputClick, X: 600}); err != nil {
		t.Errorf("a click beside the screen: %v", err)
	}

	here.Scroll(3)
	until(t, "the scroll", func() bool { return there.Scrolled() == 3 })
	time.Sleep(50 * time.Millisecond) // the PC is sent where it ended
	same(t, here, there)
	here.SendKey(uv.Key{Code: 'x', Text: "x"})
	here.Scroll(3)
	same(t, here, there)

	if st := l.Status(); st.State != Connected {
		t.Errorf("the link is %+v", st)
	}
}

func TestServerDropsBadTerminalFrames(t *testing.T) {
	s := serve(t)
	s.run(t, "a", `exec cat`)

	sub := string(frame(frameSubscribe, subscribeMsg{N: 1, ID: "a", W: 80, H: 24}))
	in := func(i term.Input) string { return sub + string(frame(frameInput, inputMsg{N: 1, Input: i})) }

	for name, sent := range map[string]string{
		"no JSON":        string(keep.AppendFrame(nil, frameSubscribe, []byte("{"))),
		"same number":    sub + sub,
		"unknown input":  in(term.Input{Kind: "eval"}),
		"input no JSON":  sub + string(keep.AppendFrame(nil, frameInput, nil)),
		"leave no JSON":  sub + string(keep.AppendFrame(nil, frameLeave, []byte("x"))),
		"ack of nothing": string(frame(frameAck, nil)),
		"ack that talks": sub + string(keep.AppendFrame(nil, frameAck, []byte("x"))),
		"screen":         string(frame(frameScreen, screenMsg{})),
	} {
		_, r := dial(t, s, hi("a", false)+sent)
		answer(t, r)

		for {
			if _, _, err := keep.ReadFrame(r); err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					t.Errorf("%s: the connection was left open", name)
				}

				break
			}
		}
	}
}

func TestDecodeScreen(t *testing.T) {
	before := term.Screen{Width: 4, Height: 2, Lines: blank(4, 2)}

	for name, bad := range map[string]string{
		"no size":          `{"full":true}`,
		"huge":             `{"full":true,"w":100000,"h":100000}`,
		"other size":       `{"w":5,"h":2}`,
		"cursor out":       `{"w":4,"h":2,"x":4}`,
		"back too far":     `{"w":4,"h":2,"back":2,"hist":1}`,
		"no such line":     `{"w":4,"h":2,"r":{"2":[]}}`,
		"negative line":    `{"w":4,"h":2,"r":{"-1":[]}}`,
		"too long":         `{"w":4,"h":2,"r":{"0":[{"t":"abcde"}]}}`,
		"too many empty":   `{"w":4,"h":2,"r":{"0":[{"n":1000000000}]}}`,
		"negative count":   `{"w":4,"h":2,"r":{"0":[{"n":-1}]}}`,
		"too wide":         `{"w":4,"h":2,"r":{"0":[{"t":"a","w":99}]}}`,
		"no such color":    `{"w":4,"h":2,"r":{"0":[{"t":"a","f":17}]}}`,
		"no such line art": `{"w":4,"h":2,"r":{"0":[{"t":"a","u":9}]}}`,
		"not runs":         `{"w":4,"h":2,"r":{"0":"abc"}}`,
	} {
		var msg screenMsg
		if err := json.Unmarshal([]byte(bad), &msg); err != nil {
			t.Fatal(err)
		}

		if _, err := decodeScreen(&msg, before); err == nil {
			t.Errorf("%s: taken", name)
		}
	}

	// Control characters do not get through, in whatever they come.
	var msg screenMsg
	if err := json.Unmarshal([]byte(`{"w":4,"h":2,"title":"a\u001b]0;b\u0007","r":{
		"0":[{"t":"\u001b\u009b\n"},{"t":"a\u001b[2J","w":2}],
		"1":[{"t":"x","l":"http://a\u0007\u001b[2J"},{"t":"y","l":"u","p":"\u009c"}]}}`), &msg); err != nil {
		t.Fatal(err)
	}

	s, err := decodeScreen(&msg, before)
	if err != nil {
		t.Fatal(err)
	}

	if out := uv.Lines(s.Lines).Render() + s.Title; strings.ContainsAny(out, "\x1b\x07\u009b\u009c") {
		t.Errorf("it would write %q", out)
	}
}

// A line whose hyperlinks do not fit goes without them, and a screen that does
// not fit one frame goes in several.
func TestHugeScreen(t *testing.T) {
	line := uv.NewLine(term.MaxWidth)
	for x := range line {
		line[x] = uv.Cell{Content: "x", Width: 1, Link: uv.Link{URL: strings.Repeat("u", 3000) + fmt.Sprint(x)}}
	}

	if data := encodeLine(line, true); len(data) > maxLine || !strings.Contains(string(data), "xxxx") {
		t.Errorf("a line of %d bytes", len(data))
	}

	s := serve(t)
	there := s.run(t, "a", `stty -echo; echo ready; read x; i=0; while [ $i -lt 800 ]; do i=$((i+1)); printf '\033]8;;http://%01000d\007x' $i; done; printf 'done'; exec cat`)
	here := connect(t, "a").Terminal("a", 100, 40)
	shows(t, here, "ready")
	here.SendKey(enter)
	shows(t, here, "done")
	same(t, here, there)
}

// How much goes over the link, for the log.
func TestBytesSent(t *testing.T) {
	s := serve(t)
	there := s.run(t, "a", `stty -echo; read x; seq -f '\033[32m%06.0f\033[0m the quick brown fox jumps over the lazy dog' 1 20000 | while read -r l; do printf "$l\n"; done; printf '\033[2m│\033[0m \033[1m>\033[0m the end of a prompt that is being typed '; stty echo; exec cat`)
	c, r := dial(t, s, hi("a", false))
	answer(t, r)

	_, _ = c.Write(frame(frameSubscribe, subscribeMsg{N: 1, ID: "a", W: 160, H: 48}))

	var screen term.Screen

	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	first := next(t, r, &screen)

	_, _ = c.Write(frame(frameAck, nil))

	there.SendKey(enter)

	sent, screens := 0, 0
	for !strings.Contains(uv.Lines(screen.Lines).String(), "the end") {
		sent += next(t, r, &screen)
		screens++

		_, _ = c.Write(frame(frameAck, nil))
	}

	time.Sleep(100 * time.Millisecond)

	key := frame(frameInput, inputMsg{N: 1, Input: term.Input{Kind: term.InputKey, Text: "a", Code: 'a'}})
	_, _ = c.Write(key)
	echo := next(t, r, &screen)

	t.Logf("an empty screen: %d bytes; a burst of 1.2 MB: %d bytes in %d screens; one key: %d bytes there, %d back", first, sent, screens, len(key), echo)

	if len(key) > 100 || echo > 400 {
		t.Errorf("one key takes %d bytes there and %d back", len(key), echo)
	}
}
