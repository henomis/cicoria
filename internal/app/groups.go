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
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// sessionRow is a row of the Sessions panel: session i, or the row of a
// group when i is -1.
type sessionRow struct {
	i     int
	group string
}

// sessionRows returns the rows of the Sessions panel: the sessions in no
// group, then each group with its sessions under it while it is open.
// shortcut: the digits number m.sessions, which matches these rows only while
// place keeps each group's sessions together; sort on restore if a saved
// state ever comes out of order.
func (m *Model) sessionRows() []sessionRow {
	var rows, inGroups []sessionRow

	for i, s := range m.sessions {
		if s.Group == "" {
			rows = append(rows, sessionRow{i: i})
			continue
		}

		if !slices.ContainsFunc(inGroups, func(r sessionRow) bool { return r.group == s.Group }) {
			inGroups = append(inGroups, sessionRow{i: -1, group: s.Group})
			for j, o := range m.sessions {
				if o.Group == s.Group && !m.closed[s.Group] {
					inGroups = append(inGroups, sessionRow{i: j, group: s.Group})
				}
			}
		}
	}

	return append(rows, inGroups...)
}

// rowOf returns the row of session i, or of its group while that is closed.
func (m *Model) rowOf(i int) int {
	for n, row := range m.sessionRows() {
		if row.i == i || row.i < 0 && m.closed[row.group] && row.group == m.sessions[i].Group {
			return n
		}
	}

	return 0
}

// cursorRow returns the row under the cursor of the Sessions panel; i is -1
// on a group, and group empty too when there is no row.
func (m *Model) cursorRow() sessionRow {
	if rows := m.sessionRows(); m.sessionCursor >= 0 && m.sessionCursor < len(rows) {
		return rows[m.sessionCursor]
	}

	return sessionRow{i: -1}
}

// openGroup opens or closes a group of the Sessions panel.
func (m *Model) openGroup(name string, open bool) {
	if open {
		delete(m.closed, name)
	} else {
		m.closed[name] = true
	}

	m.save()
}

// place puts s in the list after the last session of its group, and
// returns where. The sessions in no group come first; a new group goes at
// the end.
func (m *Model) place(s *session.Session) int {
	at := len(m.sessions)
	if s.Group == "" {
		at = 0
	}

	for i, o := range m.sessions {
		if o.Group == s.Group {
			at = i + 1
		}
	}

	m.sessions = slices.Insert(m.sessions, at, s)
	if len(m.sessions) > 1 && m.active >= at {
		m.active++
	}

	return at
}

// groupPrompt asks for the name of a new group.
const groupPrompt = "group: "

// groupPick is a choice of the group palette: the group to put a session
// in, none when name is empty, or ask to type a new name.
type groupPick struct {
	id, name string
	ask      bool
}

// askGroup asks for the group of the session under the cursor: one of the
// others, a new one, or none. With no group yet, it asks for a name.
func (m *Model) askGroup() tea.Cmd {
	s := m.target()
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	var others []string

	for _, o := range m.sessions {
		if o.Group != "" && o.Group != s.Group && !slices.Contains(others, o.Group) {
			others = append(others, o.Group)
		}
	}

	if len(others) == 0 && s.Group == "" {
		return m.askGroupName(s.ID)
	}

	var items []ui.Item

	for _, g := range others {
		n := 0

		for _, o := range m.sessions {
			if o.Group == g {
				n++
			}
		}

		hint := fmt.Sprint(n, " sessions")
		if n == 1 {
			hint = "1 session"
		}

		items = append(items, ui.Item{Label: g, Hint: hint, Value: groupPick{id: s.ID, name: g}})
	}

	if s.Group != "" {
		items = append(items, ui.Item{Label: s.Group, Hint: "◂ now in", Value: groupPick{id: s.ID, name: s.Group}})
	}

	items = append(items, ui.Item{Label: "New group…", Value: groupPick{id: s.ID, ask: true}})
	if s.Group != "" {
		items = append(items, ui.Item{Label: "No group", Value: groupPick{id: s.ID}})
	}

	m.openPalette("group › ", items)

	return nil
}

// askGroupName asks for the name of a new group for session id; empty
// changes nothing.
func (m *Model) askGroupName(id string) tea.Cmd {
	p := &prompt{input: ui.Input{Prompt: groupPrompt}}
	p.done = func(name string) tea.Cmd {
		if name != "" {
			m.setGroup(id, name)
		}

		return nil
	}
	m.prompt = p

	return nil
}

// setGroup puts session id in the group name, or in none when it is empty,
// after the last session of that group.
func (m *Model) setGroup(id, name string) {
	cur, _ := m.byID(id)
	if cur == nil || name == cur.Group {
		return
	}

	shown := m.current()
	// The setup of its worktree goes with it, to stay next to it.
	for _, s := range append([]*session.Session{cur}, m.setupsOf(cur)...) {
		_, i := m.byID(s.ID)
		m.sessions = slices.Delete(m.sessions, i, i+1)
		s.Group = name
		m.place(s)
	}

	_, m.active = m.byID(shown.ID)
	m.sessionCursor = m.rowOf(slices.Index(m.sessions, cur))
	m.save()
}

// moveGroup swaps group name with the next group, down, or the one before
// it; the sessions in no group stay first.
func (m *Model) moveGroup(name string, down bool) {
	var groups []string

	for _, row := range m.sessionRows() {
		if row.i < 0 {
			groups = append(groups, row.group)
		}
	}

	at := slices.Index(groups, name)

	to := at - 1
	if down {
		to = at + 1
	}

	if at < 0 || to < 0 || to >= len(groups) {
		return
	}

	groups[at], groups[to] = groups[to], groups[at]
	shown := m.current()
	slices.SortStableFunc(m.sessions, func(a, b *session.Session) int {
		return slices.Index(groups, a.Group) - slices.Index(groups, b.Group)
	})

	_, m.active = m.byID(shown.ID)
	m.sessionCursor = slices.Index(m.sessionRows(), sessionRow{i: -1, group: name})
	m.save()
}

// groupRow draws the header of a group, w wide, in the columns of a session
// row: its fold arrow, the mark of a session in it that needs the user while
// it is closed, its name, a rule and how many sessions it holds.
func (m *Model) groupRow(name string, w int) string {
	n, need := 0, ""

	for _, s := range m.sessions {
		if s.Group == name {
			n++

			if need == "" && s.Status == agent.NeedsInput {
				need = badge(s)
			}
		}
	}

	arrow, lead, style := "▾", " ", ui.Info
	if m.closed[name] {
		arrow = "▸"
		// A session on screen hidden in it marks the group, as it would its own row.
		if on := m.current(); on != nil && on.Group == name || m.other() != nil && m.other().Group == name {
			lead, style = ui.Accent.Render("▸"), ui.Accent.Bold(true)
		}
	} else {
		need = ""
	}

	if need == "" {
		need = ui.Dim.Render("─")
	}

	tail := ""
	if w >= 12 {
		tail = " " + ui.Dim.Render(fmt.Sprint(n))
	}
	// The name gives way first, so that at least one dash of the rule stays.
	if room := w - 7 - ansi.StringWidth(tail); ansi.StringWidth(name) > room {
		name = ansi.Truncate(name, max(room, 0), "…")
	}

	rule := max(w-6-ansi.StringWidth(name)-ansi.StringWidth(tail), 1)

	return lead + ui.Info.Render(arrow) + " " + need + " " + style.Render(name) + " " +
		ui.Dim.Render(strings.Repeat("─", rule)) + tail
}
