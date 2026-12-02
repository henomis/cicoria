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
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/henomis/cicoria/internal/ipc"
)

func TestQwenMapEvent(t *testing.T) {
	working := Update{Status: Working, HasStatus: true}
	tests := []struct {
		payload string
		want    Update
		ok      bool
	}{
		{`{"hook_event_name":"SessionStart"}`, Update{Status: Idle, HasStatus: true}, true},
		{`{"hook_event_name":"UserPromptSubmit","prompt":"fix it","prompt_id":"p1","session_id":"s"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Text: "fix it", Prompt: "p1", Conversation: "s"}, true},
		{`{"hook_event_name":"PreToolUse","tool_name":"run_shell_command","tool_input":{"command":"go test"}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "run_shell_command", Detail: "go test"}}, true},
		{`{"hook_event_name":"PostToolUse","tool_name":"edit","tool_input":{"file_path":"/p/a.go"}}`, Update{Status: Working, HasStatus: true, File: "/p/a.go"}, true},
		{`{"hook_event_name":"PostToolUse","cwd":"/p","tool_name":"write_file","tool_input":{"file_path":"b.go"}}`, Update{Status: Working, HasStatus: true, File: "/p/b.go"}, true},
		// A read names a file and does not change it.
		{`{"hook_event_name":"PostToolUse","tool_name":"read_file","tool_input":{"file_path":"/p/a.go"}}`, working, true},
		{`{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"May I edit a.go?"}`, Update{Status: NeedsInput, HasStatus: true, Question: "May I edit a.go?"}, true},
		{`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, Update{Status: Idle, HasStatus: true}, true},
		{`{"hook_event_name":"Notification","notification_type":"auth_success"}`, Update{}, false},
		{`{"hook_event_name":"Stop","last_assistant_message":"done","session_id":"conv"}`, Update{Status: Idle, HasStatus: true, TurnEnded: true, Answer: "done", Conversation: "conv"}, true},
		{`{"hook_event_name":"StopFailure"}`, Update{Status: Idle, HasStatus: true, Failed: true}, true},
		// A child session must not move the one cicoria is watching.
		{`{"hook_event_name":"Stop","last_assistant_message":"done","agent_id":"child"}`, Update{}, false},
		{`garbage`, Update{}, false},
	}
	q := NewQwen(nil)
	for _, tt := range tests {
		got, ok := q.MapEvent(ipc.Event{Payload: json.RawMessage(tt.payload)})
		if got != tt.want || ok != tt.ok {
			t.Errorf("MapEvent(%s) = %+v, %v; want %+v, %v", tt.payload, got, ok, tt.want, tt.ok)
		}
	}
}

func TestQwenCommand(t *testing.T) {
	t.Setenv("QWEN_HOME", t.TempDir())
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	q := NewQwen([]string{"ollama", "launch", "qwen", "--"})
	o := LaunchOpts{SessionID: "abc", Dir: repo, Self: "/bin/cicoria", Socket: "/run/s.sock", Messages: true}
	cmd := q.Command(o)
	if got := cmd.Args[:4]; !slices.Equal(got, []string{"ollama", "launch", "qwen", "--"}) {
		t.Fatalf("args start %v", cmd.Args)
	}
	if !slices.Contains(cmd.Args, "--session-id") || !slices.Contains(cmd.Args, "abc") {
		t.Errorf("args = %v", cmd.Args)
	}
	if cmd.Dir != repo {
		t.Errorf("dir = %s", cmd.Dir)
	}
	i := slices.Index(cmd.Args, "--mcp-config")
	if i < 0 || i+1 >= len(cmd.Args) || !strings.Contains(cmd.Args[i+1], `"cicoria"`) {
		t.Errorf("mcp args = %v", cmd.Args)
	}

	settings := filepath.Join(repo, ".qwen", "settings.json")
	body := mustRead(t, settings)
	if n := qwenHookCount(t, body); n != len(qwenHookEvents) {
		t.Errorf("hook command appears %d times in:\n%s", n, body)
	}
	if err := exec.Command("git", "-C", repo, "check-ignore", "-q", "--", ".qwen/settings.json").Run(); err != nil {
		t.Fatalf("hook file is not excluded: %v", err)
	}

	// Writing it again does not add a second hook or a second exclude line.
	q.Command(o)
	again := mustRead(t, settings)
	if again != body {
		t.Errorf("settings changed on the second write")
	}
	if n := qwenHookCount(t, again); n != len(qwenHookEvents) {
		t.Errorf("command appears %d times", n)
	}

	// A project that already has settings keeps them, and git still sees the file.
	kept := filepath.Join(t.TempDir(), "kept")
	if out, err := exec.Command("git", "init", "-q", kept).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(kept, ".qwen"), 0o755); err != nil {
		t.Fatal(err)
	}
	original := []byte("{\n  \"model\": {\"name\": \"qwen3:8b\"}\n}\n")
	if err := os.WriteFile(filepath.Join(kept, ".qwen", "settings.json"), original, 0o644); err != nil {
		t.Fatal(err)
	}
	NewQwen(nil).Command(LaunchOpts{SessionID: "abc", Dir: kept, Self: "/bin/cicoria", Socket: "/run/s.sock"})
	merged := mustRead(t, filepath.Join(kept, ".qwen", "settings.json"))
	if !strings.Contains(merged, "qwen3:8b") || qwenHookCount(t, merged) != len(qwenHookEvents) {
		t.Fatalf("merged settings:\n%s", merged)
	}
	if err := exec.Command("git", "-C", kept, "check-ignore", "-q", "--", ".qwen/settings.json").Run(); err == nil {
		t.Fatal("a project's own settings were excluded")
	}

	// Comments are not JSON. The file stays as it was.
	noted := filepath.Join(t.TempDir(), "noted")
	if err := os.MkdirAll(filepath.Join(noted, ".qwen"), 0o755); err != nil {
		t.Fatal(err)
	}
	comment := []byte("{ /* local */ }\n")
	notePath := filepath.Join(noted, ".qwen", "settings.json")
	if err := os.WriteFile(notePath, comment, 0o644); err != nil {
		t.Fatal(err)
	}
	NewQwen(nil).Command(LaunchOpts{SessionID: "abc", Dir: noted, Self: "/bin/cicoria", Socket: "/run/s.sock"})
	if got := mustRead(t, notePath); got != string(comment) {
		t.Errorf("commented settings = %q", got)
	}

	// Outside cicoria, nothing is added and no file is required.
	plainDir := t.TempDir()
	plain := NewQwen(nil).Command(LaunchOpts{SessionID: "abc", Dir: plainDir})
	if got := plain.Args; !slices.Equal(got, []string{"qwen", "--session-id", "abc"}) {
		t.Errorf("args = %v", got)
	}
	if _, err := os.Stat(filepath.Join(plainDir, ".qwen")); !os.IsNotExist(err) {
		t.Errorf("settings were written without cicoria: %v", err)
	}

	// A session Qwen already has is continued. The id from the hooks wins.
	home := os.Getenv("QWEN_HOME")
	session := filepath.Join(home, "projects", qwenSanitize(repo), "chats", "abc.jsonl")
	if err := os.MkdirAll(filepath.Dir(session), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := q.Command(o).Args; !slices.Contains(got, "--resume") || !slices.Contains(got, "abc") {
		t.Errorf("resume args = %v", got)
	}
	o.Resume = "later"
	later := filepath.Join(home, "projects", qwenSanitize(repo), "chats", "later.jsonl")
	if err := os.WriteFile(later, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := q.Command(o).Args; !slices.Equal(got[len(got)-2:], []string{"--resume", "later"}) {
		// mcp-config may follow. The resume pair is before it.
		if i := slices.Index(got, "--resume"); i < 0 || got[i+1] != "later" {
			t.Errorf("args = %v", got)
		}
	}
}

// qwenHookCount is how many of cicoria's commands the settings JSON holds.
func qwenHookCount(t *testing.T, body string) int {
	t.Helper()
	var root struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		t.Fatalf("settings: %v\n%s", err, body)
	}
	n := 0
	for _, groups := range root.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Command == qwenHookCommand {
					n++
				}
			}
		}
	}
	return n
}

func TestQwenHookCommand(t *testing.T) {
	quiet := exec.Command("sh", "-c", qwenHookCommand)
	if err := quiet.Run(); err != nil {
		t.Fatalf("unguarded hook: %v", err)
	}
}

func TestQwenSanitize(t *testing.T) {
	if got := qwenSanitize("/Users/cybus-pi/proj"); got != "-Users-cybus-pi-proj" {
		t.Errorf("sanitize = %s", got)
	}
}
