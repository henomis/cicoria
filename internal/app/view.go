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
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// rect is an area of the screen.
type rect struct{ x, y, w, h int }

func (r rect) contains(x, y int) bool {
	return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h
}

// layout is where everything goes for the current window size.
type layout struct {
	// left and right say whether the panels on that side are shown; panels
	// whether any are.
	left, right, panels bool
	// body is everything above the status bar.
	body rect
	// sessions, files, changes and queue are the side panels, borders
	// included. queue is empty unless the session on screen has messages
	// waiting.
	sessions, files, changes, log, queue rect
	// about is the description of a session, which takes the place of files
	// while there is one to show: one of the two is empty.
	about rect
	// meter is the load meter, under the files; empty when hidden.
	meter rect
	// usage is the usage box, over the load meter; empty when hidden.
	usage rect
	// agentBox is the agent pane with its border; agent is the terminal
	// inside it. Without side panels there is no border and they are equal,
	// unless the pane is split.
	agentBox, agent rect
	// otherBox and other are the same for the second session, when the agent
	// pane is split in two. They are empty when it is not.
	otherBox, other rect
}

// meterH is the height of the load meter.
const meterH = 3

// splitMin is the height below which the agent pane is not split.
const splitMin = 12

// inside returns the area within the border of a box.
func (r rect) inside() rect {
	return rect{r.x + 1, r.y + 1, r.w - 2, r.h - 2}
}

// divide gives half of the agent pane to the second session, when there is
// one and the room for both.
func (m *Model) divide(l layout) layout {
	if m.splitWith() == nil || l.agentBox.h < splitMin {
		return l
	}

	box := l.agentBox
	upper := rect{box.x, box.y, box.w, (box.h + 1) / 2}
	lower := rect{box.x, box.y + upper.h, box.w, box.h - upper.h}

	l.agentBox, l.otherBox = upper, lower
	if m.below {
		l.agentBox, l.otherBox = lower, upper
	}

	l.agent, l.other = l.agentBox.inside(), l.otherBox.inside()

	return l
}

func (m *Model) layout() layout {
	l := layout{body: rect{0, 0, m.width, max(m.height-1, 1)}}
	l.agentBox, l.agent = l.body, l.body

	left, right := 32, 32
	if m.width < 120 {
		left, right = 26, 26
	}

	if m.hideLeft {
		left = 0
	}

	if m.hideRight {
		right = 0
	}

	if left+right == 0 || m.width < left+right+30 || l.body.h < 8 {
		return m.divide(l)
	}

	l.left, l.right, l.panels = left > 0, right > 0, true

	if l.left {
		sessionsH := max(min(len(m.sessionRows())+2, l.body.h/2), 3)
		l.sessions = rect{0, 0, left, sessionsH}
		l.files = rect{0, sessionsH, left, l.body.h - sessionsH}

		bottom := l.body.h
		if m.cfg.Health.Meter && l.files.h >= meterH+3 {
			l.files.h -= meterH
			bottom -= meterH
			l.meter = rect{0, bottom, left, meterH}
		}

		if u := m.usage(); u != nil && l.files.h >= usageH(u)+3 {
			l.files.h -= usageH(u)
			l.usage = rect{0, bottom - usageH(u), left, usageH(u)}
		}

		if m.describing() {
			l.about, l.files = l.files, rect{}
		}
	}

	if l.right {
		l.changes = rect{m.width - right, 0, right, l.body.h}

		queueH := 0
		if s := m.current(); s != nil && len(s.Queue) > 0 {
			queueH = max(min(len(s.Queue)+2, l.body.h/3), 3)
			l.changes.h -= queueH
		}

		if m.showsLog() {
			logH := max(min(len(m.log)+2, l.body.h/4), 3)
			l.changes.h -= logH
			l.log = rect{l.changes.x, l.changes.h, right, logH}
		}

		if queueH > 0 {
			l.queue = rect{l.changes.x, l.body.h - queueH, right, queueH}
		}
	}

	l.agentBox = rect{left, 0, m.width - left - right, l.body.h}
	l.agent = l.agentBox.inside()

	return m.divide(l)
}

// windowTitle names the session on screen and its status in the terminal's
// title, after the sessions that wait for input elsewhere, so that a tab in
// the background tells when one needs you.
func (m *Model) windowTitle() string {
	var parts []string

	for i, s := range m.sessions {
		if s.Status == agent.NeedsInput && i != m.active {
			parts = append(parts, "▲ "+s.Name)
		}
	}

	if s := m.current(); s != nil {
		status := s.Status.String()
		if s.Stalled(time.Now()) {
			status += "?"
		}

		parts = append(parts, s.Name, status)
	}

	return strings.Join(append(parts, appName), " · ")
}

// View implements tea.Model.
func (m *Model) View() tea.View {
	var v tea.View

	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.ReportFocus = true

	v.WindowTitle = m.windowTitle()
	if m.width == 0 || m.height == 0 {
		return v
	}

	rows, full := m.renderScreen(m.mode)
	if !full {
		l := m.layout()

		switch {
		case m.hold != nil:
			// The agents are out of sight while the user takes a break.
			rows = m.renderHold()
		case m.mode == modePalette && m.paletteFrom != modeHelp:
			if rows, full = m.renderScreen(m.paletteFrom); !full {
				rows = m.renderWorkspace(l)
			}
		default:
			rows = m.renderWorkspace(l)
		}

		rows = m.overWorkspace(rows, l, &v)
	}

	rows = rows[:min(len(rows), m.height-1)]
	if m.prompt != nil && len(m.prompt.matches) > 0 && len(rows) > 0 {
		// Drawn over the last row, so no pane changes size on each tab.
		line, _ := matchLine(m.prompt.matches, m.prompt.from, m.width)
		rows[len(rows)-1] = ui.Dim.Render(line)
	}

	if m.dictating() && !m.dictation.heard.IsZero() {
		rows = m.renderDictation(rows)
	}

	rows = append(rows, m.renderStatus())
	v.SetContent(strings.Join(rows, "\n"))

	return v
}

// renderScreen draws a screen that covers the workspace, and reports
// whether mode is one.
func (m *Model) renderScreen(mode mode) ([]string, bool) {
	switch mode {
	case modeView:
		return m.renderView(), true
	case modeHelp:
		return m.renderHelp(), true
	case modeBoard:
		return m.renderBoard(), true
	case modeTimeline:
		return m.renderTimeline(), true
	case modeStats:
		return m.renderStats(), true
	case modeHealth:
		return m.renderHealth(), true
	case modeSettings:
		return m.renderSettings(), true
	default:
		return nil, false
	}
}

// overWorkspace draws what goes over the workspace: the box of the web
// cockpit or the palette, or else the cursor of the agent that has the
// keys.
func (m *Model) overWorkspace(rows []string, l layout, v *tea.View) []string {
	switch s := m.current(); {
	case m.mode == modeWeb:
		box := m.renderWeb(m.width-2, l.body.h)
		w, h := ansi.StringWidth(box[0]), len(box)

		return ui.Overlay(rows, box, (m.width-w)/2, max((l.body.h-h)/2, 0))
	case m.mode == modePalette:
		w := min(m.width-4, 72)
		h := min(l.body.h-2, 18)
		box := m.palette.View("", w, h)

		return ui.Overlay(rows, box, (m.width-w)/2, max((l.body.h-h)/3, 0))
	case s != nil && s.Term != nil && m.mode == modeWorkspace && m.focus == focusAgent &&
		m.typing() && m.anim == nil && m.hold == nil:
		if x, y, visible := s.Term.Cursor(); visible && s.Status != agent.Exited {
			v.Cursor = tea.NewCursor(l.agent.x+x, l.agent.y+y)
		}
	}

	return rows
}

// typing reports whether keys go straight to the agent.
func (m *Model) typing() bool {
	return m.confirm == nil && m.prompt == nil && !m.prefix
}

func (m *Model) renderWorkspace(l layout) []string {
	agentRows := m.renderAgent(l)
	if l.other.h > 0 {
		otherRows := m.renderPane(m.splitWith(), l.otherBox, l.other, false)
		if m.below {
			agentRows = append(otherRows, agentRows...)
		} else {
			agentRows = append(agentRows, otherRows...)
		}
	}

	if !l.panels {
		return agentRows
	}

	rows := agentRows

	if l.left {
		left := m.renderSessions(l.sessions)
		if l.about.h > 0 {
			left = append(left, renderAbout(m.target(), l.about)...)
		} else {
			left = append(left, m.renderFiles(l.files)...)
		}

		if l.usage.h > 0 {
			left = append(left, renderUsage(m.usage(), l.usage, time.Now())...)
		}

		if l.meter.h > 0 {
			left = append(left, m.renderMeter(l.meter)...)
		}

		rows = ui.JoinColumns(left, rows)
	}

	if l.right {
		right := m.renderChanges(l.changes)
		if l.log.h > 0 {
			right = append(right, m.renderLog(l.log)...)
		}

		if l.queue.h > 0 {
			right = append(right, m.renderQueue(l.queue)...)
		}

		rows = ui.JoinColumns(rows, right)
	}

	return rows
}

func (m *Model) renderAgent(l layout) []string {
	s := m.current()

	var lines []string

	title := ""

	switch {
	case m.anim != nil:
		title = m.anim.title
		p := float64(time.Since(m.anim.start)) / float64(animFor)
		lines = m.anim.scene(min(p, 1), l.agent.w, l.agent.h)
	case s == nil:
		lines = []string{"", ui.Dim.Render(fmt.Sprintf("  no sessions — %s c starts one", m.cfg.Prefix))}
	default:
		return m.renderPane(s, l.agentBox, l.agent, m.focus == focusAgent)
	}

	if l.agent == l.agentBox {
		return ui.Block(lines, l.agent.w, l.agent.h)
	}

	return ui.Box(title, lines, l.agentBox.w, l.agentBox.h, m.focus == focusAgent)
}

// renderPane draws the screen of a session's agent in a pane, under a title
// that says what it is and how it is doing.
func (m *Model) renderPane(s *session.Session, box, inner rect, focused bool) []string {
	if s.Term == nil {
		lines := []string{""}
		if s.Err != nil {
			lines = append(lines, ui.Bad.Render("  could not start: "+s.Err.Error()))
			if cmd := m.missingCommand(s); cmd != "" {
				lines = append(lines, "", "  "+m.installHint(cmd))
			}
		}

		if inner == box {
			return ui.Block(lines, inner.w, inner.h)
		}

		return ui.Box(s.Name, lines, box.w, box.h, focused)
	}

	screen := s.Term.Render()
	if q := m.quote; q != nil && q.id == s.ID {
		screen = q.render()
	}

	lines := strings.Split(screen, "\n")
	if inner == box {
		return ui.Block(lines, inner.w, inner.h)
	}

	status := s.StatusText()
	if s.Stalled(time.Now()) {
		status += "?"
	}
	// Before the directory, which is what a narrow pane cuts off.
	if back := s.Term.Scrolled(); back > 0 {
		status = fmt.Sprintf("%s · %d lines back", status, back)
	}

	head := fmt.Sprintf("%s · %s · %s", s.Name, s.Adapter.Name(), status)
	// The branch that is known is that of the project in the side panels.
	branch := ""
	if s.Dir == m.shown {
		branch = m.branch
	}

	return ui.Box(paneTitle(head, tilde(s.Dir), branch, box.w-6), lines, box.w, box.h, focused)
}

// missingCommand is the command of a session that could not start because it
// is not installed, or "".
func (m *Model) missingCommand(s *session.Session) string {
	if s.Err == nil || agentPath(s.Adapter, m.cfg, s.Dir) != "" {
		return ""
	}

	return argv(s.Adapter, m.cfg)[0]
}

// installHint says what to do about a command that is not found.
func (m *Model) installHint(cmd string) string {
	return fmt.Sprintf("%s is not found — install it, or %s c picks another agent", cmd, m.cfg.Prefix)
}

// paneTitle heads the agent pane with the session, its directory and the
// branch that directory is on, in the room there is. The directory gives way
// first, keeping its end, then the branch, and what is left of the directory
// last.
func paneTitle(head, dir, branch string, room int) string {
	if branch == "" {
		// The end of a path says more than its start.
		if free, w := room-ansi.StringWidth(head+" · "), ansi.StringWidth(dir); w > free && free > 1 {
			dir = "…" + ansi.TruncateLeft(dir, w-free+1, "")
		}

		return head + " · " + dir
	}

	free := room - ansi.StringWidth(head+" ·  · ")
	if w := ansi.StringWidth(dir); w+ansi.StringWidth(branch) > free {
		// The end of a path says more than its start.
		if keep := max(free-ansi.StringWidth(branch), min(w, minPart)); keep < w {
			dir = "…" + ansi.TruncateLeft(dir, w-keep+1, "")
		}

		branch = middle(branch, max(free-ansi.StringWidth(dir), minPart))
	}

	if ansi.StringWidth(dir)+ansi.StringWidth(branch) > free {
		return head + " · " + branch
	}

	return head + " · " + dir + " · " + branch
}

// minPart is how much of a directory and of a branch's name is shown before
// the other gives way.
const minPart = 12

// middle cuts a text that is wider than width in the middle, so that both
// its start and its end can be read.
func middle(s string, width int) string {
	w := ansi.StringWidth(s)
	if w <= width {
		return s
	}

	tail := (width - 1) / 2

	return ansi.Truncate(s, width-tail, "…") + ansi.TruncateLeft(s, w-tail, "")
}

// badge is the status mark shown next to a session.
func badge(s *session.Session) string {
	switch s.Status {
	case agent.Working:
		if s.Stalled(time.Now()) {
			return ui.Dim.Render("●")
		}

		return ui.Good.Render("●")
	case agent.NeedsInput:
		return ui.Warn.Render("▲")
	case agent.Exited:
		return ui.Bad.Render("✕")
	case agent.Idle:
		if s.Unseen {
			return ui.Good.Render("✓")
		}

		return ui.Dim.Render("○")
	default:
	}

	return ui.Dim.Render("◌")
}

// lasting tells for how long a session has been in its status, once that is
// a minute or more.
func lasting(s *session.Session) string { return ago(s.Since) }

// ago tells how long ago a time was, in its largest unit, once that is a
// minute or more.
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case t.IsZero() || d < time.Minute:
		return ""
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 100*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}

	return fmt.Sprintf("%dd", int(d.Hours())/24)
}

func (m *Model) renderSessions(r rect) []string {
	focused := m.focus == focusSessions
	// The list scrolls to keep the cursor in sight, or the session on screen
	// while the panel does not have the keys.
	rows := m.sessionRows()

	cursor := m.rowOf(m.active)
	if focused {
		cursor = m.sessionCursor
	}

	m.sessionTop = ui.Window(cursor, m.sessionTop, r.h-2, len(rows))

	var lines []string

	for at := m.sessionTop; at < len(rows); at++ {
		i := rows[at].i
		if i < 0 {
			lines = append(lines, m.groupRow(rows[at].group, r.w-2, focused && at == m.sessionCursor))
			continue
		}

		s := m.sessions[i]

		num := " "
		if i < 9 {
			num = fmt.Sprint(i + 1)
		}
		// The sessions on screen are marked and coloured, to stand out.
		lead, name := " ", s.Name
		if i == m.active || s == m.other() {
			lead, name = ui.Accent.Render("▌"), ui.Accent.Bold(true).Render(name)
		}

		// The lead stays out of the cursor's reverse video, which would hide it.
		row := fmt.Sprintf("%s %s %s", ui.Dim.Render(num), badge(s), name)
		if n := len(s.Queue); n > 0 {
			row += ui.Dim.Render(fmt.Sprintf(" ⋯%d", n))
		}

		if s.Web {
			row += ui.Info.Render(" ↗")
		}
		// How long it has been so and its project go at the right edge, as
		// far as there is room: the time first.
		tails := []string{strings.TrimSpace(lasting(s) + " " + filepath.Base(s.Dir)), lasting(s)}
		if b := s.InBackground(); b != "" {
			// The mark says idle where there is no room for the word.
			tails = append([]string{s.StatusText(), b}, tails...)
		}

		for _, tail := range tails {
			if tail != "" && ansi.StringWidth(row)+ansi.StringWidth(tail)+1 < r.w-3 {
				row = ui.Fit(row, r.w-3-ansi.StringWidth(tail)) + ui.Dim.Render(tail)
				break
			}
		}

		lines = append(lines, lead+ui.Selected(row, r.w-3, focused && at == m.sessionCursor, true))
	}

	return ui.Box("Sessions", lines, r.w, r.h, focused)
}

// mark renders the letter of a git status in its colour.
func mark(letter string) string {
	switch letter {
	case "M", "R":
		return ui.Warn.Render(letter)
	case "A", "?":
		return ui.Good.Render(letter)
	case "D", "U":
		return ui.Bad.Render(letter)
	}

	return letter
}

// fileRow draws a row of the files panel: its mark, from the changes, or
// a dot for a folder with changes in it, and its name in the colour of what
// it is.
func fileRow(row ui.Row, inner int, mk string, dirty, touched map[string]bool) string {
	name := row.Name

	switch {
	case row.Dir && row.Open:
		name = "▾ " + name + "/"
	case row.Dir:
		name = "▸ " + name + "/"
	default:
		name = "  " + name
	}

	switch {
	case row.Ignored:
		name = ui.Dim.Render(name)
	case row.Dir:
		name = ui.Info.Render(name)
	}

	tail := ""
	if row.Dir && dirty[row.Path] {
		tail = ui.Dim.Render("•")
	} else if mk != "" {
		tail = mark(mk)
	}

	if touched[row.Path] {
		name = ui.Accent.Render(name)
	}

	text := strings.Repeat(" ", row.Depth) + name
	if tail != "" {
		text = ui.Fit(text, inner-2) + " " + tail
	}

	return text
}

func (m *Model) renderFiles(r rect) []string {
	focused := m.focus == focusFiles
	inner, height := r.w-2, r.h-2
	tree := m.tree()
	rows := tree.Rows()

	total, cursor := len(rows), tree.Cursor
	if m.filesMore {
		// Room for the "… more" row, in view when the cursor is on the last row.
		total++

		if cursor == len(rows)-1 && height > 1 {
			cursor++
		}
	}

	tree.Top = ui.Window(cursor, tree.Top, height, total)

	marks := map[string]string{}
	dirty := map[string]bool{}

	for _, c := range m.changes {
		marks[c.Path] = c.Mark()
		for dir := c.Path; strings.Contains(dir, "/"); {
			dir = dir[:strings.LastIndex(dir, "/")]
			dirty[dir] = true
		}
	}

	var touched map[string]bool
	if s := m.current(); s != nil {
		touched = map[string]bool{}
		for p := range s.Touched {
			touched[p] = true
		}
	}

	var lines []string

	for i := tree.Top; i < min(tree.Top+height, len(rows)); i++ {
		text := fileRow(rows[i], inner, marks[rows[i].Path], dirty, touched)
		lines = append(lines, ui.Selected(text, inner, i == tree.Cursor, focused))
	}

	if m.filesMore && len(lines) < height {
		lines = append(lines, ui.Dim.Render("  … more"))
	}

	if len(rows) == 0 && !m.loading {
		lines = []string{ui.Dim.Render(" no files")}
	}

	return ui.Box("Files · "+filepath.Base(m.project()), lines, r.w, r.h, focused)
}

func (m *Model) renderChanges(r rect) []string {
	focused := m.focus == focusChanges
	inner, height := r.w-2, r.h-2
	m.changeTop = ui.Window(m.changeCursor, m.changeTop, height, len(m.changes))

	var lines []string

	for i := m.changeTop; i < min(m.changeTop+height, len(m.changes)); i++ {
		c := m.changes[i]

		stat := ""
		if c.Added > 0 {
			stat += ui.Good.Render(fmt.Sprintf(" +%d", c.Added))
		}

		if c.Deleted > 0 {
			stat += ui.Bad.Render(fmt.Sprintf(" -%d", c.Deleted))
		}
		// A file the agent changed since its diff was last read has a dot
		// between its mark and its name.
		gap := " "
		if s := m.current(); s != nil && m.commit == "" && s.Unread(c.Path) {
			gap = ui.Accent.Render("•")
		}
		// Long paths lose their start, not the file name.
		path := c.Path
		if room := inner - 2 - ansi.StringWidth(stat); ansi.StringWidth(path) > room && room > 1 {
			path = ansi.TruncateLeft(path, ansi.StringWidth(path)-room+1, "…")
		}

		text := mark(c.Mark()) + gap + ui.Fit(path, max(inner-2-ansi.StringWidth(stat), 1)) + stat
		lines = append(lines, ui.Selected(text, inner, i == m.changeCursor, focused))
	}

	title := "Changes"

	switch {
	case m.loading:
		lines = nil
	case !m.repo:
		lines = []string{ui.Dim.Render(" not a git repository")}
	case len(m.changes) == 0:
		lines = []string{ui.Dim.Render(" working tree clean")}
	default:
		title = fmt.Sprintf("Changes (%d)", len(m.changes))
	}
	// How many commits the changes span, when they are counted from where
	// the session started, or the one commit they are narrowed to.
	if s := m.current(); !m.loading && m.repo && s != nil && s.Base != "" && !s.Uncommitted {
		switch {
		case m.commit != "":
			title += " · " + m.shortCommit()
		case m.commits == 1:
			title += " · 1 commit"
		case m.commits > 1:
			title += fmt.Sprintf(" · %d commits", m.commits)
		}
	}

	unread := 0

	for _, c := range m.changes {
		// Narrowed to a commit, a diff marks nothing read: no file is unread.
		if s := m.current(); s != nil && !m.loading && m.commit == "" && s.Unread(c.Path) {
			unread++
		}
	}

	if unread > 0 {
		title += fmt.Sprintf(" · %d unread", unread)
	}

	return ui.Box(title, lines, r.w, r.h, focused)
}

// showsLog reports whether the commits panel is on screen: commits were made
// since the session started.
func (m *Model) showsLog() bool {
	s := m.current()
	return s != nil && s.Base != "" && m.repo && !m.loading && len(m.log) > 0
}

// shortCommit names the commit the changes are narrowed to.
func (m *Model) shortCommit() string {
	for _, c := range m.log {
		if c.Hash == m.commit {
			return c.Short
		}
	}

	return m.commit[:min(len(m.commit), 7)]
}

func (m *Model) renderLog(r rect) []string {
	focused := m.focus == focusCommits
	inner, height := r.w-2, r.h-2
	m.logTop = ui.Window(m.logCursor, m.logTop, height, len(m.log))

	var lines []string

	for i := m.logTop; i < min(m.logTop+height, len(m.log)); i++ {
		c := m.log[i]

		age := ""
		if a := ago(c.When); a != "" {
			age = " " + a
		}

		mark := " "
		if c.Hash == m.commit {
			mark = "▸"
		}

		head := mark + ui.Dim.Render(c.Short) + " "
		room := max(inner-ansi.StringWidth(head)-ansi.StringWidth(age), 1)
		text := head + ui.Fit(c.Subject, room) + ui.Dim.Render(age)
		lines = append(lines, ui.Selected(text, inner, i == m.logCursor, focused))
	}

	return ui.Box(fmt.Sprintf("Commits (%d)", len(m.log)), lines, r.w, r.h, focused)
}

func (m *Model) renderView() []string {
	kind := "file"

	switch {
	case m.view.diff:
		kind = "diff"
	case m.view.rendered:
		kind = "rendered"
	}

	header := fmt.Sprintf(" %s  %s", kind, m.view.path)
	if c := m.view.commit; c != nil {
		header = fmt.Sprintf(" commit  %s %s", c.Short, c.Subject)
	}

	if where := ui.Dim.Render(tilde(m.view.dir)) + " "; ansi.StringWidth(header)+ansi.StringWidth(where) < m.width {
		header = ui.Fit(header, m.width-ansi.StringWidth(where)) + where
	}

	header = ui.Reverse.Render(ansi.Strip(ui.Fit(header, m.width)))

	return append([]string{header}, m.view.pager.View(m.width, m.viewHeight())...)
}

func (m *Model) renderHelp() []string {
	p := m.cfg.Prefix
	lines := []string{
		"",
		ui.Bold.Render("  Everything you type goes to the agent. " + p + " starts a command:"),
		"",
	}

	for _, c := range commands {
		if c.key == "" {
			continue
		}

		lines = append(lines, fmt.Sprintf("    %s %s %s",
			ui.Accent.Render(p), ui.Accent.Render(fmt.Sprintf("%-6s", c.key)), c.name))
	}

	lines = append(lines,
		fmt.Sprintf("    %s %s %s",
			ui.Accent.Render(p), ui.Accent.Render(fmt.Sprintf("%-6s", "1-9")), "Go to session by number"),
		fmt.Sprintf("    %s %s %s", ui.Accent.Render(p), ui.Accent.Render(fmt.Sprintf("%-6s", p)), "Send "+p+" to the agent"),
		"    These work in a full-screen file or diff too. t, /, space and ? open",
		"    over the file; a, r, x, q, , and m leave it on screen and d shows a",
		"    diff in its place, unless they go to another session, close this one",
		"    or quit.",
		"",
	)
	lines = append(lines, helpSessions(p)...)
	lines = append(lines, helpScreen(p)...)
	lines = append(lines, helpACP()...)
	lines = append(lines, helpPanels(p)...)
	// The text scrolls when it is longer than the screen.
	height := max(m.height-1, 2)
	m.helpTop = max(min(m.helpTop, len(lines)-(height-2)), 0)

	return ui.Box("Help", lines[m.helpTop:], m.width, height, true)
}

// renderStatus draws the bottom line.
// panelHint names the keys of the side panel that has the focus, or how to
// get help when the agent has it.
func (m *Model) panelHint() string {
	switch m.focus {
	case focusSessions:
		return "enter go · , rename · e describe · g group · r restart · x close · c new · J/K move · esc back"
	case focusFiles:
		return "enter open · d diff · e edit · o open · @ mention · i ignored · esc back"
	case focusChanges:
		return "enter diff · v view · s all ⇄ uncommitted · e edit · @ mention · esc back"
	case focusCommits:
		return "enter narrow · d diff · @ mention · esc back"
	case focusQueue:
		return "enter send · p pause · e edit · x delete · J/K move · m add"
	default:
	}

	return m.cfg.Prefix + " ? help"
}

func (m *Model) renderStatus() string {
	if line, ok := m.statusAsk(); ok {
		return line
	}

	// A palette over the full-screen view leaves its status on screen.
	under := m.mode
	if under == modePalette {
		under = m.paletteFrom
	}

	right, more := m.statusHint(under)
	text := " " + strings.Join(append(m.statusLeft(under), more...), ui.Dim.Render(" · "))
	right = ui.Dim.Render(right) + " "

	gap := m.width - ansi.StringWidth(text) - ansi.StringWidth(right)
	if gap < 1 && m.mode == modeHelp {
		// The keys of help stay in sight.
		return ui.Fit(text, m.width-ansi.StringWidth(right)) + right
	}

	if gap < 1 {
		return ui.Fit(text, m.width)
	}

	return text + strings.Repeat(" ", gap) + right
}

// matchLine lists as many of the matches of a completion as fit in width,
// starting at from, and returns how many it lists. When some are left out,
// it says which ones are shown.
func matchLine(matches []string, from, width int) (string, int) {
	total, rest := len(matches), matches[from:]
	// Each name takes at least three columns, the space before the first
	// being one and not two, so more never fit.
	for n := min(len(rest), (width+1)/3); n > 0; n-- {
		line := " " + strings.Join(rest[:n], "  ")
		if n < total {
			line += fmt.Sprintf("  %d-%d of %d", from+1, from+n, total)
		}

		if ansi.StringWidth(line) <= width {
			return ui.Fit(line, width), n
		}
	}

	// Not even one name fits: cut it, with its place first.
	return ui.Fit(fmt.Sprintf(" %d of %d  %s", from+1, total, rest[0]), width), 1
}

// statusAsk returns the status line when it is taken by a question, a text
// field, a search or a hold.
func (m *Model) statusAsk() (string, bool) {
	switch {
	case m.confirm != nil:
		answers := " [y/N]"
		if m.confirm.yesFirst {
			answers = " [Y/n]"
		}

		return ui.Fit(ui.Warn.Render(" "+m.confirm.question)+answers, m.width), true
	case m.dictating():
		return ui.Fit(" "+m.dictationStatus(), m.width), true
	case m.prompt != nil:
		// When the text outgrows the line, keep its end, where the typing is.
		text := " " + m.prompt.input.View()
		if over := ansi.StringWidth(text) - m.width; over > 0 {
			text = ansi.TruncateLeft(text, over+1, "…")
		}

		return ui.Fit(text, m.width), true
	case m.mode == modeView && m.view.search != nil:
		return ui.Fit(" "+m.view.search.View(), m.width), true
	case m.hold != nil:
		text, right := ui.Warn.Render(" on hold"), ui.Dim.Render("enter back to work ")
		return text + strings.Repeat(" ", max(m.width-ansi.StringWidth(text)-ansi.StringWidth(right), 1)) + right, true
	}

	return "", false
}

// statusLeft returns what the left of the status line says whatever is on
// screen under it.
func (m *Model) statusLeft(under mode) []string {
	var left []string
	if m.web != nil {
		left = append(left, ui.Info.Render("web"))
	}

	if m.notifies() {
		if m.muted {
			left = append(left, ui.Dim.Render("○ notify"))
		} else {
			left = append(left, ui.Info.Render("◉ notify"))
		}
	}

	if m.prefix {
		left = append(left, ui.Reverse.Render(" "+m.cfg.Prefix+" "))
	}

	if m.quote != nil {
		left = append(left, ui.Reverse.Render(" quote ")+" drag over the text to quote · esc stops")
	}

	if m.dictation != nil {
		left = append(left, m.dictationStatus())
	}

	if r := m.runningStatus(); r != "" {
		left = append(left, r)
	}

	if m.message != "" {
		left = append(left, m.message)
	}

	for i, s := range m.sessions {
		// The timeline says it under its bars.
		if s.Status == agent.NeedsInput && (i != m.active || under != modeWorkspace) && under != modeTimeline {
			left = append(left, ui.Warn.Render("▲ "+s.Name+" needs input"))
		}
	}

	return left
}

// statusHint returns the keys the right of the status line names for what
// is on screen, and what the left says of it.
func (m *Model) statusHint(under mode) (string, []string) {
	var (
		right string
		left  []string
	)

	switch under {
	case modeView:
		left = append(left, m.view.pager.Status(m.viewHeight()))
		if s := m.current(); s != nil && len(s.Notes) > 0 {
			left = append(left, ui.Warn.Render(fmt.Sprintf("%d note(s)", len(s.Notes))))
		}

		right = "q back · / search · [ ] hunks · tab file · d diff · v select · c note · t send"
		if m.view.commit != nil {
			right = "q back · / search · [ ] hunks · tab next file · @ mention"
		}

		if m.view.output != nil {
			right = "q back · / search · w wrap · " + m.cfg.Prefix + " ! run again"
		}
	case modeHelp:
		return "j/k space b g G scroll · any other key closes", nil
	case modeWeb:
		return "j/k move · space share ⇄ stop sharing · x stop · esc back", nil
	case modeTimeline:
		right = m.timelineHint()
	case modeStats:
		right = m.statsHint()
	case modeHealth:
		right = m.healthHint()
	case modeSettings:
		right = m.settingsHint()
	case modeBoard:
		right = m.boardHint()
		if m.board.peek {
			right = "any key closes"
		}
	default:
		if s := m.current(); s != nil {
			if cmd := m.missingCommand(s); cmd != "" {
				left = append(left, m.installHint(cmd))
			} else if s.Status == agent.Exited && !m.restarting(s) {
				left = append(left, fmt.Sprintf("%s exited — %s r restarts it, %s x closes it", s.Name, m.cfg.Prefix, m.cfg.Prefix))
			}

			if n := len(s.Queue); n > 0 {
				right = fmt.Sprintf("queue %d%s · ", n, map[bool]string{true: " paused"}[s.Paused])
			}
		}

		return right + m.panelHint(), left
	}
	// The palette over a screen is left with esc.
	if m.mode == modePalette {
		right = hintEscBack
	}

	return right, left
}

// appName is the name cicoria shows for itself.
const appName = "cicoria"

// hintEscBack is the status line hint of a view that esc leaves.
const hintEscBack = "esc back"

// helpSessions is the part of help about sessions, the timeline and the
// load.
func helpSessions(p string) []string {
	return []string{
		ui.Bold.Render("  New session"),
		"    pick the agent, the directory it works in and a name. The agents that",
		"    are not installed come last, marked not found. tab completes the",
		"    directory, ctrl+w deletes a path component, ctrl+u clears. When several",
		"    directories match, tab lists them above the prompt, and tab again shows",
		"    the next ones. The side panels follow the session on screen.",
		"    Where another session already works, the new one is offered a git worktree",
		"    of its own, <repository>.worktrees/<name>, on no branch until one is made:",
		"    y takes it, n or enter does not. A shell does not count: it is not offered",
		"    one, and is no reason to offer one.",
		"    Closing the session offers to remove it, once its agent has ended.",
		"    Changes not committed, commits on no branch or files you cannot delete",
		"    keep it: once its agent has ended, y removes it anyway when that loses",
		"    changes or commits, and opens a shell there otherwise, to fix it.",
		"",
		ui.Bold.Render("  Restart"),
		"    " + p + " r starts the agent of a session again, so that it finds an MCP",
		"    server you just added or settings you changed. While the agent runs it",
		"    asks first, then stops it. The agent goes on with its conversation once",
		"    you sent it a message; before that it starts afresh, as a shell and any",
		"    agent without integration always do. Queue, notes and worktree stay.",
		"",
		ui.Bold.Render("  Background work"),
		"    \"idle · 1 in background\" says Claude Code ended its turn with a subagent",
		"    or a workflow still running. It counts as done, with a ✓ and a notice,",
		"    only once they have reported back and its last turn ends. Quitting",
		"    before that asks first.",
		"",
		ui.Bold.Render("  Run a command"),
		"    " + p + " ! runs a command in the directory of the session on screen.",
		"    tab completes a path and, when several match, lists them above the",
		"    prompt; tab again shows the next ones. up/down go through the last 50",
		"    commands run, the last first.",
		"",
		ui.Bold.Render("  Fork"),
		"    " + p + " C starts a new session that goes on from a copy of the",
		"    conversation of the one on screen, in its directory or a new worktree.",
		"    Claude Code, Codex CLI and Grok CLI only, once the session has a",
		"    conversation. The queue, notes and description stay with the first",
		"    session. Until the fork has its first message, opening it again",
		"    copies the conversation as it is then. A fork goes in the group of",
		"    its session.",
		"",
		ui.Bold.Render("  Descriptions"),
		"    a session can have a description, of any length. While the sessions",
		"    panel has the keys, that of the session under the cursor is shown in",
		"    place of the files, which come back when you leave the panel.",
		"    e in the sessions panel, E on the board or " + p + " space writes it in the",
		"    editor; left empty, there is none. A session started from a card has",
		"    the card's text.",
		"",
		ui.Bold.Render("  Quote"),
		"    " + p + " > freezes the agent's screen: drag over the text you mean, then",
		"    write what you want about it. The agent gets the text as a quote, each",
		"    line after \"> \", then your message, through the queue. esc in the",
		"    message goes back to the selection, esc again stops. Only what is on",
		"    screen can be selected: scroll to older lines first.",
		"",
		ui.Bold.Render("  Timeline"),
		"    " + p + " e shows a bar for each session, what its agent did over time; under",
		"    it what needs you now, then what you did, newest first, and what came of",
		"    it. j/k move, a the next session that waits, d the turn of the line,",
		"    enter goes to its session, +/- a shorter or longer time.",
		"",
		ui.Bold.Render("  Health"),
		"    the load meter under the files says how high the load is now: low,",
		"    raised or high. Each rule raises it: many switches (acting in another",
		"    session), 4 or more agents at once. " + p + " y shows the rules and the",
		"    numbers behind them, and, not in the meter, a long stretch without a",
		"    pause, hours active in a day and changed files you have not read:",
		"    h/l time · z hold. The guide gives the source of each number, or calls",
		"    it a guess.",
		"    " + p + " z holds everything for a break of 15 minutes: queues pause, no",
		"    notification, the web cockpit stops, the agents go out of sight, and",
		"    what is in your head is written down on the hold screen. Agents mid-turn",
		"    finish. enter ends it and puts everything back as it was: the queues",
		"    resume and the web cockpit starts again, the same sessions shared.",
		"    " + p + " e shows what happened meanwhile.",
		"    A 4th agent at once is warned of before it starts.",
		"    In the changes panel a • after the mark, as M•api.go, marks a file the",
		"    agent changed since you last read its diff (5 s on screen, or a",
		"    scroll); the diff starts with the turn that changed it.",
		"    [health]: meter = true · warn_agents = 4 (0 = never)",
		"",
		ui.Bold.Render("  Usage"),
		"    for a Claude Code session, the usage box over the load meter shows how",
		"    full the context is and how much of each usage limit is used, with how",
		"    long until it resets, under the model and effort. cicoria is",
		"    the agent's status line, to get the numbers, so your own is not shown.",
		"    usage = false hides the box and keeps yours. Grok CLI reports no",
		"    usage, so its sessions have no box. An ACP agent has a box with its",
		"    context alone, when it reports it.",
		"",
	}
}

// helpScreen is the part of help about workspaces, updates and what is on
// screen.
func helpScreen(p string) []string {
	return []string{
		ui.Bold.Render("  Workspaces"),
		"    sessions are saved for the directory cicoria was opened on, wherever they",
		"    work, and only come back when it is opened on that directory again.",
		"    " + p + " w opens another saved workspace in place of this one.",
		"    cicoria server:path, typed in a shell, opens one on another machine",
		"    over SSH.",
		"",
		ui.Bold.Render("  Updates"),
		"    when it starts, a released cicoria asks GitHub for the latest release",
		"    and says on the status line when a newer one is out.",
		"    update_check = false stops it asking.",
		"",
		ui.Bold.Render("  Scrolling back"),
		"    the mouse wheel and pgup/pgdn scroll through what has left the agent's",
		"    screen; typing goes back to the end. An agent that reads the mouse or",
		"    takes the whole screen, like an editor, scrolls by itself.",
		"",
		ui.Bold.Render("  Two sessions on screen"),
		"    " + p + " - shows another session below the one on screen; again, and",
		"    there is one pane. " + p + " tab or a click moves the keys between the",
		"    panes. Going to a session puts it in the pane that has the keys.",
		"",
	}
}

// helpACP is the part of help about the chat cicoria draws.
func helpACP() []string {
	return []string{
		ui.Bold.Render("  ACP agents"),
		"    cicoria draws the chat with an agent that has acp = true in the settings.",
		"    enter sends · esc stops the agent · ctrl+c stops it or clears the message",
		"    ctrl+d closes the chat when the message is empty. A question is answered",
		"    with up/down and enter, or a digit. These wait until you have not typed",
		"    for a second, so that a message you are writing answers nothing. While an",
		"    earlier conversation opens, esc starts a new one instead. An ACP agent",
		"    cannot be forked.",
		"",
	}
}

// helpPanels is the part of help about the queue, the board, the web
// cockpit, the panels and the full-screen view.
func helpPanels(p string) []string {
	return []string{
		ui.Bold.Render("  Queue"),
		"    messages wait in the queue and go to the agent one by one, each when it",
		"    ends its turn; to an idle agent the first goes at once. Agents that do not",
		"    report their status only get a message when you press enter in the queue.",
		"    queue panel: enter send the next · p pause · e edit · x delete · m add",
		"                 J/K move a message down/up",
		"    " + p + " k queues a message for another session, or asks it: what its",
		"    agent says at the end of that turn comes back to this session with your",
		"    question, and with what you want done with the answer, if you say so.",
		"    Claude Code, Codex CLI, Grok CLI and ACP agents can be asked.",
		"",
		ui.Bold.Render("  Board"),
		"    " + p + " 0 shows the backlog, and every session in the column of what it",
		"    needs: needs you, working, to review, settled. A session moves when its",
		"    state does; nothing on the board starts by itself.",
		"    h/l column · j/k card · a next that needs you · q back",
		"    session: enter go · space peek · m queue · d changes · r restart · x close",
		"             E describe",
		"    backlog: c new card · e edit · x delete · J/K move · enter start",
		"    A card is written in the editor: its title, then the first message its",
		"    agent gets. Started, it asks for the agent, the directory and a name, as",
		"    a new session does, and becomes that session; the board stays. In a git",
		"    repository it is always offered a worktree of its own: enter takes it.",
		"",
		ui.Bold.Render("  Web cockpit"),
		"    " + p + " v starts a web server and shows its link as a QR code, to open on a",
		"    phone. The page shows the shared sessions: the conversation, the screen,",
		"    the changes and the queue. There you answer the agent's questions with a",
		"    tap, and send or queue messages. The conversation is not kept on disk.",
		"    In its box: space share ⇄ stop sharing · x stop the cockpit · esc close.",
		"    Shared sessions are marked ↗. web_address says where it listens;",
		"    web_cert and web_key make it HTTPS. A session shared to watch shows",
		"    no untracked file.",
		"    The link's token sits after #, so the browser never sends it.",
		"",
		ui.Bold.Render("  In a side panel"),
		"    j/k move · enter open · tab next panel · esc back to the agent",
		"    the status bar shows the other keys of the panel that has the focus",
		"    sessions: enter go to it · , rename · e describe · r restart · x close",
		"              c new · J/K move it down/up, and the digits follow",
		"              g put it in a group: pick one, New group…, or No group",
		"              on a group: enter open ⇄ close · h/l close/open",
		"                          J/K move the whole group down/up",
		"              h on a session goes to its group; a closed group",
		"              counts its sessions by state, such as ▲1 ●2",
		"              a new session goes in the group of the row under",
		"              the cursor, or of the session on screen; one on a",
		"              worktree, from ctrl+a o, in that of the session on screen",
		"    files: h/l close/open folder · d diff · e editor · @ mention to the agent",
		"           o open with the system, as an image or a web page wants",
		"           i show ⇄ hide what git ignores, which is grey",
		"    changes: enter/d diff · v file · e editor · o open · @ mention",
		"             s what is not committed ⇄ everything since the session started",
		"    commits: the ones made since the session started",
		"             enter narrow the changes to the commit ⇄ show them all again",
		"             d the whole commit as one diff · @ mention the commit to the agent",
		"",
		ui.Bold.Render("  In a full-screen file or diff"),
		"    j/k space b g G scroll · / search · n N matches · [ ] hunks",
		"    tab/shift+tab next/previous changed file · d file ⇄ diff · q back",
		"    e editor · o open with the system · @ mention to the agent",
		"    w wrap long lines ⇄ cut them · h l scroll the lines that are cut sideways",
		"    m a Markdown file as a document ⇄ its text · [ ] headings of a document",
		"    v select lines · c write a note on them · x delete it · t send the notes",
		"",
		ui.Bold.Render("  Notes"),
		"    a note is a remark on one or more lines of a file or diff. They wait,",
		"    marked with * in the margin, until you send them: together, as one",
		"    message with the file, the lines and their text, at once or through the",
		"    queue. A session with notes not sent stays when its agent exits, and",
		"    closing it by hand asks first.",
	}
}
