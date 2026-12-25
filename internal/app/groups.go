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

	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/remote"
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

	seen := map[string]bool{}

	for i, s := range m.sessions {
		seen[s.Remote] = true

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

	// A server with no session is there too, to show whether it is offline.
	for k, r := range m.shownRemotes() {
		if !seen[r.Name] {
			at := slices.IndexFunc(inGroups, func(row sessionRow) bool {
				server, _ := groupParts(row.group)
				return slices.ContainsFunc(m.cfg.Remotes[k+1:], func(o config.RemoteConfig) bool { return o.Name == server })
			})
			if at < 0 {
				at = len(inGroups)
			}

			inGroups = slices.Insert(inGroups, at, sessionRow{i: -1, group: farGroup(r.Name, "")})
		}
	}

	return append(rows, inGroups...)
}

// rowOf returns the row of session i, or of its group while that is closed.
func (m *Model) rowOf(i int) int {
	for n, row := range m.sessionRows() {
		if row.i == i || row.i < 0 && i < len(m.sessions) && m.closed[row.group] && row.group == m.sessions[i].Group {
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
// the end, before the servers.
func (m *Model) place(s *session.Session) int {
	at := len(m.local())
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

	if m.cutOff(s) {
		return nil
	}

	_, in := groupParts(s.Group)

	var others []string

	// The groups are those of the PC, or of the server, that has the session.
	for _, o := range m.sessions {
		if _, g := groupParts(o.Group); o.Remote == s.Remote && g != "" && g != in && !slices.Contains(others, g) {
			others = append(others, g)
		}
	}

	if len(others) == 0 && in == "" {
		return m.askGroupName(s.ID)
	}

	var items []ui.Item

	for _, g := range others {
		n := 0

		for _, o := range m.sessions {
			if _, group := groupParts(o.Group); o.Remote == s.Remote && group == g {
				n++
			}
		}

		hint := fmt.Sprint(n, " sessions")
		if n == 1 {
			hint = "1 session"
		}

		items = append(items, ui.Item{Label: g, Hint: hint, Value: groupPick{id: s.ID, name: g}})
	}

	if in != "" {
		items = append(items, ui.Item{Label: in, Hint: "◂ now in", Value: groupPick{id: s.ID, name: in}})
	}

	items = append(items, ui.Item{Label: "New group…", Value: groupPick{id: s.ID, ask: true}})
	if in != "" {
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
		if name == "" {
			return nil
		}

		return m.regroup(id, name)
	}
	m.prompt = p

	return nil
}

// regroup is setGroup for the user, whose session may be one of a server.
func (m *Model) regroup(id, name string) tea.Cmd {
	if s, _ := m.byID(id); m.far[s] != nil {
		return m.ask(s, remote.Action{Kind: remote.ActGroup, Name: name}, nil)
	}

	m.setGroup(id, name)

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
		if server, _ := groupParts(row.group); row.i < 0 && server == "" {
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
	slices.SortStableFunc(m.local(), func(a, b *session.Session) int {
		return slices.Index(groups, a.Group) - slices.Index(groups, b.Group)
	})

	_, m.active = m.byID(shown.ID)
	m.sessionCursor = slices.Index(m.sessionRows(), sessionRow{i: -1, group: name})
	m.save()
}

// groupRow draws the header of a group, w wide: a band, from the second
// column, with its fold arrow, its name and how many sessions it holds. Closed,
// it counts them by state instead, most urgent first, and the first column
// marks a session on screen hidden in it, as it would its own row.
func (m *Model) groupRow(name string, w int, selected bool) string {
	var in []*session.Session

	for _, s := range m.sessions {
		if s.Group == name {
			in = append(in, s)
		}
	}

	arrow, lead, tail := "▾", " ", fmt.Sprint(len(in))
	if m.closed[name] {
		arrow, tail = "▸", tally(in)

		if on := m.current(); on != nil && on.Group == name || m.other() != nil && m.other().Group == name {
			lead = ui.Accent.Render("▌")
		}
	}

	if server, group := groupParts(name); server != "" {
		name = server
		if group != "" {
			name += " · " + group
		}

		if m.isOffline(server) {
			tail = offline
		}
	}

	bw := w - 1
	head := " " + arrow + " "
	// The count gives way when it would leave the name less than four cells.
	room := bw - ansi.StringWidth(head) - ansi.StringWidth(tail) - 2
	if room < 4 {
		tail, room = "", bw-ansi.StringWidth(head)-1
	}

	if ansi.StringWidth(name) > room {
		name = ansi.Truncate(name, max(room, 0), "…")
	}

	style := ui.Band
	if selected {
		style = ui.BandSelected
	}

	return lead + style.Render(ui.Fit(head+name, bw-ansi.StringWidth(tail)-1)+tail+" ")
}

// tally counts sessions by the mark of their state, most urgent first: ▲1 ●2.
func tally(ss []*session.Session) string {
	n := map[string]int{}
	for _, s := range ss {
		n[ansi.Strip(badge(s))]++
	}

	var parts []string

	for _, mark := range []string{"▲", "●", "✕", "✓", "○", "◌"} {
		if n[mark] > 0 {
			parts = append(parts, fmt.Sprint(mark, n[mark]))
		}
	}

	return strings.Join(parts, " ")
}
