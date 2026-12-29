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
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/git"
)

// The number of changes on the page is that of the files it lists, not of
// all that changed since the session started.
func TestWebCountsWhatItLists(t *testing.T) {
	m, s := historyModel(t)
	s.Web = true

	commit := func(name string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(s.Dir, name), []byte("a\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		for _, args := range [][]string{{"add", "."}, {"commit", "-qm", name}} {
			cmd := exec.Command("git", append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)

			cmd.Dir = s.Dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
	}

	if out, err := exec.Command("git", "init", "-q", s.Dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}

	commit("a")

	s.Base, _ = git.Head(s.Dir)

	commit("b")
	commit("c")

	if err := os.WriteFile(filepath.Join(s.Dir, "new"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		uncommitted, watch bool
		want               int
	}{
		{true, false, 1},  // new
		{true, true, 0},   // a file git does not know is not shown to who watches
		{false, false, 3}, // b, c and new
		{false, true, 2},
	} {
		s.Uncommitted, s.WebWatch = tt.uncommitted, tt.watch
		m.board.polling = false
		m.Update(m.pollBoard()())

		if ws := m.webSession(s, time.Now(), false); ws.Changed != tt.want || ws.Commits != 2 {
			t.Errorf("uncommitted %v, watch %v: %d files, %d commits, want %d, 2", tt.uncommitted, tt.watch, ws.Changed, ws.Commits, tt.want)
		}
	}
}
