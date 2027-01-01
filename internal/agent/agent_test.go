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
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/ipc"
)

func TestClaudeMapEvent(t *testing.T) {
	tests := []struct {
		payload string
		want    Update
		ok      bool
	}{
		{`{"hook_event_name":"SessionStart"}`, Update{Status: Idle, HasStatus: true}, true},
		{`{"hook_event_name":"UserPromptSubmit"}`, Update{Status: Working, HasStatus: true, TurnStarted: true}, true},
		// The start and the end of a turn name the message it is for.
		{`{"hook_event_name":"UserPromptSubmit","prompt_id":"p1"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Prompt: "p1"}, true},
		{`{"hook_event_name":"UserPromptSubmit","prompt":"fix it"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Text: "fix it"}, true},
		// A turn it starts by itself is for no message.
		{`{"hook_event_name":"UserPromptSubmit","prompt_id":"p1","prompt":"<task-notification>\n<task-id>b1</task-id>"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Own: true, Prompt: "p1"}, true},
		{`{"session_id":"conv","prompt_id":"p2","permission_mode":"auto","hook_event_name":"UserPromptSubmit","prompt":"<agent-message from=\"ae40d282c20052ecb\">\n[Subagent hand-back] The text below is the final report of a subagent\n  PONG\n</agent-message>"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Own: true, Conversation: "conv", Prompt: "p2"}, true},
		// A subagent's own prompt starts no turn. A main agent has a type too
		// when it is started with --agent.
		{`{"hook_event_name":"UserPromptSubmit","session_id":"conv","agent_id":"a1","agent_type":"general-purpose","prompt":"look"}`, Update{}, true},
		{`{"hook_event_name":"UserPromptSubmit","agent_type":"reviewer","prompt":"look"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Text: "look"}, true},
		{`{"hook_event_name":"Stop","prompt_id":"p1"}`, Update{Status: Idle, HasStatus: true, TurnEnded: true, Prompt: "p1"}, true},
		{`{"hook_event_name":"PreToolUse","tool_input":{"file_path":"/p/a.go"}}`, Update{Status: Working, HasStatus: true}, true},
		// The tool about to run is what a question for permission is about.
		{`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"go test ./...","description":"Run the tests"}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "Bash", Detail: "go test ./..."}}, true},
		{`{"hook_event_name":"PreToolUse","tool_name":"Write","tool_input":{"file_path":"/p/a.go","content":"package a"}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "Write", Detail: "/p/a.go"}}, true},
		{`{"hook_event_name":"MessageDisplay","message_id":"m1","index":1,"final":false,"delta":"Here is\n"}`, Update{Said: "Here is\n", SaidID: "m1", SaidN: 1}, true},
		{`{"hook_event_name":"PreToolUse","tool_name":"ExitPlanMode","tool_input":{"plan":"# Plan"}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "ExitPlanMode"}, Said: "# Plan"}, true},
		{`{"hook_event_name":"PreToolUse","tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"Which one?","options":[{"label":"A","description":"the first"},{"label":"B"}]}]}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "AskUserQuestion"}, Said: "**Which one?**\n\n- A: the first\n- B\n\n"}, true},
		{`{"hook_event_name":"PreToolUse","tool_name":"TodoWrite","tool_input":{"todos":[]}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "TodoWrite"}}, true},
		{`{"hook_event_name":"PostToolUse","tool_input":{"file_path":"/p/a.go"}}`, Update{Status: Working, HasStatus: true, File: "/p/a.go"}, true},
		{`{"hook_event_name":"PostToolUse","tool_input":{"command":"ls"}}`, Update{Status: Working, HasStatus: true}, true},
		{`{"hook_event_name":"Notification","notification_type":"permission_prompt"}`, Update{Status: NeedsInput, HasStatus: true}, true},
		{`{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"Claude needs your permission to use Bash"}`, Update{Status: NeedsInput, HasStatus: true, Question: "Claude needs your permission to use Bash"}, true},
		{`{"hook_event_name":"Notification","notification_type":"elicitation_dialog"}`, Update{Status: NeedsInput, HasStatus: true}, true},
		{`{"hook_event_name":"Notification","notification_type":"agent_needs_input"}`, Update{Status: NeedsInput, HasStatus: true}, true},
		{`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, Update{Status: Idle, HasStatus: true}, true},
		// News that asks for nothing changes nothing.
		{`{"hook_event_name":"Notification","notification_type":"auth_success"}`, Update{}, false},
		{`{"hook_event_name":"Notification","notification_type":"quota_auto_resume_fired"}`, Update{}, false},
		{`{"hook_event_name":"Notification"}`, Update{}, false},
		{`{"hook_event_name":"Stop"}`, Update{Status: Idle, HasStatus: true, TurnEnded: true}, true},
		// A turn that failed is over, without being an answer.
		{`{"hook_event_name":"StopFailure"}`, Update{Status: Idle, HasStatus: true, Failed: true}, true},
		{`{"hook_event_name":"Interrupt","prompt_id":"p1","source":"user","reason":"stop"}`, Update{Status: Idle, HasStatus: true, Interrupted: true, Prompt: "p1"}, true},
		{`{"hook_event_name":"Stop","last_assistant_message":"done"}`, Update{Status: Idle, HasStatus: true, TurnEnded: true, Answer: "done"}, true},
		{`{"hook_event_name":"Stop","session_id":"conv"}`, Update{Status: Idle, HasStatus: true, TurnEnded: true, Conversation: "conv"}, true},
		// Subagents and workflows still at work are counted, shells are not.
		{`{"hook_event_name":"Stop","background_tasks":[{"id":"1","type":"subagent","status":"running","agent_type":"general-purpose"},{"id":"2","type":"shell"},{"id":"3","type":"workflow"}]}`, Update{Status: Idle, HasStatus: true, TurnEnded: true, Background: 2}, true},
		{`{"hook_event_name":"Stop","background_tasks":[{"id":"2","type":"shell"}]}`, Update{Status: Idle, HasStatus: true, TurnEnded: true}, true},
		{`{"hook_event_name":"Stop","background_tasks":[]}`, Update{Status: Idle, HasStatus: true, TurnEnded: true}, true},
		{`{"hook_event_name":"Stop","background_tasks":{"new":"shape"}}`, Update{Status: Idle, HasStatus: true, TurnEnded: true}, true},
		{`{"hook_event_name":"SubagentStop"}`, Update{}, false},
		{`garbage`, Update{}, false},
	}

	c := NewClaude(nil)
	for _, tt := range tests {
		got, ok := c.MapEvent(ipc.Event{Payload: json.RawMessage(tt.payload)})
		if got != tt.want || ok != tt.ok {
			t.Errorf("MapEvent(%s) = %+v, %v; want %+v, %v", tt.payload, got, ok, tt.want, tt.ok)
		}
	}
}

func TestClaudeCommand(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())

	c := NewClaude(nil)
	o := LaunchOpts{SessionID: "abc", Key: "k", Dir: "/work/my.repo", Self: "/bin/cicoria", Socket: "/run/c.sock"}

	cmd := c.Command(o)
	// Claude Code names a new conversation itself: given an ID it already
	// has, it would refuse to start.
	if cmd.Args[0] != "claude" || slices.Contains(cmd.Args, "--session-id") || slices.Contains(cmd.Args, "--resume") {
		t.Errorf("new session args = %v", cmd.Args)
	}

	if cmd.Dir != o.Dir {
		t.Errorf("Dir = %q", cmd.Dir)
	}

	if !slices.Contains(cmd.Env, "CICORIA_SESSION=abc") || !slices.Contains(cmd.Env, "CICORIA_SOCK=/run/c.sock") || !slices.Contains(cmd.Env, "CICORIA_KEY=k") {
		t.Error("session environment not set")
	}

	// The settings must be valid JSON that wires every hook to "cicoria hook".
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string }
		}
	}
	if err := json.Unmarshal([]byte(cmd.Args[len(cmd.Args)-1]), &settings); err != nil {
		t.Fatalf("settings are not JSON: %v", err)
	}

	for _, name := range claudeHookEvents {
		h := settings.Hooks[name]
		if len(h) != 1 || len(h[0].Hooks) != 1 || h[0].Hooks[0].Command != `"/bin/cicoria" hook` {
			t.Errorf("hook %s = %+v", name, h)
		}
	}

	// A conversation the user sent a message in is resumed, under its own
	// ID.
	o.Resume = "later"

	cmd = c.Command(o)
	if got := cmd.Args[:3]; !slices.Equal(got, []string{"claude", "--resume", "later"}) {
		t.Errorf("args with a conversation = %v", got)
	}

	if !slices.Contains(cmd.Env, "CICORIA_SESSION=abc") {
		t.Error("the session lost its own ID")
	}

	// A fork starts a new conversation from a copy of it.
	o.Fork = true
	if got := c.Command(o).Args[:4]; !slices.Equal(got, []string{"claude", "--resume", "later", "--fork-session"}) {
		t.Errorf("args of a fork = %v", got)
	}
}

// TestClaudeStatusLine makes cicoria the status line only when asked to.
func TestClaudeStatusLine(t *testing.T) {
	for _, usage := range []bool{false, true} {
		o := LaunchOpts{SessionID: "abc", Dir: "/w", Self: "/bin/cicoria", Socket: "/run/c.sock", Usage: usage}
		args := NewClaude(nil).Command(o).Args

		var settings struct {
			StatusLine *struct{ Type, Command string }
		}
		if err := json.Unmarshal([]byte(args[len(args)-1]), &settings); err != nil {
			t.Fatal(err)
		}

		switch {
		case !usage && settings.StatusLine != nil:
			t.Errorf("status line without usage: %+v", settings.StatusLine)
		case usage && (settings.StatusLine == nil || settings.StatusLine.Type != "command" || settings.StatusLine.Command != `"/bin/cicoria" hook statusline`):
			t.Errorf("status line = %+v", settings.StatusLine)
		}
	}
}

// TestClaudeUsage reads the context and the usage limits from the status
// line input.
func TestClaudeUsage(t *testing.T) {
	c := NewClaude(nil)
	payload := `{"effort":{"level":"medium"},"model":{"id":"claude-opus-5-5","display_name":"Opus 5.5"},
		"context_window":{"context_window_size":200000,"used_percentage":62},
		"rate_limits":{"five_hour":{"used_percentage":31,"resets_at":1796640000},"seven_day":{"used_percentage":12.5,"resets_at":"2026-12-12T09:00:00Z"}}}`
	got, ok := c.MapEvent(ipc.Event{Name: StatusLineEvent, Payload: json.RawMessage(payload)})

	want := &Usage{Context: 62, Window: 200000, Limits: []Limit{
		{Label: "5h", Percent: 31, Resets: time.Unix(1796640000, 0)},
		{Label: "week", Percent: 12.5, Resets: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)},
	}, Model: "Opus 5.5", Effort: "medium"}
	if !ok || !reflect.DeepEqual(got.Usage, want) || got.HasStatus {
		t.Errorf("MapEvent = %+v %+v, %v", got, got.Usage, ok)
	}

	// Before the first answer the percent is null, and there are no limits
	// without a subscription. A model may have no effort.
	got, ok = c.MapEvent(ipc.Event{Name: StatusLineEvent, Payload: json.RawMessage(`{"model":{"display_name":"Haiku 5.5"},"context_window":{"context_window_size":1000000,"used_percentage":null},"rate_limits":null}`)})
	if !ok || !reflect.DeepEqual(got.Usage, &Usage{Window: 1000000, Model: "Haiku 5.5"}) {
		t.Errorf("MapEvent before an answer = %+v, %v", got.Usage, ok)
	}

	// A name that would act on the terminal or break the box's row is
	// shown plain.
	got, _ = c.MapEvent(ipc.Event{Name: StatusLineEvent, Payload: json.RawMessage(`{"model":{"display_name":"\u001b[31mOpus\n5.5\u0007"},"effort":{"level":"hi\u001b]0;x\u0007gh"},"context_window":{"context_window_size":1000}}`)})
	if got.Usage == nil || got.Usage.Model != "Opus5.5" || got.Usage.Effort != "high" {
		t.Errorf("MapEvent with control characters = %+v", got.Usage)
	}

	for _, p := range []string{`{}`, `garbage`} {
		if _, mapped := c.MapEvent(ipc.Event{Name: StatusLineEvent, Payload: json.RawMessage(p)}); mapped {
			t.Errorf("MapEvent(%s) reported usage", p)
		}
	}
}

// TestToolOf describes a tool by what it does: the command it runs or the
// file it writes, a string input as it is, and a long one cut.
func TestToolOf(t *testing.T) {
	long := strings.Repeat("x", maxToolDetail+10)

	tests := []struct {
		name, input string
		want        Tool
	}{
		{"Bash", `{"command":"  ls -la  ","description":"List"}`, Tool{Name: "Bash", Detail: "ls -la"}},
		{"Edit", `{"file_path":"/p/a.go","old_string":"a"}`, Tool{Name: "Edit", Detail: "/p/a.go"}},
		{"apply_patch", `"*** Begin Patch"`, Tool{Name: "apply_patch", Detail: "*** Begin Patch"}},
		{"Bash", `{"command":"` + long + `"}`, Tool{Name: "Bash", Detail: long[:maxToolDetail] + "…"}},
		{"", `{"command":"ls"}`, Tool{}},
	}
	for _, tt := range tests {
		if got := toolOf(tt.name, json.RawMessage(tt.input)); got != tt.want {
			t.Errorf("toolOf(%q, %s) = %+v, want %+v", tt.name, tt.input[:min(len(tt.input), 40)], got, tt.want)
		}
	}
}

// The keep-alive socket is cicoria's: no agent gets it.
func TestBaseCommandDropsKeepSocket(t *testing.T) {
	t.Setenv("CICORIA_KEEP", "/tmp/keep.sock")

	cmd := baseCommand(LaunchOpts{SessionID: "s"}, []string{"true"})
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "CICORIA_KEEP=") {
			t.Fatalf("agent env has %s", kv)
		}
	}

	if !slices.Contains(cmd.Env, ipc.EnvSession+"=s") {
		t.Error("the session variable is gone too")
	}
}
