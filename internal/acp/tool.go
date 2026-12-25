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

package acp

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	sdk "github.com/coder/acp-go-sdk"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/ui"
)

// tool is one use of a tool.
type tool struct {
	id    sdk.ToolCallId
	name  string
	title string
	kind  sdk.ToolKind
	// input is what the tool is given, in JSON.
	input     json.RawMessage
	diffs     []sdk.ToolCallContentDiff
	locations []string
	done      bool
	// shown are the diffs the user saw when asked to allow it.
	shown []sdk.ToolCallContentDiff
}

// maxTitle bounds the title of a tool, and what it is given, in bytes.
const maxTitle = 8 << 10

// bounded is text the user approves, no longer than n bytes, and says so when
// it is cut.
func bounded(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return clip(s, n) + " (cut: the rest is not shown)"
}

// use is the tool as cicoria shows it.
func (t *tool) use() agent.Tool {
	name, details := cmp.Or(t.name, oneLine(t.title)), []string{}
	if name != t.title {
		details = append(details, t.title)
	}

	// The diffs are not told with it.
	if args := t.args(nil); args != "" {
		details = append(details, args)
	}

	return agent.Tool{Name: name, Detail: strings.Join(details, "\n")}
}

// args are what the tool is given, but for what its title or the diffs shown
// with it tell.
func (t *tool) args(diffs []sdk.ToolCallContentDiff) string {
	if len(t.input) == 0 {
		return ""
	}

	var fields map[string]json.RawMessage
	if json.Unmarshal(t.input, &fields) != nil {
		fields = map[string]json.RawMessage{"input": t.input}
	}

	rows := make([]string, 0, len(fields))

	for _, k := range slices.Sorted(maps.Keys(fields)) {
		value := string(fields[k])

		var text string
		if strings.HasPrefix(value, `"`) && json.Unmarshal(fields[k], &text) == nil {
			if t.tells(k, text, diffs) {
				continue
			}

			value = text
		}

		// Its other lines are set in, or one could pass for another argument.
		rows = append(rows, oneLine(k)+": "+strings.ReplaceAll(visible(value), "\n", "\n  "))
	}

	return bounded(strings.Join(rows, "\n"), maxTitle)
}

// tells reports whether the title or a diff shows the argument key already.
// When in doubt it does not: the user approves what they see.
func (t *tool) tells(key, value string, diffs []sdk.ToolCallContentDiff) bool {
	if strings.Trim(t.title, "`") == value {
		return true
	}

	key = strings.ReplaceAll(strings.ToLower(key), "_", "")

	return slices.ContainsFunc(diffs[:min(len(diffs), maxDiffs)], func(d sdk.ToolCallContentDiff) bool {
		old, text := changed(d)

		switch key {
		case "oldtext", "oldstring", "oldstr":
			return whole(old, value)
		case "newtext", "newstring", "newstr", "content":
			return whole(text, value)
		case "path", "filepath", "absolutepath", "abspath", "file", "filename":
			// The row of the diff has it on one line.
			return value == d.Path && value == oneLine(value)
		default:
			return false
		}
	})
}

// whole reports whether value is all of the lines, and none of them is cut.
func whole(lines []string, value string) bool {
	return len(lines) > 0 && len(lines) <= maxChanged &&
		!slices.ContainsFunc(lines, func(l string) bool { return len(l) > maxLine }) &&
		strings.TrimSuffix(strings.Join(lines, ""), "\n") == strings.TrimSuffix(value, "\n")
}

const (
	// maxDiffs is how many diffs of a tool are shown, and maxChanged how many
	// lines each takes away, and adds.
	maxDiffs   = 5
	maxChanged = 10
	// maxLine bounds a line of a diff, in bytes.
	maxLine = 1000
)

// row is a line of what a tool changes, not yet fit to the pane.
type row struct {
	text  string
	style lipgloss.Style
}

// changes are the lines the tool changes, a row for each, cut to a few.
func (t *tool) changes() []row {
	var rows []row

	for i, d := range t.diffs {
		if i == maxDiffs {
			return append(rows, row{fmt.Sprintf("… %d more changes are not shown", len(t.diffs)-i), ui.Warn})
		}

		if path := oneLine(d.Path); path != t.title {
			rows = append(rows, row{path, ui.Bold})
		}

		old, text := changed(d)
		if len(old)+len(text) == 0 && d.OldText != nil && *d.OldText != d.NewText {
			rows = append(rows, row{"only line endings change", ui.Dim})
		}

		rows = append(rows, changedLines("- ", old, ui.Bad)...)
		rows = append(rows, changedLines("+ ", text, ui.Good)...)
	}

	return rows
}

// changed are the lines a diff takes away, and those it adds: none when only
// line endings change.
func changed(d sdk.ToolCallContentDiff) (old, text []string) {
	if d.OldText != nil {
		if sameLines(*d.OldText, d.NewText) {
			return nil, nil
		}

		old = slices.Collect(strings.Lines(*d.OldText))
	}

	text = slices.Collect(strings.Lines(d.NewText))

	// shortcut: all between the first and the last line that differ counts as
	// changed, so the unchanged lines between edits far apart show as changed,
	// and a later edit can fall in the lines left out; compare line by line if
	// that misleads.
	for len(old) > 0 && len(text) > 0 && old[0] == text[0] {
		old, text = old[1:], text[1:]
	}

	for len(old) > 0 && len(text) > 0 && old[len(old)-1] == text[len(text)-1] {
		old, text = old[:len(old)-1], text[:len(text)-1]
	}

	return old, text
}

// sameLines reports whether two texts differ in nothing but line endings, the
// last one included.
func sameLines(a, b string) bool {
	lines := func(s string) string { return strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n") }
	return lines(a) == lines(b)
}

func changedLines(sign string, lines []string, style lipgloss.Style) []row {
	rows := make([]row, 0, min(len(lines), maxChanged+1))

	for i, l := range lines {
		if i == maxChanged {
			return append(rows, row{fmt.Sprintf("%s… %d more lines are not shown", sign, len(lines)-i), ui.Warn})
		}

		rows = append(rows, row{sign + visible(bounded(strings.TrimRight(l, "\r\n"), maxLine)), style})
	}

	return rows
}
