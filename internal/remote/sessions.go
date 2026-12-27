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

package remote

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
)

// What a snapshot holds at most, so that a session always fits in a frame:
// a longer text is cut.
const (
	// MaxMessage and MaxDescription are the bytes shown of a queued message and
	// of a description. A longer one cannot be changed from a PC, which would
	// lose what it does not see.
	MaxMessage     = 4 << 10
	MaxDescription = 8 << 10
	// MaxPath is the bytes of a path, or of what a reply says.
	MaxPath = 4 << 10
	// MaxNote is the bytes shown of a review note, as MaxMessage, and MaxQuote
	// the lines a new one quotes at most.
	MaxNote  = 2 << 10
	MaxQuote = 21

	maxQuoted = 1 << 10 // bytes of a line quoted
	// maxNotes is the bytes the notes of a session take at most in a frame, more
	// than the largest one. The notes after those are only counted.
	maxNotes = 48 << 10

	maxText     = 2 << 10 // bytes of a question, or of what a tool does
	maxShown    = 20      // queued messages of a session
	maxChoices  = 99
	maxLimits   = 16
	maxAgents   = 32
	maxMatches  = 256
	maxSessions = 1000
	// maxState is where a frame stops taking sessions: the next has the rest.
	maxState = 128 << 10
	// maxAsked is how many actions may wait for the server at once.
	maxAsked = 64
)

// Snapshot is what a PC knows of a server: its sessions, in their order, and
// what a new one can be. Paths start with "~" in the home directory there.
type Snapshot struct {
	// Dir is the directory the server was started on.
	Dir string `json:"dir"`
	// Agents names the agents configured there, and Default the one to offer.
	Agents   []string  `json:"agents"`
	Default  string    `json:"default"`
	Sessions []Session `json:"-"`
	// Offline says this is how things were when the server was last heard.
	Offline bool `json:"-"`
}

// Session is a session of a server, as session.Session has it.
type Session struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"desc,omitempty"`
	// DescriptionCut says the description goes on after what is here.
	DescriptionCut bool   `json:"desc_cut,omitempty"`
	Group          string `json:"group,omitempty"`
	Agent          string `json:"agent"`
	Dir            string `json:"dir"`
	Worktree       string `json:"worktree,omitempty"`
	Port           int    `json:"port,omitempty"`
	// Base is the commit its changes are counted from, and Mention what its
	// agent wants before the path of a file at its prompt.
	Base    string `json:"base,omitempty"`
	Mention string `json:"mention,omitempty"`

	Status agent.Status `json:"status"`
	Since  time.Time    `json:"since"`
	// Unseen marks news since the agent was started: nobody looks at a server.
	Unseen  bool `json:"unseen,omitempty"`
	Stalled bool `json:"stalled,omitempty"`
	// Err is why the agent could not be started, if it could not.
	Err string `json:"err,omitempty"`
	// News is what the user is to be told of the status that began at Since, as
	// notify_on names it, and Brief says the agent ended as soon as it started.
	News  string `json:"news,omitempty"`
	Brief bool   `json:"brief,omitempty"`
	// Reports says the agent reports its status: without it the status is a
	// guess, and the queue goes out by hand only.
	Reports bool `json:"reports,omitempty"`
	// Resumes says a restart goes on with a conversation, unless told not to.
	Resumes bool `json:"resumes,omitempty"`

	// Queue is the first messages of the queue, and Queued how many it has.
	Queue  []Message `json:"queue,omitempty"`
	Queued int       `json:"queued,omitempty"`
	Paused bool      `json:"paused,omitempty"`

	// Prompt and Choices are the menu on the screen of an agent that needs
	// input; Question and Tool are what it tells itself.
	Question string     `json:"question,omitempty"`
	Prompt   string     `json:"prompt,omitempty"`
	Choices  []string   `json:"choices,omitempty"`
	Tool     agent.Tool `json:"tool,omitzero"`

	// Last is the line of the board that tells best what the session is about.
	Last  string       `json:"last,omitempty"`
	Usage *agent.Usage `json:"usage,omitempty"`

	// Lane is the column of the board; Branch, Files and Commits are the work
	// done, and Notes how many review notes wait.
	Lane    session.Lane `json:"lane"`
	Branch  string       `json:"branch,omitempty"`
	Files   int          `json:"files,omitempty"`
	Commits int          `json:"commits,omitempty"`
	Notes   int          `json:"notes,omitempty"`
	// Noted is the first notes, as many as fit: the others show once these are
	// sent or deleted.
	Noted []Note `json:"noted,omitempty"`
}

// Note is a review note, without the lines it quotes.
type Note struct {
	Path    string `json:"path"`
	From    int    `json:"from"`
	To      int    `json:"to"`
	Removed bool   `json:"removed,omitempty"`
	Text    string `json:"text"`
	Cut     bool   `json:"cut,omitempty"` // it goes on after Text
	// Sum stands for the whole note: an action on it gives it back.
	Sum string `json:"sum"`
}

// Tree is a worktree on a server, as it was when it was looked at.
type Tree struct {
	// Path names it: an action gives it back.
	Path string `json:"path"`
	// User is a session that works there, by name and ID, and Kept why it must be
	// kept. It can go when both are empty.
	User   string `json:"user,omitempty"`
	UserID string `json:"user_id,omitempty"`
	Kept   string `json:"kept,omitempty"`
	// Lost says that what keeps it is work that would go with it, which Sum
	// stands for: only that work is given up with it.
	Lost bool   `json:"lost,omitempty"`
	Sum  string `json:"sum,omitempty"`
}

func (t *Tree) tidy() {
	t.Path = tidyPath(t.Path)
	t.User, t.UserID, t.Sum = clean(t.User), clean(t.UserID), clean(t.Sum)
	t.Kept, _ = Show(t.Kept, MaxPath)
	t.Kept = strings.ReplaceAll(t.Kept, "\n", " ")
}

// NotesFit reports whether a snapshot shows all of these notes.
func NotesFit(notes []Note) bool { return len(tidyNotes(notes)) == len(notes) }

func tidyNotes(notes []Note) []Note {
	var out []Note

	size := 0

	for _, n := range notes {
		text, cut := Show(n.Text, MaxNote)

		n.Path, n.Text, n.Cut, n.Sum = tidyPath(n.Path), text, n.Cut || cut, clean(n.Sum)

		data, _ := json.Marshal(n) //nolint:errchkjson // it always encodes
		if size += len(data); size > maxNotes {
			break
		}

		out = append(out, n)
	}

	return out
}

// tidyNote returns a new note with what it quotes cleaned, and cut to size. Both
// sides do it, and doing it again changes nothing.
func tidyNote(n *session.Note) *session.Note {
	if n == nil {
		return nil
	}

	out := *n
	out.Quote = nil

	for _, line := range n.Quote[:min(len(n.Quote), MaxQuote)] {
		// The tabs of code stay.
		parts := strings.Split(line[:min(len(line), maxQuoted)], "\t")
		for i, p := range parts {
			p, _ = Show(p, maxQuoted)
			parts[i] = strings.ReplaceAll(p, "\n", " ")
		}

		out.Quote = append(out.Quote, strings.Join(parts, "\t"))
	}

	return &out
}

// Message is a queued message.
type Message struct {
	Text string `json:"text"`
	Cut  bool   `json:"cut,omitempty"` // it goes on after Text
	// Sum stands for the whole message: an action on it gives it back.
	Sum string `json:"sum"`
	// From is the ID of the session it is from, if one sent it.
	From string `json:"from,omitempty"`
}

// tidy makes a session fit to send and to show: cleaned, and cut to size. Both
// sides do it, and doing it again changes nothing.
func (s *Session) tidy() {
	for _, line := range []*string{
		&s.Name, &s.Group, &s.Agent, &s.Err, &s.News, &s.Prompt, &s.Tool.Name, &s.Branch, &s.Last, &s.Mention,
	} {
		*line = clean(*line)
	}

	if !isHash(s.Base) {
		s.Base = ""
	}

	s.Dir, _ = Show(s.Dir, MaxPath)
	s.Worktree, _ = Show(s.Worktree, MaxPath)
	s.Question, _ = Show(s.Question, maxText)
	s.Tool.Detail, _ = Show(s.Tool.Detail, maxText)

	var cut bool

	s.Description, cut = Show(s.Description, MaxDescription)
	s.DescriptionCut = s.DescriptionCut || cut

	// New slices: those of the caller are not changed.
	s.Queue = slices.Clone(s.Queue[:min(len(s.Queue), maxShown)])
	for i := range s.Queue {
		q := &s.Queue[i]
		q.Text, cut = Show(q.Text, MaxMessage)
		q.Cut = q.Cut || cut
		q.Sum, q.From = clean(q.Sum), clean(q.From)
	}

	s.Noted = tidyNotes(s.Noted)
	s.Choices = cleanAll(s.Choices, maxChoices)

	if s.Usage != nil {
		u := *s.Usage
		u.Model, u.Effort = clean(u.Model), clean(u.Effort)

		u.Limits = slices.Clone(u.Limits[:min(len(u.Limits), maxLimits)])
		for i := range u.Limits {
			u.Limits[i].Label = clean(u.Limits[i].Label)
		}

		s.Usage = &u
	}
}

// tidy is Session.tidy for what a snapshot has besides its sessions.
func (s *Snapshot) tidy() {
	s.Dir, _ = Show(s.Dir, MaxPath)
	s.Default, s.Agents = clean(s.Default), cleanAll(s.Agents, maxAgents)
}

func cleanAll(all []string, most int) []string {
	out := make([]string, 0, min(len(all), most))
	for _, s := range all[:min(len(all), most)] {
		out = append(out, clean(s))
	}

	return out
}

// Label is a line of text, as the choice of a menu, as a snapshot has it.
func Label(s string) string { return clean(s) }

// Show makes a text fit to show: no control characters but the ends of its
// lines, and at most limit bytes. It reports whether it was cut.
func Show(text string, limit int) (string, bool) {
	// Not all of a huge text is looked at.
	const slack = 4

	cut := len(text) > slack*limit
	if cut {
		text = text[:slack*limit]
	}

	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || unicode.IsPrint(r):
			return r
		case r != '\r' && unicode.IsSpace(r):
			return ' '
		}

		return -1
	}, ansi.Strip(strings.ToValidUTF8(text, "")))

	if len(text) > limit {
		text, cut = strings.ToValidUTF8(text[:limit], ""), true
	}

	return text, cut
}

// stateMsg brings a PC from what it was last sent to what is there now.
type stateMsg struct {
	Snapshot

	// Changed are the sessions that are new or changed. With More others
	// follow, and Order, all of the sessions, comes with the last of them.
	Changed map[string]json.RawMessage `json:"changed,omitempty"`
	Order   []string                   `json:"order,omitempty"`
	More    bool                       `json:"more,omitempty"`
}

// Kind is what an action does.
type Kind string

// The actions, with the fields of Action each takes besides Session.
const (
	ActCreate    Kind = "create"    // Agent, Dir, Name ("" for a free one), Group, Worktree; no Session
	ActComplete  Kind = "complete"  // Text, a directory typed in part; no Session
	ActCheck     Kind = "check"     // Agent, Dir, before ActCreate; no Session
	ActClose     Kind = "close"     // Queued: how many messages the user agreed to drop
	ActRestart   Kind = "restart"   // Fresh: without the conversation it had
	ActSend      Kind = "send"      // Text
	ActQueue     Kind = "queue"     // Text
	ActNext      Kind = "next"      // Sum: gives the first message to the agent now
	ActChange    Kind = "change"    // Index, Sum, Text
	ActRemove    Kind = "remove"    // Index, Sum
	ActMove      Kind = "move"      // Index, Sum, Down
	ActPause     Kind = "pause"     // the queue
	ActResume    Kind = "resume"    // the queue
	ActAnswer    Kind = "answer"    // Index, Text: a choice, as the snapshot has it
	ActInterrupt Kind = "interrupt" //
	ActRename    Kind = "rename"    // Name
	ActDescribe  Kind = "describe"  // Text
	ActGroup     Kind = "group"     // Name, "" for none
	ActSeen      Kind = "seen"      // Since: the user saw what is new since then

	ActNote      Kind = "note"       // Text, and Note for a new one or the Sum of the one to change
	ActUnnote    Kind = "unnote"     // Sum: deletes a note
	ActSendNotes Kind = "send_notes" // Sums, and Queue: not now, but when the turn ends
	ActRebase    Kind = "rebase"     // counts the changes from the last commit
	// ActUntree removes the worktree Dir, as a Tree names it, of the repository of
	// the session, or the one a closed session had. Sum is that of the work the
	// user agreed to lose, if any. A Tree in the result says why it was kept.
	ActUntree Kind = "untree"
)

// Action is what the user of a PC asks of a server. An answer names the choice
// they saw, and what is done to a queued message names that one.
type Action struct {
	Kind    Kind   `json:"kind"`
	Session string `json:"session,omitempty"`

	Agent string `json:"agent,omitempty"`
	Dir   string `json:"dir,omitempty"`
	Name  string `json:"name,omitempty"`
	Text  string `json:"text,omitempty"`
	Group string `json:"group,omitempty"`

	Since time.Time `json:"since,omitzero"`

	Index  int    `json:"index,omitempty"`
	Sum    string `json:"sum,omitempty"`
	Queued int    `json:"queued,omitempty"`

	Note  *session.Note `json:"note,omitempty"`
	Sums  []string      `json:"sums,omitempty"`
	Queue bool          `json:"queue,omitempty"`

	Worktree bool `json:"worktree,omitempty"`
	Fresh    bool `json:"fresh,omitempty"`
	Down     bool `json:"down,omitempty"`
}

type askMsg struct {
	Action

	N uint32 `json:"n"`
}

// Result is what came of an action.
type Result struct {
	// Err is why it was not done, or ErrUnknown.
	Err error `json:"-"`
	// ID is that of the session created.
	ID string `json:"id,omitempty"`
	// Text is what the user should know though it was done, or for ActComplete
	// the directory as far as it is known, with Matches when it is not one. For
	// ActCheck it names the session that works there already, if any.
	Text    string   `json:"text,omitempty"`
	Matches []string `json:"matches,omitempty"`
	// Tree is a worktree that is still there, for the user to say what becomes
	// of it: that of a session closed, or one that was not removed.
	Tree *Tree `json:"tree,omitempty"`
}

type replyMsg struct {
	Result

	N uint32 `json:"n"`
	// Refused is the text of Err.
	Refused string `json:"refused,omitempty"`
}

func (r *Result) tidy() {
	r.ID = clean(r.ID)
	r.Text, _ = Show(r.Text, MaxPath)
	r.Matches = cleanAll(r.Matches, maxMatches)

	if r.Tree != nil {
		t := *r.Tree
		t.tidy()
		r.Tree = &t
	}
}

var (
	// ErrOffline is what an action gets that was not sent.
	ErrOffline = errors.New("the server is offline: nothing was done")
	// ErrUnknown is what an action gets whose answer never came. It is not to be
	// sent again before the user has looked.
	ErrUnknown = errors.New("the connection was lost before the answer: it is not known whether it was done")

	errState = errors.New("the server sent sessions that make no sense")
)

// Ask is an action a PC sent. It is done between Begin and Reply.
type Ask struct {
	Action

	// Who names the PC that asks, for the log.
	Who []any

	s *Server
	p *peer
	n uint32
}

// Asked gives the actions of the PC connected.
func (s *Server) Asked() <-chan *Ask { return s.asked }

// Done is closed once the server is.
func (s *Server) Done() <-chan struct{} { return s.stop }

// ask hands an action over, with s.mu held. It never waits.
func (s *Server) ask(p *peer, msg askMsg) {
	msg.Name, msg.Group, msg.Note = clean(msg.Name), clean(msg.Group), tidyNote(msg.Note)
	a := &Ask{Action: msg.Action, Who: s.hi.who(), s: s, p: p, n: msg.N}

	select {
	case s.asked <- a:
	default:
		a.answer(Result{Err: errors.New("the server is behind with what it was asked: try again")})
	}
}

// Begin reports whether the action may be done: whether the PC that asked is
// still the one connected. If so, no other PC gets in before Reply, which must
// follow: see take.
func (a *Ask) Begin() bool {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()

	if a.s.client != a.p {
		return false
	}

	a.s.begun++

	return true
}

// Reply ends what Begin began, and tells the PC what came of it if it is still
// there.
func (a *Ask) Reply(r Result) {
	a.answer(r)

	a.s.mu.Lock()
	defer a.s.mu.Unlock()

	a.s.begun--
	a.s.idle.Broadcast()
}

func (a *Ask) answer(r Result) {
	r.tidy()
	msg := replyMsg{N: a.n, Result: r}

	if r.Err != nil {
		if msg.Refused, _ = Show(r.Err.Error(), MaxPath); msg.Refused == "" {
			msg.Refused = "the server refused"
		}
	}

	data, _ := json.Marshal(msg) //nolint:errchkjson // it always encodes
	a.p.frame(frameReply, data)
}

// Publish gives the PC connected, if one is, what the sessions are now. It never
// waits: a PC that is behind skips to the newest.
func (s *Server) Publish(snap Snapshot) {
	// shortcut: a PC sees the first 1000 sessions; send their order in parts
	// if a server ever runs more.
	all := snap.Sessions[:min(len(snap.Sessions), maxSessions)]
	snap.tidy()
	msg := &stateMsg{Snapshot: snap, Order: make([]string, 0, len(all)), Changed: map[string]json.RawMessage{}}

	for _, one := range all {
		one.tidy()

		msg.Order = append(msg.Order, one.ID)
		msg.Changed[one.ID], _ = json.Marshal(one) //nolint:errchkjson // an agent's numbers come from JSON
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.client != nil {
		s.state = msg
		s.poke()
	}
}

// sendState sends the PC the sessions that changed since it was last sent any,
// with s.mu held. While too much is on its way it does nothing, as send.
func (s *Server) sendState() {
	if s.client == nil || s.state == nil || s.behind() {
		return
	}

	msg := stateMsg{Snapshot: s.state.Snapshot, Changed: map[string]json.RawMessage{}}
	size := 0

	for _, id := range s.state.Order {
		data := s.state.Changed[id]
		if string(data) == string(s.sent[id]) {
			continue
		}

		if size > maxState {
			// The last part follows, even if what is left changes back.
			msg.More, s.sentOrder = true, nil
			break
		}

		size += len(data)
		msg.Changed[id], s.sent[id] = data, data
	}

	if !msg.More {
		if len(msg.Changed) == 0 && s.sentOrder != nil && slices.Equal(s.sentOrder, s.state.Order) {
			return
		}

		msg.Order, s.sentOrder = s.state.Order, s.state.Order
		for id := range s.sent {
			if _, there := s.state.Changed[id]; !there {
				delete(s.sent, id)
			}
		}
	}

	data, _ := json.Marshal(msg) //nolint:errchkjson // it always encodes
	s.unacked = append(s.unacked, len(data))
	s.client.frame(frameState, data)

	if msg.More {
		s.poke()
	}
}

// Snapshot returns what is known of the server. Its slices are shared: they are
// not to be changed.
func (l *Link) Snapshot() Snapshot {
	l.mu.Lock()
	defer l.mu.Unlock()

	snap := l.snap
	snap.Offline = !l.fresh

	return snap
}

// Act sends an action to the server, and returns at once: what came of it is
// the one value the channel gets. Offline, and before the first snapshot of a
// connection, it is refused: the user does not see what it is for. It is never
// kept for later, nor sent twice. The snapshot that shows what it changed comes
// after the result: a session just created may not be in it yet.
func (l *Link) Act(a Action) <-chan Result {
	done := make(chan Result, 1)
	a.Note = tidyNote(a.Note)

	l.mu.Lock()
	defer l.mu.Unlock()

	data, _ := json.Marshal(askMsg{N: l.last + 1, Action: a}) //nolint:errchkjson // it always encodes

	switch {
	case !l.fresh:
		done <- Result{Err: ErrOffline}
	case len(data) > maxFrame:
		done <- Result{Err: errors.New("the text is too long to be sent: nothing was done")}
	case len(l.asked) >= maxAsked:
		done <- Result{Err: errors.New("too much waits for the server already: nothing was done")}
	default:
		l.last++
		l.asked[l.last] = done
		l.peer.frame(frameAsk, data)
	}

	return done
}

// replied passes on what came of an action.
func (l *Link) replied(payload []byte) error {
	var msg replyMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	done := l.asked[msg.N]
	if done == nil {
		return errState
	}

	delete(l.asked, msg.N)
	msg.tidy()

	if msg.Refused != "" {
		why, _ := Show(msg.Refused, MaxPath)
		msg.Err = errors.New(why)
	}

	done <- msg.Result

	return nil
}

// learn takes the sessions that changed on the server.
func (l *Link) learn(payload []byte) error {
	var msg stateMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	for id, data := range msg.Changed {
		var s Session
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}

		if id == "" || clean(id) != id || s.ID != id || s.Status < agent.Starting || s.Status > agent.Exited ||
			s.Lane < 0 || s.Lane >= session.Lanes || min(s.Queued, s.Files, s.Commits, s.Notes, s.Port) < 0 {
			return errState
		}

		s.tidy()
		l.known[id] = s
	}

	if len(l.known) > 2*maxSessions || len(msg.Order) > maxSessions {
		return errState
	}

	if !msg.More {
		snap := msg.Snapshot
		snap.tidy()

		known := make(map[string]Session, len(msg.Order))

		for _, id := range msg.Order {
			s, there := l.known[id]
			if !there {
				return errState
			}

			known[id] = s
			snap.Sessions = append(snap.Sessions, s)
		}

		l.snap, l.known, l.fresh = snap, known, true
		l.changed()
	}

	l.peer.frame(frameAck, nil)

	return nil
}
