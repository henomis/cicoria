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
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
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

// Notes from a PC: what names one that is not there, or is no note, changes
// nothing, and only those sent go.
func TestActNotes(t *testing.T) {
	m, s := historyModel(t)
	m.headless = true
	long := session.Note{Path: "b.go", From: 2, To: 2, Text: strings.Repeat("x", remote.MaxNote+1)}
	s.Notes = []session.Note{{Path: "a.go", From: 1, To: 1, Text: "one", Quote: []string{"q"}}, long}

	add := func(path string, from, to int) remote.Action {
		return remote.Action{Kind: remote.ActNote, Text: "x", Note: &session.Note{Path: path, From: from, To: to}}
	}

	for _, c := range []struct {
		a    remote.Action
		want string
	}{
		{remote.Action{Kind: remote.ActNote, Text: " "}, "empty"},
		{remote.Action{Kind: remote.ActNote, Text: "x"}, "no line"},
		{add("../a.go", 1, 1), "no line"},
		{add("/etc/passwd", 1, 1), "no line"},
		{add("a.go", 0, 1), "no line"},
		{add("a.go", 2, 1), "no line"},
		{remote.Action{Kind: remote.ActNote, Text: long.Text, Note: &long}, "too long"},
		{remote.Action{Kind: remote.ActNote, Text: "x", Sum: "?"}, "may have been sent"},
		{remote.Action{Kind: remote.ActNote, Text: "x", Sum: sum(long)}, "too long to be changed"},
		{remote.Action{Kind: remote.ActUnnote, Sum: "?"}, "may have been sent"},
	} {
		if _, err := m.act(s, c.a); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.a, err, c.want)
		}
	}

	if _, err := m.act(s, remote.Action{Kind: remote.ActNote, Text: "first", Sum: sum(s.Notes[0])}); err != nil {
		t.Error(err)
	}

	if len(s.Notes) != 2 || s.Notes[0].Text != "first" || len(s.Notes[0].Quote) != 1 {
		t.Fatalf("the notes are %+v", s.Notes)
	}

	sums := []string{sum(s.Notes[0])}

	if _, _, err := m.sendNoted(s, remote.Action{Sums: []string{sums[0], "?"}, Queue: true}); err == nil || len(s.Notes) != 2 {
		t.Errorf("notes that changed were sent: %v", err)
	}

	if _, _, err := m.sendNoted(s, remote.Action{Sums: sums}); err == nil || len(s.Notes) != 2 {
		t.Errorf("notes were sent to no agent: %v", err)
	}

	if _, _, err := m.sendNoted(s, remote.Action{Sums: sums, Queue: true}); err != nil {
		t.Error(err)
	}

	if len(s.Notes) != 1 || len(s.Queue) != 1 || !strings.Contains(s.Queue[0].Text, "first") {
		t.Errorf("left %+v, queued %+v", s.Notes, s.Queue)
	}

	for range 1000 {
		if _, err := m.act(s, add("a.go", 1, 1)); err != nil {
			if !strings.Contains(err.Error(), "too many notes") || !remote.NotesFit(noted(s)) {
				t.Errorf("after %d notes: %v", len(s.Notes), err)
			}

			return
		}
	}

	t.Error("there is no end to the notes")
}

// treeAt makes a repository in home, with a worktree.
func treeAt(t *testing.T, home string) (repo, top string) {
	t.Helper()

	repo, top = filepath.Join(home, "repo"), filepath.Join(home, "tree")

	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x"},
		{"-C", repo, "worktree", "add", "-q", "--detach", top},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	return repo, top
}

// What removes a worktree looks at it again: also after its teardown.
func TestRemoveTree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	repo, top := treeAt(t, home)

	nobody := func(string) (string, string) { return "", "" }
	teardown := func(script string) config.Config {
		return config.Config{Worktrees: []config.WorktreeConfig{{Repo: repo, Teardown: []string{"sh", "-c", script}}}}
	}
	remove := func(cfg config.Config, seen string, user func(string) (string, string)) (*remote.Tree, error) {
		_, left, err := removeTree(t.Context(), cfg, repo, remote.Action{Dir: "~/tree", Sum: seen}, user)
		return left, err
	}

	if left, err := remove(config.Config{}, "", func(string) (string, string) { return "busy", "1" }); left != nil ||
		err == nil || !strings.Contains(err.Error(), "busy works there") {
		t.Errorf("one in use: %+v, %v", left, err)
	}

	if left, _ := remove(teardown("exit 3"), "", nobody); left == nil || !strings.Contains(left.Kept, "teardown failed") {
		t.Errorf("a teardown that fails: %+v", left)
	}

	left, _ := remove(teardown("echo x >work"), "", nobody)
	if left == nil || !left.Lost || !strings.HasPrefix(left.Kept, notCommitted) {
		t.Fatalf("work that the teardown left: %+v", left)
	}

	// The work is no more that which the user saw.
	if more, _ := remove(teardown("echo x >more"), left.Sum, nobody); more == nil || more.Sum == left.Sum {
		t.Errorf("more work: %+v", more)
	}

	// A teardown that leaves other work each time is told of.
	left, _ = remove(config.Config{}, "", nobody)
	if other, _ := remove(teardown("date +%N >work"), left.Sum, nobody); other == nil || !other.Lost ||
		!strings.Contains(other.Kept, "have git ignore them") {
		t.Errorf("other work each time: %+v", other)
	}

	ended, stop := context.WithCancel(t.Context())
	stop()

	left, _ = remove(config.Config{}, "", nobody)
	seen := remote.Action{Dir: "~/tree", Sum: left.Sum}

	if _, _, err := removeTree(ended, config.Config{}, repo, seen, nobody); err == nil {
		t.Error("it was removed though nobody waits any more")
	}

	// Files that cannot be deleted keep it whatever the user agreed to.
	locked := filepath.Join(top, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "d"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	if stuck, _ := remove(config.Config{}, left.Sum, nobody); stuck == nil || stuck.Lost || !strings.Contains(stuck.Kept, "cannot delete") {
		t.Errorf("files that cannot be deleted: %+v", stuck)
	}

	if err := os.Chmod(locked, 0o755); err != nil {
		t.Fatal(err)
	}

	// A teardown that writes the same again is no other work.
	left, _ = remove(teardown("exit 0"), "", nobody)
	left, _ = remove(teardown("echo x >work"), left.Sum, nobody)

	if again, err := remove(teardown("echo x >work"), left.Sum, nobody); again != nil || err != nil {
		t.Errorf("work the user agreed to lose: %+v, %v", again, err)
	}

	if _, err := os.Stat(top); err == nil {
		t.Error("the worktree is still there")
	}
}

// Work that does not end does not hold back the next PC for ever.
func TestLaterGivesUp(t *testing.T) {
	defer func(d time.Duration) { askFor = d }(askFor)

	askFor = 10 * time.Millisecond
	over := make(chan struct{})

	msg, _ := later(nil, func(context.Context) func() remote.Result {
		<-over
		return nil
	})().(laterMsg)

	close(over)

	if msg.end != nil {
		t.Error("work that is not over came to something")
	}
}

// A session is found in a worktree whichever links lead to either, and when it is
// not known where it works it may be there.
func TestWorksThroughLinks(t *testing.T) {
	m, s := historyModel(t)
	home := t.TempDir()
	repo, top := treeAt(t, home)
	link := filepath.Join(t.TempDir(), "link")

	if err := errors.Join(os.Symlink(home, link), os.Mkdir(filepath.Join(top, "sub"), 0o755)); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", link)

	through := filepath.Join(link, "tree")

	for _, c := range []struct {
		what, dir string
		there     bool
	}{
		{"the link", through, true},
		{"a directory in it", filepath.Join(through, "sub"), true},
		{"a directory that is gone", filepath.Join(through, "gone", "deep"), true},
		{"a link that leads nowhere", filepath.Join(link, "lost"), true},
		{"gone elsewhere", filepath.Join(link, "tree2", "x"), false},
	} {
		if c.what == "a link that leads nowhere" {
			if err := os.Symlink(filepath.Join(home, "nowhere"), c.dir); err != nil {
				t.Fatal(err)
			}
		}

		s.Dir = c.dir

		found := m.listWorktrees(repo)()
		if len(found.list) != 1 || (found.list[0].user != "") != c.there || (m.workingIn(top) != nil) != c.there {
			t.Errorf("%s: listed %+v, working there: %v", c.what, found.list, m.workingIn(top) != nil)
		}

		ask := remote.Action{Dir: treeNow(worktreeMsg{path: through}).Path}
		if _, _, err := removeTree(t.Context(), m.cfg, repo, ask, m.worksIn()); (err != nil) != c.there ||
			err != nil && !strings.Contains(err.Error(), "works there") {
			t.Errorf("%s: %v", c.what, err)
		}

		if _, err := os.Stat(top); c.there != (err == nil) {
			t.Fatalf("%s: the worktree is there: %v", c.what, err == nil)
		}

		if !c.there {
			return
		}
	}
}

// A worktree inside another one, or work that cannot be told, keeps it whatever
// the user agreed to.
func TestTreeWithMoreInside(t *testing.T) {
	home := t.TempDir()
	repo, top := treeAt(t, home)
	inner := filepath.Join(top, "ignored", "inner")

	git := func(args ...string) {
		t.Helper()

		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	if err := os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("ignored/\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	git("-C", repo, "worktree", "add", "-q", "--detach", inner)

	if w := checkWorktree(top); w.lost || !strings.Contains(w.kept, "ignored/inner is inside it") {
		t.Errorf("with a worktree inside: %+v", w)
	}

	if w := checkWorktree(inner); w.kept != "" {
		t.Errorf("the one inside: %+v", w)
	}

	// The user agreed before it was there.
	m, _ := historyModel(t)
	m.offerDiscardWorktree(worktreeMsg{path: top, kept: notCommitted, lost: true})

	if msg, _ := m.confirm.yes()().(worktreeMsg); !strings.Contains(msg.kept, "is inside it") {
		t.Errorf("removed anyway: %+v", msg)
	}

	git("-C", repo, "worktree", "remove", inner)
	git("clone", "-q", repo, filepath.Join(top, "nested"))

	now := treeNow(checkWorktree(top))
	if now.Lost || now.Sum != "" || !strings.Contains(now.Kept, "nested is another repository") {
		t.Errorf("with a repository inside: %+v", now)
	}

	b, _ := newBox(t)
	b.m.stillThere(&there{b.m.links[0], "box", "1"}, &now, b.m.lastKey)

	if c := b.m.confirm; c == nil || !strings.Contains(c.question, "open a shell") || !strings.Contains(c.question, "by hand") {
		t.Errorf("it asks %+v", c)
	}
}
