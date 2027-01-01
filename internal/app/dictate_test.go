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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/term"
	"github.com/henomis/cicoria/internal/ui"
)

var (
	enterKey = tea.KeyPressMsg{Code: tea.KeyEnter}
	escKey   = tea.KeyPressMsg{Code: tea.KeyEsc}
)

// dictateModel is a model on whose screen an idle agent shows what it is given.
func dictateModel(t *testing.T) (*Model, *session.Session) {
	t.Helper()

	m, s := historyModel(t)
	m.width, m.height, m.trees = 100, 30, map[string]*ui.Tree{}

	tm, err := term.Start(exec.Command("cat", "-v"), 60, 10)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tm.Close() })

	s.Term, s.Status = tm, agent.Idle

	return m, s
}

// waitFile waits for a file with something in it, and returns that.
func waitFile(t *testing.T, path string) string {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if b, _ := os.ReadFile(path); strings.HasSuffix(string(b), "\n") {
			return strings.TrimSpace(string(b))
		}

		if time.Now().After(deadline) {
			t.Fatalf("%s was not written", path)
		}
	}
}

// waitGone waits for a process to end.
func waitGone(t *testing.T, pid int) {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)

			t.Fatal("the process is still there")
		}
	}
}

// listen starts a dictation whose program runs script when interrupted, and
// returns the wait for its end once it listens.
func listen(t *testing.T, m *Model, script string) tea.Cmd {
	t.Helper()

	ready := filepath.Join(t.TempDir(), "ready")
	m.cfg.DictateCommand = []string{
		"/bin/sh", "-c", "trap '" + script + "' INT; echo > \"$0\"; while :; do sleep 0.02; done", ready,
	}

	cmd := m.dictate()
	if cmd == nil {
		t.Fatalf("not started: %s", m.message)
	}

	t.Cleanup(func() {
		if m.dictation != nil {
			m.endDictation()
		}
	})
	waitFile(t, ready)

	return cmd
}

// hear dictates text, up to where the user has it to read.
func hear(t *testing.T, m *Model, text string) {
	t.Helper()

	cmd := listen(t, m, "echo "+text+"; exit")
	m.Update(enterKey)
	m.Update(cmd())

	if !m.dictating() || m.dictation.field.input.Value() != text {
		t.Fatalf("not in the field: %+v, status %q", m.dictation, m.message)
	}

	m.dictation.heard = m.dictation.heard.Add(-dictateUnread)
}

// shows waits until the agent of s was given want.
func shows(t *testing.T, s *session.Session, want string) {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(s.Term.String(), want); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the agent did not get %q:\n%s", want, s.Term.String())
		}
	}
}

// What was said is shown on one line, without what would act on a terminal,
// and goes to the agent only on enter, as the user changed it.
func TestDictate(t *testing.T) {
	m, s := dictateModel(t)
	m.focus = focusFiles

	cmd := listen(t, m, `printf "  run\n\033[31mthe tests\n"; exit 130`)
	if got := ansi.Strip(m.renderStatus()); !strings.Contains(got, "● listening") || !strings.Contains(got, "enter stops · esc drops") {
		t.Errorf("status = %q", got)
	}
	// Nothing but enter and esc does anything while it listens.
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m.Update(tea.PasteMsg{Content: "pasted"})
	m.Update(enterKey)

	if got := m.renderStatus(); !strings.Contains(got, "writing what you said") {
		t.Errorf("status once stopped = %q", got)
	}

	m.Update(cmd())
	// An enter meant to stop the program does not send what nobody has read.
	m.Update(enterKey)

	if !m.dictating() || m.delivered[s.ID] != (time.Time{}) {
		t.Fatal("sent before it could be read")
	}

	if screen := ansi.Strip(m.View().Content); !strings.Contains(screen, "│run the tests") || !strings.Contains(screen, "to api · enter sends") {
		t.Errorf("the text is not on screen:\n%s", screen)
	}

	m.dictation.heard = time.Now().Add(-dictateUnread)
	m.Update(tea.PasteMsg{Content: " now"})
	m.Update(tea.KeyPressMsg{Code: '!', Text: "!"})

	_, submit := m.Update(enterKey)
	if submit == nil || m.dictation != nil || m.prompt != nil || len(s.Queue) != 0 || m.focus != focusFiles {
		t.Fatalf("dictation %v, prompt %v, queue %v, focus %v", m.dictation, m.prompt, s.Queue, m.focus)
	}

	m.Update(submit())
	// The terminal echoes what is typed; cat writes the line again on enter.
	shows(t, s, "run the tests now!\nrun the tests now!")
}

// A queued message that goes out while the text is in the field, or is half
// way to the agent, does not mix with it.
func TestDictateBesideQueue(t *testing.T) {
	m, s := dictateModel(t)
	hear(t, m, "dictated")

	submit := m.enqueue(s, session.Message{Text: "queued"})
	if submit == nil {
		t.Fatal("the queued message was not sent")
	}

	if m.Update(enterKey); !m.dictating() || !strings.Contains(m.renderStatus(), "another message is on its way to api") {
		t.Fatalf("sent between the paste and its enter: %s", m.renderStatus())
	}

	m.Update(submit())
	shows(t, s, "queued\nqueued")

	_, submit = m.Update(enterKey)
	if m.dictation != nil {
		t.Fatalf("not sent: %s", m.renderStatus())
	}
	// The turn ends before the enter of the dictated text.
	s.Status = agent.Idle

	if m.enqueue(s, session.Message{Text: "later"}); len(s.Queue) != 1 {
		t.Fatal("a queued message joined the dictated text")
	}

	m.Update(submit())
	shows(t, s, "dictated\ndictated")
}

// What the agent cannot take now stays in the field, and can be put aside.
func TestDictateKeepsText(t *testing.T) {
	m, s := dictateModel(t)
	hear(t, m, "yes")

	tm := s.Term

	for _, c := range []struct {
		want string
		set  func()
	}{
		{"api waits for your answer", func() { s.Status = agent.NeedsInput }},
		{"api is still starting", func() { s.Status = agent.Starting }},
		{"api is not running", func() { s.Status = agent.Exited }},
		{"api is not running", func() { s.Status, s.Term = agent.Idle, nil }},
		{"api is at work", func() { s.Status, s.Term, s.Adapter = agent.Working, tm, agent.NewACP("acme", nil) }},
		{"the session was closed", func() { m.sessions = nil }},
	} {
		c.set()
		m.Update(enterKey)

		if got := m.renderStatus(); !m.dictating() || m.dictation.field.input.Value() != "yes" || !strings.Contains(got, c.want) {
			t.Errorf("want %q, status %q", c.want, got)
		}
	}

	if strings.Contains(tm.String(), "yes") {
		t.Errorf("the agent got the text:\n%s", tm.String())
	}

	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})

	if m.prompt != nil || !strings.Contains(strings.Join(m.statusLeft(modeWorkspace), ""), "dictated text kept") {
		t.Errorf("not put aside: %v", m.statusLeft(modeWorkspace))
	}

	if m.askQuit(); m.confirm == nil || !strings.Contains(m.confirm.question, "the dictated text will be lost") {
		t.Errorf("quit asked %+v", m.confirm)
	}

	// Its session is gone: it is for the one on screen.
	other := session.New("s2", "web", m.dir, agent.NewClaude(nil))
	other.Term, other.Status = tm, agent.Idle
	m.confirm, m.sessions = nil, []*session.Session{other}
	m.dictate()

	if m.Update(enterKey); m.dictation != nil || m.message != "sent to web" {
		t.Errorf("dictation %v, status %q", m.dictation, m.message)
	}

	other.Status = agent.NeedsInput

	if m.dictate(); m.dictation != nil || m.message != "web waits for your answer" {
		t.Errorf("listens to an agent that waits: %q", m.message)
	}
}

// Neither a question about a worktree nor a click takes the place of the field.
func TestDictateKeepsTheKeys(t *testing.T) {
	m, _ := dictateModel(t)
	hear(t, m, "hello")
	m.offerRemoveWorktree(worktreeMsg{path: "/w/tree"})
	m.Update(tea.MouseClickMsg{X: 1, Y: 1, Button: tea.MouseLeft})

	if m.confirm != nil || !m.dictating() || !strings.Contains(m.message, "worktree kept at /w/tree") {
		t.Errorf("confirm %+v, status %q", m.confirm, m.message)
	}
}

// A text longer than the screen can be read from its start to its end.
func TestDictateLongText(t *testing.T) {
	m, _ := dictateModel(t)
	m.width, m.height = 40, 10
	hear(t, m, "x")
	m.dictation.field.input.Set("first " + strings.Repeat("word ", 100) + "last")

	seen := m.View().Content
	if n := strings.Count(seen, "\n") + 1; n != m.height || !strings.Contains(ansi.Strip(seen), "last") {
		t.Fatalf("%d rows:\n%s", n, seen)
	}

	for range 20 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	}

	if seen = ansi.Strip(m.View().Content); !strings.Contains(seen, "irst word") || !strings.Contains(seen, "1-7 of 14") {
		t.Errorf("up does not reach the start:\n%s", seen)
	}
}

func TestDictateWithoutText(t *testing.T) {
	for _, c := range []struct{ script, want string }{
		{"exit 130", "nothing was heard"},
		{"exit", "nothing was heard"},
		{"echo loading 100% >&2; exit 0", "nothing was heard"},
		{"echo loading 100% >&2; exit 130", "nothing was heard"},
		{"echo no microphone >&2; exit 1", "dictate_command failed: no microphone"},
	} {
		m, _ := dictateModel(t)
		cmd := listen(t, m, c.script)
		m.Update(enterKey)
		m.Update(cmd())

		if m.message != c.want || m.dictation != nil || m.prompt != nil {
			t.Errorf("%q: status = %q, dictation %v", c.script, m.message, m.dictation)
		}
	}

	m, _ := dictateModel(t)
	if m.dictate(); !strings.Contains(m.message, "set dictate_command") {
		t.Errorf("without a program: %q", m.message)
	}

	m.cfg.DictateCommand = []string{"/no/such/program"}
	if m.dictate(); !strings.HasPrefix(m.message, "dictate_command failed: ") || m.dictation != nil || m.prompt != nil {
		t.Errorf("program not found: %q", m.message)
	}
}

// Esc drops the dictation at any time: while it listens, while the text is
// awaited and once it is there.
func TestDictateDrop(t *testing.T) {
	for name, before := range map[string]func(m *Model, cmd tea.Cmd){
		"listening": func(*Model, tea.Cmd) {},
		"awaited":   func(m *Model, _ tea.Cmd) { m.Update(enterKey) },
		"there":     func(m *Model, cmd tea.Cmd) { m.Update(enterKey); m.Update(cmd()) },
	} {
		m, s := dictateModel(t)
		script := ":"

		if name == "there" {
			script = "echo hello; exit"
		}

		cmd := listen(t, m, script)
		pid := m.dictation.cmd.Process.Pid
		before(m, cmd)
		m.Update(escKey)

		if name != "there" {
			m.Update(cmd())
		}

		if m.dictation != nil || m.prompt != nil || m.message != "dictation dropped" || m.delivered[s.ID] != (time.Time{}) {
			t.Errorf("%s: dictation %v, prompt %v, status %q", name, m.dictation, m.prompt, m.message)
		}

		waitGone(t, pid)
	}
}

// A recorder the program left in the background, which a shell makes deaf to
// the interrupt, ends with the program.
func TestDictateKillsRecorder(t *testing.T) {
	m, _ := dictateModel(t)
	file := filepath.Join(t.TempDir(), "pid")
	m.cfg.DictateCommand = []string{
		"/bin/sh", "-c", `trap "echo hello; exit" INT; sleep 300 >/dev/null 2>&1 & echo $! > "$0"; while :; do sleep 0.02; done`, file,
	}
	cmd := m.dictate()

	pid, err := strconv.Atoi(waitFile(t, file))
	if err != nil {
		t.Fatal(err)
	}

	m.Update(enterKey)
	m.Update(cmd())

	if m.dictation == nil || m.dictation.field.input.Value() != "hello" {
		t.Errorf("dictation %+v, status %q", m.dictation, m.message)
	}

	waitGone(t, pid)
}
