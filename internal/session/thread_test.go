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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/agent"
)

// kept writes a conversation in short, one string an entry.
func kept(t *Thread) []string {
	out := make([]string, 0, len(t.Entries()))

	for _, e := range t.Entries() {
		text := e.Text
		if e.Tool != nil {
			text = e.Tool.Name + " " + e.Tool.Detail
		}

		out = append(out, string(e.Kind)+": "+text)
	}

	return out
}

func TestThread(t *testing.T) {
	s := New("1", "a", "/w", agent.NewClaude(nil))
	now := time.Now()
	bash := agent.Tool{Name: "Bash", Detail: "go test"}
	working := func(u agent.Update) agent.Update {
		u.Status, u.HasStatus = agent.Working, true
		return u
	}

	// A turn Claude Code starts by itself is not a message of the user.
	s.Apply(working(agent.Update{TurnStarted: true, Text: "<task-notification>\n<task-id>b1</task-id>"}), true, now)

	// A message cicoria sent is not there twice once the agent takes it.
	s.Thread.Sent("fix it\n", now)

	for _, u := range []agent.Update{
		working(agent.Update{TurnStarted: true, Text: "fix it"}),
		{Said: "I will ", SaidID: "m1"},
		{Said: "test.", SaidID: "m1", SaidN: 1},
		working(agent.Update{Tool: bash}),
		// Asking for permission names the same tool again.
		{Status: agent.NeedsInput, HasStatus: true, Tool: bash},
		working(agent.Update{}),
		working(agent.Update{Tool: bash}),
		{Said: "All good.\n", SaidID: "m2"},
		{Status: agent.Idle, HasStatus: true, TurnEnded: true, Answer: "All good."},
		// The same words typed again are another message.
		working(agent.Update{TurnStarted: true, Text: "fix it"}),
		{Status: agent.Idle, HasStatus: true, Failed: true},
		{Status: agent.Idle, HasStatus: true, Failed: true},
		working(agent.Update{TurnStarted: true, Text: "again"}),
		{Status: agent.Idle, HasStatus: true, TurnEnded: true, Answer: "All good."},
	} {
		now = now.Add(time.Second)
		s.Apply(u, true, now)
	}

	want := []string{
		"user: fix it\n", "agent: I will test.", "tool: Bash go test", "tool: Bash go test", "agent: All good.",
		"user: fix it", "note: " + noteFailed, "user: again", "agent: All good.",
	}
	if got := kept(&s.Thread); !slices.Equal(got, want) {
		t.Errorf("thread:\n got %q\nwant %q", got, want)
	}

	// What came of an entry shows in its revision.
	if e := s.Thread.Entries()[1]; e.Rev <= e.N {
		t.Errorf("a message that grew has revision %d", e.Rev)
	}
}

// TestThreadOrder puts back in order what the hooks of an agent, each a
// process of its own, tell a moment too early or too late.
func TestThreadOrder(t *testing.T) {
	s := New("1", "a", "/w", agent.NewClaude(nil))
	now := time.Now()
	read := agent.Tool{Name: "Read", Detail: "go.mod"}

	for _, step := range []struct {
		after time.Duration
		u     agent.Update
	}{
		{0, agent.Update{TurnStarted: true, Text: "go"}},
		// The tool is told before the words that announce it.
		{time.Second, agent.Update{Tool: read}},
		{time.Millisecond, agent.Update{Said: "I will read it.", SaidID: "m1"}},
		// The last piece comes before the first, and the end of the turn
		// before both.
		{2 * time.Second, agent.Update{TurnEnded: true, Answer: "One.\nTwo.\nThree."}},
		{time.Millisecond, agent.Update{Said: "Three.", SaidID: "m2", SaidN: 1}},
		{time.Millisecond, agent.Update{Said: "One.\nTwo.\n", SaidID: "m2"}},
		// The end of the turn comes between two pieces, and the next message
		// before the last.
		{time.Second, agent.Update{TurnStarted: true, Text: "more"}},
		{time.Second, agent.Update{Said: "Five.", SaidID: "m3", SaidN: 1}},
		{time.Millisecond, agent.Update{TurnEnded: true, Answer: "Four.\nFive."}},
		{time.Millisecond, agent.Update{TurnStarted: true, Text: "next"}},
		{time.Millisecond, agent.Update{Said: "Four.\n", SaidID: "m3"}},
		{time.Second, agent.Update{Said: "b", SaidID: "m4", SaidN: 1}},
		{time.Millisecond, agent.Update{Said: "a", SaidID: "m4"}},
	} {
		now = now.Add(step.after)
		s.Apply(step.u, true, now)
	}

	want := []string{
		"user: go", "agent: I will read it.", "tool: Read go.mod", "agent: One.\nTwo.\nThree.",
		"user: more", "agent: Four.\nFive.", "user: next", "agent: ab",
	}
	if got := kept(&s.Thread); !slices.Equal(got, want) {
		t.Errorf("thread:\n got %q\nwant %q", got, want)
	}

	for i, e := range s.Thread.Entries() {
		if e.N != i+1 {
			t.Errorf("entry %d has number %d", i+1, e.N)
		}
	}
}

// A message is taken in the order it was sent: one the agent never reported
// does not take the place of the same words typed later.
func TestThreadTaken(t *testing.T) {
	var th Thread

	now := time.Now()
	th.Sent("go on", now)
	th.Sent("one", now)
	th.Sent("two", now)

	for _, text := range []string{"one", "two", "go on"} {
		th.follow(agent.Update{TurnStarted: true, Text: text}, agent.Tool{}, now)
	}

	want := []string{"user: go on", "user: one", "user: two", "user: go on"}
	if got := kept(&th); !slices.Equal(got, want) {
		t.Errorf("thread:\n got %q\nwant %q", got, want)
	}
}

// The end of a turn, told before its last message, leaves alone a shorter
// message told before a tool.
func TestThreadEndedEarly(t *testing.T) {
	var th Thread

	now := time.Now()

	for _, u := range []agent.Update{
		{TurnStarted: true, Text: "go"},
		{Said: "Done.", SaidID: "m1"},
		{Tool: agent.Tool{Name: "Bash", Detail: "go test"}},
		{TurnEnded: true, Answer: "Done. All good."},
		{Said: "Done. All good.", SaidID: "m2"},
	} {
		now = now.Add(time.Millisecond)
		th.follow(u, agent.Tool{}, now)
	}

	want := []string{"user: go", "agent: Done.", "tool: Bash go test", "agent: Done. All good."}
	if got := kept(&th); !slices.Equal(got, want) {
		t.Errorf("thread:\n got %q\nwant %q", got, want)
	}
}

// A turn the agent starts by itself has an answer of its own, also when it
// repeats the one before.
func TestThreadOwnTurn(t *testing.T) {
	var th Thread

	now := time.Now()

	for _, u := range []agent.Update{
		{TurnStarted: true, Text: "go"},
		{TurnEnded: true, Answer: "Done."},
		{TurnStarted: true, Text: "<task-notification>x"},
		{TurnEnded: true, Answer: "Done. It found 3 bugs."},
	} {
		now = now.Add(time.Second)
		th.follow(u, agent.Tool{}, now)
	}

	want := []string{"user: go", "agent: Done.", "agent: Done. It found 3 bugs."}
	if got := kept(&th); !slices.Equal(got, want) {
		t.Errorf("thread:\n got %q\nwant %q", got, want)
	}
}

func TestThreadBounds(t *testing.T) {
	var th Thread
	for range maxEntries + 5 {
		th.Sent("x", time.Now())
	}

	if e := th.Entries(); len(e) != maxEntries || e[0].N != 6 {
		t.Errorf("%d entries from %d", len(e), e[0].N)
	}

	for range 10 {
		th.Sent(strings.Repeat("é", maxEntry), time.Now())
	}

	size := 0
	for _, e := range th.Entries() {
		size += len(e.Text)
	}

	if size > maxThread || size != th.size {
		t.Errorf("%d bytes kept, counted %d", size, th.size)
	}
}
