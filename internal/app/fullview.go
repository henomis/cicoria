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
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// maxFile is the most of a file that the viewer loads.
const maxFile = remote.MaxText

// fullView is the full-screen view of one file or of its diff.
type fullView struct {
	pager ui.Pager
	// dir is the project the file belongs to, and path its place in it.
	dir  string
	path string
	diff bool
	// rendered says the file is shown as the document its Markdown
	// describes, and spans which lines of the file each line of it shows.
	// raw says the user asked for the text of such files instead.
	rendered bool
	spans    []ui.Span
	raw      bool
	// wrap says long lines of a file or diff are wrapped.
	wrap bool
	// plain holds the text of each line shown, without styling, and refs
	// which line of the file it is. Lines that show none cannot carry a note.
	plain []string
	refs  []ui.LineRef
	// output is set when the view shows what a command of the run box
	// wrote.
	output *run
	// outputOpen counts the times the output was opened: a refresh of an
	// earlier one stops.
	outputOpen int
	// search is set while the user types a search.
	search *ui.Input
	// commit is set when the view shows the whole diff of a commit, which
	// is of no one file.
	commit *git.Commit
	// back is where q goes: the timeline, when it was opened from there, or
	// else the workspace.
	back mode
	// readID and readPath are the session and file whose diff is on screen
	// and not yet read, readAt when it came on screen and readTop its scroll
	// then: it is read after readFor on screen, or once scrolled.
	readID, readPath string
	readAt           time.Time
	readTop          int
	// readTouch is when the agent of a session of a server had last written that
	// file when the diff was read, by the clock there: it is read up to then.
	readTouch time.Time
	// opened counts the times the view was opened or closed. While it waits for
	// a server, drop gives that up, and placed is to be done once it answered.
	opened       int
	drop, placed func()
}

// readFor is how long a diff stays on screen to count as read: opened and
// closed at once, it was not.
const readFor = 5 * time.Second

// viewHeight is the number of text rows of the full-screen view.
func (m *Model) viewHeight() int { return max(m.height-2, 1) }

// openView puts a file or a diff on the whole screen, and a commit when it is
// the diff of one. fill shows what its host answers to q: this machine at once,
// a server later.
func (m *Model) openView(
	path string, diff bool, commit *git.Commit, q remote.Query, fill func(remote.Answer),
) tea.Cmd {
	s := m.current()
	if s != nil && m.cutOff(s) {
		return nil
	}

	m.dropView()

	m.view.dir, m.view.path, m.view.diff, m.view.commit = m.project(), path, diff, commit
	m.view.output = nil
	m.view.plain, m.view.refs = nil, nil
	m.view.rendered, m.view.spans = false, nil
	m.view.pager.Title, m.view.pager.Wrap, m.view.pager.Noted = path, m.view.wrap, nil
	m.mode = modeView

	if commit != nil {
		m.view.pager.Title = commit.Short
	}

	f := m.far[s]
	if f == nil {
		fill(m.reader(s, m.view.dir, q, false)(context.Background()))
		return nil
	}

	m.view.pager.SetContent([]string{ui.Dim.Render("reading it on " + s.Remote + "…")}, nil)

	q.Session = f.ID
	wait, drop := f.link.Query(q)
	m.view.drop = drop
	n := m.view.opened

	return func() tea.Msg {
		a, err := wait()
		return viewMsg{n, s.Remote, a, err, fill}
	}
}

// viewMsg brings what a server answered for the full-screen view, as it was
// opened the nth time.
type viewMsg struct {
	n      int
	server string
	a      remote.Answer
	err    error
	fill   func(remote.Answer)
}

// viewCame shows what a server answered, if that is still what is on screen.
func (m *Model) viewCame(msg viewMsg) {
	if msg.n != m.view.opened {
		return
	}

	placed := m.view.placed
	m.view.drop, m.view.placed = nil, nil

	if msg.err != nil {
		m.view.pager.SetContent([]string{ui.Bad.Render(msg.server + ": " + msg.err.Error())}, nil)
		return
	}

	msg.fill(msg.a)

	if placed != nil {
		placed()
	}
}

// dropView gives up what the view waits for, if anything.
func (m *Model) dropView() {
	if m.view.drop != nil {
		m.view.drop()
	}

	m.view.opened++
	m.view.drop, m.view.placed = nil, nil
}

// whenShown does what needs the text of the view, once it is there.
func (m *Model) whenShown(do func()) {
	if m.view.drop != nil {
		m.view.placed = do
	} else {
		do()
	}
}

// openDiff shows the diff of a changed file on the whole screen.
func (m *Model) openDiff(c git.Change) tea.Cmd {
	s := m.current()
	q := remote.Query{
		Kind: remote.QueryDiff, Path: c.Path, Commit: m.commit, Base: m.changesBase, Untracked: c.Untracked(),
	}

	return m.openView(c.Path, true, nil, q, func(a remote.Answer) {
		if m.showDiff(a) {
			m.view.refs = ui.DiffRefs(a.Text)
		}
		// shortcut: a diff on screen readFor counts as read, scrolled to its
		// end or not; the diff of a commit marks nothing. A reload of the same
		// diff keeps the time it came on screen.
		if s != nil && q.Commit == "" &&
			(m.view.readID != s.ID || m.view.readPath != c.Path || !m.view.readTouch.Equal(a.Touched)) {
			m.view.readID, m.view.readPath, m.view.readAt, m.view.readTop = s.ID, c.Path, time.Now(), m.view.pager.Top
			m.view.readTouch = a.Touched
		}

		m.markNotes()
	})
}

// showDiff puts a diff in the view, and reports whether there is any.
func (m *Model) showDiff(a remote.Answer) bool {
	switch {
	case a.Problem != "":
		m.view.pager.SetContent([]string{ui.Bad.Render(a.Problem)}, nil)
	case a.Text == "":
		lines := []string{ui.Dim.Render("no textual differences")}
		if a.Outside {
			lines = append(lines, elsewhere)
		}

		m.view.pager.SetContent(lines, nil)
	default:
		lines, hunks := ui.DiffLines(a.Text)
		if a.Cut {
			lines = append(lines, cutHere)
		}

		if a.Outside {
			lines = append(lines, elsewhere)
		}

		m.view.pager.SetContent(lines, hunks)
		m.view.plain = strings.Split(strings.TrimSuffix(a.Text, "\n"), "\n")

		return true
	}

	return false
}

// checkRead marks the diff on screen read once it was there readFor, or was
// scrolled, and forgets it once it is gone.
func (m *Model) checkRead(now time.Time) {
	if m.view.readID == "" {
		return
	}

	s, _ := m.byID(m.view.readID)
	if s == nil || m.mode != modeView || !m.view.diff || m.view.commit != nil || m.view.path != m.view.readPath {
		m.view.readID = ""
		return
	}

	if now.Sub(m.view.readAt) >= readFor || m.view.pager.Top != m.view.readTop {
		at := m.view.readAt
		if s.Remote != "" {
			at = m.view.readTouch
		}

		s.MarkRead(m.view.readPath, at)
		m.view.readID = ""
	}
}

// openCommit shows the whole diff of a commit on the screen, every file of
// it one after the other. Its lines belong to no one file, so they take no
// notes.
func (m *Model) openCommit(c git.Commit) tea.Cmd {
	q := remote.Query{Kind: remote.QueryDiff, Commit: c.Hash}
	return m.openView("", true, &c, q, func(a remote.Answer) { m.showDiff(a) })
}

// stepCommitFile moves the cursor to the next or previous file of the
// commit on screen.
func (m *Model) stepCommitFile(dir int) {
	p := &m.view.pager
	for i := p.Cursor + dir; i >= 0 && i < len(m.view.plain); i += dir {
		if strings.HasPrefix(m.view.plain[i], "diff --git ") {
			p.Top = i
			p.SetCursor(i, m.viewHeight())

			return
		}
	}

	m.say("no more files in this commit")
}

// commitViewKey handles the keys that are about one file, which the whole
// diff of a commit is not. It reports whether the key was one of them.
func (m *Model) commitViewKey(key string) bool {
	switch key {
	case keyTab:
		m.stepCommitFile(1)
	case keyShiftTab:
		m.stepCommitFile(-1)
	case "@":
		c := m.view.commit
		m.closeView()

		if s := m.current(); s != nil && s.Term != nil && s.Status != agent.Exited && !m.unheard(s) {
			s.Term.Type(c.Short + " ")
		}
	case "c", "d", "m", "e", "o":
		m.say("this is the whole commit: enter on it in the commits panel lists its files")
	default:
		return false
	}

	return true
}

// showFile shows a file the way it reads best: a Markdown one rendered,
// unless the user asked for its text.
func (m *Model) showFile(path string) tea.Cmd {
	if ui.IsMarkdown(path) && !m.view.raw {
		return m.openRendered(path)
	}

	return m.openFile(path)
}

// openRendered shows a Markdown file as the document it describes. One
// that cannot be read whole is shown as text.
func (m *Model) openRendered(path string) tea.Cmd {
	return m.openView(path, false, nil, remote.Query{Kind: remote.QueryFile, Path: path}, func(a remote.Answer) {
		if m.fileProblem(a) != "" || a.Size > maxFile {
			m.fillFile(path, a)
			return
		}

		m.view.rendered = true

		doc := ui.Markdown(a.Text, m.dark)
		m.view.spans = doc.Spans
		m.view.pager.SetContent(doc.Lines, doc.Heads)
		// A paragraph is one line, which only reads wrapped.
		// Tables and code keep their shape and scroll sideways.
		m.view.pager.Wrap, m.view.pager.Hang, m.view.pager.Keep = true, doc.Hang, doc.Keep
		m.markNotes()
	})
}

// openFile shows the text of a file on the whole screen.
func (m *Model) openFile(path string) tea.Cmd {
	return m.openView(path, false, nil, remote.Query{Kind: remote.QueryFile, Path: path},
		func(a remote.Answer) { m.fillFile(path, a) })
}

func (m *Model) fillFile(path string, a remote.Answer) {
	lines, source := m.fileLines(path, a)
	m.view.pager.SetContent(lines, nil)

	if source != nil {
		// The numbers stay when the text scrolls sideways.
		m.view.pager.Fixed = ui.NumberWidth(len(source))
	}

	m.view.plain, m.view.refs = source, make([]ui.LineRef, len(source))
	for i := range source {
		m.view.refs[i] = ui.LineRef{Old: i + 1, New: i + 1}
	}

	m.markNotes()
}

// cutHere ends a file or a diff that is not shown whole.
var cutHere = ui.Warn.Render(fmt.Sprintf("… only the first %d MB are shown", maxFile>>20))

// elsewhere ends the diff of a commit that a server does not show whole.
var elsewhere = ui.Warn.Render("… the rest of this commit is outside the directory of the session")

// fileLines returns a file as the lines to show and, when it is text, the
// lines of the file they show.
func (m *Model) fileLines(path string, a remote.Answer) (lines, source []string) {
	if problem := m.fileProblem(a); problem != "" {
		return []string{problem}, nil
	}

	lines = ui.FileLines(path, a.Text, m.dark)

	source = strings.Split(strings.TrimSuffix(a.Text, "\n"), "\n")
	if len(source) != len(lines) {
		source = nil
	}

	if a.Size > maxFile {
		lines = append(lines, cutHere)
	}

	return lines, source
}

// fileProblem is the line to show in place of a file that is not text.
func (m *Model) fileProblem(a remote.Answer) string {
	switch {
	case a.Problem != "":
		return ui.Bad.Render(a.Problem)
	case a.Dir:
		return ui.Dim.Render("a directory")
	case a.Binary:
		text := fmt.Sprintf("binary file, %d bytes", a.Size)
		if s := m.current(); s == nil || s.Remote == "" {
			text += ": o opens it outside cicoria"
		}

		return ui.Dim.Render(text)
	}

	return ""
}

// maxQuote is the most lines a note quotes of what it is about.
const maxQuote = 20

// ref tells which line of the file line i of the view shows, if any.
func (m *Model) ref(i int) (ui.LineRef, bool) {
	if i < 0 || i >= len(m.view.refs) || m.view.refs[i] == (ui.LineRef{}) {
		return ui.LineRef{}, false
	}

	return m.view.refs[i], true
}

// noteAt returns which note of the session on screen is about line i of
// the view, or -1.
func (m *Model) noteAt(i int) int {
	s := m.current()

	r, ok := m.ref(i)
	if s == nil || !ok {
		return -1
	}

	for j, n := range s.Notes {
		if n.Covers(m.view.path, r.Old, r.New) {
			return j
		}
	}

	return -1
}

// markNotes puts a mark in the gutter of the lines that carry a note.
func (m *Model) markNotes() {
	noted := map[int]bool{}

	for i := range m.view.refs {
		if m.noteAt(i) >= 0 {
			noted[i] = true
		}
	}
	// A rendered document shows where the notes on its text are.
	if s := m.current(); s != nil {
		for i, span := range m.view.spans {
			for _, n := range s.Notes {
				if n.Path == m.view.path && !n.Removed && n.From <= span.To && n.To >= span.From {
					noted[i] = true
				}
			}
		}
	}

	m.view.pager.Noted = noted
}

// selected describes the selected lines as a note without its text. It
// reports false when they show no line of the file.
func (m *Model) selected() (session.Note, bool) {
	from, to := m.view.pager.Selection()
	note := session.Note{Path: m.view.path, Removed: true}

	var olds, news []int

	for i := from; i <= to; i++ {
		r, ok := m.ref(i)
		if !ok {
			continue
		}

		if r.New > 0 {
			news = append(news, r.New)
		} else {
			olds = append(olds, r.Old)
		}

		if len(note.Quote) < maxQuote {
			note.Quote = append(note.Quote, m.view.plain[i])
		} else if len(note.Quote) == maxQuote {
			note.Quote = append(note.Quote, "…")
		}
	}
	// Lines of the file as it is now are what the agent can look up; only
	// a selection of nothing but removed lines is told by the old numbers.
	lines := olds
	if len(news) > 0 {
		lines, note.Removed = news, false
	}

	if len(lines) == 0 {
		return note, false
	}

	note.From, note.To = slices.Min(lines), slices.Max(lines)

	return note, true
}

// notesOnText is what a rendered document answers to a note.
const notesOnText = "notes are written on the text of the file: m shows it"

// askNote asks for a note on the selected lines, or for a new text for the
// note the cursor is on.
func (m *Model) askNote() {
	s := m.current()
	if s == nil {
		m.say(errNoSession.Error())
		return
	}

	if m.view.rendered {
		m.say(notesOnText)
		return
	}

	note, ok := m.selected()
	if !ok {
		m.say("there is no line of the file here to write a note on")
		return
	}

	if m.cutOff(s) {
		return
	}

	id, old := s.ID, -1
	if !m.view.pager.Selecting() {
		old = m.noteAt(m.view.pager.Cursor)
	}

	p := &prompt{input: ui.Input{Prompt: "note on " + note.Where() + ": "}}
	if old >= 0 {
		note = s.Notes[old]
		p.input.Prompt = "note on " + note.Where() + ": "
		p.input.Set(note.Text)
	}

	before := note

	if f := m.far[s]; f != nil {
		m.askFarNote(s, note, old, p)
		return
	}

	p.done = func(text string) tea.Cmd {
		cur, _ := m.byID(id)
		if cur == nil || text == "" {
			return nil
		}

		note.Text = text
		// The notes may have changed while this one was being written.
		same := func(n session.Note) bool { return reflect.DeepEqual(n, before) }
		if i := slices.IndexFunc(cur.Notes, same); old >= 0 && i >= 0 {
			cur.Notes[i] = note
		} else {
			cur.Notes = append(cur.Notes, note)
		}

		m.view.pager.Unselect()
		m.markNotes()
		m.save()

		return nil
	}
	m.prompt = p
}

// dropNote deletes the note the cursor is on.
func (m *Model) dropNote() tea.Cmd {
	if m.view.rendered {
		m.say(notesOnText)
		return nil
	}

	s := m.current()

	i := m.noteAt(m.view.pager.Cursor)
	if s == nil || i < 0 {
		m.say("no note on this line")
		return nil
	}

	if f := m.far[s]; f != nil {
		if m.cutOff(s) {
			return nil
		}

		return m.ask(s, remote.Action{Kind: remote.ActUnnote, Sum: f.Noted[i].Sum}, nil)
	}

	s.Notes = slices.Delete(s.Notes, i, i+1)

	m.markNotes()
	m.save()

	return nil
}

// askSendNotes asks how the notes of the session on screen should reach
// its agent.
func (m *Model) askSendNotes() tea.Cmd {
	s := m.current()
	if s == nil || len(s.Notes) == 0 {
		m.say("no notes to send: c writes one on a line of a file or diff")
		return nil
	}

	if m.cutOff(s) {
		return nil
	}

	var sums []string

	if f := m.far[s]; f != nil {
		for _, n := range f.Noted {
			sums = append(sums, n.Sum)
		}
	}

	m.openPalette(fmt.Sprintf("send %d note(s) to %s › ", len(s.Notes), s.Name), []ui.Item{
		{Label: "Send to the agent now", Value: sendNotes{false, s.ID, sums}},
		{Label: "Add to the queue", Hint: "goes when the agent ends its turn", Value: sendNotes{true, s.ID, sums}},
	})

	return nil
}

// sendNotes is the choice of how notes are sent: through the queue or not. For
// those of session id of a server, sums are the ones the user saw.
type sendNotes struct {
	queue bool
	id    string
	sums  []string
}

// sendReview hands the notes of the session on screen to its agent as one
// message and forgets them.
func (m *Model) sendReview(queue bool) tea.Cmd {
	s := m.current()
	if s == nil || len(s.Notes) == 0 {
		return nil
	}

	cmd, said, err := m.giveNotes(s, func(session.Note) bool { return true }, queue)
	if err != nil {
		m.say(err.Error())
		return nil
	}

	if said != "" {
		m.say(said)
	}

	m.markNotes()
	// The review is over: back to the agent it went to.
	m.focus = focusAgent

	return cmd
}

// giveNotes hands the notes of a session that take picks to its agent as one
// message, and forgets them. said is why they are in the queue, when they were to
// be sent now.
func (m *Model) giveNotes(
	s *session.Session, take func(session.Note) bool, queue bool,
) (cmd tea.Cmd, said string, err error) {
	var notes, rest []session.Note

	for _, n := range s.Notes {
		if take(n) {
			notes = append(notes, n)
		} else {
			rest = append(rest, n)
		}
	}

	text := session.Review(notes)
	// A question on the agent's screen would take the message for its
	// answer.
	if !queue && s.Status == agent.NeedsInput {
		queue, said = true, s.Name+" is waiting for an answer: the notes are in the queue"
	}

	if !queue && (s.Term == nil || s.Status == agent.Exited) {
		return nil, "", errors.New(s.Name + " is not running")
	}

	if !queue {
		if cmd, err = m.deliver(s, text, fromNotes, session.FromTUI); err != nil {
			queue, said = true, err.Error()+": the notes are in the queue"
		}
	}

	s.Notes = rest

	if queue {
		return m.enqueueFrom(s, session.Message{Text: text, From: fromNotes}, session.FromTUI), said, nil
	}

	m.save()

	return cmd, said, nil
}

// reloadView reads again what the full-screen view shows, keeping its place.
func (m *Model) reloadView() tea.Cmd {
	top, cursor, wrap, left := m.view.pager.Top, m.view.pager.Cursor, m.view.pager.Wrap, m.view.pager.Left
	if r := m.view.output; r != nil {
		m.showOutput(r)
		return nil
	}

	var cmd tea.Cmd
	if c := m.view.commit; c != nil {
		cmd = m.openCommit(*c)
	} else if c, ok := m.change(m.view.path); m.view.diff && ok {
		cmd = m.openDiff(c)
	} else if m.view.rendered {
		cmd = m.openRendered(m.view.path)
	} else {
		cmd = m.openFile(m.view.path)
	}

	m.whenShown(func() {
		m.view.pager.Top, m.view.pager.Wrap = top, wrap
		m.view.pager.Slide(left)
		m.view.pager.SetCursor(cursor, m.viewHeight())
		// The scroll put back is not the user scrolling the diff.
		m.view.readTop = m.view.pager.Top
	})

	return cmd
}

// toggleView switches between a file and its diff.
func (m *Model) toggleView() tea.Cmd {
	if m.view.diff {
		return m.openFile(m.view.path)
	}

	if c, ok := m.change(m.view.path); ok {
		return m.openDiff(c)
	}

	m.say(m.view.path + " has no changes")

	return nil
}

// toggleRendered switches between a Markdown file as a document and its
// text, staying on the same part of it.
func (m *Model) toggleRendered() tea.Cmd {
	if !ui.IsMarkdown(m.view.path) {
		m.say(m.view.path + " is not a Markdown file")
		return nil
	}

	if s := m.current(); s != nil && m.cutOff(s) {
		return nil
	}

	line := m.fileLine()

	m.view.raw = m.view.rendered

	open := m.openRendered
	if m.view.rendered {
		open = m.openFile
	}

	cmd := open(m.view.path)

	m.whenShown(func() {
		at := line - 1
		if m.view.rendered {
			at = 0

			for i, span := range m.view.spans {
				if span.From > 0 && span.From <= line {
					at = i
				}
			}
		}

		if line > 0 {
			m.view.pager.Top = at
			m.view.pager.SetCursor(at, m.viewHeight())
		}
	})

	return cmd
}

// fileLine returns the line of the file the cursor is on, or the one
// before it that shows one, or 0.
func (m *Model) fileLine() int {
	for i := m.view.pager.Cursor; i >= 0; i-- {
		if i < len(m.view.spans) && m.view.spans[i].From > 0 {
			return m.view.spans[i].From
		}

		if r, ok := m.ref(i); ok && r.New > 0 {
			return r.New
		}
	}

	return 0
}

// stepView moves to the next or previous changed file.
func (m *Model) stepView(dir int) tea.Cmd {
	if len(m.changes) == 0 {
		return nil
	}

	i := -1

	for j, c := range m.changes {
		if c.Path == m.view.path {
			i = j
		}
	}

	i += dir
	if i < 0 || i >= len(m.changes) {
		m.say("no more changed files")
		return nil
	}

	m.changeCursor = i
	if m.view.diff {
		return m.openDiff(m.changes[i])
	}

	return m.openFile(m.changes[i].Path)
}

// slideStep is how far a line that is cut scrolls sideways at a time: half
// the screen, as in less.
func (m *Model) slideStep() int {
	return max(m.width/2, 1)
}

// leaveView goes back to what the full-screen view was opened from. Esc
// first drops a selection.
func (m *Model) leaveView(esc bool) {
	if p := &m.view.pager; esc && p.Selecting() {
		p.Unselect()
		return
	}

	if m.view.back == modeTimeline {
		m.dropView()

		m.view.back, m.mode = modeWorkspace, modeTimeline

		return
	}

	m.closeView()
}

// nextMark goes to the next hunk, or heading of a document, in a direction.
func (m *Model) nextMark(dir int) {
	if m.view.pager.Mark(dir) {
		return
	}

	if m.view.rendered {
		m.say("no more headings")
	} else {
		m.say("no more hunks")
	}
}

// toggleWrap wraps long lines, or cuts them. The line the cursor is on
// stays on screen. A document goes back to being wrapped the next time one
// is opened.
func (m *Model) toggleWrap() {
	p := &m.view.pager

	p.Wrap = !p.Wrap
	if !m.view.rendered {
		m.view.wrap = p.Wrap
	}

	p.Slide(0)
	p.SetCursor(p.Cursor, m.viewHeight())
}

// searchKey types into the search of the full-screen view.
func (m *Model) searchKey(k tea.KeyPressMsg) {
	switch in := m.view.search; k.String() {
	case keyEnter:
		m.view.pager.Search(in.Value())

		m.view.search = nil
	case keyEsc:
		m.view.search = nil
	default:
		in.Key(k)
	}
}

// moveKey moves through the full-screen view, and reports whether key was
// one that does.
func (m *Model) moveKey(key string) bool {
	p, h := &m.view.pager, m.viewHeight()

	switch key {
	case "j", keyDown:
		p.Move(1, h)
	case "k", keyUp:
		p.Move(-1, h)
	case "l", keyRight:
		p.Slide(m.slideStep())
	case "h", keyLeft:
		p.Slide(-m.slideStep())
	case keySpace, " ", "f", keyPgDown:
		p.Scroll(h-1, h)
	case "b", keyPgUp:
		p.Scroll(-(h - 1), h)
	case "g", keyHome:
		p.Move(-p.Len(), h)
	case "G", keyEnd:
		p.Move(p.Len(), h)
	case "n":
		p.NextMatch(1)
	case "N":
		p.NextMatch(-1)
	default:
		return false
	}

	return true
}

func (m *Model) viewKey(k tea.KeyPressMsg) tea.Cmd {
	p := &m.view.pager

	if m.view.search != nil {
		m.searchKey(k)
		return nil
	}

	if m.view.commit != nil && m.commitViewKey(k.String()) {
		return nil
	}

	if m.view.output != nil && m.outputViewKey(k.String()) {
		return nil
	}

	if m.moveKey(k.String()) {
		return nil
	}

	switch k.String() {
	case keyEsc, "q":
		m.leaveView(k.String() == keyEsc)
	case "v":
		p.Select()
	case "c":
		m.askNote()
	case "x":
		return m.dropNote()
	case "t":
		return m.askSendNotes()
	case "]":
		m.nextMark(1)
	case "[":
		m.nextMark(-1)
	case "/":
		m.view.search = &ui.Input{Prompt: "/"}
	case keyTab:
		return m.stepView(1)
	case keyShiftTab:
		return m.stepView(-1)
	case "d":
		return m.toggleView()
	case "m":
		return m.toggleRendered()
	case "w":
		m.toggleWrap()
	case "e":
		return m.edit(m.view.path)
	case "o":
		return m.open(m.view.path)
	case "@":
		m.closeView()
		m.mention(m.view.path)
	}

	return nil
}
