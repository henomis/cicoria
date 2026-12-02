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
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/henomis/cicoria/internal/ipc"
)

// Qwen runs Qwen Code. The interactive command has no per-process hook
// flag, so cicoria adds one hook block to the project's .qwen/settings.json.
// The command does nothing unless this process was started by cicoria, so a
// Qwen the user starts alone is left alone. Settings in the home directory
// are not written: that is where a local model is configured.
type Qwen struct {
	argv []string
}

// NewQwen returns the Qwen Code adapter. argv is the command line to start
// it with; nil means plain "qwen".
func NewQwen(argv []string) *Qwen {
	if len(argv) == 0 {
		argv = []string{"qwen"}
	}
	return &Qwen{argv: argv}
}

// Name implements Adapter.
func (q *Qwen) Name() string { return "qwen" }

// ReportsStatus implements Adapter.
func (q *Qwen) ReportsStatus() bool { return true }

// ReportsReady implements Adapter. SessionStart runs when the session opens.
func (q *Qwen) ReportsReady() bool { return true }

// ReportsAnswer implements Adapter. Stop carries the last message.
func (q *Qwen) ReportsAnswer() bool { return true }

// Mention implements Adapter.
func (q *Qwen) Mention(path string) string { return "@" + path + " " }

// qwenHookEvents are the hooks cicoria listens to. A subagent's own events
// are ignored in MapEvent: they belong to another session.
var qwenHookEvents = []string{
	"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Notification", "Stop", "StopFailure",
}

// qwenHookCommand reports the event when cicoria started this process, and
// exits 0 otherwise. Exit 2 on Stop would keep the agent working. The binary
// is read from the environment so the file does not change when cicoria moves.
const qwenHookCommand = `if [ -n "$CICORIA_SOCK" ] && [ -n "$CICORIA_BIN" ]; then "$CICORIA_BIN" hook; fi`

// qwenHookIgnore is the git exclude line for a settings file that holds
// only cicoria's hooks. A file the project already uses is not excluded.
const qwenHookIgnore = ".qwen/settings.json"

// Command implements Adapter.
func (q *Qwen) Command(o LaunchOpts) *exec.Cmd {
	argv := append([]string{}, q.argv...)
	// Without cicoria there is nowhere to report, and nothing to write.
	if o.Dir != "" && o.Self != "" && o.Socket != "" {
		qwenInstallHooks(o.Dir)
	}
	// Qwen names a new session from --session-id, and continues one with
	// --resume. The id it reported last comes first.
	resume := ""
	for _, id := range []string{o.Resume, o.SessionID} {
		if id != "" && resume == "" && qwenSessionExists(o.Dir, id) {
			resume = id
		}
	}
	if resume != "" {
		argv = append(argv, "--resume", resume)
	} else if o.SessionID != "" {
		argv = append(argv, "--session-id", o.SessionID)
	}
	if command, args, ok := mcpServer(o); ok {
		argv = append(argv, "--mcp-config", mcpJSON(command, args, nil))
	}
	return baseCommand(o, argv)
}

// qwenInstallHooks adds the hook block and hides the file from git when the
// file is only that block. A failure leaves Qwen running: it then reports
// nothing, as before the block existed. A settings file that is not JSON is
// left byte for byte, so comments in it are not thrown away.
func qwenInstallHooks(dir string) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	path := filepath.Join(dir, ".qwen", "settings.json")
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return
	}
	root := map[string]any{}
	if err == nil {
		if json.Unmarshal(old, &root) != nil || root == nil {
			return
		}
	}
	if root["hooks"] != nil {
		if _, isMap := root["hooks"].(map[string]any); !isMap {
			return
		}
	}
	changed := qwenAddHooks(root)
	if changed {
		// Marshal would write && as \u0026\u0026. The file should hold the
		// command as the shell reads it.
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(root); err != nil {
			return
		}
		body := buf.Bytes()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			return
		}
	}
	qwenHideSettings(dir, len(root) == 1)
}

// qwenAddHooks makes sure each event cicoria listens to has one command
// hook. Hooks already in the file stay. It reports whether it added one.
func qwenAddHooks(root map[string]any) bool {
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
		root["hooks"] = hooks
	}
	group := map[string]any{
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": qwenHookCommand,
				"name":    "cicoria",
				"timeout": 5,
			},
		},
	}
	changed := false
	for _, name := range qwenHookEvents {
		if qwenEventHasHook(hooks[name]) {
			continue
		}
		groups, _ := hooks[name].([]any)
		hooks[name] = append(groups, group)
		changed = true
	}
	return changed
}

// qwenEventHasHook reports whether groups already run cicoria's command.
func qwenEventHasHook(groups any) bool {
	list, _ := groups.([]any)
	for _, g := range list {
		gm, _ := g.(map[string]any)
		hs, _ := gm["hooks"].([]any)
		for _, h := range hs {
			hm, _ := h.(map[string]any)
			if hm["command"] == qwenHookCommand {
				return true
			}
		}
	}
	return false
}

// qwenHideSettings adds or removes the exclude line. only is true when the
// settings file has nothing but the hooks, so a project's own settings are
// not hidden from git.
func qwenHideSettings(dir string, only bool) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		return
	}
	path := strings.TrimSpace(string(out))
	if path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return
	}
	var kept []string
	present := false
	for line := range strings.SplitSeq(string(old), "\n") {
		if strings.TrimSpace(line) == qwenHookIgnore {
			present = true
			if only {
				kept = append(kept, line)
			}
			continue
		}
		kept = append(kept, line)
	}
	if only && present || !only && !present {
		return
	}
	if only {
		kept = append(kept, qwenHookIgnore)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	body := strings.Join(kept, "\n")
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	_ = os.WriteFile(path, []byte(body), 0o644)
}

// qwenHome is where Qwen keeps sessions. QWEN_HOME overrides ~/.qwen.
func qwenHome() string {
	if root := os.Getenv("QWEN_HOME"); root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".qwen")
}

// qwenSanitize names a project directory the way Qwen does: every character
// that is not a letter or a digit becomes a dash. Windows folds case.
func qwenSanitize(dir string) string {
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(dir)
	}
	var b strings.Builder
	b.Grow(len(dir))
	for _, r := range dir {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('-')
	}
	return b.String()
}

// qwenSessionExists reports whether Qwen has a transcript for this id in dir.
func qwenSessionExists(dir, id string) bool {
	if dir == "" || id == "" || strings.ContainsRune(id, os.PathSeparator) {
		return false
	}
	path := filepath.Join(qwenHome(), "projects", qwenSanitize(dir), "chats", id+".jsonl")
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// qwenHook is the part of a Qwen hook payload cicoria reads. The names are
// the same ones Claude Code uses.
type qwenHook struct {
	Event       string          `json:"hook_event_name"`
	SessionID   string          `json:"session_id"`
	Cwd         string          `json:"cwd"`
	PromptID    string          `json:"prompt_id"`
	Prompt      string          `json:"prompt"`
	NoteType    string          `json:"notification_type"`
	Message     string          `json:"message"`
	LastMessage string          `json:"last_assistant_message"`
	ToolName    string          `json:"tool_name"`
	ToolInput   json.RawMessage `json:"tool_input"`
	// AgentID is set only when the event fires inside a subagent.
	AgentID string `json:"agent_id"`
}

// MapEvent implements Adapter.
func (q *Qwen) MapEvent(ev ipc.Event) (Update, bool) {
	var h qwenHook
	if err := json.Unmarshal(ev.Payload, &h); err != nil {
		return Update{}, false
	}
	// A subagent's events belong to its own session.
	if h.AgentID != "" {
		return Update{}, false
	}
	u, ok := q.mapHook(h)
	if ok {
		u.Conversation, u.Prompt = h.SessionID, h.PromptID
	}
	return u, ok
}

func (q *Qwen) mapHook(h qwenHook) (Update, bool) {
	switch h.Event {
	case "SessionStart":
		return Update{Status: Idle, HasStatus: true}, true
	case "UserPromptSubmit":
		return Update{Status: Working, HasStatus: true, TurnStarted: true, Text: h.Prompt}, true
	case "PreToolUse":
		return Update{Status: Working, HasStatus: true, Tool: toolOf(h.ToolName, h.ToolInput)}, true
	case "PostToolUse":
		return Update{Status: Working, HasStatus: true, File: h.edited()}, true
	case "Notification":
		return notification(h.NoteType, h.Message)
	case "Stop":
		return Update{Status: Idle, HasStatus: true, TurnEnded: true, Answer: h.LastMessage}, true
	case "StopFailure":
		return Update{Status: Idle, HasStatus: true, Failed: true}, true
	}
	return Update{}, false
}

// qwenWriteTools are the tools whose input names a file they change.
var qwenWriteTools = map[string]bool{
	"write_file": true,
	"edit":       true,
	"Write":      true,
	"Edit":       true,
}

// edited returns the file a tool wrote, if it is a tool that writes one.
func (h qwenHook) edited() string {
	if !qwenWriteTools[h.ToolName] {
		return ""
	}
	var fields struct {
		FilePath     string `json:"file_path"`
		FilePathAlt  string `json:"filePath"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
	}
	_ = json.Unmarshal(h.ToolInput, &fields)
	file := fields.FilePath
	if file == "" {
		file = fields.FilePathAlt
	}
	if file == "" {
		file = fields.Path
	}
	if file == "" {
		file = fields.NotebookPath
	}
	if file != "" && !filepath.IsAbs(file) && h.Cwd != "" {
		file = filepath.Join(h.Cwd, file)
	}
	return file
}
