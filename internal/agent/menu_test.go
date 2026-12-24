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
	"slices"
	"testing"
)

func TestReadMenu(t *testing.T) {
	tests := []struct {
		name, screen string
		want         Menu
		ok           bool
	}{
		{
			name: "claude permission",
			screen: `● Bash(rm -rf build)
╭──────────────────────────────────────────────────────────╮
│ Bash command                                             │
│                                                          │
│   rm -rf build                                           │
│   Remove the build directory                             │
│                                                          │
│ Do you want to proceed?                                  │
│ ❯ 1. Yes                                                 │
│   2. Yes, and don't ask again for rm commands in /p      │
│   3. No, and tell Claude what to do differently (esc)    │
╰──────────────────────────────────────────────────────────╯
`,
			want: Menu{Prompt: "Do you want to proceed?", Choices: []string{
				"Yes", "Yes, and don't ask again for rm commands in /p", "No, and tell Claude what to do differently",
			}, Selected: 0},
			ok: true,
		},
		{
			name: "codex approval, cursor on the second",
			screen: `  Would you like to run the following command?

  $ go test ./...

    1. Yes, proceed (y)
  › 2. Yes, and don't ask again for this command (a)
    3. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to cancel
`,
			want: Menu{Prompt: "$ go test ./...", Choices: []string{
				"Yes, proceed", "Yes, and don't ask again for this command", "No, and tell Codex what to do differently",
			}, Selected: 1},
			ok: true,
		},
		{
			name: "a wrapped label",
			screen: `Allow this edit?
❯ 1. Yes
  2. Yes, and allow all edits in this directory for the rest of
     the session
  3. No
`,
			want: Menu{Prompt: "Allow this edit?", Choices: []string{
				"Yes", "Yes, and allow all edits in this directory for the rest of", "No",
			}, Selected: 0},
			ok: true,
		},
		{
			name: "no cursor drawn",
			screen: `Pick one:
1) red
2) blue
`,
			want: Menu{Prompt: "Pick one:", Choices: []string{"red", "blue"}, Selected: -1},
			ok:   true,
		},
		{
			name: "a list the agent wrote, followed by more text",
			screen: `Here is the plan:
1. Add the endpoint
2. Write a test
I'll start with the endpoint and then
write the test, and finally I will run
the whole suite to make sure nothing
else broke along the way.
>
`,
			ok: false,
		},
		{
			name: "grok question",
			screen: `  ┃  Which fruit?
  ┃
  ┃  1 (○) Apple  red
  ┃  2 (○) Pear   green
  ┃  z (○) Type your answer here
  ┃
  ┃  [1/2] ↑/↓ navigate · ←/→ question · y copy                   Enter:select
  ┃
  Tab:next answer  │  Esc:scrollback  │  Shift+x:dismiss
`,
			want: Menu{Prompt: "Which fruit?", Choices: []string{"Apple: red", "Pear: green", "Type your answer here"}, Selected: -1, Keys: []string{"1", "2", "z"}},
			ok:   true,
		},
		{
			name: "grok question with several answers",
			screen: `  ┃  Which days?
  ┃  1 [ ] Mon  Monday
  ┃  2 [x] Tue
  ┃  [2/2] ↑/↓ navigate · ←/→ question · y copy                   Enter:submit
`,
			want: Menu{Prompt: "Which days?", Choices: []string{"[ ] Mon: Monday", "[x] Tue", "Submit"}, Selected: -1, Keys: []string{"1", "2", ""}},
			ok:   true,
		},
		{
			name: "claude question with several answers",
			screen: `  Ask  Fruit ✔   Days ✔   Submit
  Which days?
    1. [✔] Mon
           Monday
    2. [ ] Tue
           Tuesday
    3. [ ] Type something else
  ❯    Next
  ↑/↓ to navigate · enter to confirm · esc to cancel
`,
			want: Menu{Prompt: "Which days?", Choices: []string{"[x] Mon", "[ ] Tue", "[ ] Type something else", "Next"}, Selected: 3},
			ok:   true,
		},
		{
			name: "grok permission",
			screen: `  ┃  ┆ curl -sI https://example.com
  ┃  ←/→ widen/narrow scope
  ┃
  ┃  2 (●) Yes, proceed
  ┃  3 (○) No, reject (type to add feedback)
  ┃  4 (○) Never allow: rm -f
  ┃    (○) Yes, and don't ask again for anything (always-approve mode)
  ┃
  2/4:select  │  Tab:next option  │  ←/→:scope  │  Ctrl+c:cancel
`,
			want: Menu{Choices: []string{"Yes, proceed", "No, reject", "Never allow: rm -f"}, Selected: -1, Keys: []string{"2", "3", "4"}},
			ok:   true,
		},
		{name: "a lone first item", screen: "❯ 1. Yes\n", ok: false},
		{name: "numbers out of order", screen: "1. a\n3. b\n", ok: false},
		{name: "nothing", screen: "", ok: false},
	}
	for _, tt := range tests {
		got, ok := ReadMenu(tt.screen)
		if ok != tt.ok {
			t.Errorf("%s: ok = %v, want %v (%+v)", tt.name, ok, tt.ok, got)
			continue
		}

		if !ok {
			continue
		}

		if got.Prompt != tt.want.Prompt || got.Selected != tt.want.Selected || !slices.Equal(got.Choices, tt.want.Choices) ||
			!slices.Equal(got.Keys, tt.want.Keys) {
			t.Errorf("%s:\n got %+v\nwant %+v", tt.name, got, tt.want)
		}
	}
}
