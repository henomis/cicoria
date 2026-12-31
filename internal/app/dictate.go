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

package app

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// dictation is what the user says to an agent: a dictate_command listens
// until it is interrupted and writes what it heard, which stays here until
// the user sends or drops it.
type dictation struct {
	cmd *exec.Cmd
	// session is the ID of the session the text is for.
	session string
	// stopped says the command was told to stop listening.
	stopped   bool
	out, errs run
	// field takes the user's keys while it is the prompt of the model. Put
	// aside, it keeps the text.
	field prompt
	// heard is when the text came, zero until then.
	heard time.Time
	// why is the reason the text could not be sent, until the next key.
	why string
}

// dictatedMsg reports that the command of a dictation ended.
type dictatedMsg struct {
	d   *dictation
	err error
}

// dictateUnread is how long enter does nothing once the text has come: it was
// pressed to stop listening, before the text could be seen.
const dictateUnread = 500 * time.Millisecond

// dictating reports whether the dictation has the keys.
func (m *Model) dictating() bool { return m.dictation != nil && m.prompt == &m.dictation.field }

// dictate starts to listen for the session on screen, or shows again the
// text that was put aside.
func (m *Model) dictate() tea.Cmd {
	s := m.current()

	if d := m.dictation; d != nil {
		// The text of a session that was closed is for the one on screen.
		if to, _ := m.byID(d.session); to == nil && s != nil {
			d.session = s.ID
		}

		m.prompt = &d.field

		return nil
	}

	argv := m.cfg.DictateCommand
	if len(argv) == 0 {
		m.say("dictation needs a program: set dictate_command (" + m.cfg.Prefix + " S)")
		return nil
	}

	if err := takesText(s); err != nil {
		m.say(err.Error())
		return nil
	}

	d := &dictation{cmd: exec.Command(argv[0], argv[1:]...), session: s.ID}
	d.cmd.Stdout, d.cmd.Stderr = runWriter{&d.out}, runWriter{&d.errs}
	// A group of its own: a script and its recorder are stopped as a whole.
	d.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	d.cmd.WaitDelay = time.Second

	if err := d.cmd.Start(); err != nil {
		m.say("dictate_command failed: " + err.Error())
		return nil
	}

	m.dictation, m.prompt = d, &d.field

	return func() tea.Msg {
		err := d.cmd.Wait()
		// A recorder left in the background would keep the microphone on.
		d.signal(syscall.SIGKILL)

		return dictatedMsg{d, err}
	}
}

// takesText says why a session cannot be given a text now, if it cannot.
func takesText(s *session.Session) error {
	switch {
	case s == nil:
		return errNoSession
	case s.Term == nil || s.Status == agent.Exited:
		return errors.New(s.Name + " is not running")
	case s.Status == agent.NeedsInput:
		// The text would be taken for the answer.
		return errors.New(s.Name + " waits for your answer")
	}

	return nil
}

// signal sends a signal to the command and to what it started.
func (d *dictation) signal(sig syscall.Signal) { _ = syscall.Kill(-d.cmd.Process.Pid, sig) }

// endDictation forgets the dictation, and stops its command if it still runs.
func (m *Model) endDictation() {
	if m.dictation.heard.IsZero() {
		m.dictation.signal(syscall.SIGKILL)
	}

	if m.dictating() {
		m.prompt = nil
	}

	m.dictation = nil
}

// dictated shows the text of a dictation, for the user to read and send.
func (m *Model) dictated(msg dictatedMsg) {
	d := msg.d
	if m.dictation != d {
		return
	}

	out, _, _ := d.out.snapshot()
	// One line: a shell would run each line of several.
	if text := strings.Join(strings.Fields(ui.Clean(out)), " "); text != "" {
		d.field.input.Set(text)
		d.heard = time.Now()

		return
	}

	m.endDictation()

	errs, _, _ := d.errs.snapshot()
	why := lastLine(ui.Clean(errs))
	// An interrupted program ends on a signal, or as a shell tells one.
	code := d.cmd.ProcessState.ExitCode()

	switch {
	case code == 0 || d.stopped && (code == -1 || code == 130):
		// What it wrote on standard error is no failure: it may be progress.
		m.say("nothing was heard")
	case why != "":
		m.say("dictate_command failed: " + why)
	case d.stopped:
		m.say("nothing was heard")
	default:
		m.say("dictate_command failed: " + msg.err.Error())
	}
}

// dictationKey takes a key while the dictation has them.
func (m *Model) dictationKey(k tea.KeyPressMsg) tea.Cmd {
	d := m.dictation
	d.why = ""

	switch key := k.String(); {
	case key == keyEsc:
		m.endDictation()
		m.say("dictation dropped")
	case d.heard.IsZero():
		if key == keyEnter && !d.stopped {
			d.stopped = true
			d.signal(syscall.SIGINT)
		}
	case key == keyEnter:
		if time.Since(d.heard) >= dictateUnread {
			return m.sendDictation()
		}
	case key == keyTab:
		m.prompt = nil
	case key == keyUp, key == keyDown:
		// The text has no line breaks: a row away is a width away.
		step := tea.KeyPressMsg{Code: tea.KeyLeft}
		if key == keyDown {
			step.Code = tea.KeyRight
		}

		for range m.width - 2 {
			d.field.input.Key(step)
		}
	default:
		d.field.input.Key(k)
	}

	return nil
}

// sendDictation sends the text to the agent it is for. One that cannot take
// it now leaves it in the field.
func (m *Model) sendDictation() tea.Cmd {
	d := m.dictation

	text := strings.TrimSpace(d.field.input.Value())
	if text == "" {
		m.endDictation()
		m.say("dictation dropped")

		return nil
	}

	s, _ := m.byID(d.session)

	err := takesText(s)
	switch {
	case s == nil:
		err = errors.New("the session was closed")
	case err == nil && s.Status == agent.Starting:
		err = errors.New(s.Name + " is still starting")
	}

	var cmd tea.Cmd
	if err == nil {
		cmd, err = m.deliver(s, text, "", session.FromTUI)
	}

	if err != nil {
		d.why = err.Error()
		return nil
	}

	m.endDictation()
	m.say("sent to " + s.Name)

	return cmd
}

// dictationStatus is what the status bar says of the dictation.
func (m *Model) dictationStatus() string {
	switch d := m.dictation; {
	case d.heard.IsZero() && !d.stopped:
		return ui.Reverse.Render(" ● listening ") + " enter stops · esc drops it"
	case d.heard.IsZero():
		return ui.Info.Render("● writing what you said") + " · esc drops it"
	case !m.dictating():
		return ui.Info.Render("● dictated text kept") + ui.Dim.Render(" · "+m.cfg.Prefix+" V shows it")
	case d.why != "":
		return ui.Warn.Render(d.why) + ": the text is kept"
	default:
		return "read it, change it if you want, then press enter"
	}
}

// renderDictation draws the dictated text over the last of rows, whole or as
// much of it around the cursor as there is room for.
func (m *Model) renderDictation(rows []string) []string {
	d := m.dictation
	lines := strings.Split(ansi.Hardwrap(d.field.input.View(), max(m.width-2, 1), true), "\n")
	total := len(lines)

	cursor := 0

	for i, l := range lines {
		if strings.Contains(l, "\x1b[7m") {
			cursor = i
		}
	}

	n := max(min(total, len(rows)-2), 1)
	top := ui.Window(cursor, 0, n, total)

	title := "enter sends · tab keeps it for later · esc drops it"
	if s, _ := m.byID(d.session); s != nil {
		title = "to " + s.Name + " · " + title
	}

	if n < total {
		title = fmt.Sprintf("%d-%d of %d, up/down · %s", top+1, top+n, total, title)
	}

	box := ui.Box(title, lines[top:top+n], m.width, n+2, true)

	return ui.Overlay(rows, box, 0, len(rows)-len(box))
}
