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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
)

// The server side of the sessions a PC shows: what it is told of them, and
// what it asks for. There is nobody at a server to answer a question: what
// would lead to one here comes with the answer, or is refused.

// treeMsg brings the worktree made for a session a PC asked for.
type treeMsg struct {
	ask     *remote.Ask
	adapter agent.Adapter
	name    string
	tree    newTree
}

// waitAsk blocks until the PC connected asks for something.
func waitAsk(srv *remote.Server) tea.Cmd {
	return func() tea.Msg {
		select {
		case a := <-srv.Asked():
			return a
		case <-srv.Done():
			return nil
		}
	}
}

// inform tells the PC connected how the sessions are now.
func (m *Model) inform() {
	if m.server == nil || !m.server.Connected() {
		return
	}

	snap := remote.Snapshot{Dir: tilde(m.dir), Default: m.cfg.DefaultAgent}
	for _, a := range m.adapters {
		snap.Agents = append(snap.Agents, a.Name())
	}

	now := time.Now()
	for _, s := range m.sessions {
		snap.Sessions = append(snap.Sessions, m.describe(s, now))
	}

	m.server.Publish(snap)
}

// describe is a session as a PC is told of it.
func (m *Model) describe(s *session.Session, now time.Time) remote.Session {
	w := m.board.info[s.ID]
	r := remote.Session{
		ID: s.ID, Name: s.Name, Description: s.Description, Group: s.Group, Agent: s.Adapter.Name(),
		Dir: tilde(s.Dir), Worktree: tilde(s.Worktree), Port: s.Port,
		Base: s.Base, Mention: strings.TrimSpace(s.Adapter.Mention("")),
		Status: s.Status, Since: s.Since, Unseen: s.Unseen, Stalled: s.Stalled(now),
		Reports: s.Adapter.ReportsStatus(), Resumes: s.Conversation != "" || s.ForkFrom != "",
		Brief:  s.Status == agent.Exited && s.Err == nil && !isACP(s.Adapter) && s.Since.Sub(s.Started) < startupGrace,
		Queued: len(s.Queue), Paused: s.Paused, Tool: s.Tool, Usage: s.Usage, Last: lastWords(s),
		Lane: s.Lane(m.changed(s)), Branch: w.branch, Notes: len(s.Notes),
	}

	if !isShell(s.Adapter) {
		r.Files, r.Commits = w.files, w.commits
	}

	if s.Err != nil {
		r.Err = s.Err.Error()
	}

	if n := m.news[s.ID]; n.since.Equal(s.Since) {
		r.News = n.event
	}

	for _, q := range s.Queue {
		r.Queue = append(r.Queue, remote.Message{Text: q.Text, Sum: sum(q), From: cmp.Or(q.ReplyTo, q.Sender)})
	}

	if s.Status == agent.NeedsInput {
		r.Question = s.Question
		if s.Term != nil {
			if menu, ok := agent.ReadMenu(s.Term.String()); ok {
				r.Prompt, r.Choices = menu.Prompt, menu.Choices
			}
		}
	}

	return r
}

// sum stands for a queued message, of which a PC may have seen only a part.
func sum(q session.Message) string {
	data, _ := json.Marshal(q) //nolint:errchkjson // it always encodes

	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// asked does what the PC connected asked for, and tells it what came of it. One
// that another PC took the place of since is not listened to.
func (m *Model) asked(a *remote.Ask) tea.Cmd {
	if !a.Begin() {
		return nil
	}

	defer m.inform()

	switch a.Kind {
	case remote.ActCreate:
		return m.create(a)
	case remote.ActComplete:
		if _, cut := remote.Show(a.Text, remote.MaxPath); cut {
			a.Reply(remote.Result{Err: errors.New("the path is too long")})
			return nil
		}

		base := m.dir

		return func() tea.Msg {
			text, matches := completeDir(base, a.Text)
			a.Reply(remote.Result{Text: text, Matches: matches})

			return nil
		}
	default:
	}

	s, i := m.byID(a.Session)
	if s == nil {
		a.Reply(remote.Result{Err: errClosed})
		return nil
	}

	if a.Kind == remote.ActClose {
		return m.closeAsked(a, s, i)
	}

	cmd, err := m.act(s, a.Action)
	a.Reply(remote.Result{Err: err})

	return cmd
}

// act does an action on a session that stays.
func (m *Model) act(s *session.Session, a remote.Action) (tea.Cmd, error) {
	switch a.Kind {
	case remote.ActSend, remote.ActQueue, remote.ActChange:
		if strings.TrimSpace(a.Text) == "" {
			return nil, errors.New("the message is empty")
		}
	default:
	}

	// The user is at the terminal of a PC: the history says so.
	const src = session.FromTUI

	switch a.Kind {
	case remote.ActSend:
		return m.sendNow(s, a.Text, src)
	case remote.ActQueue:
		return m.enqueueFrom(s, session.Message{Text: a.Text}, src), nil
	case remote.ActNext, remote.ActChange, remote.ActRemove, remote.ActMove:
		return m.actQueued(s, a)
	case remote.ActPause, remote.ActResume:
		s.Paused = a.Kind == remote.ActPause

		m.save()

		return m.trySend(s), nil
	case remote.ActAnswer:
		seen := func(label string) bool { return remote.Label(label) == a.Text }
		return nil, m.pick(s, a.Index, seen, src)
	case remote.ActInterrupt:
		return nil, m.interrupt(s, src)
	case remote.ActRestart:
		return m.startAgain(s, a.Fresh)
	case remote.ActRename:
		if a.Name == "" {
			return nil, errors.New("the name is empty")
		}

		m.rename(s, a.Name)
	case remote.ActDescribe:
		_, long := remote.Show(a.Text, remote.MaxDescription)
		if _, cut := remote.Show(s.Description, remote.MaxDescription); cut || long {
			return nil, errors.New("the description is too long to be changed from a PC")
		}

		s.Description = strings.TrimSpace(a.Text)

		m.save()
	case remote.ActGroup:
		m.setGroup(s.ID, a.Name)
	case remote.ActSeen:
		// What came since is not what they saw.
		if s.Since.Equal(a.Since) {
			s.Unseen = false
		}
	default:
		return nil, errors.New("the server does not know how to do that")
	}

	return nil, nil
}

// actQueued does an action on a queued message: the one the PC saw.
func (m *Model) actQueued(s *session.Session, a remote.Action) (tea.Cmd, error) {
	same := func(q session.Message) bool { return sum(q) == a.Sum }
	if a.Kind == remote.ActRemove {
		return nil, m.unqueue(s, a.Index, same, session.FromTUI)
	}

	i, err := queued(s, a.Index, same)
	if err != nil {
		return nil, err
	}

	switch a.Kind {
	case remote.ActNext:
		if i > 0 {
			return nil, errors.New("this message is not the first of the queue any more")
		}

		if s.Term == nil || s.Status == agent.Exited {
			return nil, errors.New("the agent is not running: the message stays in the queue")
		}

		if err = atMenu(s); err != nil {
			return nil, err
		}

		return m.giveNext(s)
	case remote.ActChange:
		if _, cut := remote.Show(s.Queue[i].Text, remote.MaxMessage); cut {
			return nil, errors.New("this message is too long to be changed from a PC")
		}

		s.Queue[i].Text = a.Text
	default:
		delta := -1
		if a.Down {
			delta = 1
		}

		if s.MoveQueued(i, delta) == i {
			return nil, errors.New("this message cannot go further")
		}
	}

	m.save()

	return nil, nil
}

// closeAsked closes a session, unless its queue has more messages than the user
// agreed to drop. Its worktree stays, whatever is in it: a server offers nobody
// to remove it.
func (m *Model) closeAsked(a *remote.Ask, s *session.Session, i int) tea.Cmd {
	if n := len(s.Queue); n > a.Queued {
		a.Reply(remote.Result{Err: fmt.Errorf("%s now: look again before closing it", plural(n, "queued message"))})
		return nil
	}

	cmd, kept := m.closeSession(i), ""
	if _, err := os.Stat(s.Worktree); err == nil {
		kept = keptAt(s.Worktree, "")
	}

	a.Reply(remote.Result{Text: kept})

	return cmd
}

// create creates a session. Its worktree is made in the background: no other
// PC gets in until that is over and the session is there.
func (m *Model) create(a *remote.Ask) tea.Cmd {
	refused := func(err error) tea.Cmd {
		a.Reply(remote.Result{Err: err})
		return nil
	}

	// Its name is taken only once its worktree is there.
	if m.creating {
		return refused(errors.New("another session is being created: try again in a moment"))
	}

	ad := m.adapter(a.Agent)
	if ad == nil {
		return refused(fmt.Errorf("no agent %q is configured on the server", a.Agent))
	}

	dir, err := resolveDir(m.dir, a.Dir)
	if err != nil {
		return refused(err)
	}

	if !a.Worktree {
		return m.created(treeMsg{a, ad, cmp.Or(a.Name, m.newName(ad, nil)), newTree{dir: dir}})
	}

	if ad.Name() == config.Shell {
		return refused(errors.New("a shell gets no worktree of its own"))
	}

	base := m.cfg.WorktreeDir
	name := cmp.Or(a.Name, m.newName(ad, func(name string) bool { return worktreeFree(base, name, dir) }))

	m.creating = true

	// shortcut: a server stopped meanwhile leaves the worktree with no session,
	// and nobody is told; record it first if that ever matters.
	return func() tea.Msg { return treeMsg{a, ad, name, makeTree(base, name, dir)} }
}

// created opens the session a PC asked for, now that its directory is there.
func (m *Model) created(msg treeMsg) tea.Cmd {
	defer m.inform()

	m.creating = false

	if msg.tree.err != nil {
		msg.ask.Reply(remote.Result{Err: fmt.Errorf("no worktree could be made: %w", msg.tree.err)})
		return nil
	}

	warning := cmp.Or(msg.tree.problem, m.mixed(msg.adapter, msg.tree.dir))

	m.newGroup = msg.ask.Group

	s, cmd := m.openSession(msg.adapter, msg.name, msg.tree, nil)
	if s.Err != nil {
		warning = s.Name + " was created, but its agent could not start: " + s.Err.Error()
	}

	msg.ask.Reply(remote.Result{ID: s.ID, Text: warning})

	return cmd
}
