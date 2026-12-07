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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/henomis/cicoria/internal/ipc"
)

// Claude runs Claude Code. It registers hooks, for the launched process only,
// that report what the agent is doing.
type Claude struct {
	argv []string
}

// NewClaude returns the Claude Code adapter. argv is the command line to
// start it with; nil means plain "claude".
func NewClaude(argv []string) *Claude {
	if len(argv) == 0 {
		argv = []string{"claude"}
	}
	return &Claude{argv: argv}
}

// Name implements Adapter.
func (c *Claude) Name() string { return "claude" }

// ReportsStatus implements Adapter.
func (c *Claude) ReportsStatus() bool { return true }

// ReportsReady implements Adapter.
func (c *Claude) ReportsReady() bool { return true }

// ReportsAnswer implements Adapter.
func (c *Claude) ReportsAnswer() bool { return true }

// Mention implements Adapter.
func (c *Claude) Mention(path string) string { return "@" + path + " " }

// claudeHookEvents are the hooks cicoria listens to.
var claudeHookEvents = []string{
	"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Notification", "Stop", "StopFailure",
}

// hookSettings returns Claude Code settings that run command on every hook
// cicoria listens to and, given a statusLine, as the status line too, whose
// input is the only place Claude Code tells its usage limits. The rest of
// statusLine, such as its refreshInterval, is kept.
func hookSettings(command string, statusLine map[string]any) string {
	type hook struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	}
	type matcher struct {
		Hooks []hook `json:"hooks"`
	}

	hooks := map[string][]matcher{}
	for _, name := range claudeHookEvents {
		hooks[name] = []matcher{{Hooks: []hook{{Type: "command", Command: command}}}}
	}
	settings := map[string]any{"hooks": hooks}
	if statusLine != nil {
		statusLine["type"], statusLine["command"] = "command", command+" "+StatusLineEvent
		settings["statusLine"] = statusLine
	}
	b, _ := json.Marshal(settings)
	return string(b)
}

// Command implements Adapter.
func (c *Claude) Command(o LaunchOpts) *exec.Cmd {
	argv := append([]string{}, c.argv...)

	// A session that already has a transcript is resumed; otherwise a new one
	// is started under the same ID, so that it can be resumed next time. The
	// conversation Claude Code was last in comes first: /clear starts another
	// one, under an ID of its own.
	resume := ""
	for _, id := range []string{o.Resume, o.SessionID} {
		if _, err := os.Stat(claudeTranscript(o.Dir, id)); id != "" && resume == "" && err == nil {
			resume = id
		}
	}
	if resume != "" {
		argv = append(argv, "--resume", resume)
	} else {
		argv = append(argv, "--session-id", o.SessionID)
	}

	// The option takes several values: given with "=", it takes only this
	// one.
	if command, args, ok := mcpServer(o); ok {
		argv = append(argv, "--mcp-config="+mcpJSON(command, args, nil))
	}
	if o.Self != "" && o.Socket != "" {
		var statusLine map[string]any
		if o.Usage {
			statusLine = userStatusLine(o.Dir)
			if statusLine == nil {
				statusLine = map[string]any{}
			}
		}
		argv = append(argv, "--settings", hookSettings(strconv.Quote(o.Self)+" hook", statusLine))
	}
	return baseCommand(o, argv)
}

var nonAlnum = regexp.MustCompile(`[^a-zA-Z0-9]`)

// claudeConfigDir is where Claude Code keeps its settings and transcripts.
func claudeConfigDir() string {
	if root := os.Getenv("CLAUDE_CONFIG_DIR"); root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

// claudeTranscript returns where Claude Code keeps the transcript of a
// session started in dir.
func claudeTranscript(dir, sessionID string) string {
	return filepath.Join(claudeConfigDir(), "projects", nonAlnum.ReplaceAllString(dir, "-"), sessionID+".jsonl")
}

// claudeHook is the part of a Claude Code hook payload cicoria reads.
type claudeHook struct {
	Event            string `json:"hook_event_name"`
	SessionID        string `json:"session_id"`
	PromptID         string `json:"prompt_id"`
	PromptText       string `json:"prompt"`
	NotificationType string `json:"notification_type"`
	Message          string `json:"message"`
	LastMessage      string `json:"last_assistant_message"`
	ToolName         string `json:"tool_name"`
	// ToolInput is an object for most tools, but not for all of them.
	ToolInput json.RawMessage `json:"tool_input"`
}

// StatusLineEvent names the event "cicoria hook" reports when Claude Code
// runs it as its status line.
const StatusLineEvent = "statusline"

// claudeStatus is the part of Claude Code's status line input cicoria
// reads. A percent is null until the first answer.
type claudeStatus struct {
	Context struct {
		Size    int      `json:"context_window_size"`
		Percent *float64 `json:"used_percentage"`
	} `json:"context_window"`
	Limits map[string]*struct {
		Percent float64 `json:"used_percentage"`
		// Resets is Unix seconds or an RFC 3339 time: both are read.
		Resets json.RawMessage `json:"resets_at"`
	} `json:"rate_limits"`
	Workspace struct {
		ProjectDir string `json:"project_dir"`
	} `json:"workspace"`
}

// claudeLimits are the usage limits Claude Code reports, in the order shown.
var claudeLimits = []struct{ key, label string }{
	{"five_hour", "5h"}, {"seven_day", "week"}, {"spend_limit", "spend"},
}

func statusUsage(payload []byte) (Update, bool) {
	var st claudeStatus
	if err := json.Unmarshal(payload, &st); err != nil || st.Context.Size == 0 {
		return Update{}, false
	}
	u := &Usage{Window: st.Context.Size}
	if st.Context.Percent != nil {
		u.Context = *st.Context.Percent
	}
	for _, l := range claudeLimits {
		if w := st.Limits[l.key]; w != nil {
			lim := Limit{Label: l.label, Percent: w.Percent, Resets: resetsAt(w.Resets)}
			u.Limits = append(u.Limits, lim)
		}
	}
	return Update{Usage: u}, true
}

// resetsAt reads when a limit resets, given as Unix seconds or as an
// RFC 3339 time; zero when it is neither.
func resetsAt(raw json.RawMessage) time.Time {
	var secs float64
	var text string
	switch {
	case json.Unmarshal(raw, &secs) == nil && secs > 0:
		return time.Unix(int64(secs), 0)
	case json.Unmarshal(raw, &text) == nil:
		t, _ := time.Parse(time.RFC3339, text)
		return t
	}
	return time.Time{}
}

// UserStatusLine returns the status line command the user set for Claude
// Code, which cicoria's own replaces, given the status line input.
func UserStatusLine(input []byte) string {
	var st claudeStatus
	_ = json.Unmarshal(input, &st)
	command, _ := userStatusLine(st.Workspace.ProjectDir)["command"].(string)
	return command
}

// userStatusLine returns the status line the user set for Claude Code in a
// project: the project's local settings come first, then its shared ones,
// then the user's. nil if there is none.
func userStatusLine(dir string) map[string]any {
	var files []string
	if dir != "" {
		files = append(files, filepath.Join(dir, ".claude", "settings.local.json"), filepath.Join(dir, ".claude", "settings.json"))
	}
	for _, f := range append(files, filepath.Join(claudeConfigDir(), "settings.json")) {
		var s struct {
			StatusLine map[string]any `json:"statusLine"`
		}
		b, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(b, &s) != nil || s.StatusLine == nil {
			continue
		}
		return s.StatusLine
	}
	return nil
}

// MapEvent implements Adapter.
func (c *Claude) MapEvent(ev ipc.Event) (Update, bool) {
	if ev.Name == StatusLineEvent {
		return statusUsage(ev.Payload)
	}
	var h claudeHook
	if err := json.Unmarshal(ev.Payload, &h); err != nil {
		return Update{}, false
	}
	u, ok := c.mapHook(h)
	if ok {
		u.Conversation, u.Prompt = h.SessionID, h.PromptID
	}
	return u, ok
}

func (c *Claude) mapHook(h claudeHook) (Update, bool) {
	switch h.Event {
	case "SessionStart":
		//
		return Update{Status: Idle, HasStatus: true}, true
	case "UserPromptSubmit":
		return Update{Status: Working, HasStatus: true, TurnStarted: true, Text: h.PromptText}, true
	case "PreToolUse":
		return Update{Status: Working, HasStatus: true, Tool: toolOf(h.ToolName, h.ToolInput)}, true
	case "PostToolUse":
		var input struct {
			FilePath     string `json:"file_path"`
			NotebookPath string `json:"notebook_path"`
		}
		_ = json.Unmarshal(h.ToolInput, &input)
		file := input.FilePath
		if file == "" {
			file = input.NotebookPath
		}
		return Update{Status: Working, HasStatus: true, File: file}, true
	case "Notification":
		return notification(h.NotificationType, h.Message)
	case "Stop", "StopFailure":
		// A turn that ended on an error is over, but there is no answer to
		// follow up on: what waits in the queue stays there.
		failed := h.Event == "StopFailure"
		return Update{
			Status:    Idle,
			HasStatus: true,
			TurnEnded: !failed,
			Answer:    h.LastMessage,
			Failed:    failed,
		}, true
	}
	return Update{}, false
}

// notification interprets a notification of the given type, which Claude
// Code and Copilot CLI name alike, and its message.
func notification(kind, message string) (Update, bool) {
	switch kind {
	case "permission_prompt", "elicitation_dialog", "elicitation_url_dialog", "agent_needs_input":
		return Update{Status: NeedsInput, HasStatus: true, Question: strings.TrimSpace(message)}, true
	case "idle_prompt":
		return Update{Status: Idle, HasStatus: true}, true
	}
	// The rest is news, such as a login that went well, and asks for
	// nothing.
	return Update{}, false
}
