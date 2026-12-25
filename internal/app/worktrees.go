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
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/ui"
)

// oldWorktree is a worktree of the repository on screen, as the list of
// worktrees shows it.
type oldWorktree struct {
	worktreeMsg

	// user is a session that works there, by name and id: it is kept then too.
	user, userID string
}

// worktreeAction is something to do with a worktree picked from the list.
type worktreeAction struct {
	run func(m *Model) tea.Cmd
}

// sessionIn is an agent picked to start a new session in dir.
type sessionIn struct {
	a   agent.Adapter
	dir string
}

// worktreesMsg brings the worktrees of the repository on screen, looked at
// away from the screen: telling what can go reads every file of each.
type worktreesMsg struct {
	list []oldWorktree
	err  error
}

// askWorktrees lists the worktrees of the repository on screen, the ones
// that can go first, to act on one.
func (m *Model) askWorktrees() tea.Cmd {
	if s := m.current(); m.far[s] != nil {
		return m.farWorktrees(s)
	}

	dir := m.project()
	if _, ok := git.Root(dir); !ok {
		m.say("not a git repository")
		return nil
	}

	list := m.listWorktrees(dir)

	m.say(lookingAtTrees)

	return func() tea.Msg { return list() }
}

const lookingAtTrees = "looking at the worktrees…"

// realPath returns where the symbolic links of a path lead. What is not there any
// more is where it would be. It reports false when it cannot tell.
func realPath(path string) (string, bool) {
	rest := ""

	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if to, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(to, rest), true
		}

		// A link that leads nowhere now is there itself.
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return path, false
		}

		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// holds reports whether dir is in the directory top, or may be when it cannot tell.
func holds(top, dir string) bool {
	realTop, ok := realPath(top)
	realDir, known := realPath(dir)
	rel, err := filepath.Rel(realTop, realDir)

	return !ok || !known || err == nil && filepath.IsLocal(rel)
}

// worksIn returns what tells which session of this PC works in a directory. It is
// called in Update; what it returns may be called elsewhere.
func (m *Model) worksIn() func(path string) (name, id string) {
	type at struct{ name, id, dir string }

	all := m.local()
	if m.headless {
		// An agent that is ending may still write.
		all = slices.Concat(all, m.stopping)
	}

	sessions := make([]at, 0, len(all))
	for _, s := range all {
		sessions = append(sessions, at{s.Name, s.ID, s.Dir})
	}

	return func(path string) (name, id string) {
		for _, s := range sessions {
			if holds(path, s.dir) {
				return s.name, s.id
			}
		}

		return "", ""
	}
}

// listWorktrees returns what looks at the worktrees of the repository of dir. It
// is called in Update; what it returns takes long.
func (m *Model) listWorktrees(dir string) func() worktreesMsg {
	user := m.worksIn()

	return func() worktreesMsg {
		paths, err := git.Worktrees(dir)
		if err != nil {
			return worktreesMsg{err: err}
		}

		var list []oldWorktree

		for _, path := range paths {
			w := oldWorktree{worktreeMsg: worktreeMsg{path: path}}
			if w.user, w.userID = user(path); w.user == "" {
				w.worktreeMsg = checkWorktree(path)
			}

			list = append(list, w)
		}

		return worktreesMsg{list: list}
	}
}

// showWorktrees offers the worktrees that were looked at, unless something
// else was opened in the meantime.
func (m *Model) showWorktrees(msg worktreesMsg) {
	switch {
	case msg.err != nil:
		m.say(msg.err.Error())
		return
	case len(msg.list) == 0:
		m.say("this repository has no worktree")
		return
	case m.mode == modePalette || m.mode == modeHelp || m.prompt != nil || m.confirm != nil:
		return
	}

	m.message = ""
	rank := func(w oldWorktree) int {
		switch {
		case w.user != "":
			return 2
		case w.kept != "":
			return 1
		}

		return 0
	}

	slices.SortStableFunc(msg.list, func(a, b oldWorktree) int { return cmp.Compare(rank(a), rank(b)) })

	var items []ui.Item

	for _, w := range msg.list {
		hint := "can be removed"

		switch {
		case w.user != "":
			hint = w.user + " works there"
		case w.kept != "":
			hint = "kept: " + strings.TrimPrefix(w.kept, "it ")
		}
		// The name first: the paths of a repository's worktrees mostly
		// differ at the end.
		hint += " · " + tilde(filepath.Dir(w.path))
		items = append(items, ui.Item{Label: filepath.Base(w.path), Hint: hint, Value: w})
	}

	m.openPalette("worktree › ", items)
}

// chooseWorktree offers what can be done with a worktree picked from the
// list: going to the session that works there, starting one there, as to
// have an agent commit what it holds, opening a shell there, and removing it.
func (m *Model) chooseWorktree(w oldWorktree) {
	var items []ui.Item

	add := func(label, hint string, run func(m *Model) tea.Cmd) {
		items = append(items, ui.Item{Label: label, Hint: hint, Value: worktreeAction{run}})
	}
	if w.user != "" {
		add("Go to "+w.user, "", func(m *Model) tea.Cmd {
			if _, i := m.byID(w.userID); i >= 0 {
				return m.switchTo(i)
			}

			m.say(w.user + " is closed")

			return nil
		})
	}

	add("New session there", "", func(m *Model) tea.Cmd { return m.askSessionIn(w, false) })
	add("Shell there", "", func(m *Model) tea.Cmd { return m.askSessionIn(w, true) })

	switch {
	case w.user != "":
	case w.kept == "":
		// Whether it can go is looked at again once the answer is yes.
		add("Remove", "", func(m *Model) tea.Cmd { m.offerRemoveWorktree(w.worktreeMsg); return nil })
	case w.lost:
		add("Remove anyway", strings.TrimPrefix(w.kept, "it ")+", lost with it",
			func(m *Model) tea.Cmd { m.offerDiscardWorktree(w.worktreeMsg); return nil })
	}

	m.openPalette(filepath.Base(w.path)+" › ", items)
}

// askSessionIn starts a new session in a worktree: a shell, or one of the agents,
// asking which.
func (m *Model) askSessionIn(w oldWorktree, shell bool) tea.Cmd {
	if w.on != nil {
		return m.askFarSessionIn(w, shell)
	}

	dir := w.path
	if _, err := os.Stat(dir); err != nil {
		m.say(tilde(dir) + " is gone")
		return nil
	}

	var agents []agent.Adapter

	for _, a := range m.adapters {
		if isShell(a) == shell {
			agents = append(agents, a)
		}
	}

	m.newGroup = ""
	if s := m.current(); s != nil && s.Remote == "" {
		m.newGroup = s.Group
	}

	if len(agents) == 1 {
		return m.askWorktree(agents[0], dir, nil)
	}

	var items []ui.Item
	for _, a := range agents {
		items = append(items, ui.Item{Label: a.Name(), Value: sessionIn{a, dir}})
	}

	m.openPalette("agent › ", items)

	return nil
}

// offerDiscardWorktree asks whether to remove a worktree with the work that
// keeps it, and keeps it on a no.
func (m *Model) offerDiscardWorktree(w worktreeMsg) {
	path, lost := w.path, w.kept
	if s := m.workingIn(path); s != nil {
		m.say(s.Name + " works in " + tilde(path) + ": close it first")
		return
	}

	m.confirm = &confirm{
		// The question comes first: the reason can go past the status bar.
		question: fmt.Sprintf("remove the worktree %s anyway? %s, lost with it", filepath.Base(path), lost),
		no:       func() tea.Cmd { m.say(keptAt(path, lost)); return nil },
		yes: func() tea.Cmd {
			if w.on != nil {
				return m.farRemove(w)
			}

			cfg := m.cfg

			return func() tea.Msg {
				// Another worktree in it is no work the user agreed to lose.
				if found := checkWorktree(path); found.kept != "" && !found.lost {
					return found
				}

				if kept := teardown(cfg, path); kept != "" {
					return worktreeMsg{path: path, kept: kept}
				}

				return removedMsg{path, git.DiscardWorktree(path)}
			}
		},
	}
}
