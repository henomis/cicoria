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
	"image/color"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/term"
)

const (
	maxCell  = 128       // bytes of one character
	maxLink  = 4 << 10   // bytes of a hyperlink; a longer one is left out
	maxTitle = 1 << 10   // bytes looked at of a window title
	maxLine  = 512 << 10 // a line that takes more goes without its hyperlinks
	// maxLines is where a frame stops taking lines: the next one has the rest.
	// With one line more it is still below what a frame may carry.
	maxLines = 256 << 10
)

// subscribeMsg asks for the terminal of a session. N names it from then on:
// it is new each time in a connection.
type subscribeMsg struct {
	N  uint32 `json:"n"`
	ID string `json:"id"`
	W  int    `json:"w"`
	H  int    `json:"h"`
}

type inputMsg struct {
	term.Input

	N uint32 `json:"n"`
}

type leaveMsg struct {
	N uint32 `json:"n"`
}

// endMsg says that no more screens of N follow: its command exited, with the
// error Why if any, or something else that Why tells.
type endMsg struct {
	N      uint32 `json:"n"`
	Exited bool   `json:"exited,omitempty"`
	Why    string `json:"why,omitempty"`
}

// head is a screen but for its lines.
type head struct {
	N uint32 `json:"n"`
	// Full says that the screen starts blank, and not as the one before.
	Full    bool   `json:"full,omitempty"`
	W       int    `json:"w"`
	H       int    `json:"h"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Hidden  bool   `json:"hide,omitempty"`
	Owns    bool   `json:"owns,omitempty"`
	History int    `json:"hist,omitempty"`
	Back    int    `json:"back,omitempty"`
	Title   string `json:"title,omitempty"`
	Bell    bool   `json:"bell,omitempty"`
}

// screenMsg is a screen, with those of its lines that changed, by their place
// in term.Screen.Lines.
type screenMsg struct {
	head

	Lines map[int]json.RawMessage `json:"r,omitempty"`
}

// run is cells of one style. They are N empty ones, as the second half of a
// wide character is, or one of T that is W-1 columns wide, or when there is
// neither N nor W, one for each rune of T, one column wide.
type run struct {
	T string `json:"t,omitempty"`
	W int    `json:"w,omitempty"`
	N int    `json:"n,omitempty"`

	Fg     uint64       `json:"f,omitempty"` // as packColor
	Bg     uint64       `json:"b,omitempty"`
	Under  uint64       `json:"uc,omitempty"`
	Line   uv.Underline `json:"u,omitempty"`
	Attrs  uint8        `json:"a,omitempty"`
	URL    string       `json:"l,omitempty"`
	Params string       `json:"p,omitempty"`
}

// maxWide is the most columns a cell takes: a few characters take over two.
const maxWide = 8

// blank is the lines of a screen with nothing on it.
func blank(width, height int) []uv.Line {
	lines := make([]uv.Line, height)
	for y := range lines {
		lines[y] = uv.NewLine(width)
	}

	return lines
}

// encodeLine leaves out the blanks at the end.
func encodeLine(line uv.Line, links bool) json.RawMessage {
	for len(line) > 0 && line[len(line)-1] == uv.EmptyCell {
		line = line[:len(line)-1]
	}

	runs := make([]run, 0, len(line))

	for _, c := range line {
		r := run{
			Fg: packColor(c.Style.Fg), Bg: packColor(c.Style.Bg), Under: packColor(c.Style.UnderlineColor),
			Line: c.Style.Underline, Attrs: c.Style.Attrs,
		}
		if links && len(c.Link.URL)+len(c.Link.Params) <= maxLink {
			r.URL, r.Params = c.Link.URL, c.Link.Params
		}

		var last *run

		if len(runs) > 0 {
			last = &runs[len(runs)-1]
			style := *last
			style.T, style.W, style.N = "", 0, 0

			if style != r || last.W > 0 {
				last = nil
			}
		}

		switch {
		case c.Width == 0 && c.Content == "":
			if last != nil && last.N > 0 {
				last.N++
				continue
			}

			r.N = 1
		case c.Width == 1 && utf8.RuneCountInString(c.Content) == 1:
			if last != nil && last.N == 0 {
				last.T += c.Content
				continue
			}

			r.T = c.Content
		default:
			r.T, r.W = strings.ToValidUTF8(c.Content[:min(len(c.Content), maxCell)], ""), min(c.Width, maxWide)+1
		}

		runs = append(runs, r)
	}

	data, _ := json.Marshal(runs) //nolint:errchkjson // runs always encode
	if links && len(data) > maxLine {
		return encodeLine(line, false)
	}

	return data
}

var errScreen = errors.New("the server sent a screen that makes no sense")

// decodeLine is the reverse of encodeLine, for a line of at most width cells.
// Nothing in them can be taken for a control sequence.
func decodeLine(data []byte, width int) (uv.Line, error) {
	var runs []run
	if err := json.Unmarshal(data, &runs); err != nil {
		return nil, err
	}

	line := make(uv.Line, 0, width)

	for _, r := range runs {
		cell := uv.Cell{Link: uv.Link{URL: r.URL, Params: r.Params}}
		cell.Style.Attrs, cell.Style.Underline = r.Attrs, r.Line

		if strings.ContainsFunc(r.URL+r.Params, unicode.IsControl) {
			cell.Link = uv.Link{}
		}

		var fgOK, bgOK, underOK bool

		cell.Style.Fg, fgOK = unpackColor(r.Fg)
		cell.Style.Bg, bgOK = unpackColor(r.Bg)
		cell.Style.UnderlineColor, underOK = unpackColor(r.Under)

		n := r.N
		if n == 0 {
			n = 1
			if r.W == 0 {
				n = utf8.RuneCountInString(r.T)
			}
		}

		if !fgOK || !bgOK || !underOK || r.Line > uv.UnderlineDashed || r.W < 0 || r.W > maxWide+1 ||
			n < 0 || n > width-len(line) {
			return nil, errScreen
		}

		switch {
		case r.N > 0:
			for range n {
				line = append(line, cell)
			}
		case r.W > 0:
			cell.Content, cell.Width = strings.Map(printable, r.T), r.W-1
			line = append(line, cell)
		default:
			for _, c := range r.T {
				cell.Content, cell.Width = strings.Map(printable, string(c)), 1
				line = append(line, cell)
			}
		}
	}

	return line, nil
}

func printable(r rune) rune {
	if unicode.IsControl(r) {
		return unicode.ReplacementChar
	}

	return r
}

// How packColor tells the kinds of colors apart: 0 is none, then come the 16
// basic ones, the 256 indexed ones, and RGBA.
const (
	basicColors  = 1
	basicCount   = 16
	indexed      = 1 << 8
	indexedCount = 1 << 8
	trueColors   = 1 << 32
)

//nolint:mnd // the bytes of a color
func packColor(c color.Color) uint64 {
	switch c := c.(type) {
	case nil:
		return 0
	case ansi.BasicColor:
		return basicColors + uint64(c)
	case ansi.IndexedColor:
		return indexed + uint64(c)
	default:
		r, g, b, a := c.RGBA()
		return trueColors | uint64(r>>8<<24|g>>8<<16|b>>8<<8|a>>8)
	}
}

//nolint:mnd,gosec // the bytes of a color
func unpackColor(p uint64) (color.Color, bool) {
	switch {
	case p == 0:
		return nil, true
	case p < basicColors+basicCount:
		return ansi.BasicColor(p - basicColors), true
	case p >= indexed && p < indexed+indexedCount:
		return ansi.IndexedColor(p - indexed), true
	case p>>32 == 1:
		return color.RGBA{R: uint8(p >> 24), G: uint8(p >> 16), B: uint8(p >> 8), A: uint8(p)}, true
	}

	return nil, false
}

// decodeScreen returns the screen a frame makes of the one before.
func decodeScreen(msg *screenMsg, before term.Screen) (term.Screen, error) {
	if msg.W < 1 || msg.W > term.MaxWidth || msg.H < 1 || msg.H > term.MaxHeight ||
		msg.X < 0 || msg.X >= msg.W || msg.Y < 0 || msg.Y >= msg.H ||
		msg.Back < 0 || msg.Back > msg.History ||
		!msg.Full && (msg.W != before.Width || msg.H != before.Height) {
		return before, errScreen
	}

	s := term.Screen{
		Width: msg.W, Height: msg.H, X: msg.X, Y: msg.Y, Hidden: msg.Hidden, Owns: msg.Owns,
		History: msg.History, Back: msg.Back, Title: clean(msg.Title),
	}

	lines := before.Lines
	if msg.Full {
		lines = blank(s.Width, s.Height)
	}

	s.Lines = make([]uv.Line, s.Height+s.Shown(s.Back))
	copy(s.Lines, lines)

	for i, data := range msg.Lines {
		if i < 0 || i >= len(s.Lines) {
			return before, errScreen
		}

		line, err := decodeLine(data, s.Width)
		if err != nil {
			return before, fmt.Errorf("%w: %w", errScreen, err)
		}

		if i < s.Height {
			line = append(line, uv.NewLine(s.Width-len(line))...)
		}

		s.Lines[i] = line
	}

	return s, nil
}

// view is the terminal of a session as the PC connected sees it.
type view struct {
	n  uint32
	id string
	t  *term.Terminal
	// seen is what Changes was when the screen was last looked at.
	seen  uint64
	stale bool // to be looked at whatever Changes says
	// What the PC was last sent: lines is nil before the first screen.
	head  head
	lines []uv.Line
	bells uint32
}

// next returns the frame that brings the PC to what is on the screen now, or
// nil when it is there. When that takes too much it brings it part of the
// way, and the view stays stale.
func (v *view) next() []byte {
	changes := v.t.Changes()
	if changes == v.seen && !v.stale {
		return nil
	}

	s := v.t.Screen()
	msg := screenMsg{Lines: map[int]json.RawMessage{}, head: head{
		N: v.n, W: s.Width, H: s.Height, X: s.X, Y: s.Y, Hidden: s.Hidden, Owns: s.Owns,
		History: s.History, Back: s.Back, Title: clean(s.Title[:min(len(s.Title), maxTitle)]),
	}}
	v.seen, v.stale = changes, false

	same := msg.head == v.head && s.Bells == v.bells

	msg.Bell = s.Bells != v.bells
	v.bells = s.Bells

	if v.lines == nil || msg.W != v.head.W || msg.H != v.head.H {
		msg.Full = true
		v.lines = blank(msg.W, msg.H)
	}

	sent := make([]uv.Line, len(s.Lines))
	copy(sent, v.lines)

	size := 0

	for i, line := range s.Lines {
		if slices.Equal(line, sent[i]) {
			continue
		}

		if size > maxLines {
			v.stale = true
			break
		}

		data := encodeLine(line, true)
		size += len(data)
		msg.Lines[i], sent[i] = data, line
	}

	if same && len(msg.Lines) == 0 {
		return nil
	}

	v.lines, v.head = sent, msg.head
	v.head.Full, v.head.Bell = false, false

	data, _ := json.Marshal(msg) //nolint:errchkjson // it always encodes

	return data
}
