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
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/term"
	"github.com/henomis/cicoria/internal/web"
)

// acpModel returns a workspace with a running session of an ACP agent.
func acpModel(t *testing.T) (*Model, *session.Session) {
	t.Helper()
	m, s := historyModel(t)
	s.Adapter = agent.NewACP("acme", []string{"acme-acp"})

	tm, err := term.Start(exec.Command("cat"), 80, 24)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tm.Close() })

	s.Term = tm

	return m, s
}

// An ACP agent takes one message at a time: what is sent while it is not
// idle stays with cicoria, whoever sends it.
func TestACPSendsOnlyWhenIdle(t *testing.T) {
	m, s := acpModel(t)
	s.Web = true

	for status, why := range map[agent.Status]string{
		agent.Starting: "still starting", agent.Working: "at work", agent.NeedsInput: "needs your input",
	} {
		s.Status = status
		s.Queue = []session.Message{{Text: "a question", ReplyTo: "other"}}

		if cmd := m.queueKey(keyEnter); cmd != nil || len(s.Queue) != 1 || s.Answering != nil || !strings.Contains(m.message, why) {
			t.Errorf("%s: queue = %+v, message %q", status, s.Queue, m.message)
		}

		a := web.Action{Session: s.ID, Kind: web.ActSend, Text: "from the web", Done: make(chan error, 1)}
		if cmd := m.handleWeb(a); cmd != nil {
			t.Errorf("%s: sent from the web", status)
		}

		if err := <-a.Done; err == nil || !strings.Contains(err.Error(), why) || !strings.Contains(err.Error(), "queue the message instead") {
			t.Errorf("%s: the page is told %v", status, err)
		}

		s.Notes = []session.Note{{Path: "a.go", From: 1, To: 1, Text: "why?"}}

		m.sendReview(false)

		if len(s.Notes) != 0 || len(s.Queue) != 2 || !strings.Contains(s.Queue[1].Text, "why?") ||
			!strings.Contains(m.message, "the notes are in the queue") {
			t.Errorf("%s: notes %+v, queue %+v, message %q", status, s.Notes, s.Queue, m.message)
		}

		if s.Status != status || len(eventsOf(m, session.KindSend)) != 0 {
			t.Errorf("%s: a message was recorded as sent", status)
		}
	}

	s.Status = agent.Idle
	s.Queue = []session.Message{{Text: "a question", ReplyTo: "other"}}

	if cmd := m.queueKey(keyEnter); cmd == nil || len(s.Queue) != 0 || s.Answering == nil || s.Status != agent.Working {
		t.Errorf("idle: queue = %+v, status %s", s.Queue, s.Status)
	}
}

// The chat tells itself that a conversation cannot be continued: closing it
// soon after it started says nothing of that.
func TestACPConversationLost(t *testing.T) {
	m, s := acpModel(t)
	m.cfg.CloseOnExit = false
	s.Key, s.Conversation, s.Started = "k", "conv", time.Now()

	report := func(e agent.ACPEvent) {
		payload, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}

		m.handleHook(ipc.Event{Session: s.ID, Key: "k", Payload: payload})
	}

	report(agent.ACPEvent{Event: agent.ACPGone, Text: "no key is set"})
	m.exited(exitMsg{id: s.ID, term: s.Term})

	if s.Conversation != "conv" {
		t.Errorf("conversation = %q after the agent did not start", s.Conversation)
	}

	report(agent.ACPEvent{Event: agent.ACPGone, Text: "ended", Lost: true})

	st, err := session.LoadState(session.StatePath(m.dir))
	if err != nil || len(st.Sessions) != 1 || st.Sessions[0].Conversation != "" {
		t.Errorf("saved = %+v, %v", st.Sessions, err)
	}
}

// The box of an ACP agent has its context, not the limits of the Claude
// account.
func TestACPUsage(t *testing.T) {
	m, s := acpModel(t)
	s.Usage = &agent.Usage{Context: 5, Window: 1000}
	m.limits = []agent.Limit{{Label: "5h", Percent: 40}}

	if u := m.usage(); u == nil || u.Context != 5 || len(u.Limits) != 0 {
		t.Errorf("usage = %+v", u)
	}
}

// An answer from the web does not wait for what the user types in the chat.
func TestACPAnswerFromWeb(t *testing.T) {
	m, s := acpModel(t)
	see := showMenu(t, s, `Allow? x\r\n❯ 1. Yes\r\n  2. No\r\n`)

	if _, err := m.chooseFromWeb(s, 1, "No", ""); err != nil {
		t.Fatal(err)
	}

	see("^[[B^Y")

	// The chat tells of it too: it is one answer.
	payload, err := json.Marshal(agent.ACPEvent{Event: agent.ACPWork, Choice: "No"})
	if err != nil {
		t.Fatal(err)
	}

	m.handleHook(ipc.Event{Session: s.ID, Key: s.Key, Payload: payload})

	if got := eventsOf(m, session.KindAnswer); len(got) != 1 || got[0].V != "No" || got[0].Src != session.FromWeb {
		t.Errorf("answers = %+v", got)
	}
}

// showMenu gives a session a terminal that shows a menu and then the keys it
// is sent, and returns a wait for a text on it.
func showMenu(t *testing.T, s *session.Session, menu string) (see func(want string)) {
	t.Helper()

	tm, err := term.Start(exec.Command("sh", "-c", `stty raw -echo; printf "$1"; printf 'ready\r\n'; exec cat -v`, "sh", menu), 80, 24)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tm.Close() })

	s.Term, s.Status = tm, agent.NeedsInput
	see = func(want string) {
		t.Helper()

		for end := time.Now().Add(10 * time.Second); !strings.Contains(tm.String(), want); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no %q on the screen:\n%s", want, tm.String())
			}
		}
	}

	see("ready")

	return see
}

// The history keeps of an answer what the settings say, here nothing: words
// written in a field can be the choice itself, or its label once drawn again.
func TestWordsAreNotRecorded(t *testing.T) {
	for _, tt := range []struct {
		menu, label, words string
		choice             int
		recorded, said     []string
	}{
		{`Which?\r\n❯ 1. Blue\r\n  2. Type something\r\n`, "Type something", "[secret] plan", 1, []string{""}, []string{"[secret] plan"}},
		// Only ticked, it is not an answer yet.
		{`Which?\r\n❯ 1. [ ] Blue\r\n  2. [ ] Type something\r\n  Next\r\n`, "[ ] Type something", "secret", 1, nil, nil},
		{`Which?\r\n❯ 1. [ ] Blue\r\n  2. [x] secret\r\n  Next\r\n`, "Next", "", 2, []string{""}, []string{"secret"}},
		// Written at the terminal, taken from the page.
		{`Which?\r\n  1. Blue\r\n❯ 2. secret\r\n`, "secret", "", 1, []string{""}, []string{"secret"}},
	} {
		m, s := historyModel(t)
		m.cfg.Timeline.Text = session.TextNone

		showMenu(t, s, tt.menu)

		if _, err := m.chooseFromWeb(s, tt.choice, tt.label, tt.words); err != nil {
			t.Fatal(err)
		}

		events, entries := m.history.Events(), s.Thread.Entries()
		recorded := make([]string, 0, len(events))
		said := make([]string, 0, len(entries))

		for _, e := range events {
			recorded = append(recorded, e.V+e.X)
		}

		for _, e := range entries {
			said = append(said, e.Text)
		}

		if !slices.Equal(recorded, tt.recorded) || !slices.Equal(said, tt.said) {
			t.Errorf("%s: recorded %q, said %q", tt.label, recorded, said)
		}
	}
}

// An answer given at the terminal follows the settings too.
func TestTerminalAnswerIsRecorded(t *testing.T) {
	for mode, want := range map[string]string{session.TextNone: "", session.TextPreview: "secret"} {
		m, s := historyModel(t)
		m.cfg.Timeline.Text = mode

		showMenu(t, s, `Which?\r\n  1. Blue\r\n❯ 2. secret\r\n`)
		s.Since = time.Now()
		m.recordKey(s, keyEnter, time.Now())

		if got := eventsOf(m, session.KindAnswer); len(got) != 1 || got[0].V != want {
			t.Errorf("%s: answers = %+v, want %q", mode, got, want)
		}

		if said := s.Thread.Entries(); len(said) != 1 || said[0].Text != "secret" {
			t.Errorf("%s: said %+v", mode, said)
		}
	}
}

// A menu that draws a key for each choice, as Grok CLI does, takes the key
// alone; what is ticked goes with enter.
func TestMenuKeysFromWeb(t *testing.T) {
	m, s := historyModel(t)
	see := showMenu(t, s, `Days?\r\n1 [ ] Mon\r\n2 [x] Tue\r\n`)

	for i, label := range []string{"[ ] Mon", "[x] Tue", "Submit"} {
		if _, err := m.chooseFromWeb(s, i, label, ""); err != nil {
			t.Fatal(err)
		}
	}

	see("12^M")

	if got := eventsOf(m, session.KindAnswer); len(got) != 1 || got[0].V != "Tue" {
		t.Errorf("answers = %+v", got)
	}
}
