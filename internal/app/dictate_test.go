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
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/term"
)

// listen starts a dictation whose program runs script when interrupted, and
// returns the wait for its end once it listens.
func listen(t *testing.T, m *Model, script string) tea.Cmd {
	t.Helper()

	ready := filepath.Join(t.TempDir(), "ready")
	m.cfg.DictateCommand = []string{
		"/bin/sh", "-c", "trap '" + script + "' INT; : > \"$0\"; while :; do sleep 0.02; done", ready,
	}

	cmd := m.dictate()
	if cmd == nil {
		t.Fatalf("not started: %s", m.message)
	}

	t.Cleanup(func() {
		if m.dictation != nil {
			m.dictation.kill()
		}
	})

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			return cmd
		}

		if time.Now().After(deadline) {
			t.Fatal("the program did not start")
		}
	}
}

// What was said is written at the prompt on one line, without what would act
// on a terminal, and is not sent.
func TestDictate(t *testing.T) {
	m, s := historyModel(t)

	tm, err := term.Start(exec.Command("cat", "-v"), 60, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close()

	s.Term, s.Status = tm, agent.Idle
	m.focus = focusFiles

	cmd := listen(t, m, `printf "  run\n\033[31mthe tests\n"; exit 130`)
	if !strings.Contains(m.dictationStatus(), "listening") {
		t.Errorf("status = %q", m.dictationStatus())
	}

	m.dictate()

	if !strings.Contains(m.dictationStatus(), "writing") {
		t.Errorf("status once stopped = %q", m.dictationStatus())
	}

	m.Update(cmd())

	if m.dictation != nil || m.prompt != nil || len(s.Queue) != 0 || m.focus != focusAgent {
		t.Errorf("dictation %v, prompt %v, queue %v, focus %v", m.dictation, m.prompt, s.Queue, m.focus)
	}

	// The terminal echoes what is typed; cat would write the line again had
	// enter been pressed.
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(tm.Render(), "run the tests") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if got := strings.Count(tm.Render(), "run the tests"); got != 1 {
		t.Errorf("written %d times:\n%s", got, tm.Render())
	}
}

// A text the agent would not take as a message is offered for the queue, and
// one that comes during a hold or a question waits.
func TestDictateKeepsText(t *testing.T) {
	m, s := historyModel(t)
	s.Status = agent.NeedsInput

	cmd := listen(t, m, "echo yes; exit")
	m.startHold()

	msg := cmd()
	if _, again := m.Update(msg); again == nil || m.dictation == nil {
		t.Fatal("the text did not wait for the end of the hold")
	}

	m.hold = nil
	if _, again := m.Update(msg); again == nil || m.dictation == nil {
		t.Fatal("the text did not wait for the open prompt")
	}

	m.prompt = nil
	m.Update(msg)

	if m.prompt == nil || m.prompt.input.Prompt != "queue for api: " || m.prompt.input.Value() != "yes" {
		t.Errorf("prompt = %+v", m.prompt)
	}
}

func TestDictateWithoutText(t *testing.T) {
	for _, c := range []struct{ script, want string }{
		{"exit 130", "nothing was heard"},
		{"exit", "nothing was heard"},
		{"echo no microphone >&2; exit 1", "dictate_command failed: no microphone"},
	} {
		m, _ := historyModel(t)
		cmd := listen(t, m, c.script)
		m.dictate()
		m.Update(cmd())

		if m.message != c.want || m.dictation != nil {
			t.Errorf("%q: status = %q, dictation %v", c.script, m.message, m.dictation)
		}
	}

	m, _ := historyModel(t)
	if m.dictate(); !strings.Contains(m.message, "set dictate_command") {
		t.Errorf("without a program: %q", m.message)
	}

	m.cfg.DictateCommand = []string{"/no/such/program"}
	if m.dictate(); !strings.HasPrefix(m.message, "dictate_command failed: ") || m.dictation != nil {
		t.Errorf("program not found: %q", m.message)
	}
}

// A program that does not end can be dropped, and what it says is lost.
func TestDictateDrop(t *testing.T) {
	m, _ := historyModel(t)
	cmd := listen(t, m, ":")
	m.dictate()
	m.dictate()

	if m.Update(cmd()); m.dictation != nil || m.prompt != nil || m.message != "dictation dropped" {
		t.Errorf("dictation %v, prompt %v, status %q", m.dictation, m.prompt, m.message)
	}
}
