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

func TestGrokMapEvent(t *testing.T) {
	working := Update{Status: Working, HasStatus: true}
	tests := []struct {
		payload string
		want    Update
		ok      bool
	}{
		{`{"hook_event_name":"SessionStart"}`, Update{Status: Idle, HasStatus: true}, true},
		{`{"hook_event_name":"UserPromptSubmit","prompt":"fix it","prompt_id":"p1"}`, Update{Status: Working, HasStatus: true, TurnStarted: true, Text: "fix it", Prompt: "p1"}, true},
		// Grok's own names, without the Claude aliases.
		{`{"hookEventName":"pre_tool_use","toolName":"run_terminal_command","toolInput":{"command":"go test"}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "run_terminal_command", Detail: "go test"}}, true},
		{`{"hook_event_name":"PreToolUse","tool_name":"search_replace","tool_input":{"file_path":"/p/a.go","old_string":"a","new_string":"b"}}`, Update{Status: Working, HasStatus: true, Tool: Tool{Name: "search_replace", Detail: "/p/a.go"}}, true},
		{`{"hook_event_name":"PostToolUse","tool_name":"search_replace","tool_input":{"file_path":"/p/a.go"}}`, Update{Status: Working, HasStatus: true, File: "/p/a.go"}, true},
		{`{"hook_event_name":"PostToolUse","cwd":"/p","tool_name":"write","tool_input":{"file_path":"b.go","content":"x"}}`, Update{Status: Working, HasStatus: true, File: "/p/b.go"}, true},
		// A read names a file and does not change it.
		{`{"hook_event_name":"PostToolUse","tool_name":"read_file","tool_input":{"file_path":"/p/a.go"}}`, working, true},
		{`{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"May I edit a.go?"}`, Update{Status: NeedsInput, HasStatus: true, Question: "May I edit a.go?"}, true},
		{`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, Update{Status: Idle, HasStatus: true}, true},
		{`{"hook_event_name":"Notification","notification_type":"task_complete"}`, Update{}, false},
		{`{"hook_event_name":"Stop","reason":"end_turn","last_assistant_message":"done","session_id":"conv"}`, Update{Status: Idle, HasStatus: true, TurnEnded: true, Answer: "done", Conversation: "conv"}, true},
		// The same Stop fires again when the session closes. It is not a turn.
		{`{"hook_event_name":"Stop","reason":"shutdown","last_assistant_message":"done"}`, Update{}, false},
		{`{"hook_event_name":"StopFailure"}`, Update{Status: Idle, HasStatus: true, Failed: true}, true},
		{`{"hook_event_name":"StopCancelled"}`, Update{Status: Idle, HasStatus: true, Interrupted: true}, true},
		// A child session must not move the one cicoria is watching.
		{`{"hook_event_name":"Stop","reason":"end_turn","subagentType":"explore"}`, Update{}, false},
		{`{"hookEventName":"session_start","sessionId":"abc"}`, Update{Status: Idle, HasStatus: true, Conversation: "abc"}, true},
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
	t.Setenv("GROK_HOME", t.TempDir())
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	g := NewGrok([]string{"ollama", "launch", "grok", "--"})
	o := LaunchOpts{SessionID: "abc", Dir: repo, Self: "/bin/cicoria", Socket: "/run/s.sock"}
	cmd := g.Command(o)
	if got := cmd.Args; !slices.Equal(got, []string{"ollama", "launch", "grok", "--", "--session-id", "abc"}) {
		t.Errorf("args = %v", got)
	}
	if cmd.Dir != repo {
		t.Errorf("Dir = %q", cmd.Dir)
	}
	for _, env := range []string{"CICORIA_SOCK=/run/s.sock", "CICORIA_SESSION=abc", "CICORIA_BIN=/bin/cicoria"} {
		if !slices.Contains(cmd.Env, env) {
			t.Errorf("env lacks %s", env)
		}
	}

	// The hook file is the one Grok loads, and git does not see it.
	hook := filepath.Join(repo, ".grok", "hooks", "cicoria.json")
	body, err := os.ReadFile(hook)
	if err != nil {
		t.Fatalf("hook file: %v", err)
	}
	var file struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type, Command string
				Timeout       int
			}
		}
	}
	if err := json.Unmarshal(body, &file); err != nil {
		t.Fatalf("hook file is not JSON: %v", err)
	}
	for _, name := range grokHookEvents {
		h := file.Hooks[name]
		if len(h) != 1 || len(h[0].Hooks) != 1 || h[0].Hooks[0].Command != grokHookCommand || h[0].Hooks[0].Timeout != 5 {
			t.Errorf("hook %s = %+v", name, h)
		}
	}
	if strings.Contains(string(body), "/bin/cicoria") {
		t.Errorf("hook file names the binary: %s", body)
	}
	if err := exec.Command("git", "-C", repo, "check-ignore", "-q", "--", grokHookIgnore).Run(); err != nil {
		out, _ := exec.Command("git", "-C", repo, "status", "--porcelain", "-uall").CombinedOutput()
		t.Fatalf("git does not ignore the hook file: %v\n%s", err, out)
	}

	// Writing it again does not add a second exclude line.
	g.Command(o)
	exclude, err := exec.Command("git", "-C", repo, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSpace(string(exclude))
	if !filepath.IsAbs(path) {
		path = filepath.Join(repo, path)
	}
	lines := 0
	for line := range strings.SplitSeq(mustRead(t, path), "\n") {
		if strings.TrimSpace(line) == grokHookIgnore {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("exclude lists the hook %d times", lines)
	}

	// Outside cicoria, nothing is added and no file is required.
	plain := NewGrok(nil).Command(LaunchOpts{SessionID: "abc", Dir: repo})
	if got := plain.Args; !slices.Equal(got, []string{"grok", "--session-id", "abc"}) {
		t.Errorf("args = %v", got)
	}

	// A session Grok already has is continued. The id from the hooks wins.
	session := filepath.Join(grokSessionGroup(repo), "abc")
	if err := os.MkdirAll(session, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := g.Command(o).Args[len(g.Command(o).Args)-2:]; !slices.Equal(got, []string{"--resume", "abc"}) {
		t.Errorf("resume args = %v", g.Command(o).Args)
	}
	o.Resume = "later"
	later := filepath.Join(grokSessionGroup(repo), "later")
	if err := os.MkdirAll(later, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := g.Command(o).Args; !slices.Equal(got[len(got)-2:], []string{"--resume", "later"}) {
		t.Errorf("args end on %v", got[len(got)-2:])
	}
}

func TestGrokHookCommand(t *testing.T) {
	// With cicoria's environment unset, the command exits 0 and runs nothing.
	quiet := exec.Command("sh", "-c", grokHookCommand)
	if err := quiet.Run(); err != nil {
		t.Fatalf("unguarded hook: %v", err)
	}

	bin := filepath.Join(t.TempDir(), "cicoria")
	got := filepath.Join(t.TempDir(), "payload")
	script := "#!/bin/sh\ncat > " + shellQuote(got) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", grokHookCommand)
	cmd.Env = append(os.Environ(), "CICORIA_SOCK=/run/s.sock", "CICORIA_BIN="+bin)
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"Stop","reason":"end_turn"}`)
	if err := cmd.Run(); err != nil {
		t.Fatalf("hook: %v", err)
	}
	body, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"hook_event_name":"Stop","reason":"end_turn"}` {
		t.Errorf("payload = %q", body)
	}
}

func TestGrokSessionGroup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GROK_HOME", home)
	if grokEncode("/Users/cybus-pi") != "%2FUsers%2Fcybus-pi" {
		t.Errorf("encode = %s", grokEncode("/Users/cybus-pi"))
	}
	dir := "/" + strings.Repeat("a/", 100) + "b"
	if len(grokEncode(dir)) <= 255 {
		t.Fatal("the fixture path is short enough for the plain name")
	}
	group := filepath.Join(home, "sessions", "hashed")
	if err := os.MkdirAll(group, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(group, ".cwd"), []byte(dir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := grokSessionGroup(dir); got != group {
		t.Errorf("group = %s, want %s", got, group)
	}
	if err := os.MkdirAll(filepath.Join(group, "abc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !grokSessionExists(dir, "abc") {
		t.Error("the long path's session was not found")
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func shellQuote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
