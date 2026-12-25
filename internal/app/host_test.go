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
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/remote"
)

// What a PC reads stays in the directory of the session, whatever leads out of
// it. A link is followed inside it, as here.
func TestReaderStaysInside(t *testing.T) {
	m, s := historyModel(t)
	out := t.TempDir()
	in := func(name string) string { return filepath.Join(m.dir, name) }

	secret := filepath.Join(out, "secret")
	for _, err := range []error{
		os.WriteFile(secret, []byte("secret\n"), 0o600),
		os.WriteFile(in("a.txt"), []byte("text\n"), 0o600),
		os.WriteFile(in("b"), []byte("a\x00b"), 0o600),
		os.Mkdir(in("dir"), 0o700),
		os.Symlink("../a.txt", in("dir/near")),
		os.Symlink(in("a.txt"), in("whole")),
		os.Symlink(secret, in("far")),
		os.Symlink(out, in("out")),
		syscall.Mkfifo(in("pipe"), 0o600),
		os.Symlink("pipe", in("to-pipe")),
		os.Mkdir(filepath.Join(out, "sub"), 0o700),
		os.Symlink(filepath.Join(out, "sub"), in("deep")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// What waits for the end of a pipe is ended.
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()

	read := func(kind remote.QueryKind, path string, asked bool) remote.Answer {
		q := remote.Query{Kind: kind, Path: path, Untracked: true, Open: []string{"out", "..", "../x"}}
		return m.reader(s, m.dir, q, asked)(ctx)
	}

	for path, want := range map[string]remote.Answer{
		"a.txt":      {Text: "text\n", Size: 5},
		"dir/near":   {Text: "text\n", Size: 5},
		"whole":      {Text: "text\n", Size: 5},
		"b":          {Binary: true, Size: 3},
		"dir":        {Dir: true},
		"far":        {Problem: remote.ErrOutside.Error()},
		"out/secret": {Problem: remote.ErrOutside.Error()},
		"../x":       {Problem: "no such file"},
		"pipe":       {Problem: "not a file with a text"},
	} {
		got := read(remote.QueryFile, path, true)
		if !strings.Contains(got.Problem, want.Problem) || got.Text != want.Text ||
			got.Size != want.Size || got.Dir != want.Dir || got.Binary != want.Binary {
			t.Errorf("%s: %+v, want %+v", path, got, want)
		}
	}

	// The user of this PC goes where a link leads.
	if got := read(remote.QueryFile, "far", false); got.Text != "secret\n" {
		t.Errorf("here a link shows %+v", got)
	}

	for _, path := range []string{"out/secret", "far"} {
		got := read(remote.QueryDiff, path, true)
		if strings.Contains(got.Text, "+secret") || got.Text == "" && got.Problem != remote.ErrOutside.Error() {
			t.Errorf("the diff of %s: %+v", path, got)
		}
	}

	// The kernel follows the link before the "..", which leads to the secret.
	for path, want := range map[string]string{
		"deep/../secret": remote.ErrOutside.Error(),
		"pipe":           errNoText.Error(),
		"to-pipe":        errNoText.Error(),
		"dir":            errNoText.Error(),
	} {
		if got := read(remote.QueryDiff, path, true); got.Text != "" || got.Problem != want {
			t.Errorf("the diff of %s: %+v", path, got)
		}
	}

	for _, f := range read(remote.QueryLook, "", true).List.Files {
		if strings.Contains(f, "secret") {
			t.Errorf("a directory outside was looked into: %s", f)
		}
	}
}

// answer has the server answer the nth query of a kind.
func (b *box) answer(kind remote.QueryKind, nth int, a remote.Answer) {
	b.t.Helper()

	var asked [][][]byte

	b.until("the query", func() bool {
		said, _ := os.ReadFile(b.path + ".in")
		asked = regexp.MustCompile(`\{"kind":"`+string(kind)+`"[^}]*"n":(\d+)\}`).FindAllSubmatch(said, -1)

		return len(asked) >= nth
	})

	var n uint32
	if err := json.Unmarshal(asked[nth-1][1], &n); err != nil {
		b.t.Fatal(err)
	}

	head, err := json.Marshal(a)
	if err != nil {
		b.t.Fatal(err)
	}

	var data bytes.Buffer

	z := gzip.NewWriter(&data)
	_, _ = z.Write(append(append(head, '\n'), a.Text...))
	_ = z.Close()

	const framePart = 15

	part := append(binary.BigEndian.AppendUint32(nil, n), 1)
	b.write(keep.AppendFrame(nil, framePart, append(part, data.Bytes()...)))
}

// comes takes what a command brings, which must not take long.
func (b *box) comes(cmd tea.Cmd) {
	b.t.Helper()

	if cmd == nil {
		b.t.Fatal("nothing was asked")
	}

	done := make(chan tea.Msg, 1)

	go func() { done <- cmd() }()

	select {
	case msg := <-done:
		b.m.Update(msg)
	case <-time.After(5 * time.Second):
		b.t.Fatal("no answer came")
	}
}

func (b *box) shows(want string) {
	b.t.Helper()

	if got := ansi.Strip(strings.Join(b.m.renderView(), "\n")); !strings.Contains(got, want) {
		b.t.Errorf("the view does not show %q:\n%s", want, got)
	}
}

// The files of a session of a server are asked for, and shown when they come if
// they are still wanted.
func TestFarFiles(t *testing.T) {
	b, _ := newBox(t)
	m := b.m
	at := time.Now()

	one := remote.Session{
		ID: "1", Name: "one", Agent: "claude", Dir: m.dir, Reports: true, Since: at, Base: "abcd", Mention: "@",
	}
	b.say(one)

	m.switchTo(0)
	m.active, m.refreshing = 1, false
	s := m.current()
	s.Uncommitted = false

	look := m.showProject()

	b.answer(remote.QueryLook, 1, remote.Answer{
		List: &remote.List{Files: []string{"a.md", "b.go"}}, ListSum: "L", WorkSum: "W",
		Work: &remote.Work{
			Repo: true, Branch: "far", Changes: []git.Change{{Path: "b.go", Code: "??", Added: 1}, {Path: "c.go", Code: " M"}},
			Commits: 1, Log: []git.Commit{{Hash: "beef", Short: "beef", Subject: "s"}},
			Touched: map[string]time.Time{"b.go": at},
		},
	})
	b.comes(look)

	if len(m.files) != 2 || !m.showsLog() || m.branch != "far" || !s.Unread("b.go") || m.loading {
		t.Fatalf("a look brought %v, %v", m.files, m.changes)
	}

	// The same again.
	look = m.refresh()

	b.heard(`"have_list":"L","have_work":"W"`)
	b.answer(remote.QueryLook, 2, remote.Answer{ListSum: "L", WorkSum: "W"})
	b.comes(look)

	if len(m.files) != 2 || len(m.changes) != 2 {
		t.Errorf("what did not change is gone: %v, %v", m.files, m.changes)
	}

	// A diff: something is on screen at once, and it is read once it was there.
	open := m.openDiff(m.changes[0])

	b.shows("reading it on box")
	m.checkRead(at.Add(time.Hour))

	if !s.Unread("b.go") {
		t.Error("a diff that did not come is read")
	}

	b.answer(remote.QueryDiff, 1, remote.Answer{Text: "@@ -0,0 +1 @@\n+new\n", Cut: true, Touched: at})
	b.comes(open)
	b.shows("+new")
	b.shows("only the first 2 MB")

	if m.view.refs[1].New != 1 {
		t.Errorf("its lines are %+v", m.view.refs)
	}

	m.checkRead(time.Now().Add(time.Hour))

	if s.Unread("b.go") {
		t.Error("a diff that was on screen is not read")
	}

	// Going on gives up the one before; what comes of it changes nothing.
	late := m.stepView(1)
	next := m.stepView(-1)

	b.comes(late)
	b.shows("reading it on box")
	b.answer(remote.QueryDiff, 3, remote.Answer{Problem: "no\x1b[2J way"})
	b.comes(next)
	b.shows("no way")

	// A document, then its text at the same place.
	open = m.showFile("a.md")

	b.answer(remote.QueryFile, 1, remote.Answer{Text: "# Title\n\nwords\n", Size: 15})
	b.comes(open)
	b.shows("rendered  a.md")

	m.view.pager.Cursor = m.view.pager.Len() - 1
	open = m.toggleRendered()

	b.answer(remote.QueryFile, 2, remote.Answer{Text: "# Title\n\nwords\n", Size: 15})
	b.comes(open)
	b.shows("3 words")

	if m.view.pager.Cursor != 2 || m.view.rendered {
		t.Errorf("the text is at line %d", m.view.pager.Cursor)
	}

	for _, key := range []string{"c", "x", "t", "e", "o"} {
		m.message = ""
		if m.viewKey(tea.KeyPressMsg{Code: rune(key[0]), Text: key}); !strings.Contains(m.message, "does not work there yet") {
			t.Errorf("%s says %q", key, m.message)
		}
	}

	if got := s.Adapter.Mention("a b"); got != "@a b " {
		t.Errorf("a file is mentioned as %q", got)
	}

	// Closed before it came.
	open = m.openFile("b.go")
	m.closeView()
	b.comes(open)

	if m.mode != modeWorkspace {
		t.Error("a file that came late is on screen")
	}

	// The link goes with one on its way, and with the panels read.
	open, look = m.openFile("b.go"), m.refresh()
	m.links[0].Close()
	b.comes(open)
	b.shows("box: the connection was lost before the answer")
	b.comes(look)
	m.mirror(m.links[0])

	if len(m.files) != 2 || m.refreshing || m.refresh() != nil {
		t.Errorf("offline the files are %v", m.files)
	}

	m.closeView()

	for name, ask := range map[string]func() tea.Cmd{
		"a file": func() tea.Cmd { return m.openFile("b.go") },
		"narrow": func() tea.Cmd { return m.narrow("beef") },
		"view":   func() tea.Cmd { return m.changesKey("s") },
	} {
		m.message = ""
		if ask() != nil || m.message != "box is offline: nothing was done" || m.mode != modeWorkspace || m.commit != "" {
			t.Errorf("%s offline says %q", name, m.message)
		}
	}

	// They are there again when the user comes back to it.
	m.switchTo(0)
	m.switchTo(1)

	if !slices.Equal(m.files, []string{"a.md", "b.go"}) || len(m.changes) != 2 {
		t.Errorf("back on it the files are %v", m.files)
	}
}

// A session that goes while a file of it is read closes the view, and the
// project then on screen does not wait for that server.
func TestFarFilesGone(t *testing.T) {
	b, local := newBox(t)
	m := b.m

	if out, err := exec.Command("git", "init", "-q", m.dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	b.say(remote.Session{ID: "1", Name: "one", Agent: "claude", Dir: "~/a", Since: time.Now(), Status: agent.Idle})
	m.switchTo(1)

	look := m.refresh()
	if look != nil {
		t.Fatal("a second look at once")
	}

	open := m.openFile("a")

	b.heard(`"kind":"file"`)
	b.say()

	if m.mode != modeWorkspace || m.current() != local {
		t.Error("the view of a session that is gone stays")
	}

	b.comes(open)

	if m.mode != modeWorkspace || !m.refreshing || m.dropLook != nil {
		t.Errorf("a look here waits for the server: %v", m.dropLook != nil)
	}

	b.heard("\x0e\x00\x00\x00") // a frame that drops one
}

// Of a commit a PC sees what is in the directory of the session, and that there
// is more.
func TestReaderCommit(t *testing.T) {
	m, s := historyModel(t)

	run := func(args ...string) {
		t.Helper()

		all := append([]string{
			"-C", m.dir, "-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "commit.gpgsign=false",
		}, args...)
		if out, err := exec.Command("git", all...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run("init", "-q")

	sub := filepath.Join(m.dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		files   []string
		text    string
		outside bool
	}{
		{[]string{"top.txt", "sub/in.txt"}, "in.txt", true},
		{[]string{"sub/more.txt"}, "more.txt", false},
		{[]string{"last.txt"}, "", true},
	} {
		for _, name := range c.files {
			if err := os.WriteFile(filepath.Join(m.dir, name), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		run("add", "-A")
		run("commit", "-q", "-m", "c")

		hash, _ := git.Head(m.dir)
		q := remote.Query{Kind: remote.QueryDiff, Commit: hash}

		a := m.reader(s, sub, q, true)(context.Background())
		if a.Outside != c.outside || !strings.Contains(a.Text, c.text) || c.text == "" && a.Text != "" ||
			strings.Contains(a.Text, "top.txt") || a.Problem != "" {
			t.Errorf("the commit of %v: %+v", c.files, a)
		}

		m.showDiff(a)

		m.width, m.height = 100, 40
		if got := strings.Join(m.renderView(), "\n"); strings.Contains(got, "the rest of this commit") != c.outside {
			t.Errorf("the commit of %v shows:\n%s", c.files, got)
		}

		if a = m.reader(s, m.dir, q, true)(context.Background()); a.Outside || !strings.Contains(a.Text, c.files[0]) {
			t.Errorf("at the top the commit of %v: %+v", c.files, a)
		}
	}
}

// A file of a server is read up to what the diff showed, whatever the time is
// there.
func TestFarReadBySkewedClock(t *testing.T) {
	for _, skew := range []time.Duration{-time.Hour, time.Hour} {
		b, _ := newBox(t)
		m := b.m

		b.say(remote.Session{ID: "1", Name: "one", Agent: "claude", Dir: "~/a", Since: time.Now()})

		look := m.switchTo(1)
		s, looks := m.current(), 0
		wrote := time.Now().Add(skew)

		looked := func(cmd tea.Cmd, changes ...git.Change) {
			t.Helper()

			looks++
			b.answer(remote.QueryLook, looks, remote.Answer{
				List: &remote.List{}, ListSum: "L", WorkSum: "W",
				Work: &remote.Work{Repo: true, Changes: changes, Touched: map[string]time.Time{"a.go": wrote}},
			})
			b.comes(cmd)
		}
		change := git.Change{Path: "a.go", Code: " M"}

		looked(look, change)

		// The agent writes it again after the server read it, and the PC hears
		// of that first.
		open, read := m.openDiff(change), wrote
		wrote = wrote.Add(time.Minute)

		looked(m.refresh(), change)
		b.answer(remote.QueryDiff, 1, remote.Answer{Text: "+x\n", Touched: read})
		b.comes(open)
		m.checkRead(time.Now().Add(readFor))

		if !s.Unread("a.go") || m.view.readID != "" {
			t.Errorf("%s: what the diff did not show is read", skew)
		}

		open = m.openDiff(change)

		b.answer(remote.QueryDiff, 2, remote.Answer{Text: "+y\n", Touched: wrote})
		b.comes(open)
		m.checkRead(time.Now().Add(readFor))

		if s.Unread("a.go") {
			t.Errorf("%s: what the diff showed is not read", skew)
		}

		wrote = wrote.Add(time.Second)

		looked(m.refresh(), change)

		if !s.Unread("a.go") {
			t.Errorf("%s: what came later is read", skew)
		}

		// Committed, it is not unread; written after that, it is.
		looked(m.refresh())

		if s.Unread("a.go") {
			t.Errorf("%s: a file with no changes is unread", skew)
		}

		wrote = wrote.Add(time.Second)

		looked(m.refresh(), change)

		if !s.Unread("a.go") {
			t.Errorf("%s: written after the commit, it is read", skew)
		}
	}
}
