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
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/henomis/cicoria/internal/git"
)

// A query reads the files of a session, or their git state, and changes
// nothing. So no takeover waits for one, and one that nobody waits for any more
// is dropped, by the PC or with its connection.
//
// An answer is one line of JSON and a text as it is, compressed together and
// sent in parts, few at a time: the screens go out between them.

const (
	// MaxText is the bytes of a file or a diff that an answer has at most.
	MaxText = 2 << 20

	// The bytes the lists of an answer take at most, about.
	maxFiles   = 4 << 20
	maxIgnored = 1 << 20
	maxChanges = 1 << 20
	maxTouched = 1 << 20
	maxLog     = 1000
	maxTrees   = 256

	// maxAnswer is the bytes of an answer that a PC takes: more than the most
	// above, each character of a path escaped.
	maxAnswer = 32 << 20

	partHead = 5 // bytes of a part before its data: the number, and 1 in the last
)

// QueryKind is what a query asks for.
type QueryKind string

// The queries, with the fields of Query each takes besides Session.
const (
	QueryLook QueryKind = "look" // Base, Since, Commit, Ignored, Open, HaveList, HaveWork
	QueryDiff QueryKind = "diff" // Path, and Commit or Base and Untracked; no Path for all of Commit
	QueryFile QueryKind = "file" // Path
	// QueryTrees asks for the worktrees of the repository of the session.
	QueryTrees QueryKind = "trees"
)

// Query asks for what the panels or the full view show of a session.
type Query struct {
	Kind    QueryKind `json:"kind"`
	Session string    `json:"session"`
	// Path is relative to the directory of the session, and stays in it.
	Path string `json:"path,omitempty"`

	// Base is the commit the changes are counted from, Since the one the commits
	// are listed from, and Commit the one the changes are narrowed to: hashes.
	Base      string `json:"base,omitempty"`
	Since     string `json:"since,omitempty"`
	Commit    string `json:"commit,omitempty"`
	Untracked bool   `json:"untracked,omitempty"`

	// Ignored asks for the files git ignores, and Open names the directories to
	// look into.
	Ignored bool     `json:"ignored,omitempty"`
	Open    []string `json:"open,omitempty"`

	// HaveList and HaveWork are the sums of what the PC has: it is not sent again.
	HaveList string `json:"have_list,omitempty"`
	HaveWork string `json:"have_work,omitempty"`
}

type queryMsg struct {
	Query

	N uint32 `json:"n"`
}

var hash = regexp.MustCompile(`^([0-9a-f]{4,64})?$`)

func isHash(s string) bool { return hash.MatchString(s) }

// ErrOutside is why a path is refused.
var ErrOutside = errors.New("this file is outside the directory of the session: it is not read")

// Inside reports whether a path a PC names stays in a directory as text, and has
// no ".." at all: after a symbolic link that leads elsewhere, it would too.
func Inside(path string) bool { return filepath.IsLocal(path) && filepath.Clean(path) == path }

// check refuses what no PC has a reason to ask. Where symbolic links lead is for
// the one that reads to see.
func (q *Query) check() error {
	switch {
	case !isHash(q.Base) || !isHash(q.Since) || !isHash(q.Commit):
		return errors.New("a commit is named by its hash")
	case q.Path != "" && !Inside(q.Path):
		return ErrOutside
	case q.Path == "" && (q.Kind == QueryFile || q.Kind == QueryDiff && q.Commit == ""):
		return errors.New("no file was named")
	case !slices.Contains([]QueryKind{QueryLook, QueryDiff, QueryFile, QueryTrees}, q.Kind):
		return errors.New("the server does not know how to read that")
	}

	return nil
}

// Answer is what a query leads to.
type Answer struct {
	// List and Work answer a look. Either is nil when the PC has it: its sum is
	// the one it said it has.
	List    *List  `json:"list,omitempty"`
	Work    *Work  `json:"work,omitempty"`
	ListSum string `json:"list_sum,omitempty"`
	WorkSum string `json:"work_sum,omitempty"`

	// Text is a diff or the start of a file of Size bytes. Cut says that the diff
	// goes on.
	Text string `json:"-"`
	Cut  bool   `json:"cut,omitempty"`
	// Outside says the rest of a commit is of files outside the directory.
	Outside bool `json:"outside,omitempty"`
	// Touched is when the agent had last written the file of a diff before it was
	// read, by the clock of the server.
	Touched time.Time `json:"touched,omitzero"`
	Size    int64     `json:"size,omitempty"`
	Trees   []Tree    `json:"trees,omitempty"`
	// There is no Text of a directory or of a binary file, nor when there is a
	// Problem: what git or the system says.
	Dir     bool   `json:"dir,omitempty"`
	Binary  bool   `json:"binary,omitempty"`
	Problem string `json:"problem,omitempty"`

	// Refused is the text of the error in place of an answer.
	Refused string `json:"refused,omitempty"`
}

// List is the files of a project. More says there are others.
type List struct {
	Files   []string `json:"files,omitempty"`
	Ignored []string `json:"ignored,omitempty"`
	More    bool     `json:"more,omitempty"`
}

// Work is what git says of a project.
type Work struct {
	// Repo says it is a repository that git could read.
	Repo   bool   `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Lost says Base is no longer there: the changes are what is not committed.
	Lost bool `json:"lost,omitempty"`
	// Changes are the changed files; More says there are others.
	Changes []git.Change `json:"changes,omitempty"`
	More    bool         `json:"more,omitempty"`
	// Commits counts those since Base, and Log lists those from Since.
	Commits int          `json:"commits,omitempty"`
	Log     []git.Commit `json:"log,omitempty"`
	// Touched is when the agent of a session of a server last wrote each file.
	Touched map[string]time.Time `json:"touched,omitempty"`
}

// tidy makes an answer fit to send and to show, as Session.tidy does. A text
// is left as it is: it is shown as that of a file here.
func (a *Answer) tidy() {
	if a.List != nil {
		l := *a.List

		var more, moreIgnored bool

		l.Files, more = tidyPaths(l.Files, maxFiles)
		l.Ignored, moreIgnored = tidyPaths(l.Ignored, maxIgnored)
		l.More = l.More || more || moreIgnored
		a.List = &l
	}

	if a.Work != nil {
		w := *a.Work
		w.tidy()
		a.Work = &w
	}

	if len(a.Text) > MaxText {
		// The last line is a whole one, unless it is all there is.
		a.Text, a.Cut = a.Text[:MaxText], true
		if i := strings.LastIndexByte(a.Text, '\n'); i > 0 {
			a.Text = a.Text[:i+1]
		}
	}

	// shortcut: a PC is told of the first 256 worktrees; say so to the user if a
	// repository ever has more.
	a.Trees = slices.Clone(a.Trees[:min(len(a.Trees), maxTrees)])
	for i := range a.Trees {
		a.Trees[i].tidy()
	}

	a.Touched = tidyTime(a.Touched)
	a.Problem, _ = Show(a.Problem, MaxPath)
	a.Refused, _ = Show(a.Refused, MaxPath)
}

func (w *Work) tidy() {
	w.Branch = clean(w.Branch)

	// About what the rest of a change, or of a file touched, takes.
	const rest = 64

	changes, size := make([]git.Change, 0, len(w.Changes)), 0
	for _, c := range w.Changes {
		c.Path = tidyPath(c.Path)
		// One may be above the directory, in the same repository.
		if c.Path == "" || filepath.IsAbs(c.Path) {
			continue
		}

		if size += len(c.Path) + rest; size > maxChanges {
			w.More = true
			break
		}

		if len(c.Code) > 2 { //nolint:mnd // git's two letters
			c.Code = c.Code[:2]
		}

		changes = append(changes, c)
	}

	w.Changes = changes

	w.Log = slices.Clone(w.Log[:min(len(w.Log), maxLog)])
	for i := range w.Log {
		c := &w.Log[i]
		c.Short, c.Subject, c.When = clean(c.Short), clean(c.Subject), tidyTime(c.When)
	}

	touched := map[string]time.Time{}
	size = 0

	// Sorted: the same ones are left out each time.
	for _, p := range slices.Sorted(maps.Keys(w.Touched)) {
		if size += len(p) + rest; size > maxTouched {
			break
		}

		touched[tidyPath(p)] = tidyTime(w.Touched[p])
	}

	w.Touched = touched
}

// tidyPath makes a path fit for a line. One that has to change cannot be read
// from a PC.
func tidyPath(p string) string {
	odd := func(r rune) bool { return r == utf8.RuneError || !unicode.IsPrint(r) }
	if len(p) <= MaxPath && !strings.ContainsFunc(p, odd) {
		return p
	}

	p, _ = Show(p, MaxPath)

	return strings.ReplaceAll(p, "\n", " ")
}

// tidyPaths returns the first paths, as many as fit in limit bytes, without
// those that lead elsewhere.
func tidyPaths(all []string, limit int) (paths []string, more bool) {
	const rest = 3 // quotes and a comma

	paths = make([]string, 0, len(all))

	for _, p := range all {
		if p = tidyPath(p); !filepath.IsLocal(p) {
			continue
		}

		if limit -= len(p) + rest; limit < 0 {
			return paths, true
		}

		paths = append(paths, p)
	}

	return paths, false
}

// tidyTime drops a time that JSON has no way to write.
func tidyTime(t time.Time) time.Time {
	const lastYear = 9999

	if t = t.UTC(); t.Year() < 0 || t.Year() > lastYear {
		return time.Time{}
	}

	return t
}

// encode returns the bytes of the answer to q, without what the PC has.
func (a *Answer) encode(q *Query) []byte {
	a.tidy()

	if a.List != nil {
		if a.ListSum = sumOf(a.List); a.ListSum == q.HaveList {
			a.List = nil
		}
	}

	if a.Work != nil {
		if a.WorkSum = sumOf(a.Work); a.WorkSum == q.HaveWork {
			a.Work = nil
		}
	}

	var out bytes.Buffer

	z := gzip.NewWriter(&out)
	enc := json.NewEncoder(z)
	enc.SetEscapeHTML(false)

	// Nothing fails to be written to memory. The encoder ends its line.
	_ = enc.Encode(a) //nolint:errchkjson // it always encodes: see tidyTime
	_, _ = io.WriteString(z, a.Text)
	_ = z.Close()

	return out.Bytes()
}

func sumOf(v any) string {
	data, _ := json.Marshal(v) //nolint:errchkjson // it always encodes

	return fmt.Sprintf("%x", sha256.Sum256(data))
}

var errAnswer = errors.New("the server sent an answer that makes no sense")

// decode reads the answer to q.
func decode(data []byte, q *Query) (a Answer, err error) {
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return a, errAnswer
	}

	all, err := io.ReadAll(io.LimitReader(z, maxAnswer+1))
	head, text, _ := bytes.Cut(all, []byte("\n"))

	if err != nil || len(all) > maxAnswer || len(text) > MaxText || json.Unmarshal(head, &a) != nil {
		return Answer{}, errAnswer
	}

	a.Text = string(text)
	a.tidy()

	if a.Refused != "" {
		return Answer{}, errors.New(a.Refused)
	}

	if q.Kind == QueryLook &&
		(a.List == nil && (q.HaveList == "" || a.ListSum != q.HaveList) ||
			a.Work == nil && (q.HaveWork == "" || a.WorkSum != q.HaveWork)) {
		return Answer{}, errAnswer
	}

	if a.Work != nil && (a.Work.Commits < 0 ||
		slices.ContainsFunc(a.Work.Changes, func(c git.Change) bool { return min(c.Added, c.Deleted) < 0 }) ||
		slices.ContainsFunc(a.Work.Log, func(c git.Commit) bool { return c.Hash == "" || !isHash(c.Hash) })) {
		return Answer{}, errAnswer
	}

	return a, nil
}

// Lookup is a query a PC sent.
type Lookup struct {
	Query

	s *Server
	n uint32
	// stop ends what Begin began.
	stop context.CancelFunc
}

type outgoing struct {
	n    uint32
	data []byte // not sent yet
}

// Queries gives the queries of the PC connected.
func (s *Server) Queries() <-chan *Lookup { return s.queries }

// obeyQuery is obey for the frames of queries, with s.mu held.
func (s *Server) obeyQuery(t byte, payload []byte) bool {
	switch t {
	case frameQuery:
		var msg queryMsg
		return json.Unmarshal(payload, &msg) == nil && s.query(msg)
	case frameDrop:
		var msg leaveMsg
		if json.Unmarshal(payload, &msg) != nil {
			return false
		}

		s.drop(msg.N)

		return true
	case frameTook:
		s.parts--
		s.poke()

		return len(payload) == 0 && s.parts >= 0
	}

	return false
}

// query hands a query over, with s.mu held. It never waits. It reports false
// when the PC uses a number again, or has more of them than a link sends.
func (s *Server) query(msg queryMsg) bool {
	if s.wanted[msg.N] != nil || len(s.wanted) >= maxAsked {
		return false
	}

	q := &Lookup{Query: msg.Query, s: s, n: msg.N}
	s.wanted[q.n] = q

	err := q.check()
	if err == nil {
		select {
		case s.queries <- q:
			return true
		default:
			err = errors.New("the server is behind with what it was asked: try again")
		}
	}

	a := Answer{Refused: err.Error()}
	s.answers = append(s.answers, outgoing{q.n, a.encode(&q.Query)})
	s.poke()

	return true
}

// drop forgets a query, with s.mu held.
func (s *Server) drop(n uint32) {
	if q := s.wanted[n]; q != nil && q.stop != nil {
		q.stop()
	}

	delete(s.wanted, n)
	s.answers = slices.DeleteFunc(s.answers, func(a outgoing) bool { return a.n == n })
}

// dropAll forgets the queries of a PC that is gone, with s.mu held.
func (s *Server) dropAll() {
	for n := range s.wanted {
		s.drop(n)
	}

	s.wanted, s.answers = nil, nil
}

// Begin returns a context that ends once nobody waits for the answer.
func (q *Lookup) Begin() context.Context {
	ctx, stop := context.WithCancel(context.Background())

	q.s.mu.Lock()
	defer q.s.mu.Unlock()

	if q.stop = stop; q.s.wanted[q.n] != q {
		stop()
	}

	return ctx
}

// Wanted reports whether the PC that asked is still connected, and still waits.
func (q *Lookup) Wanted() bool {
	q.s.mu.Lock()
	defer q.s.mu.Unlock()

	return q.s.wanted[q.n] == q
}

// Answer sends the PC the answer, if it is still wanted.
func (q *Lookup) Answer(a Answer) {
	data := a.encode(&q.Query)

	q.s.mu.Lock()
	defer q.s.mu.Unlock()

	if q.s.wanted[q.n] == q {
		q.s.answers = append(q.s.answers, outgoing{q.n, data})
		q.s.poke()
	}
}

// sendParts sends the PC the next parts of the answers, with s.mu held, while
// few enough are on their way.
func (s *Server) sendParts() {
	for len(s.answers) > 0 && s.parts < maxParts {
		a := &s.answers[0]
		size := min(len(a.data), partSize)

		part := append(binary.BigEndian.AppendUint32(nil, a.n), 0)
		part = append(part, a.data[:size]...)
		a.data = a.data[size:]

		if len(a.data) == 0 {
			part[partHead-1] = 1

			delete(s.wanted, a.n)
			s.answers = s.answers[1:]
		}

		s.parts++
		s.client.frame(framePart, part)
	}
}

// waiting is a query on its way, with what came of its answer.
type waiting struct {
	got  []byte
	done chan received
}

type received struct {
	data []byte
	err  error
}

var (
	errLost    = errors.New("the connection was lost before the answer")
	errDropped = errors.New("nobody waits for the answer any more")
)

// Query sends a query to the server, and returns at once. wait waits for the
// answer, and is called once; drop ends that when the answer is of no use any
// more, and may be called at any time. Offline it is refused, as an action.
func (l *Link) Query(q Query) (wait func() (Answer, error), drop func()) {
	w := &waiting{done: make(chan received, 1)}

	l.mu.Lock()
	defer l.mu.Unlock()

	n := l.last + 1
	data, _ := json.Marshal(queryMsg{N: n, Query: q}) //nolint:errchkjson // it always encodes

	switch {
	case !l.fresh:
		w.done <- received{err: ErrOffline}
	case len(data) > maxFrame || len(l.queries) >= maxAsked:
		w.done <- received{err: errors.New("this is too much to ask the server at once")}
	default:
		l.last, l.queries[n] = n, w
		l.peer.frame(frameQuery, data)
	}

	wait = func() (Answer, error) {
		r := <-w.done
		if r.err != nil {
			return Answer{}, r.err
		}

		return decode(r.data, &q)
	}

	drop = func() {
		l.mu.Lock()
		defer l.mu.Unlock()

		if l.queries[n] == w {
			delete(l.queries, n)
			l.send(frameDrop, leaveMsg{N: n})

			w.done <- received{err: errDropped}
		}
	}

	return wait, drop
}

// take takes a part of an answer. One that was dropped may have some on their way.
func (l *Link) take(payload []byte) error {
	if len(payload) < partHead {
		return errAnswer
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	n := binary.BigEndian.Uint32(payload)
	if w := l.queries[n]; w != nil {
		if w.got = append(w.got, payload[partHead:]...); len(w.got) > maxAnswer {
			return errAnswer
		}

		if payload[partHead-1] == 1 {
			delete(l.queries, n)

			w.done <- received{data: w.got}
		}
	}

	l.peer.frame(frameTook, nil)

	return nil
}
