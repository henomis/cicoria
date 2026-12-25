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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// What the panels and the full-screen view show of the files of a session is
// read on its host by reader: here for a session of this PC, and on its server
// for another, which the PC asks with the same remote.Query.

// reader returns what answers a query about the files in dir, of session s when
// it is not nil. It is called in Update, for what only that may look at; what it
// returns only reads files and runs git, and may be called elsewhere. asked says
// a PC asks: what is outside dir is then refused, and a diff ends with ctx.
func (m *Model) reader(
	s *session.Session, dir string, q remote.Query, asked bool,
) func(ctx context.Context) remote.Answer {
	var (
		touched map[string]time.Time
		written time.Time
		intent  string
	)

	switch {
	case s == nil:
	case q.Kind == remote.QueryLook && asked:
		touched = maps.Clone(s.Touched)
	case q.Kind == remote.QueryDiff && q.Commit == "":
		// The turn that changed the file heads its diff; its lines show no
		// line of the file, so they take no notes.
		intent = strings.Join(m.fileIntent(s.ID, q.Path, s.Touched[q.Path]), "")
		// Taken before the file is read: what is written later is not in it.
		if asked {
			written = s.Touched[q.Path]
		}
	}

	return func(ctx context.Context) remote.Answer {
		switch q.Kind {
		case remote.QueryLook:
			list, work := look(dir, q)
			work.Touched = touched

			return remote.Answer{List: &list, Work: &work}
		case remote.QueryDiff:
			diff, outside, err := readDiff(ctx, dir, q, asked)
			if err != nil {
				return remote.Answer{Problem: err.Error()}
			}

			if diff != "" {
				diff = intent + diff
			}

			return remote.Answer{Text: diff, Outside: outside, Touched: written}
		default:
			return readFile(dir, q.Path, asked)
		}
	}
}

// look reads what the side panels show.
func look(dir string, q remote.Query) (list remote.List, work remote.Work) {
	list.Files, list.More, _ = git.Files(dir, q.Open)
	if q.Ignored {
		var more bool

		list.Ignored, more = git.Ignored(dir, q.Open)
		list.More = list.More || more
	}

	base, commit := q.Base, q.Commit
	if base != "" && !git.Exists(dir, base) {
		base, work.Lost = "", true
	}

	if base != "" {
		work.Commits = git.Commits(dir, base)
	}

	if q.Since != "" && git.Exists(dir, q.Since) {
		work.Log, _ = git.Log(dir, q.Since)
	}
	// A commit that is no longer since base is not narrowed to.
	if commit != "" && !slices.ContainsFunc(work.Log, func(c git.Commit) bool { return c.Hash == commit }) {
		commit = ""
	}

	changes, err := git.Status(dir, base)
	if commit != "" {
		changes, err = git.CommitStatus(dir, commit)
	}

	if err == nil {
		work.Changes, work.Repo = changes, true
		work.Branch = git.Branch(dir)
	}

	return list, work
}

// readDiff reads the diff of a file, or of a whole commit: of its files in dir
// alone when asked, and outside says that there are others.
func readDiff(ctx context.Context, dir string, q remote.Query, asked bool) (diff string, outside bool, err error) {
	c := git.Change{Path: q.Path}
	if q.Untracked {
		c.Code = "??"
	}

	switch {
	case asked && q.Path != "" && !remote.Inside(q.Path):
		return "", false, remote.ErrOutside
	case asked && q.Commit != "" && q.Path == "":
		diff, err = git.CommitDiffUpTo(ctx, maxFile, dir, q.Commit, ".")
		return diff, git.CommitElsewhere(dir, q.Commit), err
	case asked && q.Commit != "":
		diff, err = git.CommitDiffUpTo(ctx, maxFile, dir, q.Commit, q.Path)
	case asked:
		if q.Untracked {
			err = mayDiff(dir, q.Path)
		}

		if err == nil {
			diff, err = git.DiffUpTo(ctx, maxFile, dir, c, q.Base)
		}
	case q.Commit != "" && q.Path == "":
		diff, err = git.CommitDiff(dir, q.Commit)
	case q.Commit != "":
		diff, err = git.CommitDiff(dir, q.Commit, q.Path)
	default:
		diff, err = git.Diff(dir, c, q.Base)
	}

	return diff, false, err
}

// mayDiff refuses a file git does not track that is not in dir, or that git would
// read with no end. Of a symbolic link git shows where it leads, not what is
// there, but for a pipe. Those in the way to the file it follows.
func mayDiff(dir, path string) error {
	parent, err := inside(dir, filepath.Dir(path))
	if err != nil {
		return err
	}

	full := filepath.Join(dir, parent, filepath.Base(path))

	st, err := os.Lstat(full)
	if err != nil {
		return err
	}

	link := st.Mode()&os.ModeSymlink != 0
	if !link && !st.Mode().IsRegular() {
		return errNoText
	}

	if to, statErr := os.Stat(full); link && statErr == nil && to.Mode()&os.ModeNamedPipe != 0 {
		return errNoText
	}

	return nil
}

// inside returns where the symbolic links of a path lead, relative to where
// those of dir do, and refuses what is not in there.
func inside(dir, path string) (string, error) {
	top, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}

	full, err := filepath.EvalSymlinks(filepath.Join(top, path))
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(top, full)
	if err != nil || !filepath.IsLocal(rel) {
		return "", remote.ErrOutside
	}

	return rel, nil
}

// readFile reads the start of a file, which is all of a file no larger than
// maxFile. A symbolic link is followed: wherever it leads for the user of this
// PC, and only inside dir when asked.
func readFile(dir, path string, asked bool) remote.Answer {
	var (
		full = filepath.Join(dir, path)
		stat = func() (os.FileInfo, error) { return os.Stat(full) }
		open = func() (*os.File, error) { return os.Open(full) }
	)

	if asked {
		rel, err := inside(dir, path)
		if err != nil {
			return remote.Answer{Problem: err.Error()}
		}

		// It holds even if a link changes meanwhile.
		root, err := os.OpenRoot(dir)
		if err != nil {
			return remote.Answer{Problem: err.Error()}
		}
		defer func() { _ = root.Close() }()

		stat = func() (os.FileInfo, error) { return root.Stat(rel) }
		open = func() (*os.File, error) { return root.Open(rel) }
	}

	st, err := stat()

	switch {
	case err != nil:
		return remote.Answer{Problem: err.Error()}
	case st.IsDir():
		return remote.Answer{Dir: true}
	case asked && !st.Mode().IsRegular():
		// A pipe would never end.
		return remote.Answer{Problem: errNoText.Error()}
	}

	f, err := open()
	if err != nil {
		return remote.Answer{Problem: err.Error()}
	}
	defer func() { _ = f.Close() }()

	data := make([]byte, min(st.Size(), maxFile))
	n, _ := f.Read(data)
	data = data[:n]

	if ui.IsBinary(data) {
		return remote.Answer{Binary: true, Size: st.Size()}
	}

	return remote.Answer{Text: string(data), Size: st.Size()}
}

// readers is how many queries of a PC a server answers at once.
const readers = 4

// waitLookup blocks until the PC connected queries something. As many of them
// wait as there are readers: each goes on once it has answered.
func waitLookup(srv *remote.Server) tea.Cmd {
	return func() tea.Msg {
		select {
		case q := <-srv.Queries():
			return q
		case <-srv.Done():
			return nil
		}
	}
}

// lookup answers a query in the background, unless nobody waits for it by then.
// shortcut: only the git of a diff is stopped when the PC drops its query; stop
// those of a look or of the worktrees too if slow ones ever keep all the readers busy.
func (m *Model) lookup(q *remote.Lookup) tea.Cmd {
	next := waitLookup(m.server)

	s, _ := m.byID(q.Session)
	if s == nil {
		q.Answer(remote.Answer{Refused: errClosed.Error()})
		return next
	}

	read := m.reader(s, s.Dir, q.Query, true)
	if q.Kind == remote.QueryTrees {
		read = m.readTrees(s)
	}

	return func() tea.Msg {
		if q.Wanted() {
			q.Answer(read(q.Begin()))
		}

		return next()
	}
}

var errNoText = errors.New("not a file with a text")

var errClosed = errors.New("this session was closed")
