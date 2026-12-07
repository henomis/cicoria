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
	"os/exec"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/term"
)

// screen makes still lines of the given width from text.
func screen(width int, rows ...string) []uv.Line {
	lines := make([]uv.Line, len(rows))
	for y, row := range rows {
		lines[y] = make(uv.Line, width)
		for x := range lines[y] {
			lines[y][x] = uv.EmptyCell
		}

		x := 0

		for _, r := range row {
			c := uv.NewCell(ansi.WcWidth, string(r))
			lines[y][x] = *c
			// The second half of a wide character is an empty cell.
			for i := 1; i < c.Width; i++ {
				lines[y][x+i] = uv.Cell{}
			}

			x += c.Width
		}
	}

	return lines
}

func TestBlockquote(t *testing.T) {
	got := blockquote("\n⏺ The bug is in parse:   \n    it skips ⏺\n\n  the last line\n\n")

	want := "> The bug is in parse:\n>   it skips ⏺\n>\n> the last line"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}

	if blockquote(" \n  ") != "" {
		t.Error("blank text makes a quote")
	}
}

func TestQuoteText(t *testing.T) {
	q := &quote{lines: screen(12, "one two", "日本 three", "four")}
	// Dragged backwards from row 1 to the middle of row 0; the start falls
	// on the second half of 日.
	q.a, q.b = [2]int{1, 1}, [2]int{4, 0}
	if got := q.text(); got != "two     \n日" {
		t.Errorf("text = %q", got)
	}

	q.a, q.b = [2]int{0, 0}, [2]int{3, 2}
	if got := blockquote(q.text()); got != "> one two\n> 日本 three\n> four" {
		t.Errorf("quote = %q", got)
	}

	if !strings.Contains(q.render(), "\x1b[7m") {
		t.Error("the selection is not in reverse video")
	}
}

func TestQuoteSends(t *testing.T) {
	m, s := historyModel(t)
	m.quote = &quote{id: s.ID, lines: screen(10, "fix it", "now"), a: [2]int{-1, -1}, b: [2]int{-1, -1}}
	pane := rect{x: 2, y: 1, w: 10, h: 2}
	m.quoteMouse(m.quote, tea.MouseClickMsg{X: 2, Y: 1}, pane)
	m.quoteMouse(m.quote, tea.MouseMotionMsg{X: 40, Y: 1}, pane)
	m.quoteMouse(m.quote, tea.MouseReleaseMsg{X: 40, Y: 1}, pane)

	if m.prompt == nil {
		t.Fatal("no prompt after the drag")
	}
	// A paste does not reach the agent behind the still screen.
	m.Update(tea.PasteMsg{Content: "hidden"})

	if m.prompt.input.Value() != "hidden" {
		t.Errorf("the message prompt got %q", m.prompt.input.Value())
	}

	m.prompt.input.Set("")
	// No message, no send: the selection stays.
	m.prompt.done("")

	if m.quote == nil || len(s.Queue) != 0 {
		t.Fatal("an empty message sent the quote")
	}

	m.prompt.done("why?")

	if m.quote != nil || len(s.Queue) != 1 || s.Queue[0].Text != "> fix it\n\nwhy?" {
		t.Errorf("queue = %+v", s.Queue)
	}
}

func TestNoPasteBehindQuote(t *testing.T) {
	m, s := historyModel(t)

	tm, err := term.Start(exec.Command("cat"), 20, 3)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tm.Close() }()

	s.Term = tm

	m.startQuote()
	m.Update(tea.PasteMsg{Content: "hidden"})
	m.quote = nil
	m.Update(tea.PasteMsg{Content: "shown"})

	deadline := time.After(5 * time.Second)

	for !strings.Contains(tm.String(), "shown") {
		select {
		case <-tm.Updates():
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatalf("the paste never came: %q", tm.String())
		}
	}

	if strings.Contains(tm.String(), "hidden") {
		t.Errorf("a paste reached the agent behind the still screen: %q", tm.String())
	}
}
