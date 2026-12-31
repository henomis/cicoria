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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
	"github.com/henomis/cicoria/internal/web"
)

// webMsg carries what a page of the web cockpit asks, or what went wrong
// serving it, and the server it came through.
type webMsg struct {
	web.Action

	srv *web.Server
	err error
}

// waitWeb blocks until a page of the web cockpit asks for something, or
// serving one went wrong.
func waitWeb(srv *web.Server) tea.Cmd {
	return func() tea.Msg {
		select {
		case a := <-srv.Actions():
			return webMsg{Action: a, srv: srv}
		case err := <-srv.Errors():
			return webMsg{srv: srv, err: err}
		case <-srv.Done():
			return nil
		}
	}
}

// askWeb opens the web cockpit, starting it when it is off. The first time
// it shares the session on screen, so that the page has something to show.
func (m *Model) askWeb() tea.Cmd {
	var cmd tea.Cmd
	if m.web == nil {
		if cmd = m.startWeb(); m.web == nil {
			return nil
		}

		if s := m.current(); s != nil {
			s.Web = true
		}
	}

	m.mode, m.webCursor = modeWeb, m.active
	m.publish()

	return cmd
}

// startWeb starts the web cockpit, sharing nothing yet.
func (m *Model) startWeb() tea.Cmd {
	srv, err := web.Start(m.cfg.WebAddress, m.cfg.WebCert, m.cfg.WebKey)
	if err != nil {
		m.say("web cockpit: " + err.Error())
		return nil
	}

	m.web, m.webQR = srv, nil
	if qr, qrErr := ui.QR(srv.URL()); qrErr == nil {
		m.webQR = qr
	}
	// The columns of the board need a look at the work of each session.
	return tea.Batch(waitWeb(srv), m.pollBoard())
}

// stopWeb stops the web cockpit; no session is shared any more.
func (m *Model) stopWeb() {
	if m.web == nil {
		return
	}

	_ = m.web.Close()

	m.web, m.webQR = nil, nil
	for _, s := range m.sessions {
		s.Web = false
	}
}

func (m *Model) webKey(key string) {
	switch key {
	case "j", keyDown:
		m.webCursor = min(m.webCursor+1, len(m.sessions)-1)
	case "k", keyUp:
		m.webCursor = max(m.webCursor-1, 0)
	case keySpace, " ", keyEnter:
		if m.webCursor >= 0 && m.webCursor < len(m.sessions) {
			s := m.sessions[m.webCursor]
			s.Web = !s.Web
		}
	case "w":
		// Watching is a way of sharing: it shares a session that was not.
		if m.webCursor >= 0 && m.webCursor < len(m.sessions) {
			s := m.sessions[m.webCursor]
			if !s.Web {
				s.Web, s.WebWatch = true, true
			} else {
				s.WebWatch = !s.WebWatch
			}
		}
	case "x":
		m.stopWeb()
		m.mode = modeWorkspace
		m.say("stopped the web cockpit")
	case keyEsc, "q":
		m.mode = modeWorkspace
	}

	m.publish()
}

// lanes names the columns of the board for the page.
//
//nolint:goconst // the names the page knows
var lanes = [session.Lanes]string{
	session.LaneNeedsYou: "needs", session.LaneWorking: "working",
	session.LaneReview: "review", session.LaneSettled: "settled",
}

// publish hands the web cockpit what it shows: the shared sessions, with
// the screen of those a page looks at.
func (m *Model) publish() {
	if m.web == nil {
		return
	}

	now, watching := time.Now(), m.web.Watching()

	snap := web.Snapshot{Workspace: tilde(m.dir), Light: !m.dark, Sessions: []web.Session{}}
	for _, s := range m.sessions {
		if !s.Web {
			continue
		}

		snap.Sessions = append(snap.Sessions, m.webSession(s, now, slices.Contains(watching, s.ID)))
	}

	m.web.Publish(snap)
}

// webChanges says which changes of a session the page lists: those of the
// view the changes panel has.
func webChanges(s *session.Session) web.Session {
	ws := web.Session{Dir: s.Dir, Control: !s.WebWatch}
	if !s.Uncommitted {
		ws.Base = s.Base
	}

	return ws
}

// webSession is what the page shows of a session. watched says a page looks
// at it, and is given its screen.
func (m *Model) webSession(s *session.Session, now time.Time, watched bool) web.Session {
	ws := web.Session{
		ID: s.ID, Name: s.Name, Agent: s.Adapter.Name(), Project: filepath.Base(s.Dir), Path: tilde(s.Dir),
		Status: s.Status.String(), Since: s.Since, Stalled: s.Stalled(now),
		Background: s.Background,
		Queue:      []string{}, Paused: s.Paused, Answer: s.Answer, Dir: s.Dir,
		Running: s.Term != nil && s.Status != agent.Exited,
		Control: !s.WebWatch, Touched: len(s.Touched),
		Reports: s.Adapter.ReportsAnswer(), Rev: s.Thread.Rev(), Thread: s.Thread.Entries(),
	}
	if s.Worktree != "" {
		ws.Worktree = filepath.Base(s.Worktree)
	}

	w := m.board.info[s.ID]
	ws.Lane = lanes[s.Lane(m.changed(s))]

	ws.Branch, ws.Unseen, ws.Notes = w.branch, s.Unseen, len(s.Notes)
	if !isShell(s.Adapter) {
		ws.Changed, ws.Commits = w.listed, w.commits
	}

	if s.Tool.Name != "" {
		tool := s.Tool
		ws.Tool = &tool
	}

	if s.Status == agent.NeedsInput {
		ws.Question = s.Question
		if s.Term != nil {
			if menu, ok := agent.ReadMenu(s.Term.String()); ok {
				ws.Prompt, ws.Choices = menu.Prompt, menu.Choices
			}
		}
	}

	// Typed into a menu, a message could pick a choice, and an agent that
	// speaks ACP takes one at a time.
	ws.Now = ws.Control && ws.Running && len(ws.Choices) == 0 && (!isACP(s.Adapter) || s.Status == agent.Idle)

	ws.Base = webChanges(s).Base
	ws.FromStart = ws.Base != ""

	for _, q := range s.Queue {
		ws.Queue = append(ws.Queue, q.Text)
	}

	if s.Term != nil && watched {
		ws.Screen = s.Term.Styled()
	}

	return ws
}

// handleWeb does what a page asked of a shared session, and tells the page
// what came of it.
func (m *Model) handleWeb(a web.Action) tea.Cmd {
	s, _ := m.byID(a.Session)
	if s == nil || !s.Web {
		a.Reply(errors.New("this session is not shared any more"))
		return nil
	}
	defer m.publish()

	running := s.Term != nil && s.Status != agent.Exited

	direct := a.Kind == web.ActSend || a.Kind == web.ActChoose || a.Kind == web.ActInterrupt
	switch {
	case direct && s.WebWatch:
		a.Reply(errors.New("this session is shared to watch: queue the message instead"))
		return nil
	case direct && !running:
		a.Reply(errors.New("the agent is not running: queue the message instead"))
		return nil
	case a.Kind == web.ActSend && s.Status == agent.NeedsInput:
		// Typed into a menu, a message could pick one of its choices.
		if _, menu := agent.ReadMenu(s.Term.String()); menu {
			a.Reply(errors.New("it is asking you to pick an answer: answer it first, or queue the message"))
			return nil
		}
	}

	switch a.Kind {
	case web.ActSend:
		return m.sendFromWeb(s, a)
	case web.ActQueue:
		m.say("from the web: a message queued for " + s.Name)
		a.Reply(nil)

		return m.enqueueFrom(s, session.Message{Text: a.Text}, session.FromWeb)
	case web.ActUnqueue:
		// The page names the message it saw: if the queue moved on since,
		// the same message is looked for elsewhere, and nothing else goes.
		i := a.Index
		if i < 0 || i >= len(s.Queue) || s.Queue[i].Text != a.Text {
			i = slices.IndexFunc(s.Queue, func(q session.Message) bool { return q.Text == a.Text })
		}

		if i < 0 {
			a.Reply(errors.New("this message is not queued any more: it may have been sent"))
			return nil
		}

		m.recordText(s, session.Event{K: session.KindUnqueue, Src: session.FromWeb}, s.Queue[i].Text)
		s.RemoveQueued(i)
		m.save()
		m.say("from the web: a queued message taken back from " + s.Name)
		a.Reply(nil)
	case web.ActChoose:
		cmd, err := m.chooseFromWeb(s, a.Index, a.Text, a.Words)
		a.Reply(err)

		return cmd
	case web.ActInterrupt:
		s.NoteInput(time.Now())
		s.Term.SendKey(uv.Key{Code: uv.KeyEscape})
		m.record(s, session.Event{K: session.KindInterrupted, Src: session.FromWeb})
		s.Thread.Stopped(time.Now())
		m.say("from the web: " + s.Name + " interrupted")
		a.Reply(nil)
	}

	return nil
}

// sendFromWeb gives the agent the message of a page now, or tells the page why
// it cannot.
func (m *Model) sendFromWeb(s *session.Session, a web.Action) tea.Cmd {
	cmd, err := m.deliver(s, a.Text, "", session.FromWeb)
	if err != nil {
		a.Reply(fmt.Errorf("%w: queue the message instead", err))
		return nil
	}

	m.say("from the web: a message for " + s.Name)
	a.Reply(nil)

	return cmd
}

// chooseFromWeb answers the menu on the agent's screen with choice i, as the page
// saw it. The menu is read again first: if the choice is not the same one
// any more, nothing is pressed, so that an answer never goes to another
// question. words are written in a choice that is a field, as the last one of
// a question of Claude Code is, before it is taken.
func (m *Model) chooseFromWeb(s *session.Session, i int, label, words string) (tea.Cmd, error) {
	menu, ok := agent.ReadMenu(s.Term.String())
	if !ok || s.Status != agent.NeedsInput {
		return nil, errors.New("the question is not on the screen any more: look again")
	}

	if i < 0 || i >= len(menu.Choices) || menu.Choices[i] != label {
		return nil, errors.New("the question changed: look again before answering")
	}

	// Written anywhere else, the words could pick a choice.
	field := agent.IsField(label) && (menu.Selected >= 0 || menu.Keys != nil)
	if field && strings.TrimSpace(words) == "" {
		return nil, errors.New("this answer needs words of yours")
	}

	s.NoteInput(time.Now())

	if menu.Keys != nil {
		// Its key takes a choice at once.
		s.Term.Type(menu.Keys[i])
	} else if menu.Selected < 0 {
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

	var cmd tea.Cmd

	answer := label

	switch {
	case isACP(s.Adapter):
		s.Term.Type(agent.ACPAnswer)
	case field:
		answer = strings.Join(strings.Fields(words), " ")
		s.Term.Paste(answer)
		s.Pasted = s.Term

		id, t := s.ID, s.Term
		cmd = tea.Tick(submitAfter, func(time.Time) tea.Msg { return submitMsg{id, t} })
	case menu.Keys == nil || menu.Keys[i] == "":
		s.Term.SendKey(uv.Key{Code: uv.KeyEnter})
	}

	// A choice that is only ticked is not an answer yet.
	if strings.HasPrefix(label, "[") {
		return cmd, nil
	}

	if ticked := menu.Ticked(); len(ticked) > 0 && i == len(menu.Choices)-1 {
		answer = strings.Join(ticked, ", ")
	}

	m.recordAnswer(s, answer, session.FromWeb, time.Now())
	m.say(fmt.Sprintf("from the web: %q chosen for %s", answer, s.Name))

	return cmd, nil
}

// renderWeb draws the web cockpit box: the code to scan, the link, and the
// sessions with whether each is shared. The code is left out when there is
// no room for it.
func (m *Model) renderWeb(maxW, maxH int) []string {
	url := m.web.URL()

	var lines []string
	if m.web.Local() {
		lines = append(lines, ui.Warn.Render(" only this machine can open it: set web_address to reach it from a phone"))
	}

	lines = append(lines, " "+ui.Accent.Render(url), "")

	rows := make([]string, 0, len(m.sessions))

	for _, s := range m.sessions {
		check := "[ ]"

		switch {
		case s.Web && s.WebWatch:
			check = ui.Info.Render("[w]")
		case s.Web:
			check = ui.Info.Render("[x]")
		}

		rows = append(rows, fmt.Sprintf(" %s %s %s %s ", check, badge(s), s.Name, ui.Dim.Render(s.StatusText())))
	}

	hint := ui.Dim.Render(" space share ⇄ stop sharing · w watch only ⇄ control · x stop the cockpit · esc close")

	width := 0
	for _, l := range slices.Concat(lines, rows, []string{hint}) {
		width = max(width, ansi.StringWidth(l))
	}

	width = min(width, maxW-3)
	for i, row := range rows {
		lines = append(lines, ui.Selected(row, width, i == m.webCursor, true))
	}

	lines = append(lines, "", hint)

	qrW := 0
	if len(m.webQR) > 0 {
		qrW = ansi.StringWidth(m.webQR[0])
	}

	if qrW > 0 && qrW+2 <= maxW && len(m.webQR)+len(lines)+3 <= maxH {
		pad := strings.Repeat(" ", max((max(width, qrW)-qrW)/2, 0))

		code := make([]string, 0, len(m.webQR))
		for _, row := range m.webQR {
			code = append(code, pad+row)
		}

		lines = append(append(code, ""), lines...)
		width = max(width, qrW)
	}

	return ui.Box("Web cockpit", lines, min(width+3, maxW), min(len(lines)+2, maxH), true)
}
