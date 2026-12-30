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
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/term"
	"github.com/henomis/cicoria/internal/ui"
)

// runningModel is a workspace whose session runs a command that ends only
// when killed, and that starts one when restarted.
func runningModel(t *testing.T) (*Model, *session.Session, *exec.Cmd) {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	m, s := historyModel(t)

	srv, err := ipc.Listen()
	if err != nil {
		t.Fatal(err)
	}

	m.ipc, m.trees = srv, map[string]*ui.Tree{}
	s.Adapter = agent.NewClaude([]string{"sh", "-c", "sleep 300"})

	cmd := exec.Command("sh", "-c", "trap '' HUP; echo up; while :; do sleep 1; done")

	s.Term, err = term.Start(cmd, 80, 24)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		for _, s := range append(m.stopping, m.sessions...) {
			s.Close()
		}

		_ = srv.Close()
	})

	// The trap is set once it says so.
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(s.Term.String(), "up"); {
		if time.Now().After(deadline) {
			t.Fatal("the command did not start")
		}

		time.Sleep(10 * time.Millisecond)
	}

	s.Status, s.Key, s.Conversation = agent.Idle, "key", "conv"

	return m, s, cmd
}

// The new agent starts once, after the old one has ended, which reaches the
// session no more.
func TestRestartWaitsForOldAgent(t *testing.T) {
	m, s, cmd := runningModel(t)
	old := s.Term
	s.Queue, s.Answering = []session.Message{{Text: "next"}}, &session.Message{Text: "q"}

	m.restart()

	if m.confirm == nil || m.confirm.question != "restart api? It continues its conversation" {
		t.Fatalf("asked %+v", m.confirm)
	}

	stop := m.confirm.yes()
	m.confirm = nil

	if stop == nil || s.Term != nil || s.Key != "" || s.Answering != nil {
		t.Fatalf("the session still has its old agent: %+v", s)
	}

	if m.restart() != nil || m.confirm != nil || len(m.stopping) != 1 {
		t.Error("a second restart did something")
	}

	if m.sendNext(s) != nil || len(s.Queue) != 1 {
		t.Error("a message went to the agent that ends")
	}

	msg := stop()

	if cmd.ProcessState == nil {
		t.Fatal("the old agent still runs")
	}

	m.done(exitMsg{s.ID, old})
	m.done(msg)

	if s.Term == nil || s.Term == old || s.Conversation != "conv" || len(m.stopping) != 0 || len(m.sessions) != 1 {
		t.Errorf("not restarted: %+v", s)
	}
}

// A session closed while its old agent ends starts no other one, and waits
// for the old one before its worktree is looked at.
func TestCloseWhileRestarting(t *testing.T) {
	m, s, cmd := runningModel(t)

	stop := m.restartNow(s.ID)

	closing := m.closeSession(0)

	if len(m.sessions) != 0 || len(m.stopping) != 2 || m.message != "" {
		t.Fatalf("%d sessions, %d stopping, message %q", len(m.sessions), len(m.stopping), m.message)
	}

	// The stop of the close comes first in its batch. It waits by itself:
	// that of the restart has not run yet.
	msg := closing()
	if batch, ok := msg.(tea.BatchMsg); ok {
		msg = batch[0]()
	}

	if _, ok := msg.(stoppedMsg); !ok || cmd.ProcessState == nil {
		t.Fatalf("the close did not wait for the old agent: %T", msg)
	}

	m.done(stop())

	if s.Term != nil || len(m.stopping) != 1 {
		t.Errorf("after the end: %+v", s)
	}
}

// The question says what is lost: the work under way, the conversation.
func TestRestartQuestion(t *testing.T) {
	for _, c := range []struct {
		status             agent.Status
		conversation, fork string
		background         int
		setup              bool
		want               string
	}{
		{agent.Idle, "", "", 0, false, "restart api? It starts afresh"},
		{agent.Idle, "", "c", 0, false, "restart api? It continues its conversation"},
		{agent.Working, "c", "", 0, false, "api is working: stop it and restart?"},
		{agent.Idle, "c", "", 1, false, "api is working: stop it and restart?"},
		{agent.Working, "", "", 0, false, "api is working: stop it and restart? It starts afresh"},
		{agent.Working, "", "", 0, true, ""},
	} {
		m, s := historyModel(t)
		s.Status, s.Conversation, s.ForkFrom, s.Background, s.Setup = c.status, c.conversation, c.fork, c.background, c.setup

		m.restart()

		switch {
		case c.want == "":
			if m.confirm != nil || m.message != "api is still running" {
				t.Errorf("a setup: asked %+v, said %q", m.confirm, m.message)
			}
		case m.confirm == nil || m.confirm.question != c.want:
			t.Errorf("asked %+v, want %q", m.confirm, c.want)
		}
	}
}
