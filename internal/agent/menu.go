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

package agent

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Menu is a question an agent draws on its screen with numbered choices,
// one of them under its cursor, as Claude Code, Codex CLI and Copilot CLI
// ask for permission.
type Menu struct {
	// Prompt is the line above the choices, when there is one: the
	// question in the agent's words.
	Prompt string
	// Choices are the labels of the choices, in order.
	Choices []string
	// Selected is the choice under the cursor, or -1 when no cursor is
	// drawn.
	Selected int
	// Keys are the keys that take each choice at once, when the agent draws
	// one before each, as Grok CLI does. menuSubmit submits what is ticked.
	Keys []string
}

// menuSubmit is the last choice of a menu whose other choices are ticked: it
// has no key of its own, and is taken with enter.
const menuSubmit = "Submit"

// menuLine is a numbered choice: an optional cursor, its number and its
// label.
var menuLine = regexp.MustCompile(`^\s*([❯›>▶→●]\s*)?(\d{1,2})[.)]\s+(\S.*)$`)

// menuShortcut is the key a choice names at its end, such as "(esc)":
// the page answers with the choice, not the key.
var menuShortcut = regexp.MustCompile(`(?i)\s*\((?:y|n|a|p|esc|enter|tab|shift\+tab)\)$`)

// Ticked returns the choices that are ticked, of a menu that takes several.
func (m *Menu) Ticked() []string {
	var out []string

	for _, c := range m.Choices {
		if label, ok := strings.CutPrefix(c, "[x] "); ok {
			out = append(out, label)
		}
	}

	return out
}

// menuField is a choice that is itself a field to write the answer in, as the
// last one of a question of Claude Code.
var menuField = regexp.MustCompile(`(?i)^(\[.\] )?type (something|your|here)\b`)

// IsField reports whether a choice is a field to write the answer in.
func IsField(label string) bool { return menuField.MatchString(label) }

// keyLine is a choice with the key that takes it, when it has one, and a
// button or a box to tick: "2 (●) Yes, proceed", "1 [ ] Mon  Monday".
var keyLine = regexp.MustCompile(`^(?:([0-9a-z])\s+)?([(\[])([ ○●xX✓])[)\]]\s+(\S.*)$`)

// keyHint is what a choice says of the keys it takes, and keyGap the blanks
// between a choice and what it means.
var (
	keyHint = regexp.MustCompile(`\s*\(type to [^)]*\)$`)
	keyGap  = regexp.MustCompile(`\s{2,}`)
)

// frame is what draws a box around a menu, and is not part of its words.
const frame = "│┃|╭╮╰╯─━┌┐└┘"

// menuReach is how many lines of text may follow the last choice: the hints
// under a menu, but not a whole answer the agent wrote after a list.
const menuReach = 4

// MenuRows is how many rows at the bottom of a screen can hold the last choice.
const MenuRows = menuReach + 1

// ReadMenu finds the menu at the bottom of a screen. It takes the last run
// of choices numbered from 1, near enough to the end of the screen; a list
// higher up is something the agent wrote, not a question.
func ReadMenu(screen string) (Menu, bool) {
	var lines []string

	for l := range strings.SplitSeq(screen, "\n") {
		l = strings.TrimSpace(strings.Trim(strings.TrimSpace(l), frame))
		if l != "" {
			lines = append(lines, l)
		}
	}
	// From the bottom up: the last choice, then the ones before it down
	// to the first.
	for end := len(lines) - 1; end >= 0 && end >= len(lines)-1-menuReach; end-- {
		m, ok := keyedEndingAt(lines, end)
		if !ok {
			m, ok = menuEndingAt(lines, end)
		}

		if ok {
			return m, true
		}
	}

	return Menu{}, false
}

// keyedEndingAt reads a menu that draws the key of each choice, whose last
// row is lines[end]. A row with no key is left out: only the arrows reach it.
func keyedEndingAt(lines []string, end int) (Menu, bool) {
	m := Menu{Selected: -1}
	ticks, i := false, end

	for ; i >= 0; i-- {
		row := keyLine.FindStringSubmatch(lines[i])
		if row == nil {
			break
		}

		if row[1] == "" {
			continue
		}

		label := keyGap.ReplaceAllString(keyHint.ReplaceAllString(row[4], ""), ": ")
		if row[2] == "[" {
			ticks = true

			if row[3] == " " {
				label = "[ ] " + label
			} else {
				label = "[x] " + label
			}
		}

		m.Choices, m.Keys = append(m.Choices, label), append(m.Keys, row[1])
	}

	if len(m.Choices) < minChoices {
		return Menu{}, false
	}

	slices.Reverse(m.Choices)
	slices.Reverse(m.Keys)

	if ticks {
		m.Choices, m.Keys = append(m.Choices, menuSubmit), append(m.Keys, "")
	}

	// The line above can be a hint of what the arrows do.
	if i >= 0 && !strings.HasPrefix(lines[i], "←") {
		m.Prompt = lines[i]
	}

	return m, true
}

// boxRow is a choice to tick, and doneRow the row under the last of them that
// goes on with what is ticked, as Claude Code draws them.
var (
	boxRow  = regexp.MustCompile(`^\[(.)\]\s+(.*)$`)
	doneRow = regexp.MustCompile(`^([❯›>]\s+)?(Next|Submit)$`)
)

// boxes completes a menu that takes several answers, whose last numbered
// choice is lines[end]: its ticks are written one way, and the row that goes on
// is its last choice.
func (m *Menu) boxes(lines []string, end int) {
	for i, c := range m.Choices {
		row := boxRow.FindStringSubmatch(c)
		if row == nil {
			return
		}

		if row[1] != " " {
			m.Choices[i] = "[x] " + row[2]
		}
	}

	if end+1 >= len(lines) {
		return
	}

	if row := doneRow.FindStringSubmatch(lines[end+1]); row != nil {
		if row[1] != "" {
			m.Selected = len(m.Choices)
		}

		m.Choices = append(m.Choices, row[2])
	}
}

// minChoices is the fewest choices of a menu.
const minChoices = 2

// menuEndingAt reads a menu whose last choice is lines[end].
func menuEndingAt(lines []string, end int) (Menu, bool) {
	match := menuLine.FindStringSubmatch(lines[end])
	if match == nil {
		return Menu{}, false
	}

	n, _ := strconv.Atoi(match[2])
	if n < minChoices {
		return Menu{}, false
	}

	m := Menu{Choices: make([]string, n), Selected: -1}
	want, i := n, end
	// A label that wraps puts a line between two choices: one is let by.
	for skipped := 0; want >= 1 && i >= 0; i-- {
		row := menuLine.FindStringSubmatch(lines[i])
		if row == nil {
			if skipped++; skipped > 1 {
				return Menu{}, false
			}

			continue
		}

		if k, _ := strconv.Atoi(row[2]); k != want {
			return Menu{}, false
		}

		skipped = 0

		m.Choices[want-1] = strings.TrimSpace(menuShortcut.ReplaceAllString(row[3], ""))
		if row[1] != "" {
			m.Selected = want - 1
		}

		want--
	}

	if want != 0 {
		return Menu{}, false
	}

	m.boxes(lines, end)
	// i is now the line above the first choice.
	if i >= 0 && menuLine.FindStringSubmatch(lines[i]) == nil {
		m.Prompt = lines[i]
	}

	return m, true
}
