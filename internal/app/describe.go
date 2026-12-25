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
	"slices"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// While the sessions panel has the keys, the description of the session under
// its cursor is shown in place of the files panel. Nothing else moves, so no
// agent is covered or gets another size.

// askDescribe opens the description of a session in the user's editor.
func (m *Model) askDescribe() tea.Cmd {
	s := m.target()
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	if m.cutOff(s) {
		return nil
	}

	if f := m.far[s]; f != nil && f.DescriptionCut {
		m.say("the description of " + s.Name + " is too long to be changed from here")
		return nil
	}

	id := s.ID
	edit := func(path string) tea.Cmd {
		return tea.ExecProcess(m.editor(path), func(err error) tea.Msg { return describedMsg{id, path, err} })
	}

	// What the server did not take goes on from where it was.
	if f := m.far[s]; f != nil && f.described != "" {
		return edit(f.described)
	}

	path, err := tempText("cicoria-description-*.md", session.DescriptionText(s.Description))
	if err != nil {
		m.say("could not write the description: " + err.Error())
		return nil
	}

	return edit(path)
}

// described takes the description written in the editor.
func (m *Model) described(msg describedMsg) tea.Cmd {
	data, err := os.ReadFile(msg.path)

	s, _ := m.byID(msg.id)

	f := m.far[s]
	if f != nil && msg.err == nil && err == nil {
		// The file goes once the server has what was written.
		return m.ask(s, remote.Action{Kind: remote.ActDescribe, Text: session.ParseDescription(string(data))},
			func(r remote.Result) tea.Cmd {
				if r.Err != nil {
					f.described = msg.path
					m.say(notTaken(s, r.Err) + " · it is in " + msg.path)
				} else {
					if f.described == msg.path {
						f.described = ""
					}

					_ = os.Remove(msg.path)
				}

				return nil
			})
	}

	if f == nil || f.described != msg.path {
		_ = os.Remove(msg.path)
	}

	if f != nil && err != nil {
		f.described = "" // its file is gone
	}

	if msg.err != nil {
		m.say("editor: " + msg.err.Error())
		return nil
	}

	if err != nil {
		m.say("could not read the description: " + err.Error())
		return nil
	}

	if s == nil {
		// It was closed while its description was written.
		m.say("the session is gone: what was written is lost")
		return nil
	}

	s.Description = session.ParseDescription(string(data))
	if s.Description == "" {
		m.say(s.Name + " has no description")
	} else {
		m.say("described " + s.Name)
	}
	// Last, for it says when it fails.
	m.save()

	return nil
}

// describing says descriptions are shown in place of the files: while the
// user picks a session, when any has one. It does not depend on the one under
// the cursor, so that the files do not come and go as it moves.
func (m *Model) describing() bool {
	return m.focus == focusSessions && slices.ContainsFunc(m.sessions, func(s *session.Session) bool {
		return s.Description != ""
	})
}

// renderAbout draws the description of a session, as much as there is room
// for.
func renderAbout(s *session.Session, r rect) []string {
	if s == nil {
		return ui.Box("", nil, r.w, r.h, false)
	}

	text, style := printable(s.Description), func(line string) string { return line }
	if text == "" {
		text, style = "no description · e adds one", func(line string) string { return ui.Dim.Render(line) }
	}
	// Inside the frame, with a cell on both sides of the text.
	w, h := max(r.w-4, 1), max(r.h-2, 1)

	lines := strings.Split(ansi.Wrap(text, w, ""), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}

	if len(lines) > h {
		lines = lines[:h]
		// What says the text goes on follows text, not an empty line.
		for len(lines) > 1 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}

		last := len(lines) - 1
		lines[last] = ansi.Truncate(lines[last], w-1, "") + "…"
	}

	for i := range lines {
		lines[i] = " " + style(lines[i])
	}

	return ui.Box(s.Name, lines, r.w, r.h, false)
}

// printable is a text with nothing in it that would act on the terminal.
func printable(text string) string {
	text = strings.ReplaceAll(ansi.Strip(text), "\t", "    ")

	return strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}

		return r
	}, text)
}
