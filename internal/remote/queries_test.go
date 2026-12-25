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
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/keep"
)

type answered struct {
	a   Answer
	err error
}

// ask sends a query, and gives what comes of it.
func ask(l *Link, q Query) (<-chan answered, func()) {
	wait, drop := l.Query(q)
	done := make(chan answered, 1)

	go func() {
		a, err := wait()
		done <- answered{a, err}
	}()

	return done, drop
}

func got(t *testing.T, c <-chan answered) answered {
	t.Helper()

	select {
	case a := <-c:
		return a
	case <-time.After(5 * time.Second):
		t.Fatal("the query was never answered")
		return answered{}
	}
}

func queried(t *testing.T, s *Server) *Lookup {
	t.Helper()

	select {
	case q := <-s.Queries():
		return q
	case <-time.After(5 * time.Second):
		t.Fatal("the query never came")
		return nil
	}
}

// heard returns a server and a link that knows of its sessions.
func heard(t *testing.T) (*Server, *Link) {
	t.Helper()

	s := serve(t)
	l := connect(t, "a")
	l.wait(t, Connected, "")

	if a := got(t, first(ask(l, Query{Kind: QueryLook}))); !errors.Is(a.err, ErrOffline) {
		t.Errorf("a query before the first snapshot: %+v", a)
	}

	s.Publish(Snapshot{})
	informed(t, l, "")

	return s, l
}

func first(c <-chan answered, _ func()) <-chan answered { return c }

func TestQueries(t *testing.T) {
	s, l := heard(t)

	// A text comes as it is, however many parts it takes.
	var text strings.Builder
	for text.Len() < 200<<10 {
		fmt.Fprintf(&text, "%x\x1b\xff<\n", rand.Uint64())
	}

	c, _ := ask(l, Query{Kind: QueryFile, Session: "x", Path: "a/b"})
	q := queried(t, s)

	if q.Kind != QueryFile || q.Session != "x" || q.Path != "a/b" || !q.Wanted() {
		t.Fatalf("the server was asked %+v", q.Query)
	}

	q.Answer(Answer{Text: text.String(), Size: 7})

	if r := got(t, c); r.err != nil || r.a.Text != text.String() || r.a.Size != 7 {
		t.Errorf("the text came as %d bytes, %v", len(r.a.Text), r.err)
	}

	// A longer one is cut at the end of a line.
	c, _ = ask(l, Query{Kind: QueryFile, Path: "a"})

	queried(t, s).Answer(Answer{Text: strings.Repeat("0123456789\n", MaxText/10)})

	if r := got(t, c); !r.a.Cut || len(r.a.Text) > MaxText || !strings.HasSuffix(r.a.Text, "9\n") {
		t.Errorf("a long text: cut %v, %d bytes, %v", r.a.Cut, len(r.a.Text), r.err)
	}

	// What the PC has is not sent again.
	look := Query{Kind: QueryLook}
	answer := Answer{List: &List{Files: []string{"a"}}, Work: &Work{Repo: true}}

	for _, want := range []struct{ list, work bool }{{true, true}, {false, false}, {false, true}} {
		c, _ = ask(l, look)

		queried(t, s).Answer(answer)

		r := got(t, c)
		if r.err != nil || (r.a.List != nil) != want.list || (r.a.Work != nil) != want.work {
			t.Fatalf("a look: %+v, want %+v", r, want)
		}

		look.HaveList, look.HaveWork = r.a.ListSum, r.a.WorkSum

		if !want.work {
			answer.Work = &Work{Repo: true, Branch: "b"}
		}
	}
}

// What no PC has a reason to ask never gets to the sessions.
func TestQueryRefused(t *testing.T) {
	s, l := heard(t)

	for _, q := range []Query{
		{Kind: QueryFile, Path: "/etc/passwd"},
		{Kind: QueryFile, Path: "a/../../b"},
		{Kind: QueryDiff, Path: "..", Untracked: true},
		{Kind: QueryDiff, Path: "link/../secret", Untracked: true},
		{Kind: QueryFile, Path: "link/../secret"},
		{Kind: QueryFile},
		{Kind: QueryDiff},
		{Kind: QueryDiff, Path: "a", Base: "--output=x"},
		{Kind: QueryLook, Since: "HEAD"},
		{Kind: "write", Path: "a"},
	} {
		if r := got(t, first(ask(l, q))); r.err == nil || errors.Is(r.err, errLost) {
			t.Errorf("%+v: %+v", q, r)
		}
	}

	if len(s.Queries()) > 0 {
		t.Error("one was handed over")
	}
}

// A query dropped, or of a PC that is gone, is not answered.
func TestQueryDropped(t *testing.T) {
	s, l := heard(t)

	c, drop := ask(l, Query{Kind: QueryLook})
	q := queried(t, s)
	ctx := q.Begin()

	drop()
	drop()

	if r := got(t, c); !errors.Is(r.err, errDropped) {
		t.Errorf("dropped: %+v", r)
	}

	until(t, "the drop", func() bool { return !q.Wanted() && ctx.Err() != nil })
	q.Answer(Answer{Text: "late"})

	c, _ = ask(l, Query{Kind: QueryLook})
	q = queried(t, s)
	ctx = q.Begin()

	second := connect(t, "b")
	second.wait(t, Busy, "")
	second.TakeOver()
	second.wait(t, Connected, "")

	if r := got(t, c); !errors.Is(r.err, errLost) || q.Wanted() || ctx.Err() == nil || q.Begin().Err() == nil {
		t.Errorf("of a PC taken over: %+v, wanted %v", r, q.Wanted())
	}

	q.Answer(Answer{})

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.answers) > 0 || len(s.wanted) > 0 {
		t.Error("the next PC gets the answer")
	}
}

// A large answer waits for the PC, a few parts at a time, and what changes
// meanwhile goes out before the rest of it.
func TestAnswerHoldsNothingUp(t *testing.T) {
	s := serve(t)
	c, r := dial(t, s, hi("a", false))
	answer(t, r)

	_, _ = c.Write(frame(frameQuery, queryMsg{N: 1, Query: Query{Kind: QueryFile, Path: "a"}}))

	noise := make([]byte, 200<<10)
	for i := range noise {
		noise[i] = byte(rand.Uint32())
	}

	queried(t, s).Answer(Answer{Text: string(noise)})

	read := func(want byte) int {
		t.Helper()

		typ, payload, err := keep.ReadFrame(r)
		if err != nil || typ != want {
			t.Fatalf("got frame %d, %v, want %d", typ, err, want)
		}

		return len(payload)
	}

	for range maxParts {
		if n := read(framePart); n > partSize+partHead {
			t.Errorf("a part of %d bytes", n)
		}
	}

	s.Publish(Snapshot{})
	read(frameState)

	_, _ = c.Write(frame(frameTook, nil))

	read(framePart)

	// It is dropped half way.
	_, _ = c.Write(append(frame(frameDrop, leaveMsg{N: 1}), frame(frameTook, nil)...))
	_, _ = c.Write(append(frame(frameTook, nil), frame(framePing, nil)...))

	read(framePong)

	// One it never got.
	_, _ = c.Write(frame(frameTook, nil))
	_, _ = c.Write(frame(frameTook, nil))

	if _, _, err := keep.ReadFrame(r); err == nil {
		t.Error("the server goes on with a PC that took what it was not sent")
	}
}

func TestAnswerThatMakesNoSense(t *testing.T) {
	look := &Query{Kind: QueryLook}
	whole := func() Answer { return Answer{List: &List{}, Work: &Work{}} }

	for name, change := range map[string]func(a *Answer){
		"nothing":        func(a *Answer) { a.List, a.Work = nil, nil },
		"negative count": func(a *Answer) { a.Work.Commits = -1 },
		"negative lines": func(a *Answer) { a.Work.Changes = []git.Change{{Path: "a", Added: -1}} },
		"no hash":        func(a *Answer) { a.Work.Log = []git.Commit{{Hash: "--output=x"}} },
	} {
		a := whole()
		change(&a)

		if _, err := decode(a.encode(look), look); !errors.Is(err, errAnswer) {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, err := decode([]byte("x"), look); !errors.Is(err, errAnswer) {
		t.Errorf("no gzip: %v", err)
	}

	// Paths that lead elsewhere, or that a terminal would obey, and odd times.
	a := whole()
	a.List.Files = []string{"/etc/x", "../x", "", "a\x1b[31m\nb", "dir/"}
	a.Work.Changes = []git.Change{{Path: "/x"}, {Path: "../x", Code: "long"}}
	a.Work.Log = []git.Commit{{Hash: "abcd", Subject: "a\x07", When: time.Unix(1<<50, 0)}}
	a.Work.Touched = map[string]time.Time{"a": time.Unix(1<<50, 0)}

	b, err := decode(a.encode(look), look)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"a b", "dir/"}; !reflect.DeepEqual(b.List.Files, want) {
		t.Errorf("the files are %q", b.List.Files)
	}

	if c := b.Work.Changes; len(c) != 1 || c[0].Path != "../x" || c[0].Code != "lo" || b.Work.Log[0].Subject != "a" {
		t.Errorf("the work is %+v", b.Work)
	}
}

// The largest answer there can be is one a PC takes.
func TestHugeAnswer(t *testing.T) {
	a := Answer{List: &List{}, Work: &Work{Touched: map[string]time.Time{}}, Text: strings.Repeat("x", MaxText)}

	for i := range 40000 {
		p := fmt.Sprintf("%06d", i) + strings.Repeat(`"`, 150)
		a.List.Files = append(a.List.Files, p)
		a.List.Ignored = append(a.List.Ignored, p)
		a.Work.Changes = append(a.Work.Changes, git.Change{Path: p, Code: "??"})
		a.Work.Touched[p] = time.Now()
	}

	look := &Query{Kind: QueryLook}

	b, err := decode(a.encode(look), look)
	if err != nil {
		t.Fatal(err)
	}

	if !b.List.More || !b.Work.More || len(b.List.Files) == 0 || len(b.Work.Changes) == 0 {
		t.Errorf("%d files, more %v; %d changes, more %v",
			len(b.List.Files), b.List.More, len(b.Work.Changes), b.Work.More)
	}
}

// What a look at a repository of 5000 files takes on the wire.
func TestBytesOfALook(t *testing.T) {
	a := Answer{List: &List{}, Work: &Work{Repo: true, Branch: "main", Touched: map[string]time.Time{}}}
	dirs := []string{"internal/app", "internal/remote", "web/src/components", "docs/guide", "pkg/api/v1"}

	for i := range 5000 {
		// Names that have no more in common than those of a real one.
		p := fmt.Sprintf("%s/%s_%x.go", dirs[i%len(dirs)], []string{"view", "model", "client", "server"}[i%4], rand.Uint32()>>8)
		a.List.Files = append(a.List.Files, p)

		if i < 50 {
			a.Work.Changes = append(a.Work.Changes, git.Change{Path: p, Code: " M", Added: i, Deleted: 3})
			a.Work.Touched[p] = time.Now()
		}
	}

	raw, _ := json.Marshal(a.List) //nolint:errchkjson // it always encodes
	q := Query{Kind: QueryLook, Session: strings.Repeat("0", 36)}
	size := func() int { b := a; return len(b.encode(&q)) }
	all := size()

	a.tidy()
	q.HaveList, q.HaveWork = sumOf(a.List), sumOf(a.Work)
	none := size()

	q.HaveWork = ""
	work := size()
	asked, _ := json.Marshal(q) //nolint:errchkjson // it always encodes

	t.Logf("list as JSON %d bytes; first look %d; nothing changed %d, asked with %d; only the changes %d",
		len(raw), all, none, len(asked), work)

	if none > 300 || work > 8<<10 || all > 100<<10 {
		t.Errorf("a look takes %d, %d, %d bytes", all, work, none)
	}
}
