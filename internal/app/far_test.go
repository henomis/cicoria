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
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/term"
	"github.com/henomis/cicoria/internal/ui"
)

// box is a server as the PC hears it: what is written to a file.
type box struct {
	t    *testing.T
	m    *Model
	path string
}

// newBox gives a model with one local session a link to a server.
func newBox(t *testing.T) (*box, *session.Session) {
	t.Helper()

	m, s := historyModel(t)
	b := &box{t, m, filepath.Join(t.TempDir(), "said")}
	m.width, m.height, m.closed, m.trees = 150, 40, map[string]bool{}, map[string]*ui.Tree{}

	b.write([]byte(`{"v":1,"ok":true}` + "\n"))

	m.cfg.Remotes = []config.RemoteConfig{{
		Name:    "box",
		Command: []string{"sh", "-c", `tail -c +1 -f "$0" & cat >"$0.in"; kill $!`, b.path},
	}}
	m.openLinks()
	t.Cleanup(m.links[0].Close)

	return b, s
}

func (b *box) write(data []byte) {
	b.t.Helper()

	f, err := os.OpenFile(b.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.Write(data)
	}

	if err != nil {
		b.t.Fatal(err)
	}

	_ = f.Close()
}

// say has the server send its sessions, and the model take them.
func (b *box) say(sessions ...remote.Session) {
	b.t.Helper()

	order, changed := make([]string, 0, len(sessions)), map[string]remote.Session{}
	for _, s := range sessions {
		order, changed[s.ID] = append(order, s.ID), s
	}

	const frameState = 10

	data, err := json.Marshal(map[string]any{"dir": "~", "agents": []string{"claude"}, "order": order, "changed": changed})
	if err != nil {
		b.t.Fatal(err)
	}

	b.write(keep.AppendFrame(nil, frameState, data))

	l := b.m.links[0]
	b.until("the sessions", func() bool {
		snap := l.Snapshot()

		return !snap.Offline && slices.EqualFunc(snap.Sessions, sessions, func(x, y remote.Session) bool {
			return x.ID == y.ID && x.Name == y.Name && x.Since.Equal(y.Since) && len(x.Queue) == len(y.Queue)
		})
	})

	b.m.mirror(l)
}

func (b *box) until(what string, ok func() bool) {
	b.t.Helper()

	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			b.t.Fatalf("never came: %s", what)
		}
	}
}

// heard waits until the PC sent want to the server.
func (b *box) heard(want string) {
	b.t.Helper()
	b.until(want, func() bool {
		data, _ := os.ReadFile(b.path + ".in")
		return strings.Contains(string(data), want)
	})
}

func names(m *Model) string {
	all := make([]string, 0, len(m.sessions))
	for _, s := range m.sessions {
		all = append(all, s.Name)
	}

	return strings.Join(all, " ")
}

// The sessions of a server come after those of this PC, in groups of their own,
// and the one on screen stays there. They are not saved, nor in the history.
func TestMirror(t *testing.T) {
	b, local := newBox(t)
	m := b.m
	t0 := time.Now().Add(-time.Hour)

	if rows := m.sessionRows(); len(rows) != 2 || !strings.Contains(m.groupRow(rows[1].group, 30, false), "box") {
		t.Errorf("before it is heard the panel has %+v", rows)
	}

	one := remote.Session{ID: "1", Name: "one", Agent: "claude", Dir: "~/a", Status: agent.Idle, Since: t0, Reports: true}
	two := remote.Session{ID: "2", Name: "two", Agent: "claude", Dir: "/a", Status: agent.Idle, Since: t0, Group: "g"}
	b.say(one, two)

	if got := names(m); got != "api one two" || m.current() != local {
		t.Fatalf("the sessions are %q, on screen %q", got, m.current().Name)
	}

	// A group of the same name here, and a new session, stay apart.
	other := session.New("s2", "other", m.dir, agent.NewClaude(nil))
	other.Group = "g"
	m.place(other)

	if got := names(m); got != "api other one two" || len(m.sessionRows()) != 7 {
		t.Errorf("the sessions are %q in %d rows", got, len(m.sessionRows()))
	}

	m.moveGroup("g", true)

	if got := names(m); got != "api other one two" {
		t.Errorf("a group went past a server: %q", got)
	}

	m.switchTo(3)

	if m.current().Dir != "box:/a" || m.home() != m.dir {
		t.Errorf("its directory is %q, and home %q", m.current().Dir, m.home())
	}

	m.save()

	st, err := session.LoadState(session.StatePath(m.dir))
	if err != nil || len(st.Sessions) != 2 || len(st.Closed) != 0 {
		t.Errorf("saved %+v, %v", st, err)
	}

	for _, e := range m.history.Events() {
		if strings.HasPrefix(e.S, "box/") {
			t.Errorf("in the history: %+v", e)
		}
	}

	// The one on screen moves, then goes.
	b.say(two, one)

	if m.current().Name != "two" || names(m) != "api other two one" {
		t.Errorf("on screen %q of %q", m.current().Name, names(m))
	}

	b.say(one)

	if names(m) != "api other one" || len(m.far) != 1 || m.current() == nil {
		t.Errorf("left are %q", names(m))
	}

	m.links[0].Close()
	m.mirror(m.links[0])

	last := m.sessions[2]
	if last.Name != "one" || !m.cutOff(last) || !strings.Contains(m.groupRow(last.Group, 30, false), offline) {
		t.Errorf("offline it says %q", m.message)
	}

	m.active = 2
	last.Status = agent.Working
	m.message = ""
	m.send(tea.KeyPressMsg{Code: 'x', Text: "x"})

	if m.message != "box is offline: nothing was sent" {
		t.Errorf("typing says %q", m.message)
	}

	if m.askQuit(); m.confirm != nil {
		t.Errorf("quitting asks %q", m.confirm.question)
	}
}

// The user is told what is new, once, and the server what they saw.
func TestFarNews(t *testing.T) {
	b, _ := newBox(t)
	m := b.m
	m.cfg.NotifyOn = []string{config.EventNeedsInput, config.EventDone}
	t0 := time.Now().Add(-time.Hour).UTC()

	s := remote.Session{
		ID: "1", Name: "one", Agent: "claude", Reports: true, Since: t0, Unseen: true,
		Status: agent.NeedsInput, News: config.EventNeedsInput,
	}

	b.say(s)

	if !m.sessions[1].Unseen {
		t.Error("what nobody looked at is seen")
	}

	fresh := session.New("box/2", "", "", nil)
	fresh.Remote, m.far[fresh] = "box", &far{}

	if got := m.heard(fresh, s, false); got != "" {
		t.Errorf("old news is told: %q", got)
	}

	f := m.far[m.sessions[1]]
	next := s
	next.Since = t0.Add(time.Minute)

	if got := m.heard(m.sessions[1], next, false); got != config.EventNeedsInput {
		t.Errorf("news is not told: %q", got)
	}

	other := next
	other.Since, other.Unseen = t0.Add(90*time.Second), false

	if got := m.heard(m.sessions[1], other, false); got != "" {
		t.Errorf("what was seen on another PC is told: %q", got)
	}

	m.heard(m.sessions[1], next, false)

	if got := m.heard(m.sessions[1], next, true) + m.heard(m.sessions[1], next, false); got != "" {
		t.Errorf("a reconnect tells again: %q", got)
	}

	// Looked at, it is seen here and there; later news is not.
	m.sessions[1].Unseen = true
	m.switchTo(1)

	if m.sessions[1].Unseen || !f.told {
		t.Error("it is not seen")
	}

	b.heard(`"kind":"seen"`)
	m.switchTo(0)

	next.Since = t0.Add(2 * time.Minute)
	b.say(next)

	if !m.sessions[1].Unseen {
		t.Error("what came later counts as seen")
	}

	m.switchTo(1)

	next.Since = t0.Add(3 * time.Minute)
	b.say(next)

	if m.sessions[1].Unseen {
		t.Error("what comes while it is on screen is not seen")
	}
}

// What needs the files of a session does nothing for one of a server, though
// its directory is one here too.
func TestFarFilesLeftAlone(t *testing.T) {
	b, local := newBox(t)
	m := b.m

	if out, err := exec.Command("git", "init", "-q", m.dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	b.say(remote.Session{
		ID: "1", Name: "one", Agent: "claude", Dir: m.dir, Worktree: m.dir, Port: 4000, Reports: true, Since: time.Now(),
	})
	m.switchTo(1)

	far := m.current()

	for _, key := range []string{"C", "!"} {
		m.message = ""

		cmd := m.runPrefix(tea.KeyPressMsg{Code: rune(key[0]), Text: key})
		if cmd != nil || m.message != "one is on box: this does not work on a server" || m.prompt != nil || m.mode != modeWorkspace {
			t.Errorf("%s: says %q, command %v", key, m.message, cmd != nil)
		}
	}

	for name, cmd := range map[string]tea.Cmd{"edit": m.edit("a"), "view": m.open("a")} {
		if cmd != nil {
			t.Errorf("%s of a file there runs here", name)
		}
	}

	if other, _ := m.sharing(far.Adapter)(m.dir); m.workingIn(m.dir, local) != nil || other == far.Name || m.mixed(far.Adapter, "/x") != "" {
		t.Error("its directory was taken for one here")
	}

	msg, _ := m.pollBoard()().(boardMsg)
	if _, looked := msg.info[far.ID]; looked || len(msg.info) != 1 {
		t.Errorf("the board looked at %+v", msg.info)
	}

	// Agents here neither find it nor reach it.
	if r, _ := m.handleCall(local.ID, ipc.Call{Op: ipc.OpList}); len(r.Sessions) > 0 {
		t.Errorf("an agent is told of %+v", r.Sessions)
	}

	if r, _ := m.handleCall(local.ID, ipc.Call{Op: ipc.OpSend, To: "one", Text: "x"}); r.OK || !strings.Contains(r.Text, "stay on this PC") {
		t.Errorf("a message to it: %+v", r)
	}
}

// An agent that ended at once can be started without its conversation.
func TestFarRestart(t *testing.T) {
	b, _ := newBox(t)
	m := b.m

	b.say(remote.Session{
		ID: "1", Name: "one", Agent: "claude", Reports: true, Since: time.Now(), Status: agent.Exited, Brief: true, Resumes: true,
		Queue: []remote.Message{{Text: "a", Sum: "A"}, {Text: "b", Sum: "B"}}, Queued: 2,
	})
	m.switchTo(1)
	m.restart()

	if m.confirm == nil {
		t.Fatal("it does not ask")
	}

	m.confirm.answer("y")
	b.heard(`"kind":"restart","session":"1","fresh":true`)

	m.confirm, m.queueCursor = nil, 1
	m.queueKey("K")
	b.heard(`"kind":"move","session":"1","index":1,"sum":"B"`)

	// The cursor stays on the message.
	b.say(remote.Session{
		ID: "1", Name: "moved", Agent: "claude", Since: time.Now(), Status: agent.Exited,
		Queue: []remote.Message{{Text: "b", Sum: "B"}, {Text: "a", Sum: "A"}}, Queued: 2,
	})

	if m.queueCursor != 0 {
		t.Errorf("the cursor is on message %d", m.queueCursor)
	}
}

// What a server tells of an agent: its news while it lasts, and what was seen
// only if nothing came since.
func TestServerNews(t *testing.T) {
	m, s := historyModel(t)
	m.headless, m.blurred = true, true
	m.server, m.news = &remote.Server{}, map[string]noticeMsg{}
	s.Key = "k"
	m.handleHook(ipc.Event{Session: s.ID, Key: "k", Payload: []byte(`{"hook_event_name":"UserPromptSubmit"}`)})
	m.handleHook(ipc.Event{Session: s.ID, Key: "k", Payload: []byte(`{"hook_event_name":"StopFailure"}`)})

	r := m.describe(s, time.Now())
	if r.News != config.EventFailed || !r.Unseen {
		t.Fatalf("a turn that failed: %+v", r)
	}

	if _, err := m.act(s, remote.Action{Kind: remote.ActSeen, Since: s.Since.Add(-time.Second)}); err != nil || !s.Unseen {
		t.Errorf("older news seen: %v, %v", err, s.Unseen)
	}

	if _, err := m.act(s, remote.Action{Kind: remote.ActSeen, Since: s.Since}); err != nil || s.Unseen {
		t.Errorf("seen: %v, %v", err, s.Unseen)
	}
}

// Whichever is heard of first, that the agent exited or that its terminal is
// over, the next agent gets a terminal.
func TestFarAgain(t *testing.T) {
	for _, stateFirst := range []bool{true, false} {
		b, _ := newBox(t)
		m := b.m
		at := time.Now()
		say := func(st agent.Status) {
			at = at.Add(time.Second)
			b.say(remote.Session{ID: "1", Name: "one", Agent: "claude", Reports: true, Since: at, Status: st})
		}

		if stateFirst {
			say(agent.Exited)
		} else {
			say(agent.Idle)
		}

		s := m.sessions[1]
		old := s.Term

		b.heard(`"id":"1"`)
		b.write(keep.AppendFrame(nil, 9, []byte(`{"n":1,"exited":true}`)))
		b.until("the end", func() bool {
			select {
			case <-old.Done():
				return true
			default:
				return false
			}
		})
		m.Update(exitMsg{s.ID, old})

		if !stateFirst {
			say(agent.Exited)
		}

		if s.Term != old {
			t.Error("the screen of an agent that exited is gone")
		}

		say(agent.Starting)

		if s.Term == old {
			t.Errorf("state first %v: the terminal is that of the agent before", stateFirst)
		}
	}
}

// What the user wrote and the server did not take comes back in the same
// prompt, until they send it.
func TestFarKept(t *testing.T) {
	b, _ := newBox(t)
	m := b.m
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	one := remote.Session{
		ID: "1", Name: "one", Agent: "claude", Reports: true, Since: time.Now(),
		Queue: []remote.Message{{Text: "old", Sum: "A"}}, Queued: 1,
	}

	b.say(one)
	m.switchTo(1)

	s := m.current()
	f := m.far[s]

	m.askQueue()
	m.prompt.input.Set("a new one")
	unknown := m.promptKey(enter) // sent, and never answered

	m.askQueue()
	m.links[0].Close()
	m.prompt.input.Set("second")
	m.Update(m.promptKey(enter)())

	if !strings.Contains(m.message, "your text is kept") || m.prompt != nil {
		t.Errorf("refused, it says %q, prompt %v", m.message, m.prompt != nil)
	}

	m.Update(unknown())

	if !strings.Contains(m.message, "it may have been done") || !strings.Contains(m.message, "your text is kept") {
		t.Errorf("not answered, it says %q", m.message)
	}

	m.farQueueKey(s, 0, "e")
	m.prompt.input.Set("changed")
	m.Update(m.promptKey(enter)())

	m.quote = &quote{id: s.ID}
	m.askQuote(m.quote)
	m.prompt.input.Set("what of this")
	m.Update(m.promptKey(enter)())

	path := filepath.Join(t.TempDir(), "text")
	if err := os.WriteFile(path, []byte("about it"), 0o600); err != nil {
		t.Fatal(err)
	}

	m.Update(m.described(describedMsg{id: s.ID, path: path})())

	if data, _ := os.ReadFile(f.described); string(data) != "about it" {
		t.Errorf("of the description %q is kept", data)
	}

	// Each prompt has its own back. Esc leaves it there.
	open := func(ask func(), want string) {
		t.Helper()

		m.prompt = nil

		ask()

		if m.prompt == nil || m.prompt.input.Value() != want {
			t.Fatalf("the prompt does not have %q: %+v", want, m.prompt)
		}
	}
	queue := func() { m.askQueue() }

	f.offline = false

	open(queue, "second")
	m.promptKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	open(queue, "second")
	m.promptKey(enter)
	open(queue, "a new one")
	m.promptKey(enter)
	open(queue, "")
	open(func() { m.farQueueKey(s, 0, "e") }, "changed")
	open(func() { m.askQuote(&quote{id: s.ID}) }, "what of this")

	// The message it changes is gone from the queue.
	f.Queue = nil

	open(queue, "changed")
}

// When the session on screen goes, the focus stays, and what is typed at it
// does not go to the next.
func TestFarGone(t *testing.T) {
	b, local := newBox(t)
	m := b.m
	key := tea.KeyPressMsg{Code: 'x', Text: "x"}
	one := remote.Session{ID: "1", Name: "one", Agent: "claude", Reports: true, Since: time.Now()}

	b.say(one)
	m.switchTo(1)
	m.setFocus(focusSessions)
	b.say()

	if m.focus != focusSessions || m.current() != local {
		t.Errorf("the focus went to %v", m.focus)
	}

	b.say(one)
	m.switchTo(1)
	b.say()

	m.message = ""
	m.handleKey(key)

	if m.message != wentAway {
		t.Errorf("a key typed on says %q", m.message)
	}

	m.message = ""
	local.Term = term.NewRemote(80, 24, func(term.Input) {}, func() {})

	m.pasted(tea.PasteMsg{Content: "x"})

	if m.message != wentAway {
		t.Errorf("a paste says %q", m.message)
	}

	m.message = ""

	m.strayed, m.lastKey = m.strayed.Add(-askAfter), m.lastKey.Add(-askAfter)
	m.handleKey(key)

	if m.message == wentAway {
		t.Error("after a pause the keys still go nowhere")
	}

	m.strayed = time.Now()
	m.switchTo(0)

	if m.astray() {
		t.Error("a session the user put on screen gets no keys")
	}
}

// A session just created comes on screen, unless the user typed meanwhile.
func TestFarCreated(t *testing.T) {
	for _, typed := range []bool{false, true} {
		b, _ := newBox(t)
		m := b.m
		m.lastKey = time.Now().Add(-time.Second)
		m.goTo, m.goKey = "box/1", m.lastKey

		if typed {
			m.noteKey(time.Now())
		}

		b.say(remote.Session{ID: "1", Name: "one", Agent: "claude", Since: time.Now()})

		if shown := m.active == 1; shown == typed || m.goTo != "" {
			t.Errorf("typed %v: shown %v, still to go %q", typed, shown, m.goTo)
		}
	}
}

// What the server says of the directory of a new session is asked about in its
// group, unless the user went on to something else.
func TestFarChecked(t *testing.T) {
	const frameReply = 12

	taken := &confirm{question: "take over?"}

	for _, c := range []struct {
		what, reply, question, prompt string
		meanwhile                     func(m *Model)
	}{
		{what: "nobody there", reply: `{"n":1}`, prompt: "in api"},
		{what: "another agent there", reply: `{"n":1,"text":"o\u001b[1mne"}`, question: "one already works in this repository: give"},
		{what: "refused", reply: `{"n":1,"refused":"/x does not exist"}`},
		{what: "a key", reply: `{"n":1,"text":"one"}`, meanwhile: func(m *Model) { m.noteKey(time.Now()) }},
		{what: "a question", reply: `{"n":1}`, question: "take over?", meanwhile: func(m *Model) { m.confirm = taken }},
	} {
		b, _ := newBox(t)
		m := b.m
		b.say()

		m.lastKey = time.Now().Add(-time.Second)
		m.newGroup = farGroup("box", "api")
		cmd := m.askFarTree(farIn{farAgent{0, "claude"}, "~/x"})
		m.newGroup = "" // as handleKey does

		b.heard(`"kind":"check"`)

		if c.meanwhile != nil {
			c.meanwhile(m)
		}

		b.write(keep.AppendFrame(nil, frameReply, []byte(c.reply)))

		msg, _ := cmd().(actedMsg)
		m.acted(msg)

		question, asked := "", ""
		if m.confirm != nil {
			question = m.confirm.question
		}

		if m.prompt != nil {
			asked = m.prompt.input.Prompt
		}

		if (question != "") != (c.question != "") || !strings.HasPrefix(question, c.question) ||
			(asked != "") != (c.prompt != "") || !strings.Contains(asked, c.prompt) {
			t.Errorf("%s: it asks %q, and for %q", c.what, question, asked)
		}
	}
}

// A note the server did not take comes back in the same file, and in no other
// prompt. The notes of the server are marked as they come.
func TestFarNotes(t *testing.T) {
	b, _ := newBox(t)
	m := b.m
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	one := remote.Session{
		ID: "1", Name: "one", Agent: "claude", Reports: true, Since: time.Now(), Notes: 5,
		Noted: []remote.Note{{Path: "a.go", From: 2, To: 2, Text: "old", Sum: "A"}, {Path: "a.go", From: 3, To: 3, Cut: true, Sum: "B"}},
	}

	b.say(one)
	m.switchTo(1)

	s := m.current()
	open := func(path string, line int) {
		m.dropView()
		m.mode, m.view.path = modeView, path
		m.fillFile(path, remote.Answer{Text: "1\n2\n3\n", Size: 6})
		m.view.pager.Cursor = line - 1
	}

	open("a.go", 1)

	if !m.view.pager.Noted[1] || m.view.pager.Noted[0] || m.noteCount(s) != 5 {
		t.Errorf("marked: %v, %d notes", m.view.pager.Noted, m.noteCount(s))
	}

	m.view.pager.Cursor = 2
	m.askNote()

	if m.prompt != nil || !strings.Contains(m.message, "too long") {
		t.Errorf("a note seen in part can be changed: %q", m.message)
	}

	m.view.pager.Cursor = 0
	m.askNote()
	m.prompt.input.Set("a new one")
	fresh := m.promptKey(enter)

	b.heard(`"kind":"note"`)
	b.heard(`"path":"a.go","from":1,"to":1`)

	m.view.pager.Cursor = 1
	m.askNote()

	if m.prompt.input.Value() != "old" {
		t.Errorf("the note is %q", m.prompt.input.Value())
	}

	m.prompt.input.Set("changed")
	change := m.promptKey(enter)

	b.heard(`"text":"changed","sum":"A"`)
	m.links[0].Close()
	m.Update(fresh())
	m.Update(change())

	if !strings.Contains(m.message, "your text is kept") {
		t.Errorf("it says %q", m.message)
	}

	m.far[s].offline = false

	for _, c := range []struct {
		path string
		line int
		want string
	}{{"b.go", 1, ""}, {"a.go", 1, "a new one"}, {"a.go", 2, "changed"}} {
		open(c.path, c.line)
		m.askNote()

		if got := m.prompt.input.Value(); got != c.want {
			t.Errorf("%s:%d offers %q, want %q", c.path, c.line, got, c.want)
		}
	}

	m.askQueue()

	if got := m.prompt.input.Value(); got != "" {
		t.Errorf("a message starts with the note %q", got)
	}
}

// What becomes of a worktree there is asked, unless the user typed since: the key
// could answer it. Its path is none here.
func TestFarStillThere(t *testing.T) {
	b, local := newBox(t)
	m := b.m
	on := &there{m.links[0], "box", "1"}
	tree := &remote.Tree{Path: local.Dir, Kept: notCommitted, Lost: true, Sum: "A"}

	m.stillThere(on, tree, m.lastKey.Add(-time.Second))

	if m.confirm != nil || !strings.Contains(m.message, "worktree kept at box:") {
		t.Errorf("a user who types is asked, and told %q", m.message)
	}

	m.stillThere(on, tree, m.lastKey)

	if m.confirm == nil || !strings.Contains(m.confirm.question, "anyway") {
		t.Fatalf("it asks %+v", m.confirm)
	}

	b.say()
	m.confirm.yes()
	b.heard(`"kind":"untree","session":"1","dir":"` + local.Dir + `"`)
	b.heard(`"sum":"A"`)
}

// A server that comes back while the user types gets no text without its start.
// It is told as connected only once its sessions are here.
func TestFarBack(t *testing.T) {
	b, _ := newBox(t)
	m := b.m

	b.until("the connection", func() bool { return m.links[0].Status().State == remote.Connected })
	m.tellLinks(time.Now())

	if m.message != "" {
		t.Errorf("before its sessions came: %q", m.message)
	}

	b.say(remote.Session{ID: "1", Name: "one", Agent: "claude", Reports: true, Since: time.Now()})
	m.tellLinks(time.Now())

	if m.message != "box: connected" {
		t.Errorf("once its sessions came: %q", m.message)
	}

	m.switchTo(1)

	s := m.current()
	sent := 0
	s.Term = term.NewRemote(80, 24, func(in term.Input) {
		if in.Kind == term.InputKey {
			sent++
		}
	}, func() {})
	key := func() { m.handleKey(tea.KeyPressMsg{Code: 'x', Text: "x"}) }

	key()

	if m.message != "the screen of one is not here yet: nothing was sent" {
		t.Errorf("before its screen came: %q", m.message)
	}

	s.Term.Show(term.Screen{}, false)
	key()

	if sent != 0 || !strings.Contains(m.message, "missed what you typed") {
		t.Errorf("typed on as it came back: %d keys sent, %q", sent, m.message)
	}

	m.far[s].missed = m.far[s].missed.Add(-askAfter)

	key()

	if sent != 1 {
		t.Errorf("after a pause: %d keys sent", sent)
	}
}
