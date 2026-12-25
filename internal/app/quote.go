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

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// quote is a selection over a still copy of an agent's screen, to send back
// to it with a message about it.
type quote struct {
	id    string
	lines []uv.Line
	// a is where the drag started and b where it is: column, row.
	a, b     [2]int
	dragging bool
}

// startQuote freezes the screen of the session that has the keys, for the
// user to drag over what to quote.
func (m *Model) startQuote() tea.Cmd {
	s := m.current()
	if s == nil || s.Term == nil {
		m.say(errNoSession.Error())
		return nil
	}

	m.focus = focusAgent
	m.quote = &quote{id: s.ID, lines: s.Term.Snapshot(), a: [2]int{-1, -1}, b: [2]int{-1, -1}}

	return nil
}

// quoting returns the selection under way, if it is still that of the
// session on screen.
func (m *Model) quoting() *quote {
	if q := m.quote; q != nil {
		if s := m.current(); s != nil && s.ID == q.id && m.mode == modeWorkspace {
			return q
		}

		m.quote = nil
	}

	return nil
}

// quoteMouse makes the selection with a drag in the agent pane. On release
// it asks for the message that goes with the quote.
func (m *Model) quoteMouse(q *quote, msg tea.MouseMsg, pane rect) tea.Cmd {
	mouse := msg.Mouse()
	at := [2]int{max(min(mouse.X-pane.x, pane.w-1), 0), max(min(mouse.Y-pane.y, pane.h-1), 0)}

	switch msg.(type) {
	case tea.MouseClickMsg:
		if !pane.contains(mouse.X, mouse.Y) {
			return nil
		}

		q.a, q.b, q.dragging = at, at, true
	case tea.MouseMotionMsg:
		if q.dragging {
			q.b = at
		}
	case tea.MouseReleaseMsg:
		if !q.dragging {
			return nil
		}

		q.b, q.dragging = at, false
		// A click is no selection.
		if q.a != q.b && blockquote(q.text()) != "" {
			m.askQuote(q)
		}
	}

	return nil
}

// askQuote asks for the message about the quote, and sends both. Esc goes
// back to the selection.
func (m *Model) askQuote(q *quote) {
	p := &prompt{input: ui.Input{Prompt: "about the quote: "}}
	p.done = func(text string) tea.Cmd {
		s, _ := m.byID(q.id)
		if s == nil || text == "" {
			return nil
		}

		m.quote = nil

		msg := session.Message{Text: blockquote(q.text()) + "\n\n" + text}
		if m.far[s] != nil {
			return m.askText(s, remote.Action{Kind: remote.ActQueue, Text: msg.Text}, draft{at: aboutQuote, text: text})
		}

		return m.enqueue(s, msg)
	}

	if s, _ := m.byID(q.id); s != nil {
		m.offer(s, draft{at: aboutQuote}, p)
	}

	m.prompt = p
}

// span returns the start and the end of the selection in reading order.
func (q *quote) span() (from, to [2]int) {
	from, to = q.a, q.b
	if to[1] < from[1] || to[1] == from[1] && to[0] < from[0] {
		from, to = to, from
	}

	return from, to
}

// selected reports whether the cell at column x of row y is in the
// selection.
func (q *quote) selected(x, y int) bool {
	if q.a[1] < 0 {
		return false
	}

	from, to := q.span()
	switch {
	case y < from[1] || y > to[1]:
		return false
	case y == from[1] && x < from[0]:
		return false
	case y == to[1] && x > to[0]:
		return false
	}

	return true
}

// render draws the still screen with the selection in reverse video.
func (q *quote) render() string {
	rows := make([]string, len(q.lines))
	for y, line := range q.lines {
		line = append(uv.Line(nil), line...)
		for x := range line {
			if q.selected(x, y) {
				line[x].Style.Attrs |= uv.AttrReverse
			}
		}

		rows[y] = line.Render()
	}

	return strings.Join(rows, "\n")
}

// text returns the selected text, a line for each row. A wide character
// half in the selection is taken whole.
func (q *quote) text() string {
	if q.a[1] < 0 {
		return ""
	}

	from, to := q.span()

	var rows []string

	for y := from[1]; y <= to[1] && y < len(q.lines); y++ {
		line := q.lines[y]

		start, end := 0, len(line)-1
		if y == from[1] {
			start = from[0]
		}

		if y == to[1] {
			end = to[0]
		}
		// Back to the first cell of a wide character.
		for start > 0 && start < len(line) && line[start].Width == 0 && line[start].Content == "" && line[start-1].Width > 1 {
			start--
		}

		var b strings.Builder

		for x := start; x <= end && x < len(line); x++ {
			switch c := line[x]; {
			case c.Width == 0:
			case c.Content == "":
				b.WriteByte(' ')
			default:
				b.WriteString(c.Content)
			}
		}

		rows = append(rows, b.String())
	}

	return strings.Join(rows, "\n")
}

// blockquote turns text taken from an agent's screen into a quote: the mark
// Claude Code puts before what it says and the indent all lines share are
// dropped, blank lines at either end too, and each line starts with "> ".
// It is empty when the text is.
func blockquote(text string) string {
	lines := strings.Split(text, "\n")
	indent := -1

	for i, l := range lines {
		// Only the mark that starts a line, not one inside the text.
		if rest := strings.TrimLeft(l, " "); strings.HasPrefix(rest, "⏺") {
			l = l[:len(l)-len(rest)] + " " + strings.TrimPrefix(rest, "⏺")
		}

		l = strings.TrimRight(l, " ")

		lines[i] = l
		if l == "" {
			continue
		}

		if n := len(l) - len(strings.TrimLeft(l, " ")); indent < 0 || n < indent {
			indent = n
		}
	}

	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}

	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l[indent:]
		}
	}

	return strings.Join(lines, "\n")
}
