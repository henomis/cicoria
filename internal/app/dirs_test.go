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
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/session"
)

// tree creates directories (names ending in "/") and files under a new root.
func tree(t *testing.T, names ...string) string {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range names {
		path := filepath.Join(root, name)
		if name[len(name)-1] == '/' {
			err = os.MkdirAll(path, 0o755)
		} else {
			err = os.WriteFile(path, nil, 0o644)
		}

		if err != nil {
			t.Fatal(err)
		}
	}

	return root
}

func TestTilde(t *testing.T) {
	t.Setenv("HOME", "/home/me")

	for in, want := range map[string]string{
		"/home/me":       "~",
		"/home/me/src/a": "~/src/a",
		"/home/meow/src": "/home/meow/src",
		"/srv/work":      "/srv/work",
	} {
		if got := tilde(in); got != want {
			t.Errorf("tilde(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveDir(t *testing.T) {
	home := tree(t, "src/app/", "src/notes.txt")
	t.Setenv("HOME", home)
	base := filepath.Join(home, "src")

	for text, want := range map[string]string{
		"":                         base,
		"app":                      filepath.Join(base, "app"),
		"app/":                     filepath.Join(base, "app"),
		"..":                       home,
		"~/src/app":                filepath.Join(base, "app"),
		"~":                        home,
		filepath.Join(base, "app"): filepath.Join(base, "app"),
	} {
		got, err := resolveDir(base, text)
		if err != nil || got != want {
			t.Errorf("resolveDir(%q) = %q, %v; want %q", text, got, err, want)
		}
	}

	for _, text := range []string{"missing", "notes.txt", "~/nope"} {
		if got, err := resolveDir(base, text); err == nil {
			t.Errorf("resolveDir(%q) = %q, want an error", text, got)
		}
	}
}

func TestCompleteDir(t *testing.T) {
	home := tree(t, "src/alpha/", "src/alpine/", "src/beta/", "src/.hidden/", "src/almanac.txt", "src/beta/deep/")
	t.Setenv("HOME", home)
	base := filepath.Join(home, "src")

	for text, want := range map[string]string{
		"b":           "beta/",       // the only match, ready for the next part
		"al":          "alp",         // what alpha and alpine share; the file does not count
		"alp":         "alp",         // nothing more to add
		"x":           "x",           // no match
		"beta/":       "beta/deep/",  // inside a directory
		"~/src/be":    "~/src/beta/", // keeps the form it was typed in
		"~":           "~/",
		".h":          ".hidden/",      // hidden only when asked for
		base + "/bet": base + "/beta/", // absolute
	} {
		if got, _ := completeDir(base, text); got != want {
			t.Errorf("completeDir(%q) = %q, want %q", text, got, want)
		}
	}

	// With nothing typed, hidden directories are not among the candidates.
	if got, list := completeDir(base, ""); got != "" || len(list) != 3 {
		t.Errorf("completeDir(\"\") = %q %q, want nothing in common and three matches", got, list)
	}

	// Several matches are listed; one is not.
	if got, list := completeDir(base, "al"); got != "alp" || strings.Join(list, " ") != "alpha/ alpine/" {
		t.Errorf("completeDir(\"al\") = %q %q", got, list)
	}

	if _, list := completeDir(base, "b"); list != nil {
		t.Errorf("completeDir(\"b\") lists %q", list)
	}
}

func TestMatchLine(t *testing.T) {
	list := []string{"api/", "cmd/", "internal/", "web/"}
	for _, tt := range []struct {
		from, width int
		want        string
		n           int
	}{
		{0, 40, " api/  cmd/  internal/  web/", 4},
		{0, 23, " api/  cmd/  1-2 of 4", 2},
		{2, 23, " internal/  3-3 of 4", 1},
		{3, 23, " web/  4-4 of 4", 1},
		{2, 14, " 3 of 4  inte…", 1},
	} {
		got, n := matchLine(list, tt.from, tt.width)
		if got = strings.TrimRight(got, " "); got != tt.want || n != tt.n {
			t.Errorf("matchLine(%d, %d) = %q %d, want %q %d", tt.from, tt.width, got, n, tt.want, tt.n)
		}
	}

	// One-letter names that fill the line exactly all fit.
	if got, n := matchLine(strings.Split("abcdefgh", ""), 0, 23); n != 8 {
		t.Errorf("matchLine lists %d of 8 names: %q", n, got)
	}
}

// Tab again shows the next matches, and the first again after the last; any
// other key, or a paste, closes the list.
func TestTabPagesMatches(t *testing.T) {
	base := tree(t, "api/", "cmd/", "internal/", "web/")
	m := &Model{width: 23, prompt: &prompt{
		complete: func(text string) (string, []string) { return completeDir(base, text) },
	}}
	tab := tea.KeyPressMsg{Code: tea.KeyTab}

	for i, want := range []int{0, 2, 3, 0} {
		m.promptKey(tab)

		if m.prompt.from != want || len(m.prompt.matches) != 4 {
			t.Errorf("tab %d shows from %d of %q, want from %d", i+1, m.prompt.from, m.prompt.matches, want)
		}
	}

	// The screen shows the page tab went to.
	m.height = 10
	m.promptKey(tab)

	if got := m.View().Content; !strings.Contains(got, "internal/  3-3 of 4") {
		t.Errorf("the screen does not show the second page:\n%s", got)
	}

	m.promptKey(tea.KeyPressMsg{Code: 'w', Text: "w"})

	if m.prompt.matches != nil || m.prompt.from != 0 {
		t.Errorf("typing keeps %q from %d", m.prompt.matches, m.prompt.from)
	}

	m.prompt.input.Set("")
	m.promptKey(tab)
	m.Update(tea.PasteMsg{Content: "w"})
	m.promptKey(tab)

	if got := m.prompt.input.Value(); got != "web/" {
		t.Errorf("tab after a paste gives %q, want web/", got)
	}
}

func TestPaneTitle(t *testing.T) {
	const head = "s · claude · idle"
	for _, tt := range []struct {
		dir, branch string
		room        int
		want        string
	}{
		{"~/app", "main", 60, "s · claude · idle · ~/app · main"},
		// Outside a repository there is no branch to name.
		{"~/app", "", 60, "s · claude · idle · ~/app"},
		// A long path keeps its end, which is the directory's name.
		{"/private/var/folders/very/long/path/other", "", 40, "s · claude · idle · …ery/long/path/other"},
		// The directory gives way first, and keeps its end.
		{"~/work/projects/app", "feature/login", 50, "s · claude · idle · …/projects/app · feature/login"},
		{"~/work/projects/app", "feature/login", 48, "s · claude · idle · …rojects/app · feature/login"},
		// Then a long branch is cut in the middle.
		{"~/work/projects/app", "feature/a-very-long-branch-name", 50, "s · claude · idle · …rojects/app · feature…ch-name"},
		{"~/app", "feature/a-very-long-branch-name", 46, "s · claude · idle · ~/app · feature/a…nch-name"},
		// With no room for both, the branch is what stays.
		{"~/work/projects/app", "feature/a-very-long-branch-name", 40, "s · claude · idle · featur…-name"},
	} {
		got := paneTitle(head, tt.dir, tt.branch, tt.room)
		if got != tt.want {
			t.Errorf("paneTitle(%q, %q, %d) = %q, want %q", tt.dir, tt.branch, tt.room, got, tt.want)
		}

		if ansi.StringWidth(got) > tt.room {
			t.Errorf("paneTitle(%q, %q, %d) = %q is %d wide", tt.dir, tt.branch, tt.room, got, ansi.StringWidth(got))
		}
	}
}

func TestLasting(t *testing.T) {
	for want, ago := range map[string]time.Duration{
		"":    30 * time.Second,
		"1m":  90 * time.Second,
		"59m": 59*time.Minute + 30*time.Second,
		"2h":  2*time.Hour + time.Minute,
		"4d":  100 * time.Hour,
	} {
		s := &session.Session{Since: time.Now().Add(-ago)}
		if got := lasting(s); got != want {
			t.Errorf("lasting after %v = %q, want %q", ago, got, want)
		}
	}

	if got := lasting(&session.Session{}); got != "" {
		t.Errorf("lasting of a session that never started = %q", got)
	}
}
