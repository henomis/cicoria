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
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
)

// What a user who is not at this terminal does to a session, from the web
// cockpit or from the PC connected to a server. They act on what they last
// saw: what they mean is looked for again first, and when it is gone nothing
// is done and the error says why.

// reachable says why an agent can be given nothing now, if it cannot.
func reachable(s *session.Session) error {
	if s.Term == nil || s.Status == agent.Exited {
		return errors.New("the agent is not running: queue the message instead")
	}

	return nil
}

// atMenu refuses to type at an agent that shows a menu: a message, or the
// enter after it, could pick one of its choices.
func atMenu(s *session.Session) error {
	if s.Status == agent.NeedsInput {
		if _, menu := agent.ReadMenu(s.Term.String()); menu {
			return errors.New("it is asking you to pick an answer: answer it first, or queue the message")
		}
	}

	return nil
}

// sendNow gives the agent a message at once.
func (m *Model) sendNow(s *session.Session, text, src string) (tea.Cmd, error) {
	if err := reachable(s); err != nil {
		return nil, err
	}

	if err := atMenu(s); err != nil {
		return nil, err
	}

	cmd, err := m.deliver(s, text, "", src)
	if err != nil {
		return nil, fmt.Errorf("%w: queue the message instead", err)
	}

	return cmd, nil
}

// interrupt presses esc.
func (m *Model) interrupt(s *session.Session, src string) error {
	if err := reachable(s); err != nil {
		return err
	}

	s.NoteInput(time.Now())
	s.Term.SendKey(uv.Key{Code: uv.KeyEscape})
	m.record(s, session.Event{K: session.KindInterrupted, Src: src})

	return nil
}

// queued returns where the queued message is that the user saw at i: if the
// queue moved on since, the same message is looked for elsewhere.
func queued(s *session.Session, i int, same func(session.Message) bool) (int, error) {
	if i < 0 || i >= len(s.Queue) || !same(s.Queue[i]) {
		i = slices.IndexFunc(s.Queue, same)
	}

	if i < 0 {
		return 0, errors.New("this message is not queued any more: it may have been sent")
	}

	return i, nil
}

// unqueue takes back the queued message the user saw at i, and no other.
func (m *Model) unqueue(s *session.Session, i int, same func(session.Message) bool, src string) error {
	i, err := queued(s, i, same)
	if err != nil {
		return err
	}

	m.recordText(s, session.Event{K: session.KindUnqueue, Src: src}, s.Queue[i].Text)
	s.RemoveQueued(i)
	m.save()

	return nil
}

// pick answers the menu on the agent's screen with choice i, as the user saw
// it. The menu is read again first: if the choice is not the same one any more,
// nothing is pressed, so that an answer never goes to another question.
func (m *Model) pick(s *session.Session, i int, same func(label string) bool, src string) error {
	if err := reachable(s); err != nil {
		return err
	}

	menu, ok := agent.ReadMenu(s.Term.String())
	if !ok || s.Status != agent.NeedsInput {
		return errors.New("the question is not on the screen any more: look again")
	}

	if i < 0 || i >= len(menu.Choices) || !same(menu.Choices[i]) {
		return errors.New("the question changed: look again before answering")
	}

	s.NoteInput(time.Now())

	if menu.Selected < 0 {
		// A menu without a cursor takes the number of the choice.
		for _, r := range strconv.Itoa(i + 1) {
			s.Term.SendKey(uv.Key{Code: r, Text: string(r)})
		}
	} else {
		// The cursor is moved onto the choice, which is then taken.
		step := uv.Key{Code: uv.KeyDown}
		if i < menu.Selected {
			step = uv.Key{Code: uv.KeyUp}
		}

		for range max(i-menu.Selected, menu.Selected-i) {
			s.Term.SendKey(step)
		}
	}

	s.Term.SendKey(uv.Key{Code: uv.KeyEnter})
	m.answered[s.ID] = s.Since
	m.record(s, session.Event{K: session.KindAnswer, V: menu.Choices[i], Src: src})

	return nil
}
