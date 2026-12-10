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
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// groupModel has api in no group, then web and db in the group x:
// rows api, x, web, db.
func groupModel(t *testing.T) (m *Model, a, b, c *session.Session) {
	t.Helper()

	m, a = historyModel(t)
	m.width, m.height, m.closed, m.trees = 140, 40, map[string]bool{}, map[string]*ui.Tree{}
	b = session.New("s2", "web", m.dir, agent.NewClaude(nil))
	c = session.New("s3", "db", m.dir, agent.NewClaude(nil))
	b.Group, c.Group = "x", "x"
	m.sessions = append(m.sessions, b, c)
	m.focus = focusSessions

	return m, a, b, c
}

func order(t *testing.T, m *Model, want ...*session.Session) {
	t.Helper()

	for i, s := range want {
		if m.sessions[i] != s {
			t.Fatalf("session %d is %s, want %s", i, m.sessions[i].Name, s.Name)
		}
	}
}

func TestGroupRows(t *testing.T) {
	m, _, _, c := groupModel(t)

	got := ansi.Strip(strings.Join(m.renderSessions(rect{w: 26, h: 10}), "\n"))
	if !strings.Contains(got, "│ ▾ ─ x ─────────────── 2│") || !strings.Contains(got, "│ 2 ◌ web") {
		t.Errorf("open group:\n%s", got)
	}

	m.closed["x"] = true
	c.Status = agent.NeedsInput

	got = ansi.Strip(strings.Join(m.renderSessions(rect{w: 26, h: 10}), "\n"))
	if !strings.Contains(got, "│ ▸ ▲ x ─────────────── 2│") || strings.Contains(got, "web") {
		t.Errorf("closed group:\n%s", got)
	}
	// Closed on the session on screen, the group takes its mark.
	m.active = 2
	c.Status = agent.Idle

	if row := m.groupRow("x", 24); ansi.Strip(row) != "▸▸ ─ x ─────────────── 2" || !strings.Contains(row, ui.Accent.Bold(true).Render("x")) {
		t.Errorf("closed group of the session on screen %q", row)
	}
	// Open, the session shows its own mark: the group does not.
	m.closed["x"] = false
	c.Status = agent.NeedsInput

	if row := ansi.Strip(m.groupRow("x", 24)); strings.Contains(row, "▲") {
		t.Errorf("open group row %q", row)
	}
	// Narrow, the name is cut so that a dash stays, and the count goes last.
	for w, want := range map[int]string{
		14: " ▾ ─ x ───── 2",
		11: " ▾ ─ x ────",
		7:  " ▾ ─  ─",
	} {
		if row := ansi.Strip(m.groupRow("x", w)); row != want {
			t.Errorf("at %d %q, want %q", w, row, want)
		}
	}

	m.sessions[1].Group, m.sessions[2].Group = "backend", "backend"
	if row := ansi.Strip(m.groupRow("backend", 12)); row != " ▾ ─ ba… ─ 2" {
		t.Errorf("cut name %q", row)
	}
}

func TestGroupKeys(t *testing.T) {
	m, a, b, c := groupModel(t)

	m.sessionCursor = 1
	for _, step := range []struct {
		key    string
		closed bool
	}{{keyEnter, true}, {keyEnter, false}, {"h", true}, {"l", false}} {
		m.sessionsKey(step.key)

		if m.closed["x"] != step.closed || m.sessionCursor != 1 {
			t.Fatalf("%s: closed %v, cursor %d", step.key, m.closed["x"], m.sessionCursor)
		}
	}
	// h on a session goes to its group.
	m.sessionCursor = 3
	if m.sessionsKey("h"); m.sessionCursor != 1 {
		t.Errorf("h went to row %d", m.sessionCursor)
	}
	// J and K stop at the edge of the group.
	m.sessionCursor = 0
	m.sessionsKey("J")
	m.sessionCursor = 2
	m.sessionsKey("K")
	order(t, m, a, b, c)

	m.sessionsKey("J")
	order(t, m, a, c, b)

	if m.sessionsKey("J"); m.sessionCursor != 3 {
		t.Errorf("cursor %d after the edge", m.sessionCursor)
	}

	order(t, m, a, c, b)
}

func TestSetGroup(t *testing.T) {
	m, a, b, c := groupModel(t)

	m.sessionCursor = 0
	if m.sessionsKey("f"); m.prompt != nil {
		t.Fatal("f asked for a group")
	}

	m.sessionsKey("g")

	if m.prompt.input.Value() != "" {
		t.Errorf("prefilled %q", m.prompt.input.Value())
	}

	m.prompt.done("x")
	order(t, m, b, c, a)

	if a.Group != "x" || m.sessionCursor != 3 || m.sessions[m.active] != a {
		t.Errorf("group %q, cursor %d, active %s", a.Group, m.sessionCursor, m.sessions[m.active].Name)
	}
	// Out of its group, it goes after the last session in none.
	m.askGroup()
	m.prompt.done("")
	order(t, m, a, b, c)
	// A new group goes at the end; an emptied one is gone.
	m.sessionCursor = 2
	m.askGroup()
	m.prompt.done("y")
	order(t, m, a, c, b)

	m.closed["y"] = true
	m.sessionCursor = 2 // db, the last in x
	m.askGroup()
	m.prompt.done("")
	order(t, m, a, c, b)

	if rows := m.sessionRows(); len(rows) != 3 || rows[2].group != "y" {
		t.Errorf("rows %+v", rows)
	}

	m.save()

	if st, err := session.LoadState(session.StatePath(m.dir)); err != nil || st.Sessions[2].Group != "y" || len(st.Closed) != 1 {
		t.Errorf("saved %+v, %v", st, err)
	}
}

// A fork goes after the last session of its group; a new session after the
// last in none.
func TestPlace(t *testing.T) {
	m, a, b, c := groupModel(t)
	m.active = 1

	fork := session.New("s4", "fork", m.dir, agent.NewClaude(nil))
	fork.Group = "x"
	plain := session.New("s5", "new", m.dir, agent.NewClaude(nil))

	if m.place(fork) != 3 || m.place(plain) != 1 {
		t.Fatal("placed in the wrong rows")
	}

	order(t, m, a, plain, b, c, fork)

	if m.sessions[m.active] != b {
		t.Errorf("active is %s", m.sessions[m.active].Name)
	}
}

// A click on a group opens or closes it; on a session under it, goes there.
// Going to a session in a closed group opens it.
func TestGroupClickAndReveal(t *testing.T) {
	m, _, b, c := groupModel(t)
	l := m.layout()

	m.handleMouse(tea.MouseClickMsg{X: l.sessions.x + 2, Y: l.sessions.y + 2, Button: tea.MouseLeft})

	if !m.closed["x"] || m.sessionCursor != 1 {
		t.Fatalf("closed %v, cursor %d", m.closed["x"], m.sessionCursor)
	}

	m.handleMouse(tea.MouseClickMsg{X: l.sessions.x + 2, Y: l.sessions.y + 2, Button: tea.MouseLeft})
	m.handleMouse(tea.MouseClickMsg{X: l.sessions.x + 2, Y: l.sessions.y + 4, Button: tea.MouseLeft})

	if m.sessions[m.active] != c {
		t.Errorf("the click went to %s", m.sessions[m.active].Name)
	}

	m.openGroup("x", false)
	m.switchTo(1)

	if m.closed["x"] || m.sessions[m.active] != b || m.sessionCursor != 2 {
		t.Errorf("closed %v, active %s, cursor %d", m.closed["x"], m.sessions[m.active].Name, m.sessionCursor)
	}
	// The group opened is saved open.
	if st, err := session.LoadState(session.StatePath(m.dir)); err != nil || len(st.Closed) > 0 {
		t.Errorf("saved closed %v, %v", st.Closed, err)
	}
}
