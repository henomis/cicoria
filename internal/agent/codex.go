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
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/henomis/cicoria/internal/ipc"
)

// Codex runs OpenAI's Codex CLI. It registers hooks, for the launched
// process only, that report what the agent is doing.
type Codex struct {
	argv []string
}

// NewCodex returns the Codex CLI adapter. argv is the command line to start
// it with; nil means plain "codex".
func NewCodex(argv []string) *Codex {
	if len(argv) == 0 {
		argv = []string{NameCodex}
	}

	return &Codex{argv: argv}
}

// Name implements Adapter.
func (c *Codex) Name() string { return NameCodex }

// ReportsStatus implements Adapter.
func (c *Codex) ReportsStatus() bool { return true }

// ReportsReady implements Adapter. Codex CLI runs no hook until the first
// message is sent.
func (c *Codex) ReportsReady() bool { return false }

// ReportsAnswer implements Adapter.
func (c *Codex) ReportsAnswer() bool { return true }

// Forks implements Forker.
func (c *Codex) Forks() {}

// Mention implements Adapter.
func (c *Codex) Mention(path string) string { return "@" + path + " " }

// codexHookEvents are the hooks cicoria listens to.
var codexHookEvents = []string{
	hookSessionStart, hookUserPromptSubmit, hookPreToolUse, hookPermissionRequest,
	hookPostToolUse, hookStop, hookInterrupt,
}

// codexHooks returns the options that make Codex CLI run cicoria on every
// hook it listens to. The command is the same wherever cicoria is installed,
// as it finds the binary through the environment: Codex CLI asks the user to
// trust a hook once, and again whenever its command changes.
func codexHooks() []string {
	argv := make([]string, 0, len(codexHookEvents))
	for _, name := range codexHookEvents {
		// An interrupted turn waits three seconds for its hooks at most.
		argv = append(argv, "-c", "hooks."+name+`=[{hooks=[{type="command",command='"$`+ipc.EnvSelf+`" hook',timeout=3}]}]`)
	}

	return argv
}

// codexMCP returns the configuration value that gives Codex CLI cicoria's
// MCP server. A JSON string is a TOML string too.
func codexMCP(command string, args []string) string {
	quote := func(v string) string { b, _ := json.Marshal(v); return string(b) } //nolint:errchkjson // a string

	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = quote(a)
	}

	return "mcp_servers." + mcpName + "={command=" + quote(command) + ",args=[" + strings.Join(quoted, ",") + "]}"
}

// Command implements Adapter.
func (c *Codex) Command(o LaunchOpts) *exec.Cmd {
	argv := append([]string{}, c.argv...)
	if o.Self != "" && o.Socket != "" {
		argv = append(argv, codexHooks()...)
	}

	if command, args, ok := mcpServer(o); ok {
		argv = append(argv, "-c", codexMCP(command, args))
	}
	// Codex CLI names its conversations itself, and tells the name through
	// the hooks: one that it told is continued.
	switch {
	case o.Resume != "" && o.Fork:
		argv = append(argv, "fork", o.Resume)
	case o.Resume != "":
		argv = append(argv, "resume", o.Resume)
	}

	return baseCommand(o, argv)
}

// codexHook is the part of a Codex CLI hook payload cicoria reads.
type codexHook struct {
	Event       string `json:"hook_event_name"`
	SessionID   string `json:"session_id"`
	Cwd         string `json:"cwd"`
	ToolName    string `json:"tool_name"`
	LastMessage string `json:"last_assistant_message"`
	Prompt      string `json:"prompt"`
	// AgentID is set only on the hooks of a subagent.
	AgentID string `json:"agent_id"`
	// ToolInput is an object for most tools, but not for all of them.
	ToolInput json.RawMessage `json:"tool_input"`
}

// MapEvent implements Adapter.
func (c *Codex) MapEvent(ev ipc.Event) (Update, bool) {
	var h codexHook
	if err := json.Unmarshal(ev.Payload, &h); err != nil {
		return Update{}, false
	}

	u, ok := c.mapHook(h)
	if ok {
		u.Conversation = h.SessionID
	}

	return u, ok
}

func (c *Codex) mapHook(h codexHook) (Update, bool) {
	switch h.Event {
	case hookSessionStart:
		// It runs when the first message is sent, so the agent is at work
		// already.
		return Update{Status: Working, HasStatus: true}, true
	case hookUserPromptSubmit:
		// The main agent wrote it to a subagent, not the user: just a sign of
		// life.
		if h.AgentID != "" {
			return Update{}, true
		}

		return Update{Status: Working, HasStatus: true, TurnStarted: true, Text: h.Prompt}, true
	case hookPreToolUse:
		return Update{Status: Working, HasStatus: true, Tool: toolOf(h.ToolName, h.ToolInput)}, true
	case hookPermissionRequest:
		return Update{Status: NeedsInput, HasStatus: true, Tool: toolOf(h.ToolName, h.ToolInput)}, true
	case hookPostToolUse:
		return Update{Status: Working, HasStatus: true, File: h.edited()}, true
	case hookInterrupt:
		// The user stopped the turn: there is no answer to follow up on, and
		// what waits in the queue stays there.
		return Update{Status: Idle, HasStatus: true, Interrupted: true}, true
	case hookStop:
		return Update{
			Status:    Idle,
			HasStatus: true,
			TurnEnded: true,
			Answer:    h.LastMessage,
		}, true
	}

	return Update{}, false
}

// toolApplyPatch is the Codex CLI tool that writes files.
const toolApplyPatch = "apply_patch"

// edited returns the file a tool changed, if it is the one that writes
// files. A patch names each file it touches; the first stands for all.
func (h codexHook) edited() string {
	if h.ToolName != toolApplyPatch {
		return ""
	}

	var input struct {
		Command string `json:"command"`
	}

	_ = json.Unmarshal(h.ToolInput, &input)
	for line := range strings.SplitSeq(input.Command, "\n") {
		for _, mark := range []string{"*** Add File: ", "*** Update File: "} {
			if path, ok := strings.CutPrefix(line, mark); ok {
				path = strings.TrimSpace(path)
				if !filepath.IsAbs(path) {
					path = filepath.Join(h.Cwd, path)
				}

				return path
			}
		}
	}

	return ""
}
