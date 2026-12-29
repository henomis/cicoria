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
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/henomis/cicoria/internal/ipc"
)

func TestGrokMapEvent(t *testing.T) {
	working := Update{Status: Working, HasStatus: true}
	tests := []struct {
		payload string
		want    Update
		ok      bool
	}{
		{`{"hook_event_name":"SessionStart","session_id":"conv"}`, Update{Status: Idle, HasStatus: true, Conversation: "conv"}, true},
		{`{"hookEventName":"UserPromptSubmit","hook_event_name":"UserPromptSubmit","prompt":"hi"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Text: "hi"}, true},
		{`{"hook_event_name":"PreToolUse","tool_name":"run_terminal_command","tool_input":{"command":"ls"}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "run_terminal_command", Detail: "ls"}}, true},
		{`{"hook_event_name":"PostToolUse","tool_name":"search_replace","tool_input":{"file_path":"/p/a.go"}}`, Update{Status: Working, HasStatus: true, File: "/p/a.go"}, true},
		{`{"hook_event_name":"PostToolUse","tool_name":"write","tool_input":{"file_path":"/p/b.go"}}`, Update{Status: Working, HasStatus: true, File: "/p/b.go"}, true},
		// grok sends a relative path as the model wrote it.
		{`{"hook_event_name":"PostToolUse","cwd":"/p","tool_name":"hashline_edit","tool_input":{"file_path":"d/c.go"}}`, Update{Status: Working, HasStatus: true, File: "/p/d/c.go"}, true},
		// A file that was only read is not one the agent changed.
		{`{"hook_event_name":"PostToolUse","tool_name":"read_file","tool_input":{"target_file":"/p/a.go"}}`, working, true},
		{`{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"Allow?"}`, Update{Status: NeedsInput, HasStatus: true, Question: "Allow?"}, true},
		{`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, Update{Status: Idle, HasStatus: true}, true},
		{`{"hook_event_name":"Stop","reason":"end_turn","last_assistant_message":"Done."}`, Update{Status: Idle, HasStatus: true, TurnEnded: true, Answer: "Done."}, true},
		// The background tasks are read for Claude Code only.
		{`{"hook_event_name":"Stop","background_tasks":[{"type":"subagent"}]}`, Update{Status: Idle, HasStatus: true, TurnEnded: true}, true},
		// grok stops once more as it exits: no turn ended.
		{`{"hook_event_name":"Stop","reason":"shutdown"}`, Update{}, false},
		{`{"hook_event_name":"StopFailure"}`, Update{Status: Idle, HasStatus: true, Failed: true}, true},
		{`{"hook_event_name":"StopCancelled"}`, Update{Status: Idle, HasStatus: true, Interrupted: true}, true},
		{`{"hook_event_name":"SessionEnd"}`, Update{}, false},
		{`{"hook_event_name":"UserPromptSubmit","session_id":"MAIN","promptId":"0335c604","prompt":"Start one"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Text: "Start one", Conversation: "MAIN"}, true},
		// The turn grok starts by itself when a subagent reports back.
		{`{"hook_event_name":"UserPromptSubmit","session_id":"MAIN","promptId":"subagent-completed-CHILD","prompt":"<system-reminder>\nWhile you were idle, 1 background subagent completed:\n"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Own: true, Conversation: "MAIN"}, true},
		{`{"hook_event_name":"Stop","session_id":"MAIN","promptId":"subagent-completed-CHILD","reason":"end_turn","last_assistant_message":"PONG."}`, Update{Status: Idle, HasStatus: true, TurnEnded: true, Answer: "PONG.", Conversation: "MAIN"}, true},
		// The turns of a subagent are not the session's.
		{`{"hook_event_name":"SessionStart","session_id":"CHILD","agent_type":"general-purpose"}`, Update{}, true},
		{`{"hook_event_name":"UserPromptSubmit","session_id":"CHILD","promptId":"01a2c2e5","prompt":"Reply with","subagentType":"general-purpose","agent_type":"general-purpose"}`, Update{}, true},
		{`{"hook_event_name":"Stop","session_id":"CHILD","agent_type":"general-purpose","last_assistant_message":"PONG"}`, Update{}, true},
		{`{"hook_event_name":"StopFailure","session_id":"CHILD","agent_type":"general-purpose"}`, Update{}, true},
		{`{"hook_event_name":"StopCancelled","session_id":"CHILD","agent_type":"general-purpose"}`, Update{}, true},
		// It can still ask for permission, and change a file.
		{`{"hook_event_name":"Notification","agent_type":"general-purpose","notification_type":"permission_prompt","message":"Allow?"}`, Update{Status: NeedsInput, HasStatus: true, Question: "Allow?"}, true},
		{`{"hook_event_name":"PostToolUse","agent_type":"general-purpose","tool_name":"write","tool_input":{"file_path":"/p/b.go"}}`, Update{Status: Working, HasStatus: true, File: "/p/b.go"}, true},
		{`garbage`, Update{}, false},
	}

	g := NewGrok(nil)
	for _, tt := range tests {
		got, ok := g.MapEvent(ipc.Event{Payload: json.RawMessage(tt.payload)})
		if got != tt.want || ok != tt.ok {
			t.Errorf("MapEvent(%s) = %+v, %v; want %+v, %v", tt.payload, got, ok, tt.want, tt.ok)
		}
	}
}

func TestGrokCommand(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)

	g := NewGrok(nil)
	o := LaunchOpts{SessionID: "abc", Key: "k", Dir: "/proj", Self: "/bin/cicoria", Socket: "/run/s.sock", Messages: true}

	args := g.Command(o).Args
	if len(args) != 3 || args[1] != "--agent" {
		t.Fatalf("args = %v", args)
	}

	info, err := os.Stat(args[2])
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", info.Mode())
	}

	b, _ := os.ReadFile(args[2])
	front, ok := strings.CutPrefix(string(b), "---\n")
	front, _, cut := strings.Cut(front, "\n---\n")

	var file struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string }
		}
		MCPServers []struct {
			Name, Command string
			Args          []string
		}
	}
	if !ok || !cut || json.Unmarshal([]byte(front), &file) != nil {
		t.Fatalf("agent file = %s", b)
	}

	for _, name := range grokHookEvents {
		if h := file.Hooks[name]; len(h) != 1 || h[0].Hooks[0].Command != `"/bin/cicoria" hook` {
			t.Errorf("hook %s = %+v", name, h)
		}
	}

	if s := file.MCPServers; len(s) != 1 || s[0].Name != "cicoria" || s[0].Command != "/bin/cicoria" ||
		!slices.Equal(s[0].Args, wantMCPArgs) {
		t.Errorf("mcp servers = %+v", s)
	}

	// The conversation the user sent a message in is resumed, or forked.
	o.Resume = "conv"
	if got := g.Command(o).Args[1:3]; !slices.Equal(got, []string{"--resume", "conv"}) {
		t.Errorf("args = %v", got)
	}

	o.Fork = true
	if got := g.Command(o).Args[1:4]; !slices.Equal(got, []string{"--resume", "conv", "--fork-session"}) {
		t.Errorf("args = %v", got)
	}

	// Outside of cicoria there is nothing to report to.
	if got := g.Command(LaunchOpts{SessionID: "abc"}).Args; !slices.Equal(got, []string{"grok"}) {
		t.Errorf("args = %v", got)
	}
}
