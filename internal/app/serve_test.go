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
	"strings"
	"testing"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
)

// What a PC asks of a session whose agent is not running, or of a text it saw
// only a part of.
func TestAct(t *testing.T) {
	m, s := historyModel(t)
	m.headless = true
	s.Status, s.Conversation = agent.Exited, "conv"
	long := strings.Repeat("x", remote.MaxMessage+1)
	s.Queue = []session.Message{{Text: "a"}, {Text: long}, {Text: "b", Sender: "other"}}

	seen := func(i int) string { return sum(s.Queue[i]) }

	for _, c := range []struct {
		a    remote.Action
		want string
	}{
		{remote.Action{Kind: "dance"}, "does not know"},
		{remote.Action{Kind: remote.ActSend, Text: "x"}, "not running"},
		{remote.Action{Kind: remote.ActInterrupt}, "not running"},
		{remote.Action{Kind: remote.ActAnswer, Text: "Yes"}, "not running"},
		{remote.Action{Kind: remote.ActQueue, Text: " \n"}, "empty"},
		{remote.Action{Kind: remote.ActRename}, "empty"},
		{remote.Action{Kind: remote.ActNext, Sum: seen(0)}, "stays in the queue"},
		{remote.Action{Kind: remote.ActNext, Sum: seen(1)}, "not the first"},
		{remote.Action{Kind: remote.ActChange, Index: 1, Sum: seen(1), Text: "y"}, "too long"},
		{remote.Action{Kind: remote.ActChange, Index: 0, Sum: "?", Text: "y"}, "not queued any more"},
		{remote.Action{Kind: remote.ActMove, Index: 0, Sum: seen(0)}, "cannot go further"},
		{remote.Action{Kind: remote.ActRemove, Index: -1, Sum: "?"}, "not queued any more"},
		{remote.Action{Kind: remote.ActDescribe, Text: strings.Repeat("x", remote.MaxDescription+1)}, "too long"},
	} {
		if _, err := m.act(s, c.a); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.a, err, c.want)
		}
	}

	if len(s.Queue) != 3 || s.Queue[0].Text != "a" || s.Conversation != "conv" {
		t.Fatalf("something was done: %+v", s)
	}

	if _, err := m.act(s, remote.Action{Kind: remote.ActMove, Sum: seen(0), Down: true}); err != nil || s.Queue[1].Text != "a" {
		t.Errorf("moved down: %v, %q", err, s.Queue[1].Text)
	}

	r := m.describe(s, s.Since)
	if !r.Resumes || r.Queued != 3 || r.Queue[2].From != "other" || r.Queue[1].Sum != seen(1) || !r.Reports {
		t.Errorf("a PC is told %+v", r)
	}
}

// A server never asks what becomes of the worktree of a closed session.
func TestServerKeepsWorktree(t *testing.T) {
	m, _ := historyModel(t)
	m.headless = true

	if cmd := m.askRemoveWorktree(t.TempDir()); cmd != nil || m.confirm != nil || !strings.Contains(m.message, "worktree kept") {
		t.Errorf("it says %q, and asks %+v", m.message, m.confirm)
	}
}
