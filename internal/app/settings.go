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

// The settings page shows every setting: its type, its default, and what it
// means; what the file does not set is dimmed, and the box below the list
// gives its value in this run. It never writes the file: e opens it in the
// editor, and the page reads it again when the editor is closed. What the
// file says then is used at the next start.

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/ui"
)

// settingsPage is the state of the settings page.
type settingsPage struct {
	back mode
	// file is the file as last read, err why it could not be read.
	file config.Config
	err  error
	// found is where the command of each agent is on PATH, "" when it is
	// not; nil while it is looked for.
	found   map[string]string
	cursor  int
	top     int
	onlySet bool
}

type (
	// settingsEditedMsg reports that the editor of the config file was
	// closed.
	settingsEditedMsg struct{ err error }
	// settingsFoundMsg tells where the command of each agent is.
	settingsFoundMsg map[string]string
)

// Where a value comes from.
const (
	fromFile    = "file"
	fromDefault = "default"
)

// settingsItem is a row of the page: a section, or an entry the cursor
// can be on, with notes under it and what the box at the bottom says of it.
type settingsItem struct {
	section string
	row     string
	dim     bool
	notes   []string
	detail  []string
}

// openSettings shows the settings page, or goes back from it.
func (m *Model) openSettings() tea.Cmd {
	if m.mode == modeSettings {
		m.mode = m.settings.back
		return nil
	}

	m.settings = settingsPage{back: modeWorkspace, file: m.cfg}
	if m.mode == modeBoard || m.commandFrom == modeBoard {
		m.settings.back = modeBoard
	}

	m.mode = modeSettings

	return findAgents(m.adapters, m.cfg)
}

// argv is the command line agent a is started with, before cicoria's own
// options.
func argv(a agent.Adapter, cfg config.Config) []string {
	if c := cfg.Agents[a.Name()].Command; len(c) > 0 {
		return c
	}

	if a.Name() == config.Shell {
		if sh := os.Getenv("SHELL"); sh != "" {
			return []string{sh}
		}

		return []string{"sh"}
	}

	return []string{a.Name()}
}

// agentPath is where the command of agent a is, "" when it is not found. One
// given as a relative path is in dir, where the agent starts; with dir "" not
// known yet, it is not looked for.
func agentPath(a agent.Adapter, cfg config.Config, dir string) string {
	cmd := argv(a, cfg)[0]
	if strings.Contains(cmd, "/") && !filepath.IsAbs(cmd) {
		if dir == "" {
			return "in the session's folder"
		}

		cmd = filepath.Join(dir, cmd)
	}

	path, _ := exec.LookPath(cmd)

	return path
}

// pickAgent asks for one of agents: those installed first, the others
// marked. value is what choosing one acts on.
func (m *Model) pickAgent(prompt string, agents []agent.Adapter, value func(agent.Adapter) any) {
	var items, missing []ui.Item

	for _, a := range agents {
		if it := (ui.Item{Label: a.Name(), Value: value(a)}); agentPath(a, m.cfg, "") != "" {
			items = append(items, it)
		} else {
			it.Hint = "not found"
			missing = append(missing, it)
		}
	}

	m.openPalette(prompt, append(items, missing...))
}

// findAgents looks for the command of each agent.
func findAgents(adapters []agent.Adapter, cfg config.Config) tea.Cmd {
	return func() tea.Msg {
		found := settingsFoundMsg{}
		for _, a := range adapters {
			found[a.Name()] = agentPath(a, cfg, "")
		}

		return found
	}
}

// editSettings opens the config file in the user's editor.
func (m *Model) editSettings() tea.Cmd {
	path := m.cfg.Path
	if path == "" {
		m.say("there is no config file to edit")
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		m.say("could not make the folder of the config file: " + err.Error())
		return nil
	}

	return tea.ExecProcess(m.editor(path), func(err error) tea.Msg { return settingsEditedMsg{err} })
}

// settingsEdited reads the config file again once the editor is closed.
func (m *Model) settingsEdited(msg settingsEditedMsg) {
	if msg.err != nil {
		m.say("editor: " + msg.err.Error())
		return
	}

	file, err := config.Load(m.cfg.Path)

	m.settings.err = err
	if err == nil {
		m.settings.file = file
	}
}

// settingsKey handles the keys of the settings page.
func (m *Model) settingsKey(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()

	if m.prefix {
		m.prefix = false
		// The key that opened the page closes it.
		if key == "S" {
			m.mode = m.settings.back
			return nil
		}

		return m.runPrefix(k)
	}

	if key == m.cfg.Prefix {
		m.prefix = true
		return nil
	}

	page := max(m.height-2, 1)

	switch key {
	case keyEsc, "q":
		m.mode = m.settings.back
	case "e", keyEnter:
		return m.editSettings()
	case "a":
		m.settings.onlySet = !m.settings.onlySet
		m.settings.cursor, m.settings.top = 0, 0
	case "j", keyDown:
		m.settings.cursor++
	case "k", keyUp:
		m.settings.cursor--
	case keySpace, " ", "f", keyPgDown:
		m.settings.cursor += page
	case "b", keyPgUp:
		m.settings.cursor -= page
	case "g", keyHome:
		m.settings.cursor = 0
	case "G", keyEnd:
		m.settings.cursor = math.MaxInt / 2
	}

	return nil
}

// settingsHint is what the status bar says the keys of the page do.
func (m *Model) settingsHint() string {
	if m.settings.onlySet {
		return "j/k move · e edit config.toml · a every setting · q back"
	}

	return "j/k move · e edit config.toml · a only what is set · q back"
}

// settingsItems lists the rows of the page.
func (m *Model) settingsItems(w int) []settingsItem {
	file := m.settings.file

	var items []settingsItem

	for _, g := range []string{
		config.GroupScreen, config.GroupSessions, config.GroupNotifications,
		config.GroupWeb, config.GroupWorktrees, config.GroupHistory,
	} {
		var rows []config.Setting

		for _, s := range config.Settings {
			if s.Group == g && (file.Set[s.Key] || !m.settings.onlySet) {
				rows = append(rows, s)
			}
		}
		// What the file sets comes first in its group.
		slices.SortStableFunc(rows, func(a, b config.Setting) int { return boolCmp(file.Set[b.Key], file.Set[a.Key]) })

		var entries []settingsItem
		for _, s := range rows {
			entries = append(entries, m.settingItem(s, w))
		}

		if g == config.GroupWorktrees {
			for _, wt := range m.cfg.Worktrees {
				entries = append(entries, worktreeItem(wt))
			}
		}

		if len(entries) > 0 {
			head := settingRow(w, "setting", "type", "default", "meaning")
			items = append(items, settingsItem{section: g}, settingsItem{row: head})
			items = append(items, entries...)
		}
	}

	return append(items, m.agentItems()...)
}

func boolCmp(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	default:
		return -1
	}
}

// settingItem is the row of one setting.
func (m *Model) settingItem(s config.Setting, w int) settingsItem {
	file := m.settings.file
	now, _ := m.cfg.Value(s.Key)
	def, _ := config.Default().Value(s.Key)
	inFile, _ := file.Value(s.Key)

	it := settingsItem{
		row: settingRow(w, s.Key, s.Type, def, s.Meaning),
		dim: !file.Set[s.Key],
	}

	if inFile != now {
		it.notes = append(it.notes, fmt.Sprintf("the file now says %s: cicoria uses it at the next start", inFile))
	}

	it.notes = append(it.notes, m.runNote(s.Key)...)

	set := "Not in the file: the default is used."
	if file.Set[s.Key] {
		set = "You set " + inFile + "."
	}

	table, name, ok := strings.Cut(s.Key, ".")

	line := s.Key + " = " + inFile
	if ok {
		line = "[" + table + "]  " + name + " = " + inFile
	}

	it.detail = []string{
		fmt.Sprintf("In this run: %s. Default: %s. %s", now, def, set),
		"Allowed: " + s.Allowed + ". Read when cicoria starts.",
		"In config.toml:  " + line,
	}

	return it
}

// settingRow lines up the columns of a setting row and of its header.
func settingRow(w int, key, typ, def, meaning string) string {
	typeW, defW := max(min(w/5, 28), 14), max(min(w/6, 30), 12)
	return fmt.Sprintf("  %-20s %-*s %-*s %s", key, typeW, ui.Fit(typ, typeW), defW, ui.Fit(def, defW), meaning)
}

// runNote says how this run differs from the settings for key, by what the
// user switched while it runs.
func (m *Model) runNote(key string) []string {
	p := m.cfg.Prefix

	switch key {
	case "notify", "notify_via", "notify_on", "notify_command":
		if m.muted && m.notifies() {
			return []string{"off in this run: " + p + " N turns notifications on again"}
		}
	case "left_panel":
		if m.hideLeft == m.cfg.LeftPanel {
			return []string{shownHidden(!m.hideLeft) + " in this run: " + p + " [ switches it"}
		}
	case "right_panel":
		if m.hideRight == m.cfg.RightPanel {
			return []string{shownHidden(!m.hideRight) + " in this run: " + p + " ] switches it"}
		}
	case "ignored_files":
		if m.showIgnored != m.cfg.IgnoredFiles {
			return []string{shownHidden(m.showIgnored) + " in this run: i in the files panel switches it"}
		}
	}

	return nil
}

func shownHidden(shown bool) string {
	if shown {
		return "shown"
	}

	return "not shown"
}

// worktreeItem is the row of one [[worktree]] entry.
func worktreeItem(wt config.WorktreeConfig) settingsItem {
	what := []string{}
	if len(wt.Setup) > 0 {
		what = append(what, "setup: "+strings.Join(wt.Setup, " "))
	}

	if len(wt.Teardown) > 0 {
		what = append(what, "teardown: "+strings.Join(wt.Teardown, " "))
	}

	return settingsItem{
		row: fmt.Sprintf("  %-20s %s · %s", "[[worktree]]", wt.Repo, strings.Join(what, " · ")),
		detail: []string{
			"What runs in each worktree made from " + wt.Repo + ".",
			"Read when cicoria starts.",
			"In config.toml:  [[worktree]]  repo = " + fmt.Sprintf("%q", wt.Repo),
		},
	}
}

// agentItems are the rows of the agents.
func (m *Model) agentItems() []settingsItem {
	file := m.settings.file
	items := []settingsItem{
		{section: "agents · default_agent is " + m.cfg.DefaultAgent},
		{row: fmt.Sprintf("  %-10s %-9s %-40s %-8s %-28s %s", "agent", "kind", "command", "from", "found", "status")},
	}

	for _, a := range m.adapters {
		name := a.Name()
		if m.settings.onlySet && !file.Set["agents."+name] {
			continue
		}

		kind := "yours"
		if m.cfg.Agents[name].ACP {
			kind = "yours acp"
		}

		if config.BuiltIn(name) {
			kind = "built in"
		}

		from := fromDefault
		if file.Set["agents."+name] {
			from = fromFile
		}

		// A command can hold newlines, as an sh -c script does.
		command := strings.Join(strings.Fields(strings.Join(argv(a, m.cfg), " ")), " ")

		found, missing := "looking…", false
		if m.settings.found != nil {
			found = m.settings.found[name]
			if found == "" {
				found, missing = "not found on PATH", true
			}
		}

		status := "guessed from the screen"
		if a.ReportsStatus() {
			status = "reported"
			if a.ReportsAnswer() {
				status = "reported, answers questions"
			}
		}

		row := fmt.Sprintf("  %-10s %-9s %-40s %-8s ", name, kind, ui.Fit(command, 40), from)
		if missing {
			row += ui.Warn.Render(fmt.Sprintf("%-28s", found))
		} else {
			row += fmt.Sprintf("%-28s", ui.Fit(found, 28))
		}

		detail := []string{
			"Command: " + command,
			"cicoria adds its own options at the end, so a launcher that passes the rest on ends with \"--\".",
			fmt.Sprintf("In config.toml:  [agents.%s]  command = %s", name, formatArgv(argv(a, m.cfg))),
		}
		if m.cfg.Agents[name].ACP {
			detail[1] = "It speaks the Agent Client Protocol: cicoria draws the chat with it."
			detail[2] += "  acp = true"
		}

		if missing {
			detail[1] = ui.Warn.Render(fmt.Sprintf("%s is not found on PATH: a new %s session would fail to start.",
				argv(a, m.cfg)[0], name))
		}

		items = append(items, settingsItem{row: row + " " + status, detail: detail})
	}

	return items
}

// formatArgv writes a command line as a TOML array.
func formatArgv(words []string) string {
	q := make([]string, len(words))
	for i, w := range words {
		q[i] = fmt.Sprintf("%q", w)
	}

	return "[" + strings.Join(q, ", ") + "]"
}

// settingsTitle is the title of the page: the file, and how much of it
// is set, or that it could not be read.
func (m *Model) settingsTitle() string {
	file := m.settings.file
	if m.settings.err != nil {
		return fmt.Sprintf(" settings  %s · not read", m.cfg.Path)
	}

	set, changes := 0, 0

	for _, s := range config.Settings {
		if file.Set[s.Key] {
			set++
		}

		a, _ := m.cfg.Value(s.Key)
		if b, _ := file.Value(s.Key); a != b {
			changes++
		}
	}

	// Agents and worktrees set in the file count too; they have no default.
	title := fmt.Sprintf(" settings  %s · %d set in the file · %d default", m.cfg.Path,
		set+len(file.Agents)+len(file.Worktrees), len(config.Settings)-set)
	if changes > 0 {
		title += fmt.Sprintf(" · %d change(s) at the next start", changes)
	}

	return title
}

// settingsBody draws the rows of items, and says which row has the cursor
// and what the box at the bottom says.
func (m *Model) settingsBody(items []settingsItem, w int) (body []string, curRow int, detail []string) {
	// The cursor is only on entries.
	var entries []int

	for i, it := range items {
		if it.section == "" && it.detail != nil {
			entries = append(entries, i)
		}
	}

	m.settings.cursor = max(min(m.settings.cursor, len(entries)-1), 0)

	cur := -1
	if len(entries) > 0 {
		cur = entries[m.settings.cursor]
	}

	for i, it := range items {
		if it.section != "" {
			body = append(body, section(it.section, w))
			continue
		}

		row := ui.Fit(it.row, w)

		switch {
		case i == cur:
			curRow = len(body)
			row = ui.Reverse.Render(ui.Fit(ansi.Strip(it.row), w))
			name, _, _ := strings.Cut(strings.TrimSpace(it.row), " ")

			detail = append(detail, section(name, w))
			// Wrapped, not cut: a long command is shown in full here.
			for _, d := range it.detail {
				for _, line := range strings.Split(ansi.Wrap(d, max(w-4, 1), " "), "\n") {
					detail = append(detail, ui.Fit("  "+line, w))
				}
			}
		case it.dim:
			row = ui.Dim.Render(row)
		}

		body = append(body, row)
		for _, note := range it.notes {
			body = append(body, ui.Dim.Render(ui.Fit(strings.Repeat(" ", 23)+note, w)))
		}
	}

	return body, curRow, detail
}

// renderSettings draws the settings page over the whole screen but the
// status bar.
func (m *Model) renderSettings() []string {
	height := max(m.height-1, 2)
	w := max(m.width, 0)

	head := []string{ui.Reverse.Render(ui.Fit(m.settingsTitle(), w))}
	if err := m.settings.err; err != nil {
		head = append(head,
			ui.Bad.Render(ui.Fit("  "+err.Error(), w)),
			ui.Bad.Render(ui.Fit("  The file was not read. This run goes on with the settings below. e opens it again.", w)))
	}

	body, curRow, detail := m.settingsBody(m.settingsItems(w), w)

	room := max(height-len(head)-len(detail), 1)
	// The cursor stays on screen.
	if curRow < m.settings.top {
		m.settings.top = curRow
	}

	if curRow >= m.settings.top+room {
		m.settings.top = curRow - room + 1
	}

	m.settings.top = max(min(m.settings.top, len(body)-room), 0)
	body = body[m.settings.top:min(m.settings.top+room, len(body))]

	rows := append(head, body...)
	for len(rows) < height-len(detail) {
		rows = append(rows, "")
	}

	return append(rows, detail...)
}
