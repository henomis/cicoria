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

// Package term runs a command in a pseudo-terminal and keeps an emulated
// screen of its output, so the command can be drawn inside a pane.
package term

import (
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

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
	"github.com/creack/pty"
)

// Terminal is a running command attached to a PTY and a virtual screen, or
// shows one that runs elsewhere: see NewRemote.
type Terminal struct {
	// far is set only for a terminal that shows one elsewhere, which has none
	// of cmd, pty, emu, mouse and input.
	far *far

	cmd *exec.Cmd
	pty *os.File

	// mu guards emu. Reading the emulator's input pipe needs no lock, and must
	// not take one: the emulator writes to that pipe while mu is held.
	mu  sync.Mutex
	emu *vt.Emulator
	// back is how many lines of history are shown above the screen, and
	// mouse the mouse modes the command has asked for. Both are guarded by mu.
	back  int
	mouse map[ansi.Mode]bool
	input *backlog

	updates chan struct{}
	changes atomic.Uint64
	watcher atomic.Pointer[chan struct{}]
	done    chan struct{}
	exitErr error

	cursorHidden atomic.Bool
	bell         atomic.Bool
	bells        atomic.Uint32
	applied      atomic.Int64 // when Apply last gave input, until TakeInput
	// title is the window title the command last set.
	title     atomic.Value
	closeOnce sync.Once
}

// winsize is the size of a PTY.
func winsize(width, height int) *pty.Winsize {
	// No screen has 65536 cells a side.
	return &pty.Winsize{Cols: uint16(width), Rows: uint16(height)} //nolint:gosec // see above
}

// Start launches cmd in a PTY of the given size.
func Start(cmd *exec.Cmd, width, height int) (*Terminal, error) {
	width, height = max(width, 1), max(height, 1)

	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}

	cmd.Env = append(cmd.Env, "TERM=xterm-256color", "COLORTERM=truecolor")

	f, err := pty.StartWithSize(cmd, winsize(width, height))
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", cmd.Path, err)
	}

	t := &Terminal{
		cmd:     cmd,
		pty:     f,
		emu:     vt.NewEmulator(width, height),
		mouse:   map[ansi.Mode]bool{},
		input:   newBacklog(),
		updates: make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
	t.emu.SetCallbacks(vt.Callbacks{
		Bell:  func() { t.bell.Store(true); t.bells.Add(1) },
		Title: func(title string) { t.title.Store(title) },
		// The emulator calls these while it is written to, with mu held.
		EnableMode:  func(mode ansi.Mode) { t.setMode(mode, true) },
		DisableMode: func(mode ansi.Mode) { t.setMode(mode, false) },
	})
	// The emulator does not check that margins fit on the screen, and the
	// next scroll in margins that do not crashes it. A command that has not
	// seen a resize yet asks for those of its old size: they are left out,
	// and the command sets them again when it draws for the new size.
	// The handlers run before the emulator's own, with mu held.
	t.emu.RegisterCsiHandler('r', func(p ansi.Params) bool {
		bottom, _, _ := p.Param(1, 0)
		return bottom > t.emu.Height()
	})
	t.emu.RegisterCsiHandler('s', func(p ansi.Params) bool {
		right, _, _ := p.Param(1, 0)
		return right > t.emu.Width()
	})

	go t.readOutput()
	go t.writeInput()

	return t, nil
}

// readBuffer is how much of the output is read at once.
const readBuffer = 32 << 10

// readOutput feeds the command's output to the emulator until the PTY closes.
func (t *Terminal) readOutput() {
	buf := make([]byte, readBuffer)

	var control stringFilter

	for {
		n, err := t.pty.Read(buf)
		if n > 0 {
			control.filter(buf[:n])
			t.mu.Lock()
			t.input.setReplying(true)
			before := t.emu.ScrollbackLen()
			_, _ = t.emu.Write(buf[:n])
			// What is being read stays where it is while more is written.
			if t.back > 0 {
				t.back = min(t.back+max(t.emu.ScrollbackLen()-before, 0), t.emu.ScrollbackLen())
			}

			t.input.setReplying(false)
			t.mu.Unlock()
			t.notify()
		}

		if err != nil {
			break
		}
	}

	t.exitErr = t.cmd.Wait()
	close(t.done)
	t.notify()
}

// writeInput forwards what the emulator produces (encoded keys, mouse events
// and replies to terminal queries) to the command.
func (t *Terminal) writeInput() {
	go func() {
		// This goes on once the command is gone, so senders never block.
		_, _ = io.Copy(t.input, t.emu)
		t.input.close()
	}()

	for {
		p := t.input.take()
		if p == nil {
			return
		}

		if _, err := t.pty.Write(p); err != nil {
			t.input.close()
			return
		}
	}
}

func (t *Terminal) notify() {
	t.changes.Add(1)
	poke(t.updates)

	if wake := t.watcher.Load(); wake != nil {
		poke(*wake)
	}
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Updates signals that the screen changed or the command exited. Signals are
// coalesced: one receive may stand for many changes.
func (t *Terminal) Updates() <-chan struct{} { return t.updates }

// Done is closed when the command has exited.
func (t *Terminal) Done() <-chan struct{} { return t.done }

// Err returns the command's exit error. It is only valid after Done is closed.
func (t *Terminal) Err() error { return t.exitErr }

// Render returns the screen as text styled with ANSI escape codes. Scrolled
// back, the lines that left the screen take the place of its last ones.
func (t *Terminal) Render() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.far != nil {
		return uv.Lines(t.far.view()).Render()
	}

	back := t.scrolled()
	if back == 0 {
		return t.emu.Render()
	}

	history, height := t.emu.Scrollback(), t.emu.Height()

	lines := make([]string, 0, height)
	for i := history.Len() - back; i < history.Len() && len(lines) < height; i++ {
		lines = append(lines, history.Line(i).Render())
	}

	screen := strings.Split(t.emu.Render(), "\n")
	lines = append(lines, screen[:min(height-len(lines), len(screen))]...)

	return strings.Join(lines, "\n")
}

// Snapshot returns a copy of the cells on screen, as Render shows them:
// scrolled back, the lines that left the screen come first.
func (t *Terminal) Snapshot() []uv.Line {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.far != nil {
		return t.far.view()
	}

	history, width, height := t.emu.Scrollback(), t.emu.Width(), t.emu.Height()

	lines := make([]uv.Line, 0, height)
	for i := history.Len() - t.scrolled(); i < history.Len() && len(lines) < height; i++ {
		line := make(uv.Line, width)
		copy(line, history.Line(i))
		lines = append(lines, line)
	}

	for y := 0; len(lines) < height; y++ {
		lines = append(lines, t.line(y))
	}

	return lines
}

// line returns a copy of a line of the screen. The caller holds mu.
func (t *Terminal) line(y int) uv.Line {
	line := make(uv.Line, t.emu.Width())
	for x := range line {
		if c := t.emu.CellAt(x, y); c != nil {
			line[x] = *c
		}
	}

	return line
}

// setMode records that the command showed or hid the cursor, or turned a
// mouse mode on or off. The cursor is followed here rather than through the
// emulator's CursorVisibility callback, which misses a hidden cursor made
// visible again by a restore of the cursor (ESC 8), as zsh prompts do.
func (t *Terminal) setMode(mode ansi.Mode, on bool) {
	switch mode {
	case ansi.ModeTextCursorEnable:
		t.cursorHidden.Store(!on)
	case ansi.ModeMouseX10, ansi.ModeMouseNormal, ansi.ModeMouseHighlight,
		ansi.ModeMouseButtonEvent, ansi.ModeMouseAnyEvent:
		if on {
			t.mouse[mode] = true
		} else {
			delete(t.mouse, mode)
		}
	}
}

// scrolled returns how far back the screen is scrolled. A command on the
// alternate screen has no history. The caller holds mu.
func (t *Terminal) scrolled() int {
	if t.emu.IsAltScreen() {
		return 0
	}

	return min(t.back, t.emu.ScrollbackLen())
}

// OwnsScrolling reports whether scrolling is left to the command: it reads
// the mouse itself, or draws on the alternate screen as an editor does.
// Otherwise the terminal scrolls through what has left the screen.
func (t *Terminal) OwnsScrolling() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.far != nil {
		return t.far.screen.Owns
	}

	return t.owns()
}

// owns is OwnsScrolling. The caller holds mu.
func (t *Terminal) owns() bool { return len(t.mouse) > 0 || t.emu.IsAltScreen() }

// Scroll moves the screen back through its history by lines, or forward
// when lines is negative.
func (t *Terminal) Scroll(lines int) {
	if t.far != nil {
		t.scrollFar(lines)
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.back = max(min(t.scrolled()+lines, t.emu.ScrollbackLen()), 0)
}

// Scrolled returns how many lines back the screen is scrolled.
func (t *Terminal) Scrolled() int {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.far != nil {
		return t.far.screen.Back
	}

	return t.scrolled()
}

// String returns the screen as plain text.
func (t *Terminal) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.far != nil {
		return uv.TrimSpace(uv.Lines(t.far.screen.Lines[:t.far.screen.Height]).String())
	}

	return t.emu.String()
}

// Cursor returns the cursor position and whether it should be shown. It is
// not shown while the screen is scrolled back.
func (t *Terminal) Cursor() (x, y int, visible bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.far != nil {
		return t.far.cursor()
	}

	p, back := t.emu.CursorPosition(), t.scrolled()

	return p.X, p.Y, back == 0 && !t.cursorHidden.Load()
}

// Title returns the window title the command last set, if any.
func (t *Terminal) Title() string {
	title, _ := t.title.Load().(string)
	return title
}

// TakeBell reports whether the command rang the bell since the last call.
func (t *Terminal) TakeBell() bool { return t.bell.Swap(false) }

// Resize changes the size of the screen and tells the command about it.
func (t *Terminal) Resize(width, height int) {
	width, height = max(width, 1), max(height, 1)

	if t.far != nil {
		t.resizeFar(width, height)
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	if width == t.emu.Width() && height == t.emu.Height() {
		return
	}

	t.emu.Resize(width, height)
	_ = pty.Setsize(t.pty, winsize(width, height))
}

// SendKey sends a key press to the command. What is typed is typed at the
// end, so the screen leaves its history.
func (t *Terminal) SendKey(k uv.Key) {
	if t.far != nil {
		t.far.send(Input{Kind: InputKey, Text: k.Text, Code: k.Code, Mod: k.Mod})
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.back = 0
	if seq, ok := encodeKey(k); ok {
		t.emu.SendText(seq)
		return
	}
	// The emulator matches keys by exact value, so keep only the key and its
	// modifiers: Windows Terminal also reports the base key, the lock keys
	// and repeats, and esc or the arrows would otherwise send nothing.
	mod := k.Mod &^ (uv.ModCapsLock | uv.ModNumLock | uv.ModScrollLock)
	t.emu.SendKey(uv.KeyPressEvent{Code: k.Code, Mod: mod})
}

// SendMouse sends a mouse event to the command, if it asked for them.
func (t *Terminal) SendMouse(m uv.MouseEvent) {
	if t.far != nil {
		t.mouseFar(m)
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.emu.SendMouse(m)
}

// Type sends text to the command as if it had been typed.
func (t *Terminal) Type(text string) {
	if t.far != nil {
		t.far.send(Input{Kind: InputType, Text: text})
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.emu.SendText(text)
}

// Paste sends pasted text to the command.
func (t *Terminal) Paste(text string) {
	if t.far != nil {
		t.far.send(Input{Kind: InputPaste, Text: text})
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.back = 0
	t.emu.Paste(text)
}

// grace is how long a command that was told its terminal is gone has to
// end by itself.
const grace = 2 * time.Second

// signal sends a signal to the command and to what it started, unless the
// command has ended. The command leads a process group of its own, as the
// first process of a terminal does.
func (t *Terminal) signal(sig syscall.Signal) {
	select {
	case <-t.done:
	default:
		if t.cmd.Process != nil {
			_ = syscall.Kill(-t.cmd.Process.Pid, sig)
		}
	}
}

// Close ends the command and releases the PTY. The command is told that its
// terminal is gone, as when a terminal window is closed, and has a moment to
// put its things in order: only one that is still there after that is
// killed. Close waits for it. A command that runs elsewhere is left alone, and
// Done is closed at once.
func (t *Terminal) Close() error {
	var err error

	t.closeOnce.Do(func() {
		if t.far != nil {
			t.far.leave()
			t.Exit(nil)

			return
		}

		t.signal(syscall.SIGHUP)

		select {
		case <-t.done:
		case <-time.After(grace):
			t.signal(syscall.SIGKILL)
		}

		err = t.pty.Close()
		// Closing the input pipe ends writeInput. Emulator.Close would do the
		// same, but it also sets a flag that Read checks without a lock.
		if c, ok := t.emu.InputPipe().(io.Closer); ok {
			err = errors.Join(err, c.Close())
		}
	})

	return err
}
