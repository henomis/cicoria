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
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/git"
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

// askFor is how long what an action does away from Update is waited for: no other
// PC gets in meanwhile.
var askFor = 10 * time.Minute

// laterMsg goes on with an action in Update: end says what came of it, and is nil
// when it took too long.
type laterMsg struct {
	ask *remote.Ask
	end func() remote.Result
}

// later does the part of an action that takes long. Work that is not over when ctx
// ends goes on, but must begin nothing more.
func later(a *remote.Ask, work func(ctx context.Context) func() remote.Result) tea.Cmd {
	return func() tea.Msg {
		ctx, stop := context.WithTimeout(context.Background(), askFor)
		defer stop()

		done := make(chan func() remote.Result, 1)

		go func() { done <- work(ctx) }()

		select {
		case end := <-done:
			return laterMsg{a, end}
		case <-ctx.Done():
			return laterMsg{ask: a}
		}
	}
}

// ended ends an action that took long.
func (m *Model) ended(msg laterMsg) {
	defer m.inform()
	defer m.doneFor(msg.ask)()

	if msg.ask.Kind == remote.ActUntree {
		m.treeing = false
	}

	if msg.end == nil {
		err := fmt.Errorf("it took more than %s and is not waited for: look at what is there", askFor)
		msg.ask.Reply(remote.Result{Err: err})

		return
	}

	msg.ask.Reply(msg.end())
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

	r.Noted = noted(s)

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

// noted is the notes of a session as a PC is told of them.
func noted(s *session.Session) []remote.Note {
	all := make([]remote.Note, 0, len(s.Notes))
	for _, n := range s.Notes {
		all = append(all, remote.Note{
			Path: n.Path, From: n.From, To: n.To, Removed: n.Removed, Text: n.Text, Sum: sum(n),
		})
	}

	return all
}

// sum stands for a queued message or a note, of which a PC may have seen only a
// part.
func sum(q any) string {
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
	defer m.doneFor(a)()

	s, i := m.byID(a.Session)
	m.logAt(slog.LevelDebug, "asked by the PC", s, "action", a.Kind)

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
	case remote.ActCheck:
		return m.check(a)
	case remote.ActUntree:
		return m.untree(a)
	default:
	}

	if s == nil {
		a.Reply(remote.Result{Err: errClosed})
		return nil
	}

	switch a.Kind {
	case remote.ActClose:
		return m.closeAsked(a, s, i)
	case remote.ActRebase:
		return m.rebaseAsked(a, s)
	case remote.ActSendNotes:
		cmd, said, err := m.sendNoted(s, a.Action)
		a.Reply(remote.Result{Text: said, Err: err})

		return cmd
	default:
	}

	cmd, err := m.act(s, a.Action)
	a.Reply(remote.Result{Err: err})

	return cmd
}

// act does an action on a session that stays.
func (m *Model) act(s *session.Session, a remote.Action) (tea.Cmd, error) {
	switch a.Kind {
	case remote.ActSend, remote.ActQueue, remote.ActChange, remote.ActNote:
		if strings.TrimSpace(a.Text) == "" {
			return nil, errors.New("the text is empty")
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
	case remote.ActNote, remote.ActUnnote:
		return nil, m.actNote(s, a)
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

// actNote writes, changes or deletes a note: the one the PC saw.
func (m *Model) actNote(s *session.Session, a remote.Action) error {
	text, long := remote.Show(a.Text, remote.MaxNote)
	if long {
		return errors.New("the note is too long")
	}

	was, notes := s.Notes, slices.Clone(s.Notes)

	if n := a.Note; a.Kind == remote.ActNote && a.Sum == "" {
		if n == nil || !remote.Inside(n.Path) || n.From < 1 || n.To < n.From {
			return errors.New("the note is on no line of a file")
		}

		note := *n
		note.Text = text
		notes = append(notes, note)
	} else {
		i := slices.IndexFunc(notes, func(n session.Note) bool { return sum(n) == a.Sum })
		if i < 0 {
			return errors.New("this note is not there any more: it may have been sent")
		}

		if a.Kind == remote.ActUnnote {
			s.Notes = slices.Delete(notes, i, i+1)

			m.save()

			return nil
		}

		if _, cut := remote.Show(notes[i].Text, remote.MaxNote); cut {
			return errors.New("this note is too long to be changed from a PC")
		}

		notes[i].Text = text
	}

	// Each note of a PC is one that it shows.
	if s.Notes = notes; !remote.NotesFit(noted(s)) {
		s.Notes = was
		return errors.New("there are too many notes: send or delete some first")
	}

	m.save()

	return nil
}

// sendNoted hands the notes the PC saw to the agent, and leaves the others.
func (m *Model) sendNoted(s *session.Session, a remote.Action) (cmd tea.Cmd, said string, err error) {
	seen := func(n session.Note) bool { return slices.Contains(a.Sums, sum(n)) }

	there := make([]string, 0, len(s.Notes))
	for _, n := range s.Notes {
		there = append(there, sum(n))
	}

	if len(a.Sums) == 0 || slices.ContainsFunc(a.Sums, func(one string) bool { return !slices.Contains(there, one) }) {
		return nil, "", errors.New("the notes are not those you saw any more: look again before sending them")
	}

	return m.giveNotes(s, seen, a.Queue)
}

// rebaseAsked has the changes of a session counted from its last commit.
func (m *Model) rebaseAsked(a *remote.Ask, s *session.Session) tea.Cmd {
	dir := s.Dir

	return later(a, func(context.Context) func() remote.Result {
		head, ok := git.Head(dir)

		return func() remote.Result {
			cur, _ := m.byID(a.Session)

			switch {
			case cur == nil:
				return remote.Result{Err: errClosed}
			case !ok:
				return remote.Result{Err: errNoCommit}
			}

			cur.Base = head

			m.save()

			return remote.Result{}
		}
	})
}

// closeAsked closes a session, unless its queue has more messages than the user
// agreed to drop. Its worktree stays: once the agent has ended the PC is told how
// it is, and may ask to remove it. See treeLeft and untree.
func (m *Model) closeAsked(a *remote.Ask, s *session.Session, i int) tea.Cmd {
	if n := len(s.Queue); n > a.Queued {
		a.Reply(remote.Result{Err: fmt.Errorf("%s now: look again before closing it", plural(n, "queued message"))})
		return nil
	}

	cmd := m.closeSession(i)

	if _, err := os.Stat(s.Worktree); err != nil {
		a.Reply(remote.Result{})
		return cmd
	}

	m.closing[s.ID], m.left[s.ID] = a, s.Worktree

	return cmd
}

// treeLeft tells the PC that closed a session how its worktree is, now that the
// agent has ended.
func (m *Model) treeLeft(a *remote.Ask) tea.Cmd {
	delete(m.closing, a.Session)

	path := m.left[a.Session]
	if w := m.workingIn(path); w != nil {
		a.Reply(remote.Result{Text: keptAt(path, w.Name+" works there")})
		return nil
	}

	return later(a, func(context.Context) func() remote.Result {
		t := treeNow(checkWorktree(path))
		return func() remote.Result { return remote.Result{Tree: &t} }
	})
}

// treeName is what a PC knows a worktree by, whichever links lead to it.
func treeName(path string) string {
	to, _ := realPath(path)
	return tilde(to)
}

// treeNow is a worktree that was looked at, as a PC is told of it.
func treeNow(w worktreeMsg) remote.Tree {
	t := remote.Tree{Path: treeName(w.path), Kept: w.kept, Lost: w.lost}
	if w.lost {
		var err error

		t.Sum, err = git.Unsaved(w.path)
		// All that would go is named, not only what was found first.
		if w.kept == notCommitted && !git.OnBranch(w.path) {
			t.Kept += ", and commits that are on no branch"
		}
		// Nobody can agree to lose what cannot be told: a shell there is offered.
		if err != nil {
			t.Lost = false
			t.Kept += ", and " + err.Error() + ": it can only be removed by hand"
		}
	}

	return t
}

// readTrees returns what lists the worktrees of the repository of a session.
func (m *Model) readTrees(s *session.Session) func(context.Context) remote.Answer {
	list := m.listWorktrees(s.Dir)

	return func(context.Context) remote.Answer {
		found := list()
		if found.err != nil {
			return remote.Answer{Problem: found.err.Error()}
		}

		var a remote.Answer

		for _, w := range found.list {
			t := treeNow(w.worktreeMsg)
			t.User, t.UserID = w.user, w.userID
			a.Trees = append(a.Trees, t)
		}

		return a
	}
}

// untree removes a worktree, when it still can go or loses only what the user
// agreed to. What the PC calls it is only compared with what git lists here.
func (m *Model) untree(a *remote.Ask) tea.Cmd {
	dir := m.left[a.Session]
	if s, _ := m.byID(a.Session); s != nil {
		dir = s.Dir
	}

	// No session is created meanwhile, which could work in it.
	if dir == "" || m.treeing {
		err := errTreeing
		if dir == "" {
			err = errors.New("the session of this worktree is gone: nothing was removed")
		}

		a.Reply(remote.Result{Err: err})

		return nil
	}

	m.treeing = true
	cfg, user := m.cfg, m.worksIn()

	return later(a, func(ctx context.Context) func() remote.Result {
		path, left, err := removeTree(ctx, cfg, dir, a.Action, user)

		return func() remote.Result {
			switch {
			case err != nil:
				m.logAt(slog.LevelWarn, "worktree not removed", nil, "dir", dir, "err", err)
			case left != nil:
				m.logAt(slog.LevelWarn, "worktree kept", nil, "dir", path, "why", left.Kept)
			default:
				delete(m.left, a.Session)
				m.done(removedMsg{path: path})
			}

			return remote.Result{Tree: left, Err: err}
		}
	})
}

// removeTree is the part of untree that takes long. It returns the worktree when
// it must be kept.
func removeTree(
	ctx context.Context, cfg config.Config, dir string, a remote.Action, user func(string) (name, id string),
) (path string, left *remote.Tree, err error) {
	paths, err := git.Worktrees(dir)
	if err != nil {
		return "", nil, err
	}

	main, _ := git.Main(dir)

	i := slices.IndexFunc(paths, func(p string) bool { return treeName(p) == a.Dir })
	if i < 0 {
		return "", nil, errors.New("this is no worktree of the repository: nothing was removed")
	}

	path = paths[i]
	if name, _ := user(path); name != "" {
		return "", nil, errors.New(keptAt(path, name+" works there"))
	}

	var now remote.Tree

	kept := func() bool {
		w := checkWorktree(path)
		if now = treeNow(w); w.lost && now.Sum != "" && now.Sum == a.Sum {
			// What removing it anyway does not help with.
			w = undeletable(path)
			now.Kept, now.Lost = w.kept, w.kept == ""
		}

		return now.Kept != ""
	}
	if kept() {
		return path, &now, nil
	}

	if ctx.Err() == nil {
		if why := teardown(cfg, path); why != "" {
			return path, &remote.Tree{Path: treeName(path), Kept: why}, nil
		}
	}

	// The teardown takes a while, and may leave something itself: that cannot be
	// told from what somebody else wrote meanwhile.
	if kept() {
		if now.Lost && cfg.Worktree(main).Teardown != nil {
			now.Kept += " (new since its teardown ran: if that leaves new files each time, have git ignore them)"
		}

		return path, &now, nil
	}

	switch {
	case ctx.Err() != nil:
		return path, nil, ctx.Err()
	case now.Lost:
		return path, nil, git.DiscardWorktree(path)
	}

	return path, nil, git.RemoveWorktree(path)
}

var (
	errTreeing  = errors.New("a worktree is being made or removed: try again in a moment")
	errNoCommit = errors.New("no commit to count from")
)

func errNoAgent(name string) error {
	return fmt.Errorf("no agent %q is configured on the server", name)
}

// check looks at the directory of a session a PC is about to ask for, as
// askWorktree does here: the PC asks the user.
func (m *Model) check(a *remote.Ask) tea.Cmd {
	ad := m.adapter(a.Agent)
	if ad == nil {
		a.Reply(remote.Result{Err: errNoAgent(a.Agent)})
		return nil
	}

	base, sharing := m.dir, m.sharing(ad)

	return later(a, func(context.Context) func() remote.Result {
		var other string

		dir, err := resolveDir(base, a.Dir)
		if err == nil {
			other, _ = sharing(dir)
		}

		return func() remote.Result { return remote.Result{Text: other, Err: err} }
	})
}

// create creates a session. Its worktree is made in the background: no other
// PC gets in until that is over and the session is there.
func (m *Model) create(a *remote.Ask) tea.Cmd {
	refused := func(err error) tea.Cmd {
		a.Reply(remote.Result{Err: err})
		return nil
	}

	// Its name is taken only once its worktree is there.
	if m.treeing {
		return refused(errTreeing)
	}

	ad := m.adapter(a.Agent)
	if ad == nil {
		return refused(errNoAgent(a.Agent))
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

	m.treeing = true

	// shortcut: a server stopped meanwhile leaves the worktree with no session,
	// and nobody is told; record it first if that ever matters.
	return func() tea.Msg { return treeMsg{a, ad, name, makeTree(base, name, dir)} }
}

// created opens the session a PC asked for, now that its directory is there.
func (m *Model) created(msg treeMsg) tea.Cmd {
	defer m.inform()
	defer m.doneFor(msg.ask)()

	m.treeing = false

	if msg.tree.err != nil {
		m.logAt(slog.LevelWarn, "no worktree could be made", nil, "err", msg.tree.err)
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
