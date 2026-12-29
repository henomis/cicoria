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
	"path/filepath"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/session"
)

const (
	// historyLoad is how far back the history is read when cicoria opens,
	// and historyBytes how much of the file at most.
	historyLoad  = 7 * 24 * time.Hour
	historyBytes = 2 << 20
	// historyKeep is the most the file is let grow to.
	historyKeep = 5 << 20
	// awayAfter is how long without a key means the user was away.
	awayAfter = 10 * time.Minute
	// fromQueueWithin is how soon after cicoria sent a message a turn that
	// starts is taken to be for it, and not for one the user typed.
	fromQueueWithin = 10 * time.Second
)

// Where a message the agent gets comes from, besides being typed into the
// queue: what the history says of it.
const (
	fromNotes  = "notes"
	fromAsk    = "ask"
	fromAnswer = "answer"
	// fromAgent and fromAgentAsk are a message and a question the agent of
	// another session sent.
	fromAgent    = "agent"
	fromAgentAsk = "agent-ask"
	fromCard     = "card"
)

// openHistory reads the history of the workspace, after making room in it
// when no other cicoria has it open.
func (m *Model) openHistory(alone bool) {
	path := session.EventsPath(m.dir)
	now := time.Now()

	if alone {
		keep := time.Duration(m.cfg.Timeline.KeepDays) * 24 * time.Hour
		_ = session.CompactLedger(path, now.Add(-keep), historyKeep)
	}

	l, err := session.OpenLedger(path, now.Add(-historyLoad), historyBytes)
	if err != nil {
		m.say("could not read the history: " + err.Error())
	}

	m.history = l
	// The user was away since the last thing that happened.
	if events := l.Events(); len(events) > 0 {
		m.awayFrom = events[len(events)-1].T
	}
	// A workspace another cicoria has open is the other one's to record,
	// until the user says to open it here too.
	if !m.twice {
		m.beginRun()
	}
}

// conversationsFromHistory fills in, for sessions saved before their
// Conversation was saved, the Claude Code conversations the history shows a
// turn of: those were started under the session's own ID, and are resumed.
func (m *Model) conversationsFromHistory(saved []session.Saved) {
	started := map[string]bool{}

	events, _ := session.LoadEvents(session.EventsPath(m.dir), time.Time{}, historyKeep)
	for _, e := range events {
		if e.K == session.KindTurnStart {
			started[e.S] = true
		}
	}

	for i, s := range saved {
		if _, claude := m.adapter(s.Agent).(*agent.Claude); claude && s.Conversation == "" && started[s.ID] {
			saved[i].Conversation = s.ID
		}
	}
}

// beginRun records that cicoria runs on the workspace from now on.
func (m *Model) beginRun() {
	if !m.running {
		m.running = true
		m.history.Record(session.Event{K: session.KindRunStart})
	}
}

// track has a session tell the history when its status changes.
func (m *Model) track(s *session.Session) {
	// A shell is a way to run a command, not a session at work: the
	// timeline has nothing to say of it.
	if isShell(s.Adapter) {
		return
	}

	s.OnStatus = func(s *session.Session) {
		m.history.Status(s.ID, s.Status.String(), !s.Adapter.ReportsStatus(), s.Since)
	}
}

// record adds an event about a session to the history.
func (m *Model) record(s *session.Session, e session.Event) {
	if s != nil {
		if isShell(s.Adapter) {
			return
		}

		e.S = s.ID
		if e.K == session.KindSessionOpen {
			e.Agent = s.Adapter.Name()
		}
	}

	m.history.Record(e)
}

// recordSwitch records that the user went from one session to another.
func (m *Model) recordSwitch(was *session.Session) {
	if s := m.current(); s != nil && s != was {
		m.record(s, session.Event{K: session.KindSwitch, Src: session.FromTUI})
	}
}

// recordText adds an event about a text the user sent, keeping of it what
// the settings say.
func (m *Model) recordText(s *session.Session, e session.Event, text string) {
	e.N, e.X = session.Clip(text, m.cfg.Timeline.Text)
	m.record(s, e)
}

// noteKey remembers when the user last pressed a key, and from when they
// were away before it.
func (m *Model) noteKey(now time.Time) {
	if !m.lastKey.IsZero() && now.Sub(m.lastKey) >= awayAfter {
		m.awayFrom = m.lastKey
	}

	if m.lastKey.IsZero() || now.Sub(m.lastKey) >= shortestBreak {
		m.activeFrom = now
	}

	m.lastKey = now
}

// How a turn started, as the ledger keeps it: the user typed it, cicoria
// sent it from the queue, or the agent started it by itself.
const (
	turnTyped = "typed"
	turnSent  = "cicoria"
	turnOwn   = "agent"
)

// recordTurn records what the agent reported of its turn: when one starts,
// whether it is for a message cicoria sent, one the user typed or none; when one
// ends, the files it changed.
func (m *Model) recordTurn(s *session.Session, u agent.Update, now time.Time) {
	if u.TurnStarted {
		at, ok := m.delivered[s.ID]
		pending := ok && now.Sub(at) < fromQueueWithin

		from := turnTyped

		switch {
		case u.Own:
			from = turnOwn
		case pending:
			from = turnSent
		default:
			m.recordText(s, session.Event{T: now, K: session.KindPromptTyped, Src: session.FromTUI}, u.Text)
		}
		// A message just sent is still to be taken after the agent's own turn.
		if !u.Own || !pending {
			delete(m.delivered, s.ID)
		}

		m.turnFrom[s.ID] = now
		m.record(s, session.Event{T: now, K: session.KindTurnStart, V: from, Src: session.FromHook})
	}

	// A delivery older than the turn that ends was left by the agent's own
	// turn: the message is taken from now on.
	if u.TurnEnded || u.Failed || u.Interrupted {
		if at, ok := m.delivered[s.ID]; ok && !m.turnFrom[s.ID].Before(at) {
			m.delivered[s.ID] = now
		}
	}

	if u.Failed {
		m.record(s, session.Event{T: now, K: session.KindTurnFailed, Src: session.FromHook})
	}

	if u.TurnEnded {
		start, ok := m.turnFrom[s.ID]
		if !ok {
			start = s.Started
		}

		var files []string

		for path, at := range s.Touched {
			if !at.Before(start) {
				files = append(files, path)
			}
		}

		slices.Sort(files)
		delete(m.turnFrom, s.ID)
		m.recordText(s, session.Event{T: now, K: session.KindTurnEnd, Src: session.FromHook, Files: files}, u.Answer)
	}
}

// touchedMsg carries the files of a session written during its turn.
type touchedMsg struct {
	id    string
	files map[string]time.Time
}

// touchedSince looks, in the background, for the changed files of a
// session's work tree written since its turn started: what the agent wrote
// through the shell, where its hooks name no file.
func touchedSince(s *session.Session, start time.Time) tea.Cmd {
	id, dir := s.ID, s.Dir
	return func() tea.Msg { return touchedMsg{id, writtenSince(dir, start)} }
}

// writtenSince returns the changed files of the work tree of dir, relative
// to it, last written after a time, with when they were.
// shortcut: another session in the same directory, or the user, writing
// during the turn counts as this agent; a file deleted in the turn is left
// out, having no diff to read.
func writtenSince(dir string, since time.Time) map[string]time.Time {
	changes, err := git.Status(dir, "")
	if err != nil {
		return nil
	}

	out := map[string]time.Time{}

	for _, c := range changes {
		if !filepath.IsLocal(c.Path) {
			continue
		}

		if fi, statErr := os.Stat(filepath.Join(dir, c.Path)); statErr == nil && !fi.IsDir() && fi.ModTime().After(since) {
			out[c.Path] = fi.ModTime()
		}
	}

	return out
}

// applyTouched records the files a session's agent wrote, unless a hook
// told of them later.
func (m *Model) applyTouched(msg touchedMsg) {
	s, _ := m.byID(msg.id)
	if s == nil {
		return
	}

	for path, at := range msg.files {
		if at.After(s.Touched[path]) {
			s.Touched[path] = at
		}
	}
}

// recordAnswer records the answer the user gave to a question. An agent draws
// the words written in a field as the label of the choice, so that the ledger
// keeps of any answer only what the settings say.
func (m *Model) recordAnswer(s *session.Session, answer, src string, now time.Time) {
	_, kept := session.Clip(answer, m.cfg.Timeline.Text)

	m.answered[s.ID] = s.Since
	m.record(s, session.Event{T: now, K: session.KindAnswer, V: kept, Src: src})
	s.Thread.Answered(answer, now)
}

// recordKey records what a key the user typed into an agent did: the
// answer to a question it asked, or stopping its turn. The key itself is
// not kept. The chat of an ACP agent tells the answer itself, as it does not
// take every enter for one: see Update.Choice.
func (m *Model) recordKey(s *session.Session, key string, now time.Time) {
	switch {
	case s.Status == agent.NeedsInput && key == keyEnter && !isACP(s.Adapter):
		// One question is answered once.
		if m.answered[s.ID].Equal(s.Since) {
			return
		}

		label := ""
		if menu, ok := agent.ReadMenu(s.Term.String()); ok && menu.Selected >= 0 && menu.Selected < len(menu.Choices) {
			label = menu.Choices[menu.Selected]
		}

		m.recordAnswer(s, label, session.FromTUI, now)
	case s.Status == agent.Working && (key == keyEsc || key == "ctrl+c"):
		m.record(s, session.Event{T: now, K: session.KindInterrupted, Src: session.FromTUI})
		s.Thread.Stopped(now)
	}
}
