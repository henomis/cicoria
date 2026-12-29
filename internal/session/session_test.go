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

package session

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/term"
)

func TestStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "deep", "sessions.json")

	if st, err := LoadState(path); err != nil || len(st.Sessions) != 0 {
		t.Fatalf("missing file: %+v, %v", st, err)
	}

	want := State{Sessions: []Saved{{ID: "1", Name: "a", Agent: "claude"}, {ID: "2", Name: "b", Agent: "shell", Description: "what\n\nfor", Group: "api", Dir: "/work/b", Conversation: "c", Base: "abc", Worktree: "/work/b", Notes: []Note{{Path: "x", From: 1, To: 2, Quote: []string{"q"}, Text: "t"}}, Queue: []Message{{Text: "x"}, {Text: "y", ReplyTo: "1", Then: "z"}}, Paused: true}}, Active: 1, Closed: []string{"api"}}
	if err := SaveState(path, want); err != nil {
		t.Fatal(err)
	}

	got, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}

	if got.Active != 1 || len(got.Sessions) != 2 || !reflect.DeepEqual(got.Sessions[1], want.Sessions[1]) || !reflect.DeepEqual(got.Closed, want.Closed) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestStatePathDependsOnProject(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/state")

	a, b := StatePath("/work/a"), StatePath("/work/b")
	if a == b || filepath.Dir(filepath.Dir(a)) != "/state/cicoria" {
		t.Errorf("paths: %q, %q", a, b)
	}
}

func TestNewID(t *testing.T) {
	uuid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	a, b := NewID(), NewID()
	if !uuid.MatchString(a) || a == b {
		t.Errorf("NewID gave %q then %q", a, b)
	}
}

func TestApply(t *testing.T) {
	now := time.Now()
	s := New("1", "s", "/p", agent.NewClaude(nil))

	// Finishing while the user looks elsewhere is flagged; starting is not.
	s.Apply(agent.Update{Status: agent.Working, HasStatus: true}, false, now)

	if s.Status != agent.Working || s.Unseen {
		t.Errorf("after working: %v unseen=%v", s.Status, s.Unseen)
	}

	s.Apply(agent.Update{Status: agent.NeedsInput, HasStatus: true}, false, now)

	if s.Status != agent.NeedsInput || !s.Unseen {
		t.Errorf("after needs input: %v unseen=%v", s.Status, s.Unseen)
	}

	// Only files inside the project are remembered, by relative path.
	s.Apply(agent.Update{File: "/p/api/a.go"}, true, now)
	s.Apply(agent.Update{File: "/etc/passwd"}, true, now)

	if _, ok := s.Touched["api/a.go"]; !ok || len(s.Touched) != 1 {
		t.Errorf("touched = %v", s.Touched)
	}

	// The conversation the agent is in is remembered once a turn starts in
	// it, even under the session's own ID.
	s.Apply(agent.Update{Conversation: "2"}, true, now)

	if s.Conversation != "" {
		t.Errorf("conversation before a turn = %q, want none", s.Conversation)
	}

	s.Apply(agent.Update{Conversation: "1", TurnStarted: true}, true, now)

	if s.Conversation != "1" {
		t.Errorf("conversation = %q, want 1", s.Conversation)
	}

	s.Apply(agent.Update{Conversation: "2", TurnStarted: true}, true, now)

	if s.Conversation != "2" {
		t.Errorf("conversation = %q, want 2", s.Conversation)
	}

	// A question for permission keeps the tool it is about, and both go
	// once the agent moves on.
	bash := agent.Tool{Name: "Bash", Detail: "rm -rf build"}
	s.Apply(agent.Update{Status: agent.Working, HasStatus: true, Tool: bash}, true, now)
	s.Apply(agent.Update{Status: agent.NeedsInput, HasStatus: true, Question: "May I run Bash?"}, true, now)

	if s.Tool != bash || s.Question != "May I run Bash?" {
		t.Errorf("while asking: tool %v question %q", s.Tool, s.Question)
	}

	s.Apply(agent.Update{Status: agent.Working, HasStatus: true}, true, now)

	if s.Tool != (agent.Tool{}) || s.Question != "" {
		t.Errorf("after the answer: tool %v question %q", s.Tool, s.Question)
	}

	// Nothing revives an exited session.
	s.Exit(true)
	s.Apply(agent.Update{Status: agent.Working, HasStatus: true}, true, now)

	if s.Status != agent.Exited {
		t.Errorf("status after exit = %v", s.Status)
	}
}

func TestNotes(t *testing.T) {
	added := Note{Path: "a.go", From: 4, To: 6, Text: "why?"}

	gone := Note{Path: "a.go", From: 9, To: 9, Removed: true, Text: "keep it"}
	if added.Where() != "a.go:4-6" || gone.Where() != "a.go:9 (removed)" {
		t.Errorf("Where = %q, %q", added.Where(), gone.Where())
	}

	// A note is about lines of the file as it is, unless it says otherwise.
	for _, tt := range []struct {
		note     Note
		path     string
		old, cur int
		want     bool
	}{
		{added, "a.go", 0, 4, true},
		{added, "a.go", 7, 6, true},
		{added, "a.go", 5, 7, false},
		{added, "a.go", 5, 0, false},
		{added, "b.go", 4, 4, false},
		{gone, "a.go", 9, 0, true},
		{gone, "a.go", 9, 9, false},
		{gone, "a.go", 8, 0, false},
	} {
		if got := tt.note.Covers(tt.path, tt.old, tt.cur); got != tt.want {
			t.Errorf("%s covers %s old %d new %d = %v", tt.note.Where(), tt.path, tt.old, tt.cur, got)
		}
	}

	// One message, file by file in the order they were first noted, each in
	// the order of its lines.
	notes := []Note{
		{Path: "b.go", From: 30, To: 30, Quote: []string{"+x := 1"}, Text: "name it"},
		added,
		{Path: "b.go", From: 2, To: 3, Quote: []string{" a", " b"}, Text: "first"},
	}

	want := "Review notes:\n\nb.go:2-3\n>  a\n>  b\nfirst\n\nb.go:30\n> +x := 1\nname it\n\na.go:4-6\nwhy?"
	if got := Review(notes); got != want {
		t.Errorf("Review =\n%s\nwant\n%s", got, want)
	}

	if notes[0].From != 30 {
		t.Error("Review reordered the notes it was given")
	}
}

func TestStalled(t *testing.T) {
	now := time.Now()
	s := New("1", "s", "/p", agent.NewClaude(nil))
	s.Term = &term.Terminal{}

	s.Apply(agent.Update{Status: agent.Working, HasStatus: true}, true, now)

	if s.Stalled(now.Add(stallAfter - time.Second)) {
		t.Error("stalled too soon")
	}

	if !s.Stalled(now.Add(stallAfter + time.Second)) {
		t.Error("not stalled after a long silence")
	}
	// Output, or word from the agent, is a sign of life.
	s.NoteOutput(true, now.Add(20*time.Second))

	if s.Stalled(now.Add(stallAfter+time.Second)) || s.Status != agent.Working {
		t.Errorf("stalled although it drew: %v", s.Status)
	}

	s.Apply(agent.Update{Status: agent.Working, HasStatus: true}, true, now.Add(45*time.Second))

	if s.Stalled(now.Add(60 * time.Second)) {
		t.Error("stalled although it reported")
	}
	// Usage is no sign of life: a status line can refresh on a timer.
	s.Apply(agent.Update{Usage: &agent.Usage{}}, true, now.Add(time.Hour))

	if !s.Stalled(now.Add(time.Hour)) {
		t.Error("usage kept a silent session from stalling")
	}
	// Only working can stall, and only for agents that report.
	s.Apply(agent.Update{Status: agent.Idle, HasStatus: true}, true, now)

	if s.Stalled(now.Add(time.Hour)) {
		t.Error("an idle session stalled")
	}

	g := New("2", "g", "/p", agent.NewGeneric("shell", []string{"sh"}))

	g.Status = agent.Working
	if g.Stalled(now.Add(time.Hour)) {
		t.Error("a session with a guessed status stalled")
	}
}

func TestQueue(t *testing.T) {
	s := New("1", "s", "/p", agent.NewClaude(nil))
	for _, text := range []string{"a", "b", "c", "d"} {
		s.Enqueue(Message{Text: text})
	}

	if got := s.MoveQueued(0, 1); got != 1 || s.Queue[0].Text != "b" || s.Queue[1].Text != "a" {
		t.Errorf("move down: at %d, queue %v", got, s.Queue)
	}

	if got := s.MoveQueued(0, -1); got != 0 || s.Queue[0].Text != "b" {
		t.Errorf("move past the start: at %d, queue %v", got, s.Queue)
	}

	s.RemoveQueued(2)
	s.RemoveQueued(9)

	if len(s.Queue) != 3 || s.Queue[2].Text != "d" {
		t.Errorf("after remove: %v", s.Queue)
	}

	for _, want := range []string{"b", "a", "d"} {
		if got, ok := s.Dequeue(); !ok || got.Text != want {
			t.Errorf("Dequeue = %+v, %v; want %q", got, ok, want)
		}
	}

	if _, ok := s.Dequeue(); ok {
		t.Error("Dequeue on an empty queue")
	}
}

func TestReadyWhenQuiet(t *testing.T) {
	start := time.Now()
	starting := func(a agent.Adapter) *Session {
		s := New("1", "s", "/p", a)
		s.Status, s.Started = agent.Starting, start

		return s
	}

	// Copilot CLI does not say when it is ready: it is once its screen has
	// been drawn and has gone quiet.
	s := starting(agent.NewCopilot(nil))
	s.Tick(true, start.Add(time.Minute))

	if s.Status != agent.Starting {
		t.Errorf("status before any output = %v", s.Status)
	}

	s.lastOutput = start.Add(time.Second)
	s.Tick(true, start.Add(time.Second+quietAfter/2))

	if s.Status != agent.Starting {
		t.Errorf("status while drawing = %v", s.Status)
	}

	s.Tick(true, start.Add(time.Second+2*quietAfter))

	if s.Status != agent.Idle {
		t.Errorf("status once quiet = %v", s.Status)
	}

	// Claude Code says so itself.
	c := starting(agent.NewClaude(nil))
	c.lastOutput = start.Add(time.Second)
	c.Tick(true, start.Add(time.Minute))

	if c.Status != agent.Starting {
		t.Errorf("claude's status = %v", c.Status)
	}
}

func TestCanAutoSend(t *testing.T) {
	// The agent's terminal: any running command will do.
	running := func(a agent.Adapter) *Session {
		s := New("1", "s", t.TempDir(), a)

		s.Adapter = agent.NewGeneric(a.Name(), []string{"sleep", "30"})
		if err := s.Start(agent.LaunchOpts{}, 20, 5); err != nil {
			t.Fatal(err)
		}

		t.Cleanup(s.Close)
		s.Adapter = a
		s.Enqueue(Message{Text: "next"})

		return s
	}

	s := running(agent.NewClaude(nil))
	for status, want := range map[agent.Status]bool{
		agent.Starting:   false,
		agent.Working:    false,
		agent.NeedsInput: false,
		agent.Idle:       true,
		agent.Exited:     false,
	} {
		s.Status = status
		if got := s.CanAutoSend(); got != want {
			t.Errorf("status %v: CanAutoSend = %v, want %v", status, got, want)
		}
	}

	s.Status = agent.Idle

	s.Paused = true
	if s.CanAutoSend() {
		t.Error("a paused queue must not send")
	}

	if !s.CanSend() {
		t.Error("a paused queue can still be sent by hand")
	}

	s.Paused = false

	s.Queue = nil
	if s.CanAutoSend() || s.CanSend() {
		t.Error("nothing to send from an empty queue")
	}

	// An agent whose status is only guessed never gets a message unasked.
	g := running(agent.NewGeneric("shell", []string{"sh"}))

	g.Status = agent.Idle
	if g.CanAutoSend() {
		t.Error("auto-send to an agent that does not report its status")
	}

	if !g.CanSend() {
		t.Error("manual send should be possible")
	}

	g.Sent(time.Now())

	if g.Status != agent.Working {
		t.Errorf("status after Sent = %v", g.Status)
	}
}

func TestWorkspaces(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	one := []Saved{{ID: "1", Name: "a", Agent: "claude"}}
	for _, st := range []State{
		{Dir: "/work/b", Sessions: one},
		{Dir: "/work/a", Sessions: one},
		// Nothing to go back to.
		{Dir: "/work/empty"},
	} {
		if err := SaveState(StatePath(st.Dir), st); err != nil {
			t.Fatal(err)
		}
	}
	// Saved before the directory was recorded.
	if err := SaveState(StatePath("/work/old"), State{Sessions: one}); err != nil {
		t.Fatal(err)
	}

	all := Workspaces()
	if len(all) != 2 || all[0].Dir != "/work/a" || all[1].Dir != "/work/b" {
		t.Errorf("workspaces: %+v", all)
	}
}

func TestLock(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	if InUse("/work/a") {
		t.Fatal("in use before it was opened")
	}

	release := Lock("/work/a")

	if !InUse("/work/a") || InUse("/work/b") {
		t.Errorf("in use: a %v, b %v", InUse("/work/a"), InUse("/work/b"))
	}
	// Opening it a second time changes nothing, and neither does closing
	// that one.
	Lock("/work/a")()

	if !InUse("/work/a") {
		t.Error("the second opening took the mark away")
	}

	release()

	if InUse("/work/a") {
		t.Error("still in use after it was closed")
	}
}

func TestMessageSavedAsText(t *testing.T) {
	// A queue saved before a message could be a question holds texts.
	var st State

	data := `{"sessions":[{"id":"1","queue":["old",{"text":"new","reply_to":"2","then":"go on"}]}]}`
	if err := json.Unmarshal([]byte(data), &st); err != nil {
		t.Fatal(err)
	}

	want := []Message{{Text: "old"}, {Text: "new", ReplyTo: "2", Then: "go on"}}
	if got := st.Sessions[0].Queue; !reflect.DeepEqual(got, want) {
		t.Errorf("queue = %+v, want %+v", got, want)
	}
}

func TestAnswer(t *testing.T) {
	got := Answer("api", Message{Text: "what does it return?", Then: "handle it"}, "An empty list.\n\nSee orders.go.\n")

	want := "I asked the session \"api\":\n> what does it return?\n\nIt answered:\n> An empty list.\n>\n> See orders.go.\n\nhandle it"
	if got != want {
		t.Errorf("Answer =\n%s\nwant\n%s", got, want)
	}

	if answer := Answer("api", Message{Text: "q"}, "a"); answer != "I asked the session \"api\":\n> q\n\nIt answered:\n> a" {
		t.Errorf("without a follow-up: %q", answer)
	}
}

func TestSettle(t *testing.T) {
	var (
		start     = agent.Update{TurnStarted: true}
		own       = agent.Update{TurnStarted: true, Own: true}
		end       = agent.Update{TurnEnded: true}
		tool      = agent.Update{Status: agent.Working, HasStatus: true}
		failed    = agent.Update{Failed: true}
		interrupt = agent.Update{Interrupted: true}
	)

	named := func(u agent.Update, prompt string) agent.Update {
		u.Prompt = prompt
		return u
	}

	tests := []struct {
		name    string
		updates []agent.Update
		// settled and answered are what the last update gives; the ones
		// before it settle nothing.
		settled, answered bool
	}{
		{"the turn the question starts is its answer", []agent.Update{start, tool, end}, true, true},
		{"a turn that was going on is not", []agent.Update{tool, end}, false, false},
		{"nor is the one after it", []agent.Update{end, start, end}, true, true},
		{"a turn that fails has no answer", []agent.Update{start, failed}, true, false},
		{"nor one that fails before it starts", []agent.Update{failed}, true, false},
		{"nor one the user stops", []agent.Update{start, interrupt}, true, false},
		{"another message means the turn was cut short", []agent.Update{start, tool, start}, true, false},
		{"a named turn that ends is the answer", []agent.Update{named(start, "a"), named(end, "a")}, true, true},
		{"another message does not settle a named turn", []agent.Update{named(start, "a"), named(start, "b")}, false, false},
		{"which may still be the one that ends", []agent.Update{named(start, "a"), named(start, "b"), named(end, "a")}, true, true},
		{"or not", []agent.Update{named(start, "a"), named(start, "b"), named(end, "b")}, true, false},
		{"the agent's own turn before it is not", []agent.Update{own, end}, false, false},
		{"nor when it fails", []agent.Update{own, failed}, false, false},
		{"the question's turn comes after it", []agent.Update{own, end, start, end}, true, true},
		{"also after one that failed", []agent.Update{own, failed, start, end}, true, true},
		{"a failure after its end is the question's", []agent.Update{own, end, failed}, true, false},
		{"as is one once it is taken", []agent.Update{own, start, failed}, true, false},
		{"an own turn means the question's was cut short", []agent.Update{start, own}, true, false},
		{"a named own turn before it is not", []agent.Update{named(own, "a"), named(end, "a"), named(start, "b"), named(end, "b")}, true, true},
		{"a named own turn does not settle it", []agent.Update{named(start, "a"), named(own, "b"), named(end, "a")}, true, true},
	}
	for _, tt := range tests {
		s := New("1", "s", "/p", agent.NewClaude(nil))
		s.Ask(Message{Text: "q", ReplyTo: "2"})

		for i, u := range tt.updates {
			q, answered := s.Settle(u)

			last := i == len(tt.updates)-1
			if !last && q != nil {
				t.Errorf("%s: settled by update %d", tt.name, i)
			}

			if last && (q != nil != tt.settled || answered != tt.answered) {
				t.Errorf("%s: settled %v, answered %v; want %v, %v", tt.name, q != nil, answered, tt.settled, tt.answered)
			}
		}

		if tt.settled && s.Answering != nil {
			t.Errorf("%s: the question is still there", tt.name)
		}
	}

	// Without a question there is nothing to settle.
	if q, _ := New("1", "s", "/p", agent.NewClaude(nil)).Settle(end); q != nil {
		t.Error("settled a question nobody asked")
	}
}

func TestUnread(t *testing.T) {
	s := New("a", "api", t.TempDir(), agent.NewClaude(nil))
	begin := time.Now()

	if s.Unread("a.go") || s.UnreadCount() != 0 {
		t.Error("a file the agent did not change is unread")
	}

	s.Touched["a.go"] = begin
	if !s.Unread("a.go") || s.UnreadCount() != 1 {
		t.Error("a changed file is not unread")
	}

	s.MarkRead("a.go", begin.Add(time.Second))

	if s.Unread("a.go") || s.UnreadCount() != 0 {
		t.Error("an opened file is still unread")
	}

	s.Touched["a.go"] = begin.Add(2 * time.Second)
	if !s.Unread("a.go") {
		t.Error("a file changed again is not unread")
	}
	// A session restored from disk has no read marks yet.
	(&Session{}).MarkRead("b.go", begin)
}

// A turn that ends with work left in the background is not news: the one
// after it is.
func TestBackground(t *testing.T) {
	s, now := New("1", "s", "/p", agent.NewClaude(nil)), time.Now()
	start := agent.Update{Status: agent.Working, HasStatus: true, TurnStarted: true}
	stop := agent.Update{Status: agent.Idle, HasStatus: true, TurnEnded: true}
	left := stop
	left.Background = 1

	// A question not seen before does not leave its mark on the stop.
	s.Apply(start, false, now)
	s.Apply(agent.Update{Status: agent.NeedsInput, HasStatus: true}, false, now)
	s.Apply(left, false, now)

	if s.Unseen || s.StatusText() != "idle · 1 in background" {
		t.Errorf("after the first stop: unseen %v, %q", s.Unseen, s.StatusText())
	}
	// A subagent that asks is news.
	s.Apply(agent.Update{Status: agent.NeedsInput, HasStatus: true}, false, now)

	if !s.Unseen || s.StatusText() != "needs input" {
		t.Errorf("asked: unseen %v, %q", s.Unseen, s.StatusText())
	}

	s.Apply(start, false, now)

	if s.Background != 0 {
		t.Errorf("%d in background once a turn started", s.Background)
	}

	s.Apply(stop, false, now)

	if !s.Unseen || s.StatusText() != "idle" {
		t.Errorf("after the last stop: unseen %v, %q", s.Unseen, s.StatusText())
	}

	s.Apply(left, false, now)
	s.Exit(false)

	if s.Background != 0 {
		t.Errorf("%d in background after the exit", s.Background)
	}
}
