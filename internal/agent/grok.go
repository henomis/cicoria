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
	"strconv"
	"strings"

	"github.com/henomis/cicoria/internal/ipc"
)

// Grok runs Grok CLI. It loads an agent file, for the launched process only,
// whose hooks report what the agent is doing and which carries cicoria's
// MCP server.
//
// shortcut: no usage for grok, grok offers no per-process status line; upgrade if it adds a flag.
type Grok struct {
	argv []string
}

// NewGrok returns the Grok CLI adapter. argv is the command line to start it
// with; nil means plain "grok".
func NewGrok(argv []string) *Grok {
	if len(argv) == 0 {
		argv = []string{NameGrok}
	}

	return &Grok{argv: argv}
}

// Name implements Adapter.
func (g *Grok) Name() string { return NameGrok }

// ReportsStatus implements Adapter.
func (g *Grok) ReportsStatus() bool { return true }

// ReportsReady implements Adapter. SessionStart runs before the first message.
// In a folder grok must ask to trust, it runs once the user says yes; grok
// quits on a no.
func (g *Grok) ReportsReady() bool { return true }

// ReportsAnswer implements Adapter.
func (g *Grok) ReportsAnswer() bool { return true }

// Forks implements Forker.
func (g *Grok) Forks() {}

// Mention implements Adapter.
func (g *Grok) Mention(path string) string { return "@" + path + " " }

// grokStopCancelled is the Grok CLI hook that runs instead of Stop when the
// user stops a turn.
const grokStopCancelled = "StopCancelled"

// grokHookEvents are the hooks cicoria listens to.
var grokHookEvents = []string{
	hookSessionStart, hookUserPromptSubmit, hookPreToolUse, hookPostToolUse, hookNotification,
	hookStop, hookStopFailure, grokStopCancelled,
}

// grokEditTools are the Grok CLI tools that write a file.
var grokEditTools = []string{"search_replace", "write", "hashline_edit"}

// grokAgentFile returns an agent file whose frontmatter runs command on every
// hook cicoria listens to and, when the session has it, starts cicoria's MCP
// server. JSON is valid YAML, so the frontmatter is written as JSON.
//
// With no body the agent keeps grok's default system prompt, except its
// section on checking web apps in a browser (seen with grok 1.0.116).
func grokAgentFile(command string, o LaunchOpts) []byte {
	type server struct {
		Name    string   `json:"name"`
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}

	front := struct {
		Name        string                   `json:"name"`
		Description string                   `json:"description"`
		Hooks       map[string][]hookMatcher `json:"hooks"`
		// Grok CLI reads its MCP servers as a list, each with its name.
		MCPServers []server `json:"mcpServers,omitempty"`
	}{
		Name:        mcpName,
		Description: "Reports what the agent is doing to cicoria.",
		Hooks:       hookMatchers(grokHookEvents, command),
	}
	if cmd, args, ok := mcpServer(o); ok {
		front.MCPServers = []server{{Name: mcpName, Command: cmd, Args: args}}
	}

	b, _ := json.Marshal(front) //nolint:errchkjson // plain values only

	return []byte("---\n" + string(b) + "\n---\n")
}

// grokAgent writes the session's agent file and returns its path. It is one
// file per session, as the MCP server's arguments name the session and its
// key.
func grokAgent(o LaunchOpts) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}

	dir := filepath.Join(cache, "cicoria", "grok")
	if err = os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}

	// shortcut: agent files are not removed with their session, so the cache
	// keeps one per session ever started; remove them when the session is
	// deleted if the cache grows.
	path := filepath.Join(dir, o.SessionID+".md")
	if err = os.WriteFile(path, grokAgentFile(strconv.Quote(o.Self)+" hook", o), 0o600); err != nil {
		return "", err
	}

	return path, nil
}

// Command implements Adapter.
func (g *Grok) Command(o LaunchOpts) *exec.Cmd {
	argv := append([]string{}, g.argv...)

	// As with Claude Code: a conversation the user sent a message in is
	// resumed, otherwise grok names a new one and the first hook reports it.
	if o.Resume != "" {
		argv = append(argv, "--resume", o.Resume)
		if o.Fork {
			argv = append(argv, "--fork-session")
		}
	}

	// It takes the place of any agent the user picked in grok's own
	// settings. Without it the agent still runs, though it reports nothing.
	if o.Self != "" && o.Socket != "" && o.SessionID != "" {
		if path, err := grokAgent(o); err == nil {
			argv = append(argv, "--agent", path)
		}
	}

	return baseCommand(o, argv)
}

// grokHook is a Grok CLI hook payload, with the fields Claude Code's lacks.
type grokHook struct {
	claudeHook

	PromptID string `json:"promptId"`
	// AgentType is set when the hook comes from a subagent, and never for the
	// main agent, even one started with --agent.
	AgentType string `json:"agent_type"`
}

// grokTurnEvents are the hooks that tell of a conversation and its turns.
var grokTurnEvents = []string{
	hookSessionStart, hookUserPromptSubmit, hookStop, hookStopFailure, grokStopCancelled,
}

// MapEvent implements Adapter. Grok CLI sends Claude Code's names for the
// hook fields too, so its payloads read as Claude Code's do.
func (g *Grok) MapEvent(ev ipc.Event) (Update, bool) {
	var h grokHook
	if err := json.Unmarshal(ev.Payload, &h); err != nil {
		return Update{}, false
	}

	var (
		u  Update
		ok = true
	)

	switch {
	case h.AgentType != "" && slices.Contains(grokTurnEvents, h.Event):
		// A subagent's turns, in a conversation of its own, are not the
		// session's: just a sign of life.
		return Update{}, true
	case h.Event == hookStop && h.Reason == "shutdown":
		// grok stops once more as it exits, after no turn.
		return Update{}, false
	case h.Event == grokStopCancelled:
		// The user stopped the turn: there is no answer to follow up on, and
		// what waits in the queue stays there.
		u = Update{Status: Idle, HasStatus: true, Interrupted: true}
	case h.Event == hookPostToolUse:
		u = Update{Status: Working, HasStatus: true}

		if slices.Contains(grokEditTools, h.ToolName) {
			var input struct {
				FilePath string `json:"file_path"`
			}

			_ = json.Unmarshal(h.ToolInput, &input)

			// The path is as the model wrote it: absolute, or relative to cwd.
			u.File = input.FilePath
			if u.File != "" && !filepath.IsAbs(u.File) {
				u.File = filepath.Join(h.Cwd, u.File)
			}
		}
	default:
		u, ok = (&Claude{}).mapHook(h.claudeHook)
	}

	if ok {
		u.Conversation = h.SessionID
		// grok starts a turn by itself when a subagent reports back.
		if u.TurnStarted && strings.HasPrefix(h.PromptID, "subagent-completed-") {
			u.Own, u.Text = true, ""
		}
	}

	return u, ok
}
