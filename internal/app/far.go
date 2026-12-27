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
	"os/exec"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// The PC side of the sessions of the servers in the settings. Each is a
// session.Session in Model.sessions, after those of this PC, so that what shows
// and picks sessions takes both. It has Remote set, and an entry in Model.far:
// what the user does to it goes to its server, and what it is comes back in the
// next snapshot. What works on this machine alone goes over Model.local.

// offline is what is shown of a server that cannot be reached.
const (
	offline  = "offline"
	wentAway = "the session you were typing at is gone: nothing was sent"
)

// far is a session of a server as last heard.
type far struct {
	remote.Session

	link    *remote.Link
	offline bool
	// seen is the Since of the news the user looked at, and told says the server
	// knows: the next PC does not show it as news.
	seen time.Time
	told bool
	// missed is when a key was last refused: the server was offline, or the screen
	// not here yet.
	missed time.Time
	// over says the agent its terminal shows was heard to have ended: once the
	// terminal is done too, an agent that runs is another one.
	over bool
	// kept is what the user wrote that the server did not take, the oldest
	// first, and described the file of a description it did not take.
	kept      []*draft
	described string
	// had is what the last look at its files brought, which the server does not
	// send again, and last that look, unless it was narrowed to a commit: it is
	// shown until another one comes.
	had  remote.Answer
	last *refreshMsg
}

// keep fills a look with what the server did not send again.
func (f *far) keep(msg *refreshMsg) {
	if msg.found.List == nil {
		msg.found.List = f.had.List
	}

	if msg.found.Work == nil {
		msg.found.Work = f.had.Work
	}

	f.had = msg.found
	if msg.commit == "" {
		f.last = msg
	}
}

// draft is a text the user wrote at a prompt: of a new message when at is empty,
// about a quote, or of the queued message with that Sum. With path it is that of a
// note on that file instead.
type draft struct{ at, path, text string }

const aboutQuote = "quote"

// look has the user see what is new.
func (f *far) look() {
	f.seen = f.Since
	f.tell()
}

func (f *far) tell() {
	if f.Unseen && f.Since.Equal(f.seen) && !f.told && !f.offline {
		f.told = true
		f.link.Act(remote.Action{Kind: remote.ActSeen, Session: f.ID, Since: f.Since})
	}
}

// farAdapter stands for the agent of a session of a server, which may not be
// in the settings here. It is never started.
type farAdapter struct {
	name    string
	reports bool
	mention string // what goes before the path of a file
}

func (a farAdapter) Name() string                            { return a.name }
func (a farAdapter) Command(agent.LaunchOpts) *exec.Cmd      { return nil }
func (a farAdapter) ReportsStatus() bool                     { return a.reports }
func (a farAdapter) ReportsReady() bool                      { return true }
func (a farAdapter) ReportsAnswer() bool                     { return false }
func (a farAdapter) Mention(path string) string              { return a.mention + path + " " }
func (a farAdapter) MapEvent(ipc.Event) (agent.Update, bool) { return agent.Update{}, false }

// farGroup is the group of the Sessions panel for a group of a server, or for
// its sessions in none. No group the user names has a NUL in it.
func farGroup(server, group string) string { return server + "\x00" + group }

// groupParts returns the server a group of the Sessions panel is on, empty for
// this PC, and its name there.
func groupParts(key string) (server, group string) {
	server, group, remote := strings.Cut(key, "\x00")
	if !remote {
		return "", key
	}

	return server, group
}

// local returns the sessions of this PC.
func (m *Model) local() []*session.Session {
	i := slices.IndexFunc(m.sessions, func(s *session.Session) bool { return s.Remote != "" })
	if i < 0 {
		return m.sessions
	}

	return m.sessions[:i:i]
}

// shownRemotes returns the settings of the links, in their order.
func (m *Model) shownRemotes() []config.RemoteConfig { return m.cfg.Remotes[:len(m.links)] }

func (m *Model) isOffline(server string) bool {
	i := slices.IndexFunc(m.shownRemotes(), func(r config.RemoteConfig) bool { return r.Name == server })
	return i < 0 || m.links[i].Snapshot().Offline
}

// whereabouts names the server of a session, and says when it is offline.
func (m *Model) whereabouts(s *session.Session) string {
	if f := m.far[s]; f != nil && f.offline {
		return s.Remote + " · " + offline
	}

	return s.Remote
}

// needsYou reports whether the user can give a session the input it needs.
func (m *Model) needsYou(s *session.Session) bool {
	f := m.far[s]
	return s.Status == agent.NeedsInput && (f == nil || !f.offline)
}

// queueLen is how many messages a session has queued: a server sends the first.
func (m *Model) queueLen(s *session.Session) int {
	if f := m.far[s]; f != nil {
		return f.Queued
	}

	return len(s.Queue)
}

// noteCount is how many notes a session has: a server shows the first.
func (m *Model) noteCount(s *session.Session) int {
	if f := m.far[s]; f != nil {
		return f.Notes
	}

	return len(s.Notes)
}

// notThere says that a command does not work on a session of a server.
func (m *Model) notThere(s *session.Session) {
	m.say(s.Name + " is on " + s.Remote + ": this does not work on a server")
}

// here makes a command one of the sessions of this PC, whose files it needs.
func here(run func(*Model) tea.Cmd) func(*Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		if s := m.current(); s != nil && s.Remote != "" {
			m.notThere(s)
			return nil
		}

		return run(m)
	}
}

// stays is why no message goes between a session of a server and another one.
func stays(s *session.Session) string {
	return s.Name + " is on " + s.Remote + ": messages from one session to another stay on this PC"
}

// cutOff says so when the server of a session is offline.
func (m *Model) cutOff(s *session.Session) bool {
	f := m.far[s]
	if f == nil || !f.offline {
		return false
	}

	m.say(s.Remote + " is offline: nothing was done")

	return true
}

// unheard says so when what is typed at a session does not get to its server.
// Once the server is back it takes no more of a text whose start it missed: that
// ends when the user pauses.
func (m *Model) unheard(s *session.Session) bool {
	f := m.far[s]
	if f == nil {
		return false
	}

	now := time.Now()

	switch {
	case f.offline || f.link.Snapshot().Offline:
		m.say(s.Remote + " is offline: nothing was sent")
	case s.Term.Offline():
		m.say("the screen of " + s.Name + " is not here yet: nothing was sent")
	case now.Sub(f.missed) < askAfter:
		m.say(s.Remote + " missed what you typed: pause, then type it again")
	default:
		return false
	}

	f.missed = now

	return true
}

// linkMsg says the state or the sessions of a server changed.
type linkMsg struct{ l *remote.Link }

func waitLink(l *remote.Link) tea.Cmd {
	return func() tea.Msg {
		if !l.Wait() {
			return nil
		}

		return linkMsg{l}
	}
}

// mirror makes the sessions of a server here what they are there.
func (m *Model) mirror(l *remote.Link) tea.Cmd {
	server := m.cfg.Remotes[slices.Index(m.links, l)].Name
	snap := l.Snapshot()
	shown, row := m.current(), m.cursorRow()

	var on *session.Session
	if row.i >= 0 {
		on = m.sessions[row.i]
	}

	if m.far == nil {
		m.far = map[*session.Session]*far{}
	}

	var (
		mine []*session.Session
		cmds []tea.Cmd
	)

	news := map[*session.Session]string{}

	for _, r := range snap.Sessions {
		s, _ := m.byID(farID(server, r.ID))
		if s == nil {
			s = session.New(farID(server, r.ID), "", "", nil)
			s.Remote, s.Uncommitted = server, m.cfg.Changes != config.ChangesSession
			m.far[s] = &far{link: l}
		}

		if !slices.Contains(mine, s) {
			mine = append(mine, s)
			news[s] = m.heard(s, r, snap.Offline)
		}
	}

	for _, s := range m.sessions {
		if s.Remote == server && !slices.Contains(mine, s) {
			s.Close() // its terminal: at once
			delete(m.far, s)
		}
	}

	m.sessions = m.arrange(server, mine)
	if i := slices.Index(m.sessions, shown); i >= 0 {
		m.active = i
	} else {
		m.active = max(min(m.active, len(m.sessions)-1), 0)
	}

	rows := m.sessionRows()

	m.sessionCursor = max(min(m.sessionCursor, len(rows)-1), 0)
	for n, r := range rows {
		if r.i >= 0 && m.sessions[r.i] == on || r.i < 0 && on == nil && r.group == row.group {
			m.sessionCursor = n
		}
	}

	if m.splitWith() == nil && m.split != "" {
		m.split, m.below = "", false
		m.resize()
	}

	if now := m.current(); now != shown {
		if m.mode == modeView {
			m.closeView()
		}

		if now != nil {
			delete(m.closed, now.Group)
		}

		// The focus stays, as when a session closes here. What the user is
		// typing is not for the session that took the place.
		if shown != nil {
			m.strayed = time.Now()
		}

		m.resize()
		m.seen()
		m.save()

		cmds = append(cmds, m.showProject())
	}

	for i, s := range m.sessions {
		if s.Remote == server {
			cmds = append(cmds, m.follow(i, news[s]))
		}
	}

	return tea.Batch(append(cmds, m.goThere())...)
}

// astray reports whether what the user types is still for a session that went by
// itself: until they pause, or put a session on screen.
func (m *Model) astray() bool {
	if time.Since(m.strayed) >= askAfter && time.Since(m.lastKey) >= askAfter {
		m.strayed = time.Time{}
	}

	return !m.strayed.IsZero()
}

// farID names a session of a server among all: two servers may have the same.
func farID(server, id string) string { return server + "/" + id }

// arrange returns all the sessions, with mine those of server: first those of
// this PC, then those of each server, in the order of the settings.
func (m *Model) arrange(server string, mine []*session.Session) []*session.Session {
	all := slices.Clone(m.local())

	for _, r := range m.shownRemotes() {
		if r.Name == server {
			all = append(all, mine...)
			continue
		}

		for _, s := range m.sessions {
			if s.Remote == r.Name {
				all = append(all, s)
			}
		}
	}

	return all
}

// heard takes what a server says of a session. It returns the event the user is
// to be told of, as notify_on names it: one that came since this cicoria last
// heard of the session, and none when it hears of it for the first time.
func (m *Model) heard(s *session.Session, r remote.Session, isOffline bool) (event string) {
	f := m.far[s]
	if !r.Since.Equal(f.Since) {
		f.told = false

		// What was seen on another PC is no news.
		if f.ID != "" && r.Unseen {
			event = r.News
		}
	}

	// The next message keeps the cursor when the one before it goes.
	if s == m.current() && m.queueCursor < len(f.Queue) {
		same := func(q remote.Message) bool { return q.Sum == f.Queue[m.queueCursor].Sum }
		if i := slices.IndexFunc(r.Queue, same); i >= 0 && (m.queueCursor >= len(r.Queue) || !same(r.Queue[m.queueCursor])) {
			m.queueCursor = i
		}
	}

	notes := !slices.Equal(r.Noted, f.Noted)

	// One that was found to be gone does not come back: see refreshed.
	if r.Base != f.Base {
		s.Base = r.Base
	}

	f.Session, f.offline = r, isOffline
	if isOffline {
		f.told = false
	}

	s.Name, s.Description, s.Group = r.Name, r.Description, farGroup(s.Remote, r.Group)
	s.Adapter = farAdapter{r.Agent, r.Reports, r.Mention}
	s.Status, s.Since, s.Stuck, s.Paused = r.Status, r.Since, r.Stalled, r.Paused
	s.Tool, s.Question, s.Usage = r.Tool, r.Question, r.Usage

	s.Dir, s.Worktree = s.Remote+":"+r.Dir, ""
	if r.Worktree != "" {
		s.Worktree = s.Remote + ":" + r.Worktree
	}

	s.Err = nil
	if r.Err != "" {
		s.Err = errors.New(r.Err)
	}

	s.Queue = nil

	for _, q := range r.Queue {
		msg := session.Message{Text: q.Text}
		if q.From != "" {
			msg.Sender = farID(s.Remote, q.From)
		}

		s.Queue = append(s.Queue, msg)
	}

	if notes {
		s.Notes = nil
		for _, n := range r.Noted {
			s.Notes = append(s.Notes, session.Note{Path: n.Path, From: n.From, To: n.To, Removed: n.Removed, Text: n.Text})
		}

		m.markNotes()
	}

	return event
}

// follow shows the terminal of session i, of a server, which is another one
// each time its agent is started, and tells the user its news.
func (m *Model) follow(i int, event string) tea.Cmd {
	s := m.sessions[i]
	f := m.far[s]

	var cmds []tea.Cmd

	done := false

	if s.Term != nil {
		select {
		case <-s.Term.Done():
			done = true
			f.over = f.over || f.offline
		default:
		}
	}

	f.over = f.over || s.Status == agent.Exited

	switch {
	case f.offline || f.link.Snapshot().Offline:
	case s.Err != nil:
		// There is no terminal there: the pane says why.
		s.Close()
		s.Term = nil
	case s.Term == nil, s.Term.Ended() != "", done && f.over && s.Status != agent.Exited:
		s.Close()

		pane := m.pane(s)
		// shortcut: every session streams its screen, on screen here or not; have
		// only those shown subscribe when many busy agents are too much for a link.
		s.Term, f.over = f.link.Terminal(f.ID, pane.w, pane.h), s.Status == agent.Exited
		cmds = append(cmds, waitOutput(s.ID, s.Term))
	}

	if m.watching(i) {
		f.look()
	}

	s.Unseen = f.Unseen && !f.Since.Equal(f.seen)
	f.tell()

	if event == config.EventFailed {
		m.say(s.Name + ": the turn ended on an error")
	}

	if event != "" && slices.Contains(m.cfg.NotifyOn, event) && m.mayNotify(i) {
		n := noticeMsg{s.ID, event, s.Since}

		cmds = append(cmds, tea.Tick(noticeAfter, func(time.Time) tea.Msg { return n }))
	}

	return tea.Batch(cmds...)
}

// actedMsg brings what came of an action, for then to go on with.
type actedMsg struct {
	server string
	r      remote.Result
	then   func(remote.Result) tea.Cmd
}

// ask has the server of a session do something to it. A refusal is told to the
// user; then, when set, is called in any case.
func (m *Model) ask(s *session.Session, a remote.Action, then func(remote.Result) tea.Cmd) tea.Cmd {
	a.Session = m.far[s].ID
	return askServer(m.far[s].link, s.Remote, a, then)
}

func askServer(l *remote.Link, server string, a remote.Action, then func(remote.Result) tea.Cmd) tea.Cmd {
	done := l.Act(a)
	return func() tea.Msg { return actedMsg{server, <-done, then} }
}

func (m *Model) acted(msg actedMsg) tea.Cmd {
	if msg.r.Err != nil {
		m.say(msg.server + ": " + msg.r.Err.Error())
	}

	if msg.then == nil {
		return nil
	}

	return msg.then(msg.r)
}

// askText is ask for a text the user wrote at a prompt, which is kept for that
// prompt when the server does not take it.
func (m *Model) askText(s *session.Session, a remote.Action, d draft) tea.Cmd {
	f := m.far[s]

	return m.ask(s, a, func(r remote.Result) tea.Cmd {
		if r.Err != nil && m.far[s] == f {
			f.kept = append(f.kept, &d)

			m.say(notTaken(s, r.Err))
		} else if a.Kind == remote.ActQueue && m.mode == modeView {
			// The queue is not on screen.
			m.say("queued for " + s.Name)
		}

		return nil
	})
}

// notTaken says that a text is kept, and why.
func notTaken(s *session.Session, err error) string {
	why := err.Error()
	if errors.Is(err, remote.ErrUnknown) {
		why = "the connection was lost, and it may have been done"
	}

	return s.Remote + ": your text is kept, ask to write it again to get it back · " + why
}

// offer fills a prompt with the first text kept for it, which is dropped once
// the user confirms the prompt: esc leaves it for the next time. what says which
// texts the prompt is for.
func (m *Model) offer(s *session.Session, what draft, p *prompt) {
	f := m.far[s]
	if f == nil {
		return
	}

	i := slices.IndexFunc(f.kept, func(d *draft) bool {
		if d.path != what.path {
			return false
		}

		if d.at == what.at {
			return true
		}
		// The change of a message that is not queued any more makes a new one,
		// unless it was done. So does that of a note.
		return what.at == "" && d.at != aboutQuote &&
			!slices.ContainsFunc(f.Queue, func(q remote.Message) bool { return q.Sum == d.at || q.Text == d.text }) &&
			!slices.ContainsFunc(f.Noted, func(n remote.Note) bool { return n.Sum == d.at || n.Text == d.text })
	})
	if i < 0 {
		return
	}

	d, done := f.kept[i], p.done
	p.input.Set(d.text)
	p.done = func(text string) tea.Cmd {
		f.kept = slices.DeleteFunc(f.kept, func(k *draft) bool { return k == d })
		return done(text)
	}
}

// farQueueKey does what a key of the queue panel does to message i. The cursor
// follows the message once the server says where it is: see heard.
func (m *Model) farQueueKey(s *session.Session, i int, key string) tea.Cmd {
	if m.cutOff(s) || i >= len(s.Queue) {
		return nil
	}

	q := m.far[s].Queue[i]
	a := remote.Action{Index: i, Sum: q.Sum}

	switch key {
	case "J", "K":
		a.Kind, a.Down = remote.ActMove, key == "J"
		if key == "J" && i+1 >= m.queueLen(s) || key == "K" && i == 0 {
			return nil
		}
	case "x":
		a.Kind = remote.ActRemove
	case "p":
		a = remote.Action{Kind: remote.ActPause}
		if s.Paused {
			a.Kind = remote.ActResume
		}
	case keyEnter:
		a = remote.Action{Kind: remote.ActNext, Sum: m.far[s].Queue[0].Sum}
	case "e":
		switch {
		case q.Cut:
			m.say("this message is too long to be changed from here")
		case strings.Contains(q.Text, "\n"):
			m.say(severalLines)
		default:
			p := &prompt{input: ui.Input{Prompt: "edit message: "}}
			p.input.Set(q.Text)

			id := s.ID
			p.done = func(text string) tea.Cmd {
				cur, _ := m.byID(id)
				if cur == nil || text == "" || text == q.Text {
					return nil
				}

				a.Kind, a.Text = remote.ActChange, text

				return m.askText(cur, a, draft{at: q.Sum, text: text})
			}
			m.offer(s, draft{at: q.Sum}, p)
			m.prompt = p
		}

		return nil
	default:
		return nil
	}

	return m.ask(s, a, nil)
}

// farRestart starts the agent of a session again. One that ended at once may
// have a conversation it cannot go on with: the user says whether to leave it.
func (m *Model) farRestart(s *session.Session) tea.Cmd {
	if m.cutOff(s) {
		return nil
	}

	if s.Status != agent.Exited {
		m.say(s.Name + " is still running")
		return nil
	}

	id := s.ID
	again := func(fresh bool) func() tea.Cmd {
		return func() tea.Cmd {
			cur, _ := m.byID(id)
			if cur == nil {
				return nil
			}

			m.say("restarting " + cur.Name + " on " + cur.Remote)

			return m.ask(cur, remote.Action{Kind: remote.ActRestart, Fresh: fresh}, nil)
		}
	}

	if f := m.far[s]; !f.Brief || !f.Resumes {
		return again(false)()
	}

	m.confirm = &confirm{
		question: s.Name + " ended as soon as it started. start a new conversation? no goes on with the one it had",
		yes:      again(true),
		no:       again(false),
	}

	return nil
}

// farClose closes a session, with the queue of that many messages the user
// agreed to drop.
func (m *Model) farClose(s *session.Session, queued int) tea.Cmd {
	closed, typed := s.Name+" closed on "+s.Remote, m.lastKey
	on := &there{m.far[s].link, s.Remote, m.far[s].ID}

	return m.ask(s, remote.Action{Kind: remote.ActClose, Queued: queued}, func(r remote.Result) tea.Cmd {
		if r.Err == nil {
			m.say(strings.TrimSuffix(closed+": "+r.Text, ": "))
			m.stillThere(on, r.Tree, typed)
		}

		return nil
	})
}

// askFarNote has a prompt send a note to the server: a new one, or the text of
// note old.
func (m *Model) askFarNote(s *session.Session, note session.Note, old int, p *prompt) {
	a, id := remote.Action{Kind: remote.ActNote, Note: &note}, s.ID
	if old >= 0 {
		n := m.far[s].Noted[old]
		if n.Cut {
			m.say("this note is too long to be changed from here")
			return
		}

		a.Note, a.Sum = nil, n.Sum
	}

	p.done = func(text string) tea.Cmd {
		cur, _ := m.byID(id)
		if cur == nil || text == "" || old >= 0 && text == note.Text {
			return nil
		}

		a.Text = text

		m.view.pager.Unselect()

		return m.askText(cur, a, draft{a.Sum, note.Path, text})
	}
	m.offer(s, draft{at: a.Sum, path: note.Path}, p)
	m.prompt = p
}

// farSendNotes has the server hand the notes the user saw to the agent.
func (m *Model) farSendNotes(v sendNotes) tea.Cmd {
	s, _ := m.byID(v.id)
	if s == nil || m.cutOff(s) {
		return nil
	}

	m.focus = focusAgent

	return m.ask(s, remote.Action{Kind: remote.ActSendNotes, Sums: v.sums, Queue: v.queue},
		func(r remote.Result) tea.Cmd {
			if r.Text != "" {
				m.say(r.Text)
			}

			return nil
		})
}

// there is where a worktree of a server is: in the repository of a session, or
// left by it if it was closed. The path of such a worktree starts with the name of
// the server, so that it is none here.
type there struct {
	link            *remote.Link
	server, session string
}

func (t *there) worktree(w remote.Tree) worktreeMsg {
	return worktreeMsg{path: t.server + ":" + w.Path, kept: w.Kept, lost: w.Lost, on: t, sum: w.Sum}
}

// farWorktrees is askWorktrees for a session of a server.
func (m *Model) farWorktrees(s *session.Session) tea.Cmd {
	if m.cutOff(s) {
		return nil
	}

	f := m.far[s]
	on := &there{f.link, s.Remote, f.ID}
	wait, _ := f.link.Query(remote.Query{Kind: remote.QueryTrees, Session: f.ID})

	m.say(lookingAtTrees)

	return func() tea.Msg {
		a, err := wait()
		if err == nil && a.Problem != "" {
			err = errors.New(a.Problem)
		}

		if err != nil {
			return worktreesMsg{err: fmt.Errorf("%s: %w", on.server, err)}
		}

		var list []oldWorktree
		for _, t := range a.Trees {
			list = append(list, oldWorktree{on.worktree(t), t.User, farID(on.server, t.UserID)})
		}

		return worktreesMsg{list: list}
	}
}

// farRemove has the server remove a worktree, with the work the user agreed to
// lose. It looks again first, and says why when it keeps it.
func (m *Model) farRemove(w worktreeMsg) tea.Cmd {
	typed := m.lastKey
	a := remote.Action{
		Kind: remote.ActUntree, Session: w.on.session, Dir: strings.TrimPrefix(w.path, w.on.server+":"), Sum: w.sum,
	}

	m.say("removing the worktree " + w.path + "…")

	return askServer(w.on.link, w.on.server, a, func(r remote.Result) tea.Cmd {
		if r.Err == nil && r.Tree == nil {
			m.say("removed the worktree " + w.path)
		}

		m.stillThere(w.on, r.Tree, typed)

		return nil
	})
}

// stillThere asks what becomes of a worktree of a server, if there is one. A user
// who went on typing is only told: a key could answer what they did not read.
func (m *Model) stillThere(on *there, t *remote.Tree, typed time.Time) {
	if t == nil {
		return
	}

	w := on.worktree(*t)
	if !m.lastKey.Equal(typed) {
		m.say(keptAt(w.path, w.kept))
		return
	}

	m.offerRemoveWorktree(w)
}

// askFarSessionIn is askSessionIn for a worktree of a server.
func (m *Model) askFarSessionIn(w oldWorktree, shell bool) tea.Cmd {
	i := slices.Index(m.links, w.on.link)

	m.newGroup = ""
	if s := m.current(); s != nil && s.Remote == w.on.server {
		m.newGroup = s.Group
	}

	var items []ui.Item

	for _, name := range w.on.link.Snapshot().Agents {
		if (name == config.Shell) == shell {
			in := farIn{farAgent{i, name}, strings.TrimPrefix(w.path, w.on.server+":")}
			items = append(items, ui.Item{Label: name, Value: in})
		}
	}

	if len(items) == 1 {
		if in, ok := items[0].Value.(farIn); ok {
			return m.askFarIn(in)
		}
	}

	m.openPalette("agent on "+w.on.server+" › ", items)

	return nil
}

// where is a place to create a session: a link, or this PC when it is -1.
type where int

// farAgent is an agent of the server of link i.
type farAgent struct {
	i    int
	name string
}

// askWhere asks where to create a session, the place of the focus first.
func (m *Model) askWhere() tea.Cmd {
	at, _ := groupParts(m.newGroup)
	items := []ui.Item{{Label: "This PC", Value: where(-1)}}

	for i, r := range m.shownRemotes() {
		it := ui.Item{Label: r.Name, Value: where(i)}
		if m.isOffline(r.Name) {
			it.Hint = offline
		}

		if r.Name == at {
			items = slices.Insert(items, 0, it)
		} else {
			items = append(items, it)
		}
	}

	m.openPalette("new session on › ", items)

	return nil
}

// askThere asks for the agent of a new session, once its place is known.
func (m *Model) askThere(w where) tea.Cmd {
	server := ""
	if w >= 0 {
		server = m.cfg.Remotes[w].Name
	}

	// The group of the focus is of no use elsewhere.
	if at, _ := groupParts(m.newGroup); at != server {
		m.newGroup = ""
	}

	if w < 0 {
		return m.askAgent()
	}

	if m.isOffline(server) {
		m.say(server + " is offline: nothing was done")
		return nil
	}

	var items []ui.Item
	for _, name := range m.links[w].Snapshot().Agents {
		items = append(items, ui.Item{Label: name, Value: farAgent{int(w), name}})
	}

	m.openPalette("agent on "+server+" › ", items)

	return nil
}

// askFarDir asks for the directory of a new session on a server, which
// completes it, then for the rest.
func (m *Model) askFarDir(v farAgent) tea.Cmd {
	l, server := m.links[v.i], m.cfg.Remotes[v.i].Name

	dir := l.Snapshot().Dir
	if f := m.far[m.current()]; f != nil && f.link == l {
		dir = f.Dir
	}

	p := &prompt{input: ui.Input{Prompt: v.name + " in directory on " + server + ": "}}
	p.input.Set(dir)
	p.ask = func(text string) tea.Cmd {
		return askServer(l, server, remote.Action{Kind: remote.ActComplete, Text: text}, func(r remote.Result) tea.Cmd {
			// What was typed since is not touched.
			switch {
			case m.prompt != p || p.input.Value() != text:
			case r.Err != nil:
				p.matches = []string{r.Err.Error()}
			default:
				p.input.Set(r.Text)
				p.matches = r.Matches
			}

			return nil
		})
	}
	p.done = func(dir string) tea.Cmd { return m.askFarTree(farIn{v, dir}) }
	m.prompt = p

	return nil
}

// farIn is an agent of a server picked to start a new session in dir.
type farIn struct {
	farAgent

	dir string
}

func (m *Model) askFarIn(v farIn) tea.Cmd {
	return m.warnLoad(v.name == config.Shell, func() tea.Cmd { return m.askFarTree(v) })
}

// askFarTree has the server look at the directory of a new session, then asks
// what askWorktree does here: whether it gets a worktree, where another one works,
// and its name.
func (m *Model) askFarTree(v farIn) tea.Cmd {
	l, server := m.links[v.i], m.cfg.Remotes[v.i].Name

	a := remote.Action{Kind: remote.ActCreate, Agent: v.name, Dir: v.dir}
	// The group is forgotten while no question is open.
	_, a.Group = groupParts(m.newGroup)
	typed, looking := m.lastKey, "looking at the directory on "+server+"…"

	m.say(looking)

	check := remote.Action{Kind: remote.ActCheck, Agent: v.name, Dir: v.dir}

	return askServer(l, server, check, func(r remote.Result) tea.Cmd {
		if r.Err != nil {
			return nil
		}

		// A key could answer what they did not read.
		if _, asking := m.statusAsk(); asking || !m.lastKey.Equal(typed) {
			m.say("no session was created on " + server + ": you went on to something else")
			return nil
		}

		if m.message == looking {
			m.message = ""
		}

		other := remote.Label(r.Text)
		if other == "" {
			return m.askFarName(l, server, a)
		}

		tree := a
		tree.Worktree = true
		m.confirm = &confirm{
			question: treeQuestion(other),
			yes:      func() tea.Cmd { return m.askFarName(l, server, tree) },
			no:       func() tea.Cmd { return m.askFarName(l, server, a) },
		}

		return nil
	})
}

func (m *Model) askFarName(l *remote.Link, server string, a remote.Action) tea.Cmd {
	label := "session name (empty: " + server + " picks one"
	if a.Group != "" {
		label += ", in " + a.Group
	}

	p := &prompt{input: ui.Input{Prompt: label + "): "}}
	p.done = func(name string) tea.Cmd {
		a.Name = name

		m.say("creating a session on " + server + "…")

		typed := m.lastKey

		return askServer(l, server, a, func(r remote.Result) tea.Cmd {
			if r.Err != nil {
				return nil
			}

			m.say(strings.TrimSuffix(server+": the session was created: "+r.Text, ": "))
			// A user who went on typing is not taken elsewhere.
			if m.lastKey.Equal(typed) {
				m.goTo, m.goKey = farID(server, r.ID), typed
			}

			return m.goThere()
		})
	}
	m.prompt = p

	return nil
}

// goThere shows the session just created on a server, once it is there, unless
// the user does something else by then.
func (m *Model) goThere() tea.Cmd {
	s, i := m.byID(m.goTo)
	if s == nil {
		return nil
	}

	m.goTo = ""
	if _, asking := m.statusAsk(); asking || m.mode != modeWorkspace || !m.lastKey.Equal(m.goKey) {
		return nil
	}

	cmd := m.switchTo(i)
	m.play(ui.Liftoff, "launching "+s.Name, nil)

	return cmd
}

// againCommand is offered by the palette when there are servers.
var againCommand = command{name: "Connect again to a server", run: (*Model).askAgain, keepsView: true}

// againHint names the way back from a link that does not come back by itself.
func (m *Model) againHint() string {
	return fmt.Sprintf(" · %s space, %q", m.cfg.Prefix, againCommand.name)
}

// relink is a link to connect again.
type relink int

func (m *Model) askAgain() tea.Cmd {
	var (
		items []ui.Item
		last  int
	)

	for i, l := range m.links {
		if st := l.Status(); st.State != remote.Connected {
			items = append(items, ui.Item{Label: m.cfg.Remotes[i].Name, Hint: st.Why, Value: relink(i)})
			last = i
		}
	}

	switch len(items) {
	case 0:
		m.say("every server is connected")
		return nil
	case 1:
		return m.connectAgain(last)
	}

	m.openPalette("connect to › ", items)

	return nil
}

// connectAgain connects a link now. It takes the place of another PC only once
// the user says so: tellLinks asks again, as if it had never told of it.
func (m *Model) connectAgain(i int) tea.Cmd {
	m.told[i] = remote.Status{State: remote.Connecting}
	m.links[i].Retry()
	m.say(m.cfg.Remotes[i].Name + ": connecting")

	return nil
}
