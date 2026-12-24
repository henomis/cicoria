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
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/session"
)

// damaged makes a directory whose saved sessions cannot be read, and
// returns it with the path of their file.
func damaged(t *testing.T) (dir, path string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	dir = t.TempDir()
	path = session.StatePath(dir)

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	return dir, path
}

// Saved sessions that cannot be read are still there after the next save.
func TestDamagedStateKept(t *testing.T) {
	dir, path := damaged(t)

	m, err := New(config.Default(), dir, true, false)
	if err != nil {
		t.Fatal(err)
	}

	m.save()

	if err = m.Close(); err != nil {
		t.Fatal(err)
	}

	kept, _ := filepath.Glob(path + ".bad-*")
	if len(kept) != 1 {
		t.Fatalf("kept %v", kept)
	}

	if data, _ := os.ReadFile(kept[0]); string(data) != "{broken" {
		t.Errorf("the damaged file now holds %q", data)
	}

	if _, err = session.LoadState(path); err != nil {
		t.Errorf("the new file: %v", err)
	}
}

// When the damaged file cannot be set aside, cicoria does not start over it.
func TestDamagedStateNotSetAside(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root renames files in any folder")
	}

	dir, path := damaged(t)
	// The lock is there already: only the rename is refused.
	session.Lock(dir)()

	if err := os.Chmod(filepath.Dir(path), 0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })

	if _, err := New(config.Default(), dir, true, false); err == nil {
		t.Fatal("started over a file it could not set aside")
	}

	if data, _ := os.ReadFile(path); string(data) != "{broken" {
		t.Errorf("the damaged file now holds %q", data)
	}

	if session.InUse(dir) {
		t.Error("the workspace is still marked as in use")
	}
}

// onPath makes a PATH that holds only the given commands, and a new
// directory with nothing saved.
func onPath(t *testing.T, names ...string) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("SHELL", "/bin/sh")

	bin := t.TempDir()
	t.Setenv("PATH", bin)

	for _, name := range names {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	return t.TempDir()
}

// Without the default agent, cicoria asks for another one and saves no
// session that cannot start.
func TestFirstRunWithoutDefaultAgent(t *testing.T) {
	dir := onPath(t, "codex")

	m, err := New(config.Default(), dir, true, false)
	if err != nil {
		t.Fatal(err)
	}

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})

	if m.mode != modePalette {
		t.Fatalf("mode %v, want the agent picker", m.mode)
	}

	screen := ansi.Strip(m.View().Content)
	for _, want := range []string{"claude is not found: pick an agent", "not found"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the picker lacks %q:\n%s", want, screen)
		}
	}

	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})

	if screen = ansi.Strip(m.View().Content); m.mode != modeWorkspace || !strings.Contains(screen, "no sessions — ctrl+a c starts one") {
		t.Errorf("after esc, mode %v:\n%s", m.mode, screen)
	}
	// The keys do no harm with no session.
	for _, k := range []tea.KeyPressMsg{{Code: 'x', Text: "x"}, {Code: tea.KeyEnter}} {
		m.Update(k)
	}

	if err = m.Close(); err != nil {
		t.Fatal(err)
	}

	if st, loadErr := session.LoadState(session.StatePath(dir)); loadErr != nil || len(st.Sessions) != 0 {
		t.Errorf("saved %+v, %v", st.Sessions, loadErr)
	}
}

// With the default agent installed, its session is there at once.
func TestFirstRunWithDefaultAgent(t *testing.T) {
	m, err := New(config.Default(), onPath(t, "claude"), true, false)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = m.Close() }()

	if len(m.sessions) != 1 || m.sessions[0].Name != "claude-1" {
		t.Errorf("sessions %+v", m.sessions)
	}
}

// Every agent picker lists the installed agents first and marks the others.
func TestAgentPickers(t *testing.T) {
	dir := onPath(t, "codex", "grok")
	m, _ := historyModel(t)
	m.adapters = m.cfg.Adapters()

	for name, c := range map[string]struct {
		open func()
		want []string
	}{
		"new session": {func() { m.askNewSession() }, []string{"codex", "grok", "shell", "claude not found", "copilot not found"}},
		"card":        {func() { m.startCard(session.Card{Title: "x"}) }, []string{"codex", "grok", "claude not found", "copilot not found"}},
		"worktree":    {func() { m.askSessionIn(dir, false) }, []string{"codex", "grok", "claude not found", "copilot not found"}},
	} {
		m.mode = modeWorkspace

		c.open()

		var got []string

		for _, line := range m.palette.View("", 60, 18) {
			if f := strings.Fields(strings.Trim(ansi.Strip(line), "│ ")); len(f) > 0 && m.adapter(f[0]) != nil {
				got = append(got, strings.Join(f, " "))
			}
		}

		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A session whose command is missing is not said to need a restart.
func TestMissingCommandHint(t *testing.T) {
	dir := onPath(t)
	m, _ := historyModel(t)
	s := session.New("s2", "claude-1", dir, agent.NewClaude(nil))
	m.sessions = []*session.Session{s}

	// Looked up on PATH, or given as a path.
	for _, cmd := range []string{"claude", "/nope/claude"} {
		s.Adapter = agent.NewClaude([]string{cmd})
		m.cfg.Agents = map[string]config.AgentConfig{"claude": {Command: []string{cmd}}}

		if err := s.Start(agent.LaunchOpts{}, 80, 20); err == nil {
			t.Fatalf("%s: started without a command", cmd)
		}

		want := cmd + " is not found — install it, or ctrl+a c picks another agent"

		if _, left := m.statusHint(modeWorkspace); !slices.Contains(left, want) {
			t.Errorf("%s: status %q", cmd, left)
		}

		r := rect{w: 100, h: 10}
		if pane := ansi.Strip(strings.Join(m.renderPane(s, r, r, true), "\n")); !strings.Contains(pane, want) {
			t.Errorf("%s: pane:\n%s", cmd, pane)
		}
	}
}

// A command given as a relative path is looked for where the agent starts, not
// where cicoria was started, and is not said to be missing before that is known.
func TestRelativeCommand(t *testing.T) {
	dir := onPath(t, "codex")
	cfg := config.Default()
	cfg.DefaultAgent = "mine"
	cfg.Agents = map[string]config.AgentConfig{"mine": {Command: []string{"./mine"}}}

	open := func() *Model {
		m, err := New(cfg, dir, true, false)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = m.Close() })

		return m
	}

	if m := open(); len(m.sessions) != 0 {
		t.Error("a session of a command that is not there")
	}

	if err := os.WriteFile(filepath.Join(dir, "mine"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	m := open()
	if len(m.sessions) != 1 {
		t.Fatal("the default agent is taken as missing")
	}

	s := m.sessions[0]
	if err := s.Start(agent.LaunchOpts{}, 80, 20); err != nil {
		t.Errorf("it does not start: %v", err)
	}

	m.askNewSession()

	for _, line := range m.palette.View("", 60, 18) {
		if line = ansi.Strip(line); strings.Contains(line, "mine") && strings.Contains(line, "not found") {
			t.Errorf("the picker says %q", line)
		}
	}

	m.settings.found = m.openSettings()().(settingsFoundMsg)
	for _, it := range m.agentItems() {
		if row := ansi.Strip(it.row); strings.Contains(row, "mine") && !strings.Contains(row, "in the session's folder") {
			t.Errorf("the settings say %q", row)
		}
	}

	// Once it cannot start there, it is missing.
	s.Dir = t.TempDir()
	if err := s.Start(agent.LaunchOpts{}, 80, 20); err == nil || m.missingCommand(s) != "./mine" {
		t.Errorf("started elsewhere: %v, missing %q", err, m.missingCommand(s))
	}
}
