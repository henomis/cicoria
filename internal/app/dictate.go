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
	"os/exec"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/ui"
)

// dictation is a dictate_command that runs: it listens until it is
// interrupted, then writes what it heard.
type dictation struct {
	cmd *exec.Cmd
	// session is the ID of the session the text is for.
	session string
	// stopped says the command was told to stop listening.
	stopped   bool
	out, errs run
}

// dictatedMsg reports that the command of a dictation ended.
type dictatedMsg struct {
	d   *dictation
	err error
}

// dictateRetry is how long a dictated text waits before it looks again
// whether it can be written.
const dictateRetry = time.Second

// dictate starts to listen for the session on screen, stops listening, or
// drops a text that does not come.
func (m *Model) dictate() tea.Cmd {
	if d := m.dictation; d != nil {
		if !d.stopped {
			m.stopListening()
			return nil
		}

		d.kill()

		m.dictation = nil
		m.say("dictation dropped")

		return nil
	}

	s := m.current()
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	argv := m.cfg.DictateCommand
	if len(argv) == 0 {
		m.say("dictation needs a program: set dictate_command (" + m.cfg.Prefix + " S)")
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

	m.dictation = d

	return func() tea.Msg { return dictatedMsg{d, d.cmd.Wait()} }
}

// stopListening interrupts the dictation, if one listens, for it to write
// what it heard.
func (m *Model) stopListening() {
	if d := m.dictation; d != nil && !d.stopped {
		d.stopped = true
		_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGINT)
	}
}

// kill ends the command at once.
func (d *dictation) kill() { _ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL) }

// dictated writes a dictated text at the prompt of the agent it is for, and
// leaves enter to the user. Where the agent would not take it as a message,
// it is offered for the queue.
func (m *Model) dictated(msg dictatedMsg) tea.Cmd {
	d := msg.d
	if m.dictation != d {
		return nil
	}

	// A program that was interrupted may well end on an error.
	interrupted := d.stopped
	d.stopped = true
	out, _, _ := d.out.snapshot()
	// One line: a shell would run each line of several.
	text := strings.Join(strings.Fields(ui.Clean(out)), " ")

	if text == "" {
		m.dictation = nil
		errs, _, _ := d.errs.snapshot()

		switch why := lastLine(ui.Clean(errs)); {
		case why != "":
			m.say("dictate_command failed: " + why)
		case msg.err != nil && !interrupted:
			m.say("dictate_command failed: " + msg.err.Error())
		default:
			m.say("nothing was heard")
		}

		return nil
	}
	// Nothing reaches an agent during a hold or behind a frozen screen, and
	// an open question is answered first: the text waits.
	if m.hold != nil || m.quoting() != nil || m.prompt != nil || m.confirm != nil || m.mode == modePalette {
		return tea.Tick(dictateRetry, func(time.Time) tea.Msg { return msg })
	}

	s, _ := m.byID(d.session)
	if s == nil {
		s = m.current()
	}

	if s == nil {
		return tea.Tick(dictateRetry, func(time.Time) tea.Msg { return msg })
	}

	m.dictation = nil

	if s.ID != d.session || s.Term == nil || s.Status == agent.NeedsInput || s.Status == agent.Exited {
		cmd := m.askQueueFor(s)
		m.prompt.input.Set(text)

		return cmd
	}

	s.NoteInput(time.Now())
	// The space keeps the next dictation apart.
	s.Term.Paste(text + " ")
	m.say("dictated to " + s.Name + ": enter sends it")

	if m.mode == modeWorkspace && m.current() == s {
		m.focus = focusAgent
	}

	return nil
}

// dictationStatus is what the status bar says of the dictation.
func (m *Model) dictationStatus() string {
	switch d := m.dictation; {
	case d == nil:
		return ""
	case d.stopped:
		return ui.Info.Render("● writing what you said") + ui.Dim.Render(" · "+m.cfg.Prefix+" V drops it")
	default:
		return ui.Reverse.Render(" ● listening ") + " " + m.cfg.Prefix + " V stops"
	}
}
