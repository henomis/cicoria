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
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/ipc"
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
	if !strings.Contains(got, "│  ▾ x                 2 │") || !strings.Contains(got, "│ 2 ◌ web") {
		t.Errorf("open group:\n%s", got)
	}

	m.closed["x"] = true
	c.Status = agent.NeedsInput

	got = ansi.Strip(strings.Join(m.renderSessions(rect{w: 26, h: 10}), "\n"))
	if !strings.Contains(got, "│  ▸ x             ▲1 ◌1 │") || strings.Contains(got, "web") {
		t.Errorf("closed group:\n%s", got)
	}
	// Closed on the session on screen, the group takes its mark, left of the band.
	m.active = 2
	c.Status = agent.Idle

	if row := m.groupRow("x", 24, false); ansi.Strip(row) != "▌ ▸ x             ○1 ◌1 " || !strings.HasPrefix(row, ui.Accent.Render("▌")) {
		t.Errorf("closed group of the session on screen %q", row)
	}
	// Under the cursor, the band takes the accent.
	if row := m.groupRow("x", 24, true); !strings.Contains(row, ui.BandSelected.Render(" ▸ x             ○1 ◌1 ")) {
		t.Errorf("selected group %q", row)
	}
	// Open, the sessions show their own marks: the group counts them.
	m.closed["x"] = false
	c.Status = agent.NeedsInput

	if row := ansi.Strip(m.groupRow("x", 24, false)); strings.Contains(row, "▲") {
		t.Errorf("open group row %q", row)
	}
	// Narrow, the name is cut first, and the count goes when the name would get too short.
	m.sessions[1].Group, m.sessions[2].Group = "backend", "backend"
	for w, want := range map[int]string{
		14: "  ▾ backend 2 ",
		12: "  ▾ back… 2 ",
		10: "  ▾ back… ",
	} {
		if row := ansi.Strip(m.groupRow("backend", w, false)); row != want {
			t.Errorf("at %d %q, want %q", w, row, want)
		}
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

// pick types text into the open palette and takes the first match.
func pick(t *testing.T, m *Model, text string) {
	t.Helper()

	if m.mode != modePalette {
		t.Fatalf("no palette, prompt %v", m.prompt != nil)
	}

	for _, r := range text {
		m.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}

	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
}

func TestSetGroup(t *testing.T) {
	m, a, b, c := groupModel(t)

	m.sessionCursor = 0
	if m.sessionsKey("f"); m.prompt != nil || m.mode == modePalette {
		t.Fatal("f asked for a group")
	}
	// The other groups come first, with how many sessions they hold.
	m.sessionsKey("g")

	if m.palette.Input.Prompt != "group › " || m.palette.Cursor != 0 {
		t.Fatalf("palette %q at %d", m.palette.Input.Prompt, m.palette.Cursor)
	}

	if got := ansi.Strip(strings.Join(m.palette.View("", 60, 10), "\n")); !strings.Contains(got, "2 sessions") || strings.Contains(got, "No group") {
		t.Errorf("palette:\n%s", got)
	}

	pick(t, m, "x")
	order(t, m, b, c, a)

	if a.Group != "x" || m.sessionCursor != 3 || m.sessions[m.active] != a || m.focus != focusSessions {
		t.Errorf("group %q, cursor %d, active %s", a.Group, m.sessionCursor, m.sessions[m.active].Name)
	}
	// Its own group does nothing; esc changes nothing.
	m.sessionsKey("g")
	pick(t, m, "x")
	m.sessionsKey("g")
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	order(t, m, b, c, a)

	if m.mode == modePalette || m.prompt != nil {
		t.Fatal("still asking")
	}
	// No group takes it out: it goes after the last session in none. "no"
	// puts No group first.
	m.sessionsKey("g")
	pick(t, m, "no")
	order(t, m, a, b, c)
	// New group… asks for a name; empty changes nothing. A new group goes at
	// the end.
	m.sessionCursor = 2
	m.sessionsKey("g")
	pick(t, m, "new")

	if m.prompt == nil || m.prompt.input.Prompt != groupPrompt || m.prompt.input.Value() != "" {
		t.Fatal("no name asked")
	}

	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	order(t, m, a, b, c)
	m.sessionsKey("g")
	pick(t, m, "new")
	m.prompt.done("y")
	m.prompt = nil
	order(t, m, a, c, b)
	// An emptied group is gone.
	m.closed["y"] = true
	m.sessionCursor = 2 // db, the last in x
	m.sessionsKey("g")
	pick(t, m, "no group")
	order(t, m, a, c, b)

	if rows := m.sessionRows(); len(rows) != 3 || rows[2].group != "y" {
		t.Errorf("rows %+v", rows)
	}

	m.save()

	if st, err := session.LoadState(session.StatePath(m.dir)); err != nil || st.Sessions[2].Group != "y" || len(st.Closed) != 1 {
		t.Errorf("saved %+v, %v", st, err)
	}
}

// With no group yet, g asks for a name.
func TestFirstGroup(t *testing.T) {
	m, a, b, c := groupModel(t)
	b.Group, c.Group = "", ""

	m.sessionCursor = 1
	m.sessionsKey("g")

	if m.mode == modePalette || m.prompt == nil || m.prompt.input.Prompt != groupPrompt {
		t.Fatal("no name asked")
	}

	m.prompt.done("z")
	order(t, m, a, c, b)

	if b.Group != "z" {
		t.Errorf("group %q", b.Group)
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

func TestCloseRevealsGroup(t *testing.T) {
	m, _, b, _ := groupModel(t)
	m.active, m.closed["x"] = 0, true

	m.closeSession(0)

	if m.sessions[m.active] != b || m.closed["x"] {
		t.Errorf("active %s, closed %v", m.sessions[m.active].Name, m.closed["x"])
	}
}

func TestSetGroupMovesSetup(t *testing.T) {
	m, a, b, c := groupModel(t)
	a.Worktree = m.dir
	setup := session.New("s4", "api-setup", m.dir, agent.NewClaude(nil))
	setup.Setup = true
	m.sessions = slices.Insert(m.sessions, 1, setup)

	m.setGroup(a.ID, "x")

	order(t, m, b, c, a, setup)

	if setup.Group != "x" {
		t.Errorf("setup group %q", setup.Group)
	}
}

// J and K on a group move it past the next or the previous group.
func TestMoveGroup(t *testing.T) {
	m, a, b, c := groupModel(t)
	d := session.New("s4", "docs", m.dir, agent.NewClaude(nil))
	d.Group = "y"
	m.sessions = append(m.sessions, d)
	m.active = 2

	// K at the first group, J at the last do nothing.
	m.sessionCursor = 1
	m.sessionsKey("K")
	m.sessionCursor = 4
	m.sessionsKey("J")
	order(t, m, a, b, c, d)

	m.sessionCursor = 1
	m.sessionsKey("J")
	order(t, m, a, d, b, c)

	if m.sessionCursor != 3 || m.sessions[m.active] != c {
		t.Errorf("cursor %d, active %s", m.sessionCursor, m.sessions[m.active].Name)
	}

	if st, err := session.LoadState(session.StatePath(m.dir)); err != nil || st.Sessions[1].Name != "docs" {
		t.Errorf("saved %+v, %v", st, err)
	}

	m.sessionsKey("K")
	order(t, m, a, b, c, d)

	if m.sessionCursor != 1 || m.sessions[m.active] != c {
		t.Errorf("cursor %d, active %s", m.sessionCursor, m.sessions[m.active].Name)
	}
}

func TestSelectedSessionKeepsItsMark(t *testing.T) {
	m, a, _, _ := groupModel(t)
	m.active = slices.Index(m.sessions, a)
	m.sessionCursor = m.rowOf(0)

	got := strings.Join(m.renderSessions(rect{w: 26, h: 10}), "\n")
	if !strings.Contains(got, ui.Accent.Render("▌")+"\x1b[7m1 ") {
		t.Errorf("selected session on screen lost its mark:\n%q", got)
	}
}

func TestNewSessionGoesInFocusedGroup(t *testing.T) {
	// nameAsked answers the directory and returns the name prompt.
	nameAsked := func(m *Model) string {
		t.Helper()

		if m.prompt == nil {
			t.Fatal("no directory asked")
		}

		m.prompt.done(m.dir)

		if m.prompt == nil {
			t.Fatal("no name asked")
		}

		return m.prompt.input.Prompt
	}

	m, _, _, c := groupModel(t)
	c.Group = "y"
	m.adapters, m.cfg.Health.WarnAgents = []agent.Adapter{agent.NewClaude(nil)}, 0
	// ctrl+a c from web, in x.
	m.focus, m.active = focusAgent, 1
	m.askNewSession()

	if got := nameAsked(m); m.newGroup != "x" || got != "session name (in x): " {
		t.Errorf("from a session in x: group %q, prompt %q", m.newGroup, got)
	}
	// c on the header of y: rows api, x, web, y, db.
	m.prompt, m.focus, m.sessionCursor = nil, focusSessions, 3
	m.askNewSession()

	if got := nameAsked(m); m.newGroup != "y" {
		t.Errorf("from the header of y: group %q, prompt %q", m.newGroup, got)
	}
	// With two agents the picker opens first, and the group outlives its keys.
	m.prompt, m.newGroup = nil, ""
	m.adapters = append(m.adapters, agent.NewCodex(nil))
	m.handleKey(tea.KeyPressMsg{Code: 'c', Text: "c"})

	if m.mode != modePalette {
		t.Fatal("no agent asked")
	}

	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})

	if got := nameAsked(m); m.newGroup != "y" {
		t.Errorf("through the agent picker: group %q, prompt %q", m.newGroup, got)
	}
	// No focused group, no session on screen: nothing left from before.
	m.prompt, m.newGroup, m.focus, m.active = nil, "old", focusAgent, -1
	m.askNewSession()

	if m.newGroup != "" {
		t.Errorf("with no session on screen: group %q", m.newGroup)
	}
	// A card of the board starts in no group.
	m.prompt, m.newGroup = nil, ""
	m.adapters = m.adapters[:1]
	m.startCard(session.Card{Title: "card"})

	if got := nameAsked(m); m.newGroup != "" || got != "session name: " {
		t.Errorf("from a card: group %q, prompt %q", m.newGroup, got)
	}
}

func TestNewSessionSaysItsGroup(t *testing.T) {
	m, _, _, c := groupModel(t)
	// A shell running true: it starts for real, and is no reason for a warning
	// that would take the place of the message.
	m.adapters = []agent.Adapter{agent.NewGeneric(config.Shell, []string{"true"})}
	m.focus, m.active = focusAgent, 1

	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	var err error
	if m.ipc, err = ipc.Listen(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		for _, s := range m.sessions {
			s.Close()
		}

		_ = m.ipc.Close()
	})
	m.askNewSession()
	m.prompt.done(m.dir)
	m.prompt.done("sh")

	if s := m.sessions[slices.IndexFunc(m.sessions, func(s *session.Session) bool { return s.Name == "sh" })]; s.Group != c.Group {
		t.Errorf("group %q, want %q", s.Group, c.Group)
	}

	if want := "put in group x · g in the sessions panel to change"; m.message != want {
		t.Errorf("status %q, want %q", m.message, want)
	}
}
