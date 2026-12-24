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
	"testing"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
)

// A session whose agent exits is not closed over notes that were not sent.
func TestNotesKeepSession(t *testing.T) {
	m, s := historyModel(t)

	for _, setup := range []bool{false, true} {
		s.Setup, s.Notes = setup, nil
		if !m.closesOnExit(s) {
			t.Errorf("setup %v: kept with nothing to lose", setup)
		}

		s.Notes = []session.Note{{Path: "a.go", From: 1, To: 1, Text: "why?"}}
		if m.closesOnExit(s) {
			t.Errorf("setup %v: closed over a note", setup)
		}
	}
}

// Closing by hand says what is lost, whether the agent runs or not.
func TestCloseAsksAboutNotes(t *testing.T) {
	notes, queue := make([]session.Note, 3), make([]session.Message, 2)

	for _, c := range []struct {
		status agent.Status
		notes  []session.Note
		queue  []session.Message
		want   string
	}{
		{agent.Idle, nil, nil, "close api and stop its agent?"},
		{agent.Idle, notes, nil, "close api, stop its agent and drop 3 note(s)?"},
		{agent.Idle, notes, queue, "close api, stop its agent and drop 2 queued message(s) and 3 note(s)?"},
		{agent.Exited, notes, nil, "close api and drop 3 note(s)?"},
		{agent.Exited, nil, queue, "close api and drop 2 queued message(s)?"},
	} {
		m, s := historyModel(t)
		s.Status, s.Notes, s.Queue = c.status, c.notes, c.queue

		m.askClose()

		if m.confirm == nil || m.confirm.question != c.want {
			t.Errorf("asked %+v, want %q", m.confirm, c.want)
		}

		if len(m.sessions) != 1 {
			t.Errorf("%q: closed before the answer", c.want)
		}
	}
}

// The setup of a worktree closes with its session: its notes count too.
func TestNotesOfSetupKeepSession(t *testing.T) {
	m, s := historyModel(t)
	s.Worktree = s.Dir
	setup := session.New("s2", "api-setup", s.Dir, agent.NewGeneric("shell", []string{"sh"}))
	setup.Setup, setup.Notes = true, make([]session.Note, 1)
	m.sessions = append(m.sessions, setup)

	if m.closesOnExit(s) {
		t.Error("closed over a note of its setup")
	}

	s.Status = agent.Exited

	m.askClose()

	if m.confirm == nil || m.confirm.question != "close api and drop 1 note(s)?" || len(m.sessions) != 2 {
		t.Errorf("asked %+v with %d sessions left", m.confirm, len(m.sessions))
	}
}

// Quitting asks before it stops work left in the background.
func TestQuitWithBackground(t *testing.T) {
	m, s := historyModel(t)
	s.Status, s.Background = agent.Idle, 1

	m.askQuit()

	if m.confirm == nil || m.confirm.question != "1 session(s) still working will be stopped. quit?" {
		t.Errorf("asked %+v", m.confirm)
	}
}

// Quitting says what is lost with a setup session, which is not saved. The
// notes of any other session come back.
func TestQuitWithNotesOfSetup(t *testing.T) {
	m, s := historyModel(t)
	s.Notes = make([]session.Note, 2)

	if m.askQuit(); m.confirm != nil {
		t.Fatalf("asked %q about notes that are saved", m.confirm.question)
	}

	s.Setup = true

	for status, want := range map[agent.Status]string{
		agent.Exited:  "2 note(s) of a worktree setup will be lost. quit?",
		agent.Working: "1 session(s) still working will be stopped. 2 note(s) of a worktree setup will be lost. quit?",
	} {
		s.Status = status

		if m.askQuit(); m.confirm == nil || m.confirm.question != want {
			t.Errorf("asked %+v, want %q", m.confirm, want)
		}
	}
}
