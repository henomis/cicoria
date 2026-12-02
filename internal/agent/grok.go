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
	"strings"

	"github.com/henomis/cicoria/internal/ipc"
)

// Grok runs Grok Build. The interactive command has no per-process hook
// flag, so cicoria writes one hook file into the session directory, which
// Grok loads from .grok/hooks. The command does nothing unless this process
// was started by cicoria, so a Grok the user starts alone is left alone.
type Grok struct {
	argv []string
}

// NewGrok returns the Grok Build adapter. argv is the command line to start
// it with; nil means plain "grok".
func NewGrok(argv []string) *Grok {
	if len(argv) == 0 {
		argv = []string{"grok"}
	}
	return &Grok{argv: argv}
}

// Name implements Adapter.
func (g *Grok) Name() string { return "grok" }

// ReportsStatus implements Adapter.
func (g *Grok) ReportsStatus() bool { return true }

// ReportsReady implements Adapter. SessionStart runs when the session opens.
func (g *Grok) ReportsReady() bool { return true }

// ReportsAnswer implements Adapter. Stop carries the last message.
func (g *Grok) ReportsAnswer() bool { return true }

// Mention implements Adapter.
func (g *Grok) Mention(path string) string { return "@" + path + " " }

// grokHookEvents are the hooks cicoria listens to. A subagent's own events
// are ignored in MapEvent: they belong to another session.
var grokHookEvents = []string{
	"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Notification", "Stop", "StopFailure", "StopCancelled",
}

// grokHookCommand reports the event when cicoria started this process, and
// exits 0 otherwise. Exit 2 on Stop would keep the agent working. The binary
// is read from the environment, as Codex CLI's hook is, so the file does not
// change when cicoria is moved.
const grokHookCommand = `if [ -n "$CICORIA_SOCK" ] && [ -n "$CICORIA_BIN" ]; then "$CICORIA_BIN" hook; fi`

// grokHookIgnore is the git exclude line for the hook file. It is local to
// the repository and is not a committed ignore rule.
const grokHookIgnore = ".grok/hooks/cicoria.json"

// Command implements Adapter.
func (g *Grok) Command(o LaunchOpts) *exec.Cmd {
	argv := append([]string{}, g.argv...)
	// Without cicoria there is nowhere to report, and nothing to write.
	if o.Dir != "" && o.Self != "" && o.Socket != "" {
		grokInstallHooks(o.Dir)
	}
	// Grok names a new session from --session-id, and continues one with
	// --resume. The id it reported last comes first: /new starts another.
	resume := ""
	for _, id := range []string{o.Resume, o.SessionID} {
		if id != "" && resume == "" && grokSessionExists(o.Dir, id) {
			resume = id
		}
	}
	if resume != "" {
		argv = append(argv, "--resume", resume)
	} else if o.SessionID != "" {
		argv = append(argv, "--session-id", o.SessionID)
	}
	return baseCommand(o, argv)
}

// grokInstallHooks writes the hook file and hides it from git. A failure
// leaves Grok running: it then reports nothing, as before the file existed.
func grokInstallHooks(dir string) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	body := grokHookFile()
	path := filepath.Join(dir, filepath.FromSlash(grokHookIgnore))
	if old, err := os.ReadFile(path); err != nil || !bytes.Equal(old, body) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			return
		}
	}
	grokHideHook(dir)
}

// grokHookFile is the hook file Grok reads. One matcher group per event,
// with no matcher, so every call of that event is reported.
func grokHookFile() []byte {
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	type matcher struct {
		Hooks []handler `json:"hooks"`
	}
	hooks := map[string][]matcher{}
	for _, name := range grokHookEvents {
		hooks[name] = []matcher{{Hooks: []handler{{Type: "command", Command: grokHookCommand, Timeout: 5}}}}
	}
	b, _ := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	return append(b, '\n')
}

// grokHideHook adds the hook file to the repository's local exclude list,
// so it is not a change in the session. A directory that is not a repository
// keeps the file and nothing else is written.
func grokHideHook(dir string) {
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
	if err == nil {
		for line := range strings.SplitSeq(string(old), "\n") {
			if strings.TrimSpace(line) == grokHookIgnore {
				return
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	var buf bytes.Buffer
	buf.Write(old)
	if len(old) > 0 && !bytes.HasSuffix(old, []byte("\n")) {
		buf.WriteByte('\n')
	}
	buf.WriteString(grokHookIgnore)
	buf.WriteByte('\n')
	_ = os.WriteFile(path, buf.Bytes(), 0o644)
}

// grokHome is where Grok keeps sessions. GROK_HOME overrides ~/.grok.
func grokHome() string {
	if root := os.Getenv("GROK_HOME"); root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".grok")
}

// grokEncode percent-encodes a path the way Grok names a session group.
// Letters, digits and -_.~ are kept. The hex is upper case.
func grokEncode(path string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(path))
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0F])
	}
	return b.String()
}

// grokSessionGroup returns the directory that holds the sessions of dir.
// A short path is the percent-encoding of dir. A longer one is the group
// whose .cwd file names dir.
func grokSessionGroup(dir string) string {
	if dir == "" {
		return ""
	}
	root := filepath.Join(grokHome(), "sessions")
	encoded := grokEncode(dir)
	if len(encoded) <= 255 {
		return filepath.Join(root, encoded)
	}
	matches, _ := filepath.Glob(filepath.Join(root, "*", ".cwd"))
	for _, name := range matches {
		body, err := os.ReadFile(name)
		if err == nil && strings.TrimSpace(string(body)) == dir {
			return filepath.Dir(name)
		}
	}
	return ""
}

// grokSessionExists reports whether Grok has a session with this id for dir.
func grokSessionExists(dir, id string) bool {
	group := grokSessionGroup(dir)
	if group == "" || id == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(group, id))
	return err == nil && info.IsDir()
}

// grokHook is the part of a Grok hook payload cicoria reads. Grok sends
// Claude's snake_case names and its own camelCase names for the same fields.
type grokHook struct {
	Event        string          `json:"hook_event_name"`
	EventCamel   string          `json:"hookEventName"`
	SessionID    string          `json:"session_id"`
	SessionCamel string          `json:"sessionId"`
	Cwd          string          `json:"cwd"`
	PromptID     string          `json:"prompt_id"`
	PromptCamel  string          `json:"promptId"`
	Prompt       string          `json:"prompt"`
	NoteType     string          `json:"notification_type"`
	NoteCamel    string          `json:"notificationType"`
	Message      string          `json:"message"`
	LastMessage  string          `json:"last_assistant_message"`
	LastCamel    string          `json:"lastAssistantMessage"`
	ToolName     string          `json:"tool_name"`
	ToolCamel    string          `json:"toolName"`
	ToolInput    json.RawMessage `json:"tool_input"`
	InputCamel   json.RawMessage `json:"toolInput"`
	Reason       string          `json:"reason"`
	Subagent     string          `json:"subagentType"`
	SubagentAlt  string          `json:"subagent_type"`
}

func (h grokHook) event() string {
	if h.Event != "" {
		return h.Event
	}
	return grokPascal(h.EventCamel)
}

func (h grokHook) session() string {
	if h.SessionID != "" {
		return h.SessionID
	}
	return h.SessionCamel
}

func (h grokHook) promptID() string {
	if h.PromptID != "" {
		return h.PromptID
	}
	return h.PromptCamel
}

func (h grokHook) tool() (string, json.RawMessage) {
	name, input := h.ToolName, h.ToolInput
	if name == "" {
		name = h.ToolCamel
	}
	if len(input) == 0 {
		input = h.InputCamel
	}
	return name, input
}

func (h grokHook) answer() string {
	if h.LastMessage != "" {
		return h.LastMessage
	}
	return h.LastCamel
}

func (h grokHook) note() string {
	if h.NoteType != "" {
		return h.NoteType
	}
	return h.NoteCamel
}

func (h grokHook) child() bool {
	return h.Subagent != "" || h.SubagentAlt != ""
}

// grokPascal turns grok's snake_case event name into Claude's PascalCase.
func grokPascal(snake string) string {
	var b strings.Builder
	for part := range strings.SplitSeq(snake, "_") {
		if part == "" {
			continue
		}
		b.WriteString(strings.ToUpper(part[:1]))
		b.WriteString(part[1:])
	}
	return b.String()
}

// MapEvent implements Adapter.
func (g *Grok) MapEvent(ev ipc.Event) (Update, bool) {
	var h grokHook
	if err := json.Unmarshal(ev.Payload, &h); err != nil {
		return Update{}, false
	}
	// A subagent's events belong to its own session.
	if h.child() {
		return Update{}, false
	}
	u, ok := g.mapHook(h)
	if ok {
		u.Conversation, u.Prompt = h.session(), h.promptID()
	}
	return u, ok
}

func (g *Grok) mapHook(h grokHook) (Update, bool) {
	switch h.event() {
	case "SessionStart":
		return Update{Status: Idle, HasStatus: true}, true
	case "UserPromptSubmit":
		return Update{Status: Working, HasStatus: true, TurnStarted: true, Text: h.Prompt}, true
	case "PreToolUse":
		name, input := h.tool()
		return Update{Status: Working, HasStatus: true, Tool: toolOf(name, input)}, true
	case "PostToolUse":
		return Update{Status: Working, HasStatus: true, File: h.edited()}, true
	case "Notification":
		return notification(h.note(), h.Message)
	case "Stop":
		// A second Stop fires when the session ends. It is not a turn.
		if h.Reason != "" && h.Reason != "end_turn" {
			return Update{}, false
		}
		return Update{Status: Idle, HasStatus: true, TurnEnded: true, Answer: h.answer()}, true
	case "StopFailure":
		return Update{Status: Idle, HasStatus: true, Failed: true}, true
	case "StopCancelled":
		return Update{Status: Idle, HasStatus: true, Interrupted: true}, true
	}
	return Update{}, false
}

// grokWriteTools are the tools whose input names a file they change.
var grokWriteTools = map[string]bool{
	"search_replace": true,
	"write":          true,
	"hashline_edit":  true,
	"Edit":           true,
	"Write":          true,
	"MultiEdit":      true,
	"StrReplace":     true,
	"EditNotebook":   true,
}

// edited returns the file a tool wrote, if it is a tool that writes one.
func (h grokHook) edited() string {
	name, input := h.tool()
	if !grokWriteTools[name] {
		return ""
	}
	var fields struct {
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
		Target       string `json:"target_notebook"`
	}
	_ = json.Unmarshal(input, &fields)
	file := fields.FilePath
	if file == "" {
		file = fields.Path
	}
	if file == "" {
		file = fields.NotebookPath
	}
	if file == "" {
		file = fields.Target
	}
	if file != "" && !filepath.IsAbs(file) && h.Cwd != "" {
		file = filepath.Join(h.Cwd, file)
	}
	return file
}
