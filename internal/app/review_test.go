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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

func TestFileIntent(t *testing.T) {
	m := timelineModel(t, 100, 30)
	id := m.sessions[0].ID
	lines := m.fileIntent(id, "api.go", time.Time{})
	text := strings.Join(lines, "")
	// The diff is headed by the lines as they are, with one blank line under.
	if !strings.HasSuffix(text, "”\n\n") || strings.Count(text, "\n\n") != 1 {
		t.Errorf("blank lines in the intent: %q", text)
	}
	if !strings.Contains(text, "your prompt “fix it”") || !strings.Contains(text, "“done”") || strings.Contains(text, "earlier") {
		t.Errorf("intent = %q", text)
	}
	for _, l := range lines {
		for _, p := range []string{"+", "-", "@@", "diff "} {
			if strings.HasPrefix(l, p) {
				t.Errorf("%q looks like a line of a diff", l)
			}
		}
	}
	// A turn that wrote the file through the shell does not name it in its
	// end: the time the file was written finds it.
	start := time.Now()
	m.history.Record(session.Event{T: start, S: id, K: session.KindTurnStart, V: "cicoria"})
	m.history.Record(session.Event{T: start.Add(time.Minute), S: id, K: session.KindTurnEnd, X: "ran sed"})
	text = strings.Join(m.fileIntent(id, "api.go", start.Add(30*time.Second)), "")
	if !strings.Contains(text, "a message from cicoria") || !strings.Contains(text, "“ran sed”") || !strings.Contains(text, "and 1 earlier turn(s)") {
		t.Errorf("written in the second turn: %q", text)
	}
	// Written after every turn ended: the last turn that named it.
	if text := strings.Join(m.fileIntent(id, "api.go", start.Add(time.Hour)), ""); !strings.Contains(text, "your prompt “fix it”") {
		t.Errorf("written between turns: %q", text)
	}
	if lines := m.fileIntent(id, "other.go", time.Time{}); lines != nil {
		t.Errorf("a file no turn changed has intent %q", lines)
	}
}

func TestUnreadSettles(t *testing.T) {
	m, s := historyModel(t)
	now := time.Now()
	s.Touched["api.go"], s.Touched["done.go"] = now, now
	m.shown, m.trees = m.project(), map[string]*ui.Tree{}
	// A look that failed lists nothing: no file is taken to have left.
	m.applyRefresh(refreshMsg{dir: m.project()})
	if !s.Unread("api.go") || !s.Unread("done.go") {
		t.Error("a failed look cleared the unread files")
	}
	m.applyRefresh(refreshMsg{dir: m.project(), repo: true, changes: []git.Change{{Path: "api.go"}}})
	if !s.Unread("api.go") || s.Unread("done.go") {
		t.Errorf("unread: api.go %v, committed done.go %v", s.Unread("api.go"), s.Unread("done.go"))
	}
	// Narrowed to a commit, nothing is shown unread: nothing can be read there.
	if rows := m.renderChanges(rect{0, 0, 40, 5}); !strings.Contains(ansi.Strip(rows[0]), "1 unread") || !strings.Contains(ansi.Strip(rows[1]), "M•api.go") {
		t.Errorf("unread row:\n%s", ansi.Strip(strings.Join(rows, "\n")))
	}
	m.commit = "abc"
	if rows := ansi.Strip(strings.Join(m.renderChanges(rect{0, 0, 40, 5}), "\n")); strings.Contains(rows, "unread") || strings.Contains(rows, "•") {
		t.Errorf("narrowed to a commit:\n%s", rows)
	}
}

// A file written in a turn counts as the agent's, even through the shell
// and on a line already changed; one written before the turn does not.
func TestWrittenSince(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(name, text string, at time.Time) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now().Add(-time.Minute)
	old := start.Add(-time.Hour)
	write("kept.txt", "a\n", old)
	write("edited.txt", "a\n", old)
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "init")
	write("edited.txt", "b\n", old)        // changed before the turn
	write("before.txt", "x\n", old)        // new, before the turn
	write("edited.txt", "c\n", time.Now()) // one more character on the changed line, in the turn
	write("new.txt", "y\n", time.Now())

	got := writtenSince(dir, start)
	if len(got) != 2 || got["edited.txt"].IsZero() || got["new.txt"].IsZero() {
		t.Errorf("written in the turn: %v", got)
	}

	m, s := historyModel(t)
	hook := time.Now().Add(time.Hour)
	s.Touched["new.txt"] = hook
	m.applyTouched(touchedMsg{s.ID, got})
	if !s.Touched["new.txt"].Equal(hook) || s.Touched["edited.txt"].IsZero() || !s.Unread("edited.txt") {
		t.Errorf("touched = %v", s.Touched)
	}
}
