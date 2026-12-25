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
	"math"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/session"
)

// wheelStep is how many rows one notch of the mouse wheel scrolls.
const wheelStep = 3

// wheelSlide is how many cells one notch sideways scrolls a line that is cut.
const wheelSlide = 8

func (m *Model) handleKey(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()
	astray := m.astray() // before the key counts
	// During a hold only enter is the user back: a key pressed to wake the
	// screen does not cut the break short.
	if m.hold == nil || key == keyEnter {
		m.noteKey(time.Now())
	}

	// Any key ends an animation. When something waits for its end, the key
	// only brings that forward.
	if then := m.stopAnim(); then != nil {
		return then
	}

	// A new session is asked for only while its questions are open.
	defer func() {
		if m.confirm == nil && m.prompt == nil && m.mode != modePalette {
			m.forkFrom, m.newGroup = "", ""
		}
	}()
	// A pending question or text field takes every key.
	if c := m.confirm; c != nil {
		m.confirm = nil
		return c.answer(key)
	}

	if m.prompt != nil {
		return m.promptKey(k)
	}
	// While text is being selected, esc stops; nothing reaches the agent.
	if m.quoting() != nil {
		if key == keyEsc {
			m.quote = nil
		}

		return nil
	}
	// Enter ends a hold; any other key does nothing, so that one pressed to
	// wake the screen does not end the break.
	if m.hold != nil {
		if key == keyEnter {
			return m.endHold()
		}

		return nil
	}

	if cmd, ok := m.modeKey(k); ok {
		return cmd
	}

	if m.prefix {
		m.prefix = false
		return m.runPrefix(k)
	}

	if key == m.cfg.Prefix {
		m.prefix = true
		return nil
	}

	if astray && m.focus != focusSessions {
		m.say(wentAway)
		return nil
	}

	switch m.focus {
	case focusSessions:
		return m.sessionsKey(key)
	case focusFiles:
		return m.filesKey(key)
	case focusChanges:
		return m.changesKey(key)
	case focusCommits:
		return m.logKey(key)
	case focusQueue:
		return m.queueKey(key)
	default:
	}

	m.send(k)

	return nil
}

// modeKey passes a key to the screen that covers the workspace, if one
// does. It reports whether one took it.
func (m *Model) modeKey(k tea.KeyPressMsg) (tea.Cmd, bool) {
	key := k.String()

	switch m.mode {
	case modeHelp:
		m.helpKey(key)
		return nil, true
	case modeWeb:
		m.webKey(key)
		return nil, true
	case modeBoard:
		return m.boardKey(k), true
	case modeTimeline:
		return m.timelineKey(k), true
	case modeStats:
		return m.statsKey(k), true
	case modeHealth:
		return m.healthKey(k), true
	case modeSettings:
		return m.settingsKey(k), true
	case modePalette:
		if key == keyEsc {
			m.mode, m.palette = m.paletteFrom, nil
			return nil, true
		}

		if it, ok := m.palette.Key(k); ok {
			return m.choose(it), true
		}

		return nil, true
	case modeView:
		// The prefix works here too, except while a search is typed.
		if m.view.search == nil {
			if m.prefix {
				m.prefix = false
				return m.runPrefix(k), true
			}

			if key == m.cfg.Prefix {
				m.prefix = true
				return nil, true
			}
		}

		return m.viewKey(k), true
	default:
	}

	return nil, false
}

// answer takes the key pressed at a question.
func (c *confirm) answer(key string) tea.Cmd {
	if key == "y" || key == "Y" || key == keyEnter && c.yesFirst {
		return c.yes()
	}
	// Enter takes the answer the question offers, which is no.
	if c.no != nil && (c.always || key == "n" || key == "N" || key == keyEnter) {
		return c.no()
	}

	return nil
}

// promptKey types into the text field that is open.
func (m *Model) promptKey(k tea.KeyPressMsg) tea.Cmd {
	p := m.prompt

	key := k.String()
	if key == keyTab && len(p.matches) > 0 {
		// The text is as complete as it gets: show the next matches, and the
		// first again after the last.
		_, n := matchLine(p.matches, p.from, m.width)
		if p.from += n; p.from >= len(p.matches) {
			p.from = 0
		}

		return nil
	}

	p.matches, p.from = nil, 0

	switch key {
	case keyEnter:
		m.prompt = nil
		return p.done(strings.TrimSpace(p.input.Value()))
	case keyEsc:
		m.prompt = nil
	case keyTab:
		if p.complete != nil {
			text, matches := p.complete(p.input.Value())
			p.input.Set(text)
			p.matches = matches
		} else if p.ask != nil {
			return p.ask(p.input.Value())
		}
	case keyUp, keyDown:
		p.step(key == keyUp)
	default:
		p.input.Key(k)
	}

	return nil
}

// helpKey scrolls help with the keys that scroll elsewhere; any other key
// closes it.
func (m *Model) helpKey(key string) {
	page := max(m.height-4, 1)

	switch key {
	case "j", keyDown:
		m.helpTop++
	case "k", keyUp:
		m.helpTop = max(m.helpTop-1, 0)
	case keySpace, " ", "f", keyPgDown:
		m.helpTop += page
	case "b", keyPgUp:
		m.helpTop = max(m.helpTop-page, 0)
	case "g", keyHome:
		m.helpTop = 0
	case "G", keyEnd:
		m.helpTop = math.MaxInt32
	default:
		m.mode = m.helpFrom
	}
}

// panelKey handles the keys every side panel shares. It reports whether the
// key was one of them.
func (m *Model) panelKey(key string) bool {
	switch key {
	case keyEsc, "q":
		m.focus = focusAgent
	case keyTab:
		// Only the panels on screen take part in the round.
		l := m.layout()

		var round []focus
		if l.left {
			round = append(round, focusSessions, focusFiles)
		}

		if l.right {
			round = append(round, focusChanges)

			if l.log.h > 0 {
				round = append(round, focusCommits)
			}

			if l.queue.h > 0 {
				round = append(round, focusQueue)
			}
		}

		if i := slices.Index(round, m.focus); i >= 0 {
			m.focus = round[(i+1)%len(round)]
		}
	default:
		return false
	}

	return true
}

func (m *Model) sessionsKey(key string) tea.Cmd {
	if m.panelKey(key) {
		return nil
	}

	rows, row := m.sessionRows(), m.cursorRow()

	switch key {
	case "j", keyDown:
		m.sessionCursor = max(min(m.sessionCursor+1, len(rows)-1), 0)
	case "k", keyUp:
		m.sessionCursor = max(m.sessionCursor-1, 0)
	case "J", "K":
		if server, _ := groupParts(row.group); server != "" {
			m.say("the sessions of " + server + " are in the order they have there")
			return nil
		}

		if row.i < 0 {
			m.moveGroup(row.group, key == "J")
			return nil
		}
		// A session moves only among the others of its group.
		to := m.sessionCursor + 1
		if key == "K" {
			to = m.sessionCursor - 1
		}

		if row.i < 0 || to < 0 || to >= len(rows) || rows[to].i < 0 || rows[to].group != row.group {
			return nil
		}

		i, j := row.i, rows[to].i
		m.sessions[i], m.sessions[j] = m.sessions[j], m.sessions[i]
		// The active session stays the same session.
		switch m.active {
		case i:
			m.active = j
		case j:
			m.active = i
		}

		m.sessionCursor = to
		m.save()
	case "h", keyLeft:
		// On a session, the cursor goes to its group; on a group, it closes.
		if row.i < 0 && row.group != "" {
			m.openGroup(row.group, false)
		} else if row.group != "" {
			m.sessionCursor = slices.Index(rows, sessionRow{i: -1, group: row.group})
		}
	case keyEnter, "l", keyRight:
		if row.i >= 0 {
			return m.switchTo(row.i)
		}

		if row.group != "" {
			m.openGroup(row.group, key != keyEnter || m.closed[row.group])
		}
	case "g":
		return m.askGroup()
	case ",":
		return m.askRename()
	case "e":
		return m.askDescribe()
	case "r":
		return m.restart()
	case "x":
		return m.askClose()
	case "c":
		return m.askNewSession()
	}

	return nil
}

func (m *Model) filesKey(key string) tea.Cmd {
	if m.panelKey(key) {
		return nil
	}

	row := m.tree().Selected()

	switch key {
	case "j", keyDown:
		m.tree().Move(1)
	case "k", keyUp:
		m.tree().Move(-1)
	case keyPgDown:
		m.tree().Move(m.layout().files.h - 2)
	case keyPgUp:
		m.tree().Move(-(m.layout().files.h - 2))
	case "h", keyLeft:
		m.tree().SetOpen(false)
	case keyEnter, "l", keyRight:
		if row.Dir {
			m.tree().SetOpen(key != keyEnter || !row.Open)

			if row.Ignored || !m.repo {
				return m.refreshNow()
			}
		} else if row.Path != "" {
			return m.showFile(row.Path)
		}
	case "d":
		if c, ok := m.change(row.Path); ok {
			return m.openDiff(c)
		} else if row.Path != "" {
			m.say(row.Path + " has no changes")
		}
	case "e":
		if !row.Dir {
			return m.edit(row.Path)
		}
	case "o":
		return m.open(row.Path)
	case "@":
		m.mention(row.Path)
	case "i":
		if s := m.current(); s != nil && m.cutOff(s) {
			return nil
		}

		m.showIgnored = !m.showIgnored
		if m.showIgnored {
			m.say("ignored files shown")
		} else {
			m.say("ignored files hidden")
		}

		return m.refreshNow()
	}

	return nil
}

func (m *Model) changesKey(key string) tea.Cmd {
	if m.panelKey(key) {
		return nil
	}

	var path string
	if m.changeCursor < len(m.changes) {
		path = m.changes[m.changeCursor].Path
	}

	switch key {
	case "j", keyDown:
		m.changeCursor = max(min(m.changeCursor+1, len(m.changes)-1), 0)
	case "k", keyUp:
		m.changeCursor = max(m.changeCursor-1, 0)
	case keyEnter, "l", keyRight, "d":
		if path != "" {
			return m.openDiff(m.changes[m.changeCursor])
		}
	case "v":
		if path != "" {
			return m.openFile(path)
		}
	case "e":
		return m.edit(path)
	case "o":
		return m.open(path)
	case "@":
		m.mention(path)
	case "s":
		// Everything since the session started, or what is not committed.
		if s := m.current(); s != nil && s.Base != "" {
			if m.cutOff(s) {
				return nil
			}

			s.Uncommitted = !s.Uncommitted

			m.commit = ""
			if s.Uncommitted {
				m.say("changes of " + s.Name + ": what is not committed")
			} else {
				m.say("changes of " + s.Name + ": everything since it started")
			}

			return m.refresh()
		}

		m.say("this session has no commit to count its changes from")
	}

	return nil
}

// logKey handles the keys of the commits panel.
func (m *Model) logKey(key string) tea.Cmd {
	if m.panelKey(key) {
		return nil
	}

	var c git.Commit
	if m.logCursor < len(m.log) {
		c = m.log[m.logCursor]
	}

	switch key {
	case "j", keyDown:
		m.logCursor = max(min(m.logCursor+1, len(m.log)-1), 0)
	case "k", keyUp:
		m.logCursor = max(m.logCursor-1, 0)
	case keyEnter, "l", keyRight:
		if s := m.current(); c.Hash == "" || s != nil && m.cutOff(s) {
			return nil
		}
		// The commit already narrowed to gives all the changes back.
		if c.Hash == m.commit {
			m.say("all the changes since the session started")
			return m.narrow("")
		}

		m.focus = focusChanges
		m.say("changes of " + c.Short + ": " + c.Subject)

		return m.narrow(c.Hash)
	case "d":
		if c.Hash != "" {
			return m.openCommit(c)
		}
	case "@":
		if s := m.current(); c.Hash != "" && s != nil && s.Term != nil && s.Status != agent.Exited && !m.unheard(s) {
			s.Term.Type(c.Short + " ")

			m.focus = focusAgent
		}
	}

	return nil
}

func (m *Model) handleMouse(msg tea.MouseMsg) tea.Cmd {
	_, isWheel := msg.(tea.MouseWheelMsg)
	_, isClick := msg.(tea.MouseClickMsg)
	// A click ends a hold, and does nothing else; the rest of the mouse
	// waits, and so does the click while the note is being written.
	if m.hold != nil {
		if isClick && m.prompt == nil {
			return m.endHold()
		}

		return nil
	}
	// Scrolling or clicking is acting, as a key is; a moved mouse may be a
	// hand on the desk.
	if isWheel || isClick {
		m.noteKey(time.Now())
	}

	switch m.mode {
	case modeView:
		m.viewMouse(msg)
		return nil
	case modeHelp:
		m.helpTop = max(m.helpTop+wheelOf(msg), 0)
		return nil
	case modeBoard:
		return m.boardMouse(msg)
	case modePalette, modeWeb, modeTimeline, modeStats, modeHealth, modeSettings:
		return nil
	default:
	}

	l := m.layout()
	if q := m.quoting(); q != nil {
		if m.prompt != nil {
			return nil
		}

		return m.quoteMouse(q, msg, l.agent)
	}

	return m.panelMouse(msg, l)
}

// wheelOf returns how many lines a mouse event scrolls, up or down.
func wheelOf(msg tea.MouseMsg) int {
	if _, isWheel := msg.(tea.MouseWheelMsg); isWheel {
		switch msg.Mouse().Button {
		case tea.MouseWheelUp:
			return -wheelStep
		case tea.MouseWheelDown:
			return wheelStep
		}
	}

	return 0
}

// viewMouse scrolls the full-screen view, or puts its cursor where the
// mouse clicked.
func (m *Model) viewMouse(msg tea.MouseMsg) {
	mouse := msg.Mouse()
	_, isWheel := msg.(tea.MouseWheelMsg)
	_, isClick := msg.(tea.MouseClickMsg)

	m.view.pager.Scroll(wheelOf(msg), m.viewHeight())

	switch {
	case isWheel && mouse.Button == tea.MouseWheelRight:
		m.view.pager.Slide(wheelSlide)
	case isWheel && mouse.Button == tea.MouseWheelLeft:
		m.view.pager.Slide(-wheelSlide)
	}
	// The text starts under the header line.
	if isClick && mouse.Y >= 1 && mouse.Y <= m.viewHeight() {
		m.view.pager.SetCursor(m.view.pager.LineAt(mouse.Y-1, m.viewHeight()), m.viewHeight())
	}
}

// rowAt returns the row of a list of n rows, drawn in a box from top, that
// the line y of the screen is on, if it is on one.
func rowAt(top, y, n int, box rect) (int, bool) {
	row := top + y - box.y - 1
	return row, row >= 0 && row < n && y > box.y && y < box.y+box.h-1
}

// sessionsClick goes to the session clicked in the sessions panel, or opens
// or closes the group clicked.
func (m *Model) sessionsClick(y int, box rect) tea.Cmd {
	rows := m.sessionRows()

	n, ok := rowAt(m.sessionTop, y, len(rows), box)
	if !ok {
		return nil
	}

	if rows[n].i < 0 {
		m.openGroup(rows[n].group, m.closed[rows[n].group])
		m.focus, m.sessionCursor = focusSessions, n

		return nil
	}

	cmd := m.switchTo(rows[n].i)
	m.focus = focusSessions

	return cmd
}

// panelMouse passes the mouse to the pane or the panel it is over.
func (m *Model) panelMouse(msg tea.MouseMsg, l layout) tea.Cmd {
	_, isWheel := msg.(tea.MouseWheelMsg)
	_, isClick := msg.(tea.MouseClickMsg)
	wheel := wheelOf(msg)

	x, y := msg.Mouse().X, msg.Mouse().Y
	switch {
	case l.agent.contains(x, y):
		if isClick {
			m.focus = focusAgent
		}

		m.forwardMouse(msg, m.current(), l.agent)

	case l.other.contains(x, y):
		// A click takes the keys there; the wheel scrolls without them.
		if isClick {
			return m.focusOther()
		}

		if isWheel {
			m.forwardMouse(msg, m.other(), l.other)
		}

	case l.sessions.contains(x, y):
		if isClick {
			return m.sessionsClick(y, l.sessions)
		}

	case l.meter.contains(x, y):
		if isClick {
			return m.openHealth()
		}

	case l.files.contains(x, y):
		if isClick {
			m.focus = focusFiles

			tree := m.tree()
			if row, ok := rowAt(tree.Top, y, len(tree.Rows()), l.files); ok {
				tree.Cursor = row
			}
		}

		m.tree().Move(wheel)

	case l.changes.contains(x, y):
		if row, ok := rowAt(m.changeTop, y, len(m.changes), l.changes); isClick {
			m.focus = focusChanges
			if ok {
				m.changeCursor = row
			}
		}

		m.changeCursor = max(min(m.changeCursor+wheel, len(m.changes)-1), 0)

	case l.log.contains(x, y):
		if row, ok := rowAt(m.logTop, y, len(m.log), l.log); isClick {
			m.focus = focusCommits
			if ok {
				m.logCursor = row
			}
		}

		m.logCursor = max(min(m.logCursor+wheel, len(m.log)-1), 0)

	case l.queue.contains(x, y):
		if s := m.current(); s != nil {
			if row, ok := rowAt(m.queueTop(s, l.queue.h-2), y, len(s.Queue), l.queue); isClick {
				m.focus = focusQueue
				if ok {
					m.queueCursor = row
				}
			}

			m.queueCursor = max(min(m.queueCursor+wheel, len(s.Queue)-1), 0)
		}
	}

	return nil
}

// forwardMouse passes a mouse event to the agent of a session on screen, in
// the coordinates of its pane.
func (m *Model) forwardMouse(msg tea.MouseMsg, s *session.Session, pane rect) {
	if s == nil || s.Term == nil || s.Status == agent.Exited {
		return
	}
	// An agent that does not read the mouse has its screen scrolled for it.
	if _, isWheel := msg.(tea.MouseWheelMsg); isWheel && !s.Term.OwnsScrolling() {
		switch msg.Mouse().Button {
		case tea.MouseWheelUp:
			s.Term.Scroll(wheelStep)
		case tea.MouseWheelDown:
			s.Term.Scroll(-wheelStep)
		}

		return
	}

	mouse := uv.Mouse(msg.Mouse())
	mouse.X -= pane.x
	mouse.Y -= pane.y

	switch msg.(type) {
	case tea.MouseClickMsg:
		s.NoteInput(time.Now())
		s.Term.SendMouse(uv.MouseClickEvent(mouse))
	case tea.MouseReleaseMsg:
		s.Term.SendMouse(uv.MouseReleaseEvent(mouse))
	case tea.MouseMotionMsg:
		s.Term.SendMouse(uv.MouseMotionEvent(mouse))
	case tea.MouseWheelMsg:
		s.Term.SendMouse(uv.MouseWheelEvent(mouse))
	}
}

// Names of the keys the views handle.
const (
	keyEnter    = "enter"
	keyEsc      = "esc"
	keyUp       = "up"
	keyDown     = "down"
	keyLeft     = "left"
	keyRight    = "right"
	keyHome     = "home"
	keyEnd      = "end"
	keyPgUp     = "pgup"
	keyPgDown   = "pgdown"
	keySpace    = "space"
	keyTab      = "tab"
	keyShiftTab = "shift+tab"
)
