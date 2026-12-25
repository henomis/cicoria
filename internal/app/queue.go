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
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// submitAfter is how long after pasting a message enter is pressed. Pressed
// at once, agents take it for part of the paste.
const submitAfter = 150 * time.Millisecond

// askQueue asks for a message to queue for the session on screen.
func (m *Model) askQueue() tea.Cmd { return m.askQueueFor(m.current()) }

// askQueueFor asks for a message to queue for a session.
func (m *Model) askQueueFor(s *session.Session) tea.Cmd {
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	if m.cutOff(s) {
		return nil
	}

	id := s.ID
	p := &prompt{input: ui.Input{Prompt: fmt.Sprintf("queue for %s: ", s.Name)}}
	p.done = func(text string) tea.Cmd {
		cur, _ := m.byID(id)
		if cur == nil || text == "" {
			return nil
		}

		cmd := m.enqueue(cur, session.Message{Text: text})
		// Over the full-screen view the queue is not on screen. A message
		// goes out only once the queue before it has.
		if m.mode == modeView && cur.Remote == "" {
			if len(cur.Queue) == 0 {
				m.say("sent to " + cur.Name)
			} else {
				m.say("queued for " + cur.Name)
			}
		}

		return cmd
	}
	m.offer(s, draft{}, p)
	m.prompt = p

	return nil
}

// ask is the choice of a session to send a message to from another one,
// which gets the answer when reply is set.
type ask struct {
	from, to string
	reply    bool
}

// askHow is the choice between a message and a question.
type askHow ask

// askSession asks which other session to send a message to.
func (m *Model) askSession() tea.Cmd {
	from := m.current()
	if from == nil {
		m.say(errNoSession.Error())
		return nil
	}

	if from.Remote != "" {
		m.say(stays(from))
		return nil
	}

	var items []ui.Item

	for _, s := range m.sessions {
		if s != from {
			items = append(items, ui.Item{Label: s.Name, Hint: s.Adapter.Name(), Value: ask{from: from.ID, to: s.ID}})
		}
	}

	if len(items) == 0 {
		m.say("there is no other session")
		return nil
	}

	m.openPalette("message for › ", items)

	return nil
}

// askReply asks whether the answer to the message should come back to the
// session it is sent from.
func (m *Model) askReply(a ask) tea.Cmd {
	to, _ := m.byID(a.to)

	from, _ := m.byID(a.from)
	if to == nil || from == nil {
		return nil
	}

	if to.Remote != "" {
		m.say(stays(to))
		return nil
	}
	// Only an agent that says when its turn ends has an answer to take.
	if !to.Adapter.ReportsStatus() {
		return m.askMessage(a)
	}

	hint := "goes to " + from.Name + " when " + to.Name + " ends its turn"
	if !to.Adapter.ReportsAnswer() {
		hint = "not supported by " + to.Adapter.Name()
	}

	m.openPalette(fmt.Sprintf("message for %s › ", to.Name), []ui.Item{
		{Label: "Send a message", Value: askHow(a)},
		{Label: "Ask, and get the answer here", Hint: hint, Value: askHow{from: a.from, to: a.to, reply: true}},
	})

	return nil
}

// askMessage asks for the message and, when its answer comes back, for what
// the session that gets it is to do with it.
func (m *Model) askMessage(a ask) tea.Cmd {
	to, _ := m.byID(a.to)

	from, _ := m.byID(a.from)
	if to == nil || from == nil {
		return nil
	}
	// An agent that does not tell what it said has no answer to send back.
	if a.reply && !to.Adapter.ReportsAnswer() {
		m.say("asking is not supported by " + to.Adapter.Name() + ": it does not tell what it answered")
		return nil
	}
	// send queues the message, unless its session was closed in the meantime.
	send := func(msg session.Message) tea.Cmd {
		dest, _ := m.byID(a.to)
		if dest == nil {
			return nil
		}

		return m.enqueue(dest, msg)
	}

	verb := "queue for"
	if a.reply {
		verb = "ask"
	}

	p := &prompt{input: ui.Input{Prompt: fmt.Sprintf("%s %s: ", verb, to.Name)}}
	p.done = func(text string) tea.Cmd {
		switch {
		case text == "":
			return nil
		case !a.reply:
			return send(session.Message{Text: text, From: fromAsk})
		}

		then := &prompt{input: ui.Input{Prompt: fmt.Sprintf("then tell %s (optional): ", from.Name)}}
		then.done = func(follow string) tea.Cmd {
			return send(session.Message{Text: text, ReplyTo: a.from, Then: follow, From: fromAsk})
		}
		m.prompt = then

		return nil
	}
	m.prompt = p

	return nil
}

// answer follows the question of another session through what its agent
// reports, and sends what it said at the end of the turn back to the session
// that asked.
func (m *Model) answer(s *session.Session, u agent.Update) tea.Cmd {
	q, answered := s.Settle(u)
	if q == nil {
		return nil
	}

	to, _ := m.byID(q.ReplyTo)
	switch {
	case to == nil:
		m.say(s.Name + " answered a session that is gone")
		return nil
	case !answered:
		m.say(s.Name + " did not finish its turn: no answer for " + to.Name)
		return nil
	case strings.TrimSpace(u.Answer) == "":
		m.say(s.Name + " ended its turn without an answer for " + to.Name)
		return nil
	}

	m.say(s.Name + " answered " + to.Name)
	// The agent answers, not the user: no act of theirs, no switch.
	return m.enqueueFrom(
		to,
		session.Message{Text: session.Answer(s.Name, *q, u.Answer), From: fromAnswer},
		session.FromAgent,
	)
}

// enqueue adds a message to a session's queue. An agent that is idle gets
// it right away.
func (m *Model) enqueue(s *session.Session, msg session.Message) tea.Cmd {
	if m.far[s] != nil {
		return m.askText(s, remote.Action{Kind: remote.ActQueue, Text: msg.Text}, draft{text: msg.Text})
	}

	return m.enqueueFrom(s, msg, session.FromTUI)
}

// enqueueFrom adds a message to a session's queue, from the terminal or the
// web, as enqueue does.
func (m *Model) enqueueFrom(s *session.Session, msg session.Message, src string) tea.Cmd {
	s.Enqueue(msg)

	e := session.Event{K: session.KindQueue, V: msg.From, Src: src}
	if msg.ReplyTo != "" {
		e.To = msg.ReplyTo
	} else if msg.Sender != "" {
		e.To = msg.Sender
	}

	m.recordText(s, e, msg.Text)
	m.save()

	return m.trySend(s)
}

// trySend sends the next queued message if the agent is ready for it.
func (m *Model) trySend(s *session.Session) tea.Cmd {
	if !s.CanAutoSend() {
		return nil
	}

	return m.sendNext(s)
}

// sendNext hands the first queued message to the agent: pasted now, with
// enter following shortly.
func (m *Model) sendNext(s *session.Session) tea.Cmd {
	if !s.CanSend() {
		return nil
	}

	cmd, err := m.giveNext(s)
	if err != nil {
		m.say(err.Error())
	}

	return cmd
}

// giveNext is sendNext for a session that can send. The message stays in the
// queue when its agent cannot take it now.
func (m *Model) giveNext(s *session.Session) (tea.Cmd, error) {
	msg := s.Queue[0]

	text := msg.Text
	if msg.Sender != "" {
		name := "another session"
		if from, _ := m.byID(msg.Sender); from != nil {
			name = from.Name
		}

		text = session.AgentPrompt(name, msg)
	}

	cmd, err := m.deliver(s, text, msg.From, "")
	if err != nil {
		return nil, fmt.Errorf("%w: the message stays in the queue", err)
	}

	s.Dequeue()
	m.queueCursor = max(min(m.queueCursor, len(s.Queue)-1), 0)
	m.save()
	// The turn this starts is the answer to a question from another session.
	if msg.ReplyTo != "" {
		s.Ask(msg)
	}

	return cmd, nil
}

// deliver gives a message to a running agent: pasted now, with enter
// following shortly. It fails, and gives nothing, when the agent cannot take
// one now: an ACP agent takes one at a time, and only when it is idle.
func (m *Model) deliver(s *session.Session, text, from, src string) (tea.Cmd, error) {
	if isACP(s.Adapter) && s.Status != agent.Idle {
		switch s.Status {
		case agent.Starting:
			return nil, errors.New(s.Name + " is still starting")
		case agent.Working:
			return nil, errors.New(s.Name + " is at work and takes one message at a time")
		default:
			return nil, errors.New(s.Name + " needs your input first")
		}
	}

	now := time.Now()
	m.delivered[s.ID] = now
	m.recordText(s, session.Event{T: now, K: session.KindSend, V: from, Src: src}, text)
	s.NoteInput(now)
	s.Term.Paste(text)
	// From here the agent counts as working, so that nothing else is sent
	// before it says so itself.
	s.Sent(now)

	id, t := s.ID, s.Term

	return tea.Tick(submitAfter, func(time.Time) tea.Msg { return submitMsg{id, t} }), nil
}

func (m *Model) queueKey(key string) tea.Cmd {
	if m.panelKey(key) {
		return nil
	}

	s := m.current()
	if s == nil {
		return nil
	}

	m.queueCursor = max(min(m.queueCursor, len(s.Queue)-1), 0)
	i := m.queueCursor

	if m.far[s] != nil && !slices.Contains([]string{"j", "k", "m", keyDown, keyUp}, key) {
		return m.farQueueKey(s, i, key)
	}

	switch key {
	case "j", keyDown:
		m.queueCursor = min(i+1, len(s.Queue)-1)
	case "k", keyUp:
		m.queueCursor = max(i-1, 0)
	case "J":
		m.queueCursor = s.MoveQueued(i, 1)
		m.save()
	case "K":
		m.queueCursor = s.MoveQueued(i, -1)
		m.save()
	case "x":
		if i < len(s.Queue) {
			m.recordText(s, session.Event{K: session.KindUnqueue, Src: session.FromTUI}, s.Queue[i].Text)
		}

		s.RemoveQueued(i)
		m.queueCursor = max(min(i, len(s.Queue)-1), 0)
		m.save()
	case "p":
		s.Paused = !s.Paused

		m.save()

		return m.trySend(s)
	case keyEnter:
		return m.sendNext(s)
	case "m":
		return m.askQueue()
	case "e":
		switch {
		case i >= len(s.Queue):
		case strings.Contains(s.Queue[i].Text, "\n"):
			m.say(severalLines)
		default:
			m.askEdit(s, i)
		}
	}

	return nil
}

const severalLines = "a message of several lines cannot be changed here"

// askEdit lets the user change a queued message. Emptying it changes
// nothing; deleting has its own key.
func (m *Model) askEdit(s *session.Session, i int) {
	id, old := s.ID, s.Queue[i].Text
	p := &prompt{input: ui.Input{Prompt: "edit message: "}}
	p.input.Set(old)
	p.done = func(text string) tea.Cmd {
		// The queue may have moved on while the message was being edited.
		if cur, _ := m.byID(id); cur != nil && text != "" && i < len(cur.Queue) && cur.Queue[i].Text == old {
			cur.Queue[i].Text = text

			m.save()
		}

		return nil
	}
	m.prompt = p
}

// queueTop is the first message the queue panel shows in height rows: the
// cursor is kept in sight.
func (m *Model) queueTop(s *session.Session, height int) int {
	cursor := max(min(m.queueCursor, len(s.Queue)-1), 0)
	return ui.Window(cursor, 0, height, len(s.Queue))
}

func (m *Model) renderQueue(r rect) []string {
	s := m.current()
	if s == nil {
		return ui.Block(nil, r.w, r.h)
	}

	focused := m.focus == focusQueue
	inner, height := r.w-2, r.h-2

	cursor := max(min(m.queueCursor, len(s.Queue)-1), 0)
	top := m.queueTop(s, height)

	var lines []string

	for i := top; i < min(top+height, len(s.Queue)); i++ {
		lead := "  "
		if i == 0 {
			lead = ui.Accent.Render("▸ ")
		}
		// Of a message of several lines, the first tells which one it is.
		text, more, _ := strings.Cut(s.Queue[i].Text, "\n")
		if more != "" {
			text += " …"
		}
		// A question says who gets the answer, and a message from an agent
		// whose it is.
		id := s.Queue[i].ReplyTo
		if id == "" {
			id = s.Queue[i].Sender
		}

		if from, _ := m.byID(id); from != nil {
			text = "from " + from.Name + ": " + text
		}

		lines = append(lines, ui.Selected(lead+text, inner, focused && i == cursor, true))
	}

	title := fmt.Sprintf("Queue (%d)", m.queueLen(s))
	switch {
	case s.Paused:
		title += " · paused"
	case !s.Adapter.ReportsStatus():
		title += " · manual"
	}

	return ui.Box(title, lines, r.w, r.h, focused)
}
