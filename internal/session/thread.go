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
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/henomis/cicoria/internal/agent"
)

// EntryKind is what an entry of a conversation is.
type EntryKind string

// What a conversation is made of.
const (
	// EntryUser is a message for the agent, EntryAgent its words, EntryTool
	// a use of a tool, EntryAnswer what the user answered to a question, and
	// EntryNote something that happened to the turn.
	EntryUser   EntryKind = "user"
	EntryAgent  EntryKind = "agent"
	EntryTool   EntryKind = "tool"
	EntryAnswer EntryKind = "answer"
	EntryNote   EntryKind = "note"
)

// What a note says.
const (
	noteStopped = "You stopped the turn"
	noteFailed  = "The turn ended on an error"
)

const (
	// maxEntries and maxThread bound the conversation kept of a session, in
	// entries and in bytes of text, and maxEntry one message of it.
	maxEntries = 400
	maxThread  = 256 << 10
	maxEntry   = 64 << 10
)

// overtake is how late a piece of a message may come after what followed it.
// Each hook of an agent is a process of its own, so that the tool a message
// announces, or the end of its turn, can be told before the message is.
// shortcut: half a second is a guess, between the milliseconds hooks take and
// the second an agent needs to say something new; order by a time in the
// payload when agents give one.
const overtake = 500 * time.Millisecond

// Entry is one thing said or done in a conversation.
type Entry struct {
	// N numbers the entries of a session, from 1. Rev is the revision of
	// the conversation that last changed the entry.
	N    int       `json:"n"`
	Rev  int       `json:"-"`
	At   time.Time `json:"at"`
	Kind EntryKind `json:"kind"`
	// Text is what was said, and Tool what was used.
	Text string      `json:"text,omitempty"`
	Tool *agent.Tool `json:"tool,omitempty"`

	// id is the agent's own name for a message that comes in pieces, by
	// their place in it. whole says Text is all of it, so that a piece that
	// comes late adds nothing.
	id     string
	pieces map[int]string
	whole  bool
	// taken says the agent began to answer a message.
	taken bool
}

// Thread is the conversation of a session, as cicoria sent it and the agent
// reported it. It is kept in memory only, and only its latest part.
type Thread struct {
	entries []Entry
	n, rev  int
	size    int
	// turn is the number of the last entry before the turn began.
	turn int
}

// Rev is the revision of the conversation: it grows with each change.
func (t *Thread) Rev() int { return t.rev }

// Entries returns a copy of the conversation, the oldest entry first.
func (t *Thread) Entries() []Entry { return slices.Clone(t.entries) }

// Sent records a message cicoria gave the agent.
func (t *Thread) Sent(text string, now time.Time) {
	t.add(Entry{At: now, Kind: EntryUser, Text: text})
}

// Answered records the answer the user gave to a question.
func (t *Thread) Answered(label string, now time.Time) {
	if label != "" {
		t.add(Entry{At: now, Kind: EntryAnswer, Text: label})
	}
}

// Stopped records that the user stopped the turn.
func (t *Thread) Stopped(now time.Time) { t.note(noteStopped, now) }

// note records what happened to the turn, once.
func (t *Thread) note(text string, now time.Time) {
	if last := len(t.entries) - 1; last >= 0 && t.entries[last].Kind == EntryNote && t.entries[last].Text == text {
		return
	}

	t.add(Entry{At: now, Kind: EntryNote, Text: text})
}

func (t *Thread) add(e Entry) {
	e.Text = clip(e.Text)
	t.n++
	t.rev++
	e.N, e.Rev = t.n, t.rev
	t.entries = append(t.entries, e)
	t.size += e.size()

	for len(t.entries) > maxEntries || t.size > maxThread && len(t.entries) > 1 {
		t.size -= t.entries[0].size()
		t.entries = t.entries[1:]
	}
}

// rewrite gives entry i another text.
func (t *Thread) rewrite(i int, text string) {
	e := &t.entries[i]
	t.size -= e.size()
	e.Text = clip(text)
	t.size += e.size()
	t.rev++
	e.Rev = t.rev
}

func (e *Entry) size() int {
	n := len(e.Text)
	if e.Tool != nil {
		n += len(e.Tool.Name) + len(e.Tool.Detail)
	}

	return n
}

// clip bounds a text, without cutting a character in two.
func clip(text string) string {
	if len(text) <= maxEntry {
		return text
	}

	return strings.ToValidUTF8(text[:maxEntry], "") + "…"
}

// follow adds what the agent reported. using is the tool it was about to use
// before: agents report one again when they ask for permission.
func (t *Thread) follow(u agent.Update, using agent.Tool, now time.Time) {
	if u.TurnStarted {
		t.turn = t.n
	}

	if u.TurnStarted && strings.TrimSpace(u.Text) != "" {
		t.taken(u.Text, now)
	}

	if u.Said != "" {
		t.said(u, now)
	}

	if u.Tool.Name != "" && u.Tool != using {
		tool := u.Tool
		t.add(Entry{At: now, Kind: EntryTool, Tool: &tool})
	}

	if u.TurnEnded && strings.TrimSpace(u.Answer) != "" {
		t.ended(u.Answer, now)
	}

	if u.Interrupted {
		t.Stopped(now)
	}

	if u.Failed {
		t.note(noteFailed, now)
	}
}

// taken records the message a turn starts for. One that cicoria sent is
// there already.
func (t *Thread) taken(text string, now time.Time) {
	// Claude Code starts a turn by itself when work in the background ends.
	if strings.HasPrefix(text, "<task-notification>") {
		return
	}

	for i := len(t.entries) - 1; i >= 0; i-- {
		e := &t.entries[i]
		if e.Kind != EntryUser {
			continue
		}

		// Messages are taken in order: one before it was never reported.
		if e.taken {
			break
		}

		if sameWords(e.Text, text) {
			e.taken = true
			return
		}
	}

	t.add(Entry{At: now, Kind: EntryUser, Text: text, taken: true})
}

// said adds a piece of what the agent says to the message it is part of.
func (t *Thread) said(u agent.Update, now time.Time) {
	last := len(t.entries) - 1

	for i := last; i >= 0 && u.SaidID != ""; i-- {
		if t.entries[i].id == u.SaidID {
			t.piece(i, u.SaidN, u.Said)
			return
		}
	}

	if strings.TrimSpace(u.Said) == "" {
		return
	}

	// The end of the turn may have told the message already.
	for i := last; i >= 0 && now.Sub(t.entries[i].At) < overtake; i-- {
		if e := &t.entries[i]; e.whole && e.id == "" && within(u.Said, e.Text) {
			e.id = u.SaidID
			return
		}
	}

	e := Entry{At: now, Kind: EntryAgent, Text: u.Said, id: u.SaidID}
	if e.id != "" {
		e.pieces = map[int]string{u.SaidN: u.Said}
	}

	t.add(e)

	// It goes before the tools it announced. Entries keep their numbers, which
	// are their places: what they hold moves.
	for i := len(t.entries) - 1; i > 0; i-- {
		a, b := &t.entries[i-1], &t.entries[i]
		if a.Kind != EntryTool || now.Sub(a.At) >= overtake {
			break
		}

		*a, *b = *b, *a
		a.N, b.N = b.N, a.N
		a.Rev, b.Rev = t.rev, t.rev
	}
}

// piece puts a piece of the message of entry i in its place.
func (t *Thread) piece(i, n int, text string) {
	e := &t.entries[i]
	if e.whole || len(e.Text) >= maxEntry {
		return
	}

	e.pieces[n] = text

	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(e.pieces)) {
		b.WriteString(e.pieces[k])
	}

	t.rewrite(i, b.String())
}

// ended records what the agent said last in its turn. The message is there
// already, in whole or in part, when its pieces were told. An earlier turn is
// not looked at: one the agent starts by itself has no message of the user.
func (t *Thread) ended(answer string, now time.Time) {
	tool := false

	for i := len(t.entries) - 1; i >= 0 && t.entries[i].N > t.turn && t.entries[i].Kind != EntryUser; i-- {
		e := &t.entries[i]
		tool = tool || e.Kind == EntryTool

		if e.Kind != EntryAgent || !e.partOf(answer) {
			continue
		}

		// Told in pieces before a tool, it is another message, not the last.
		if tool && e.pieces != nil {
			break
		}

		// Without pieces it is one of the entries the answer went over.
		if e.pieces != nil && !e.whole {
			e.whole = true

			t.rewrite(i, answer)
		}

		return
	}

	t.add(Entry{At: now, Kind: EntryAgent, Text: answer, whole: true})
}

// partOf reports whether what was told of a message so far is in text.
func (e *Entry) partOf(text string) bool {
	if e.whole || len(e.pieces) == 0 {
		return within(e.Text, text)
	}

	for _, p := range e.pieces {
		if !within(p, text) {
			return false
		}
	}

	return true
}

// within reports whether the words of part are in text, in a row.
func within(part, text string) bool {
	return strings.Contains(strings.Join(strings.Fields(text), " "), strings.Join(strings.Fields(part), " "))
}

func sameWords(a, b string) bool { return slices.Equal(strings.Fields(a), strings.Fields(b)) }
