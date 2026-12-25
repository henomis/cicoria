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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/session"
)

func result(t *testing.T, c <-chan Result) Result {
	t.Helper()

	select {
	case r := <-c:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("the action was never answered")
		return Result{}
	}
}

func asked(t *testing.T, s *Server) *Ask {
	t.Helper()

	select {
	case a := <-s.Asked():
		return a
	case <-time.After(5 * time.Second):
		t.Fatal("the action never came")
		return nil
	}
}

// informed waits for a link to have the sessions named.
func informed(t *testing.T, l *Link, names string) Snapshot {
	t.Helper()

	var snap Snapshot

	until(t, "the sessions "+names, func() bool {
		snap = l.Snapshot()

		got := make([]string, 0, len(snap.Sessions))
		for _, s := range snap.Sessions {
			got = append(got, s.Name)
		}

		return !snap.Offline && strings.Join(got, " ") == names
	})

	return snap
}

func TestSnapshots(t *testing.T) {
	s := serve(t)
	l := connect(t, "a")

	if !l.Snapshot().Offline {
		t.Error("a link that never heard of the sessions is not offline")
	}

	l.wait(t, Connected, "")

	if r := result(t, l.Act(Action{Kind: ActPause})); !errors.Is(r.Err, ErrOffline) {
		t.Errorf("an action before the first snapshot: %+v", r)
	}

	one, two := Session{ID: "1", Name: "one"}, Session{ID: "2", Name: "two\x1b[31m\n"}
	snap := Snapshot{Dir: "~/w", Agents: []string{"claude", "shell"}, Default: "claude", Sessions: []Session{one, two}}
	s.Publish(snap)

	got := informed(t, l, "one two")
	if got.Dir != "~/w" || len(got.Agents) != 2 || got.Default != "claude" {
		t.Errorf("the server is %+v", got)
	}

	one.Queue, one.Queued = []Message{{Text: "a\x07b\nc", Sum: "s"}}, 1
	snap.Sessions = []Session{two, one}
	s.Publish(snap)

	got = informed(t, l, "two one")
	if q := got.Sessions[1].Queue; len(q) != 1 || q[0].Text != "ab\nc" || q[0].Cut {
		t.Errorf("the queue is %+v", q)
	}

	snap.Sessions = nil
	s.Publish(snap)
	informed(t, l, "")

	_ = s.Close()

	l.wait(t, Offline, "")

	if !l.Snapshot().Offline {
		t.Error("the sessions of a server that is gone are not offline")
	}
}

// Only what changed is sent, nothing when nothing did, and a PC that does not
// read gets the newest later, not all there was.
func TestSnapshotsDoNotPileUp(t *testing.T) {
	s := serve(t)
	c, r := dial(t, s, hi("a", false))
	answer(t, r)

	state := func() (msg stateMsg, size int) {
		t.Helper()

		typ, payload, err := keep.ReadFrame(r)
		if err != nil || typ != frameState {
			t.Fatalf("got frame %d, %v", typ, err)
		}

		if err = json.Unmarshal(payload, &msg); err != nil {
			t.Fatal(err)
		}

		return msg, len(payload)
	}

	big := strings.Repeat("d", MaxDescription)
	snap := Snapshot{Sessions: make([]Session, 20)}

	for i := range snap.Sessions {
		snap.Sessions[i] = Session{ID: fmt.Sprint(i), Description: big}
	}

	s.Publish(snap)

	first, _ := state()
	if !first.More || len(first.Changed) == 0 {
		t.Fatalf("the first frame has %d sessions, more: %v", len(first.Changed), first.More)
	}

	for i := range 10 {
		snap.Sessions[0].Commits = i
		s.Publish(snap)
	}

	time.Sleep(30 * time.Millisecond)

	s.mu.Lock()
	sent := len(s.unacked)
	s.mu.Unlock()

	if sent != 1 {
		t.Errorf("%d frames are on their way to a PC that is behind", sent)
	}

	_, _ = c.Write(frame(frameAck, nil))

	last, _ := state()
	if last.More || len(last.Order) != 20 || !strings.Contains(string(last.Changed["0"]), `"commits":9`) {
		t.Errorf("then it got %d sessions, order %v, %s", len(last.Changed), last.Order, last.Changed["0"])
	}

	_, _ = c.Write(frame(frameAck, nil))

	s.Publish(snap) // nothing changed
	time.Sleep(30 * time.Millisecond)

	snap.Sessions[7].Files = 3
	s.Publish(snap)

	if msg, size := state(); len(msg.Changed) != 1 || msg.Changed["7"] == nil || size > 2*MaxDescription {
		t.Errorf("one change took %d sessions, %d bytes", len(msg.Changed), size)
	}
}

// The largest sessions there can be still fit in frames.
func TestHugeSessions(t *testing.T) {
	s := serve(t)
	l := connect(t, "a")
	l.wait(t, Connected, "")

	huge := strings.Repeat("<", 1<<20)
	one := Session{
		Description: huge, Group: huge, Agent: huge, Dir: huge, Worktree: huge, Err: huge, Question: huge,
		Prompt: huge, Last: huge, Branch: huge, Tool: agent.Tool{Name: huge, Detail: huge},
		Usage: &agent.Usage{Model: huge, Effort: huge},
	}

	for range 200 {
		one.Queue = append(one.Queue, Message{Text: huge, Sum: "s"})
		one.Choices = append(one.Choices, huge)
		one.Usage.Limits = append(one.Usage.Limits, agent.Limit{Label: huge})
	}

	// The largest note, and as many as there is room for.
	one.Noted = []Note{{Path: huge, Text: huge, Sum: huge}}
	for range 1000 {
		one.Noted = append(one.Noted, Note{Path: "a.go", Text: "<", Sum: strings.Repeat("a", 64)})
	}

	snap := Snapshot{Dir: huge, Default: huge}
	for range 2 * maxAgents {
		snap.Agents = append(snap.Agents, huge)
	}

	for i := range 3 {
		one.ID, one.Name = fmt.Sprint(i), fmt.Sprint(i)
		snap.Sessions = append(snap.Sessions, one)
	}

	s.Publish(snap)

	// A frame has sessions up to maxState, one more, and what goes with them.
	s.mu.Lock()
	size, rest := len(s.state.Changed["0"]), len(jsonLine(s.state.Snapshot))+maxSessions*len(session.NewID()+`"",`)
	s.mu.Unlock()

	if size+rest+maxState > maxFrame {
		t.Errorf("a session of %d bytes, with %d more, does not fit in every frame", size, rest)
	}

	got := informed(t, l, "0 1 2").Sessions[2]
	if !got.DescriptionCut || len(got.Queue) != maxShown || !got.Queue[0].Cut || len(one.Queue[0].Text) != len(huge) {
		t.Errorf("cut: %v, %d messages", got.DescriptionCut, len(got.Queue))
	}

	if n := len(got.Noted); n < 50 || n > 1000 || !got.Noted[0].Cut || got.Noted[2].Cut || NotesFit(one.Noted) || !NotesFit(got.Noted) {
		t.Errorf("%d notes, the first cut: %v", n, got.Noted[0].Cut)
	}
}

func TestActions(t *testing.T) {
	s := serve(t)
	l := connect(t, "a")
	l.wait(t, Connected, "")
	s.Publish(Snapshot{})
	informed(t, l, "")

	done := l.Act(Action{Kind: ActRename, Session: "x", Name: "new\x1b[1m\nname"})

	a := asked(t, s)
	if a.Kind != ActRename || a.Session != "x" || a.Name != "new name" || !a.Begin() {
		t.Fatalf("the server was asked %+v", a.Action)
	}

	a.Reply(Result{ID: "id", Text: "do\x07ne", Matches: []string{"a/"}})

	if r := result(t, done); r.Err != nil || r.ID != "id" || r.Text != "done" || len(r.Matches) != 1 {
		t.Errorf("done: %+v", r)
	}

	done = l.Act(Action{Kind: ActPause})
	a = asked(t, s)
	a.Begin()
	a.Reply(Result{Err: errors.New("n\x07o")})

	if r := result(t, done); r.Err == nil || r.Err.Error() != "no" {
		t.Errorf("refused: %+v", r)
	}

	if r := result(t, l.Act(Action{Kind: ActSend, Text: strings.Repeat("x", maxFrame)})); r.Err == nil {
		t.Error("a text too long was sent")
	}

	// The server takes none for now.
	all := make([]<-chan Result, 0, maxAsked+1)
	for range maxAsked + 1 {
		all = append(all, l.Act(Action{Kind: ActPause}))
	}

	if r := result(t, all[maxAsked]); r.Err == nil || !strings.Contains(r.Err.Error(), "too much waits") {
		t.Errorf("one action too many: %+v", r)
	}

	// The link drops with those not answered. They do not come again.
	until(t, "the actions", func() bool { return len(s.asked) == maxAsked })
	s.connected().close()

	for _, c := range all[:maxAsked] {
		if r := result(t, c); !errors.Is(r.Err, ErrUnknown) {
			t.Fatalf("an action whose link dropped: %+v", r)
		}
	}

	until(t, "the connection again", func() bool { return s.Connected() })

	for range maxAsked {
		if asked(t, s).Begin() {
			t.Fatal("an action of the lost connection began")
		}
	}

	time.Sleep(50 * time.Millisecond)

	if len(s.asked) > 0 {
		t.Error("an action was sent again")
	}
}

// An action not begun when another PC takes over is not done, and one that has
// begun holds that PC back until it is over.
func TestActionRacesTakeover(t *testing.T) {
	s := serve(t)
	first := connect(t, "a")
	first.wait(t, Connected, "")
	s.Publish(Snapshot{})
	informed(t, first, "")

	begun, late := first.Act(Action{Kind: ActQueue}), first.Act(Action{Kind: ActSend})
	doing, waiting := asked(t, s), asked(t, s)

	if !doing.Begin() {
		t.Fatal("the PC connected was not listened to")
	}

	second := connect(t, "b")
	second.wait(t, Busy, "")
	second.TakeOver()
	first.wait(t, Taken, "")

	for _, c := range []<-chan Result{begun, late} {
		if r := result(t, c); !errors.Is(r.Err, ErrUnknown) {
			t.Errorf("the PC taken over was told %+v", r)
		}
	}

	time.Sleep(50 * time.Millisecond)

	if st := second.Status(); st.State != Connecting || s.Connected() {
		t.Errorf("the second PC is %+v while an action of the first is being done", st)
	}

	if waiting.Begin() {
		t.Error("an action of the PC taken over began")
	}

	doing.Reply(Result{})
	second.wait(t, Connected, "")

	if waiting.Begin() {
		t.Error("an action of the PC taken over began after the takeover")
	}

	if r := result(t, first.Act(Action{Kind: ActPause})); !errors.Is(r.Err, ErrOffline) {
		t.Errorf("an action of the PC taken over: %+v", r)
	}
}

// A server that is stopped does not wait for an action.
func TestCloseWithActionBegun(t *testing.T) {
	s := serve(t)

	c, r := dial(t, s, hi("a", false))
	answer(t, r)

	_, _ = c.Write(frame(frameAsk, askMsg{N: 1, Action: Action{Kind: ActPause}}))

	asked(t, s).Begin()

	_, r = dial(t, s, hi("b", true))

	until(t, "the takeover", func() bool { return !s.Connected() })

	_ = s.Close()

	if _, err := r.ReadByte(); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Errorf("the PC that waited got %v", err)
	}
}

func TestSessionsThatMakeNoSense(t *testing.T) {
	s := serve(t)
	c, r := dial(t, s, hi("a", false))
	answer(t, r)

	_, _ = c.Write(keep.AppendFrame(nil, frameAsk, []byte("{")))

	if _, _, err := keep.ReadFrame(r); err == nil {
		t.Error("the server went on after an action that is no JSON")
	}

	one := func(id string, s Session) map[string]json.RawMessage {
		data, _ := json.Marshal(s) //nolint:errchkjson // it always encodes
		return map[string]json.RawMessage{id: data}
	}

	for name, sent := range map[string][]byte{
		"no JSON":        keep.AppendFrame(nil, frameState, []byte("{")),
		"unknown order":  frame(frameState, stateMsg{Order: []string{"a"}}),
		"another ID":     frame(frameState, stateMsg{Changed: one("a", Session{ID: "b"})}),
		"ID to act on":   frame(frameState, stateMsg{Changed: one("a\n", Session{ID: "a\n"})}),
		"unknown status": frame(frameState, stateMsg{Changed: one("a", Session{ID: "a", Status: agent.Exited + 1})}),
		"unknown lane":   frame(frameState, stateMsg{Changed: one("a", Session{ID: "a", Lane: session.Lanes})}),
		"negative count": frame(frameState, stateMsg{Changed: one("a", Session{ID: "a", Queued: -1})}),
		"stray reply":    frame(frameReply, replyMsg{N: 7}),
	} {
		t.Run(name, func(t *testing.T) {
			var octal strings.Builder
			for _, b := range sent {
				fmt.Fprintf(&octal, `\%03o`, b)
			}

			l := script(t, 5*time.Second, `printf '{"v":1,"ok":true}\n`+octal.String()+`'; read -r _`)
			l.wait(t, Offline, "does not understand")
		})
	}
}

func TestShow(t *testing.T) {
	for _, c := range []struct {
		in, want string
		cut      bool
	}{
		{"a\tb\r\nc\x1b[31md\x00\u202e", "a b\ncd", false},
		{"12345678", "12345678", false},
		{"123456789", "12345678", true},
		{"1234567è", "1234567", true},
		{strings.Repeat("\x00", 40) + "x", "", true},
	} {
		if got, cut := Show(c.in, 8); got != c.want || cut != c.cut {
			t.Errorf("Show(%q) = %q, %v", c.in, got, cut)
		}
	}
}

// What a new note quotes is cleaned and bounded, by either side.
func TestTidyNote(t *testing.T) {
	n := session.Note{Path: "a.go", Quote: []string{"\tx :=\t\x1b[31m1\nrm\x00", strings.Repeat("è", maxQuoted)}}
	for range 2 * MaxQuote {
		n.Quote = append(n.Quote, "x")
	}

	got := tidyNote(&n)
	if len(got.Quote) != MaxQuote || got.Quote[0] != "\tx :=\t1 rm" || len(got.Quote[1]) > maxQuoted || len(n.Quote) == MaxQuote {
		t.Errorf("%d lines: %q", len(got.Quote), got.Quote[:2])
	}

	if again := tidyNote(got); !slices.Equal(again.Quote, got.Quote) {
		t.Error("it changes when it is done again")
	}
}
