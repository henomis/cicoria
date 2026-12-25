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

package term

import (
	"fmt"
	"slices"
	"sync"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
)

// Screen is what a terminal shows, for a cicoria elsewhere to show the same.
type Screen struct {
	Width, Height int
	// Lines are those of the screen, Height of them, and then the lines of
	// the history shown above them while scrolled back: Shown(Back) of them.
	Lines []uv.Line
	// X and Y are where the cursor is, and Hidden says it is not shown.
	X, Y   int
	Hidden bool
	// Owns says the command scrolls by itself: see OwnsScrolling.
	Owns bool
	// History is how many lines have left the screen, and Back how many of
	// them it is scrolled back.
	History, Back int
	Title         string
	// Bells counts how many times the bell rang.
	Bells uint32
}

// Shown is how many lines of the history are on a screen scrolled back.
func (s *Screen) Shown(back int) int { return min(back, s.Height) }

// Screen returns what the terminal shows now. Its lines are never changed.
func (t *Terminal) Screen() Screen {
	t.mu.Lock()
	defer t.mu.Unlock()

	at := t.emu.CursorPosition()
	s := Screen{
		Width: t.emu.Width(), Height: t.emu.Height(), X: at.X, Y: at.Y, Hidden: t.cursorHidden.Load(),
		Owns: t.owns(), History: t.emu.ScrollbackLen(), Back: t.scrolled(), Title: t.Title(), Bells: t.bells.Load(),
	}

	// The emulator puts a cursor saved before a shrink back where it was, off
	// the screen.
	s.X, s.Y = max(min(s.X, s.Width-1), 0), max(min(s.Y, s.Height-1), 0)

	shown := s.Shown(s.Back)
	s.Lines = make([]uv.Line, 0, s.Height+shown)

	for y := range s.Height {
		s.Lines = append(s.Lines, t.line(y))
	}

	for i := range shown {
		line := t.emu.Scrollback().Line(s.History - s.Back + i)
		s.Lines = append(s.Lines, line[:min(len(line), s.Width)])
	}

	return s
}

// Changes counts the changes that Updates signals.
func (t *Terminal) Changes() uint64 { return t.changes.Load() }

// Watch has wake signalled as Updates is, from now on.
func (t *Terminal) Watch(wake chan struct{}) { t.watcher.Store(&wake) }

// The largest screen another cicoria may ask for. Each cell takes over 100
// bytes, on two screens.
const (
	MaxWidth  = 500
	MaxHeight = 200
)

// Kinds of Input.
const (
	InputKey     = "key"
	InputType    = "type"
	InputPaste   = "paste"
	InputClick   = "click"
	InputRelease = "release"
	InputMotion  = "motion"
	InputWheel   = "wheel"
	InputScroll  = "scroll"
	InputResize  = "resize"
)

// Input is what the user did at a remote terminal. The terminal it is applied
// to encodes it, in the modes its command has asked for by then.
type Input struct {
	Kind string    `json:"k"`
	Text string    `json:"t,omitempty"` // of a key, a paste, or typed
	Code rune      `json:"c,omitempty"`
	Mod  uv.KeyMod `json:"m,omitempty"`
	// X and Y are where the mouse is, or the size asked for.
	X      int            `json:"x,omitempty"`
	Y      int            `json:"y,omitempty"`
	Button uv.MouseButton `json:"b,omitempty"`
	Lines  int            `json:"l,omitempty"` // to scroll back
}

// Apply does to a local terminal what the user did at a remote one. It never
// waits for the command: once that has too much left to read, it gets no more.
// An error is an input that makes no sense.
func (t *Terminal) Apply(in Input) error {
	mouse := uv.Mouse{X: in.X, Y: in.Y, Button: in.Button, Mod: in.Mod}

	switch in.Kind {
	case InputScroll:
		t.Scroll(in.Lines)
		return nil
	case InputResize:
		t.Resize(min(in.X, MaxWidth), min(in.Y, MaxHeight))
		return nil
	case InputClick, InputRelease, InputMotion, InputWheel:
		// The pane there can be larger than the largest screen here.
		t.mu.Lock()
		off := min(in.X, in.Y) < 0 || in.X >= t.emu.Width() || in.Y >= t.emu.Height()
		t.mu.Unlock()

		if off {
			return nil
		}
	case InputKey, InputType, InputPaste:
	default:
		return fmt.Errorf("unknown input %q", in.Kind)
	}

	if t.input.full() {
		return nil
	}

	if in.Kind != InputMotion && in.Kind != InputRelease && in.Kind != InputWheel {
		t.applied.Store(time.Now().UnixNano())
	}

	switch in.Kind {
	case InputKey:
		t.SendKey(uv.Key{Text: in.Text, Code: in.Code, Mod: in.Mod})
	case InputType:
		t.Type(in.Text)
	case InputPaste:
		t.Paste(in.Text)
	case InputClick:
		t.SendMouse(uv.MouseClickEvent(mouse))
	case InputRelease:
		t.SendMouse(uv.MouseReleaseEvent(mouse))
	case InputMotion:
		t.SendMouse(uv.MouseMotionEvent(mouse))
	case InputWheel:
		t.SendMouse(uv.MouseWheelEvent(mouse))
	}

	return nil
}

// TakeInput returns when Apply last gave the command something the user typed,
// or the zero time when it gave nothing since the last call.
func (t *Terminal) TakeInput() time.Time {
	if at := t.applied.Swap(0); at != 0 {
		return time.Unix(0, at)
	}

	return time.Time{}
}

// far is a terminal whose command runs elsewhere. Terminal.mu guards it.
type far struct {
	send  func(Input)
	leave func()
	// width and height are the size asked for: that of screen follows.
	width, height int
	screen        Screen
	offline       bool
	ended         string
	over          bool // Done is closed
}

// NewRemote returns a terminal of the given size that shows one elsewhere. It
// is offline until Show is called. What the user does goes to send, which must
// not wait; leave is called once, by Close.
func NewRemote(width, height int, send func(Input), leave func()) *Terminal {
	return &Terminal{
		far:     &far{send: send, leave: leave, width: max(width, 1), height: max(height, 1), offline: true},
		updates: make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
}

// Show makes s what a remote terminal shows, and the terminal online.
func (t *Terminal) Show(s Screen, bell bool) {
	t.mu.Lock()
	t.far.screen, t.far.offline = s, false
	t.mu.Unlock()

	t.title.Store(s.Title)

	if bell {
		t.bell.Store(true)
	}

	t.notify()
}

// Disconnect puts a remote terminal offline: it keeps its last screen.
func (t *Terminal) Disconnect() {
	t.mu.Lock()
	t.far.offline = true
	t.mu.Unlock()
	t.notify()
}

// End says that a remote terminal shows nothing more, though its command did
// not exit, and why.
func (t *Terminal) End(why string) {
	t.mu.Lock()
	t.far.ended = why
	t.mu.Unlock()
	t.notify()
}

// Exit says that the command of a remote terminal has exited, with err.
func (t *Terminal) Exit(err error) {
	t.mu.Lock()

	if !t.far.over {
		t.far.over, t.exitErr = true, err
		close(t.done)
	}

	t.mu.Unlock()
	t.notify()
}

// Offline reports whether a remote terminal waits for its connection: it
// shows its last screen, and takes no input.
func (t *Terminal) Offline() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.far != nil && t.far.offline
}

// Ended returns why a remote terminal shows nothing more, though its command
// did not exit, as when its session was closed. It is empty while it does.
func (t *Terminal) Ended() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.far == nil {
		return ""
	}

	return t.far.ended
}

// Size returns the size asked for a remote terminal.
func (t *Terminal) Size() (width, height int) {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.far.width, t.far.height
}

// view returns the lines on screen, in the size asked for, as Snapshot does.
// The caller holds mu.
func (f *far) view() []uv.Line {
	live, past := f.screen.Lines[:f.screen.Height], f.screen.Lines[f.screen.Height:]
	from := slices.Concat(past, live[:len(live)-len(past)])

	lines := make([]uv.Line, f.height)
	for y := range lines {
		lines[y] = make(uv.Line, f.width)
		if y < len(from) {
			copy(lines[y], from[y])
		}
	}

	return lines
}

func (f *far) cursor() (x, y int, visible bool) {
	s := &f.screen
	return s.X, s.Y, s.Back == 0 && !s.Hidden && s.X < f.width && s.Y < f.height
}

// scrollFar asks for older lines. That many are said to be shown at once: the
// next key may depend on it.
func (t *Terminal) scrollFar(lines int) {
	t.mu.Lock()

	f := t.far
	if !f.offline {
		f.screen.Back = max(min(f.screen.Back+lines, f.screen.History), 0)
	}
	t.mu.Unlock()

	f.send(Input{Kind: InputScroll, Lines: lines})
}

func (t *Terminal) resizeFar(width, height int) {
	t.mu.Lock()
	same := width == t.far.width && height == t.far.height
	t.far.width, t.far.height = width, height
	t.mu.Unlock()

	if !same {
		t.far.send(Input{Kind: InputResize, X: width, Y: height})
	}
}

func (t *Terminal) mouseFar(m uv.MouseEvent) {
	// The command that does not read the mouse is spared its every move.
	if !t.OwnsScrolling() {
		return
	}

	at := m.Mouse()
	in := Input{X: at.X, Y: at.Y, Button: at.Button, Mod: at.Mod}

	switch m.(type) {
	case uv.MouseClickEvent:
		in.Kind = InputClick
	case uv.MouseReleaseEvent:
		in.Kind = InputRelease
	case uv.MouseMotionEvent:
		in.Kind = InputMotion
	case uv.MouseWheelEvent:
		in.Kind = InputWheel
	}

	t.far.send(in)
}

// maxBacklog is how many bytes may wait for a command to read them, before
// another cicoria can send it no more, and before the replies to its queries
// are dropped. What is typed here is always kept.
const maxBacklog = 1 << 20

// backlog holds the input the command has not read yet. The emulator writes
// input while Terminal.mu is held: were that to wait for the command, so would
// everyone who looks at the screen.
type backlog struct {
	mu     sync.Mutex
	change sync.Cond
	buf    []byte
	closed bool
	// replying says the emulator is reading output, so what it writes are
	// replies, and replies how many bytes of them are in buf.
	// shortcut: what the emulator wrote arrives here a moment later, so a chunk
	// next to a change of replying can be counted as the other kind; have the
	// emulator write here directly if a typed key is ever lost under a flood
	// of queries.
	replying bool
	replies  int
}

func newBacklog() *backlog {
	b := &backlog{}
	b.change.L = &b.mu

	return b
}

// Write adds to the backlog. It never waits.
func (b *backlog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed || b.replying && b.replies >= maxBacklog {
		return len(p), nil
	}

	b.buf = append(b.buf, p...)
	if b.replying {
		b.replies += len(p)
	}

	b.change.Signal()

	return len(p), nil
}

// take waits for input and returns all there is, or nil once closed.
func (b *backlog) take() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()

	for len(b.buf) == 0 && !b.closed {
		b.change.Wait()
	}

	buf := b.buf
	b.buf, b.replies = nil, 0

	return buf
}

func (b *backlog) full() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	return len(b.buf) >= maxBacklog
}

// setReplying says whether what is written from now on are replies.
func (b *backlog) setReplying(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.replying = on
}

// close drops the backlog, and what is written from now on.
func (b *backlog) close() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.closed, b.buf = true, nil
	b.change.Signal()
}
