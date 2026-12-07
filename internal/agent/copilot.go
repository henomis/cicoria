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

// Copilot runs GitHub Copilot CLI. It loads a plugin, for the launched
// process only, whose hooks report what the agent is doing.
type Copilot struct {
	argv []string
}

// NewCopilot returns the Copilot CLI adapter. argv is the command line to
// start it with; nil means plain "copilot".
func NewCopilot(argv []string) *Copilot {
	if len(argv) == 0 {
		argv = []string{NameCopilot}
	}

	return &Copilot{argv: argv}
}

// Name implements Adapter.
func (c *Copilot) Name() string { return NameCopilot }

// ReportsStatus implements Adapter.
func (c *Copilot) ReportsStatus() bool { return true }

// ReportsReady implements Adapter. Copilot CLI runs no hook until the first
// message is sent.
func (c *Copilot) ReportsReady() bool { return false }

// ReportsAnswer implements Adapter. Copilot CLI ends a turn without saying
// what the model said.
func (c *Copilot) ReportsAnswer() bool { return false }

// Mention implements Adapter.
func (c *Copilot) Mention(path string) string { return "@" + path + " " }

// copilotHookTimeout is how many seconds Copilot CLI waits for a hook.
const copilotHookTimeout = 5

// Copilot CLI hook events.
const (
	copilotSessionStart        = "sessionStart"
	copilotUserPromptSubmitted = "userPromptSubmitted"
	copilotPreToolUse          = "preToolUse"
	copilotPostToolUse         = "postToolUse"
	copilotPostToolUseFailure  = "postToolUseFailure"
	copilotNotification        = "notification"
	copilotErrorOccurred       = "errorOccurred"
	copilotAgentStop           = "agentStop"
)

// copilotHookEvents are the hooks cicoria listens to.
var copilotHookEvents = []string{
	copilotSessionStart, copilotUserPromptSubmitted, copilotPreToolUse, copilotPostToolUse, copilotPostToolUseFailure,
	copilotNotification, copilotErrorOccurred, copilotAgentStop,
}

// copilotHooks returns the hooks file of a Copilot CLI plugin that reports
// every hook cicoria listens to. A payload does not say which hook it is
// from, so the command does.
func copilotHooks() []byte {
	type hook struct {
		Type    string `json:"type"`
		Bash    string `json:"bash"`
		Timeout int    `json:"timeoutSec"`
	}

	hooks := map[string][]hook{}

	for _, name := range copilotHookEvents {
		bash := `"$` + ipc.EnvSelf + `" hook ` + name
		hooks[name] = []hook{{Type: hookTypeCommand, Bash: bash, Timeout: copilotHookTimeout}}
	}

	b, _ := json.Marshal(map[string]any{"version": 1, "hooks": hooks}) //nolint:errchkjson // plain values only

	return b
}

// copilotPlugin writes the plugin that carries cicoria's hooks, unless it is
// there already, and returns its directory. It is the same for every
// session: the hooks find cicoria through the environment.
func copilotPlugin() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}

	dir := filepath.Join(cache, "cicoria", "copilot")

	files := map[string][]byte{
		"plugin.json": []byte(
			`{"name":"cicoria","description":"Reports what the agent is doing to cicoria.","version":"1.0.0"}`,
		),
		"hooks/hooks.json": copilotHooks(),
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if old, readErr := os.ReadFile(path); readErr == nil && bytes.Equal(old, content) {
			continue
		}

		if err = os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return "", err
		}

		if err = os.WriteFile(path, content, 0o600); err != nil {
			return "", err
		}
	}

	return dir, nil
}

// Command implements Adapter.
func (c *Copilot) Command(o LaunchOpts) *exec.Cmd {
	argv := append([]string{}, c.argv...)

	// One option both starts a session under an ID and continues the one
	// that has it. The conversation Copilot CLI was last in comes first:
	// /clear starts another one, under an ID of its own.
	id := o.SessionID
	if o.Resume != "" {
		id = o.Resume
	}

	argv = append(argv, "--session-id", id)

	// Without the plugin the agent still runs, though it reports nothing.
	if o.Self != "" && o.Socket != "" {
		if dir, err := copilotPlugin(); err == nil {
			argv = append(argv, "--plugin-dir", dir)
		}
	}

	if command, args, ok := mcpServer(o); ok {
		argv = append(
			argv,
			"--additional-mcp-config",
			mcpJSON(command, args, map[string]any{"type": "local", "tools": []string{"*"}}),
		)
	}

	return baseCommand(o, argv)
}

// copilotHook is the part of a Copilot CLI hook payload cicoria reads.
type copilotHook struct {
	SessionID        string `json:"sessionId"`
	NotificationType string `json:"notification_type"`
	Message          string `json:"message"`
	Title            string `json:"title"`
	Prompt           string `json:"prompt"`
	ToolName         string `json:"toolName"`
	// ToolArgs is an object for most tools, but not for all of them.
	ToolArgs    json.RawMessage `json:"toolArgs"`
	Recoverable *bool           `json:"recoverable"`
}

// MapEvent implements Adapter.
func (c *Copilot) MapEvent(ev ipc.Event) (Update, bool) {
	var h copilotHook
	if err := json.Unmarshal(ev.Payload, &h); err != nil {
		return Update{}, false
	}

	u, ok := c.mapHook(ev.Name, h)
	if ok {
		u.Conversation = h.SessionID
	}

	return u, ok
}

func (c *Copilot) mapHook(name string, h copilotHook) (Update, bool) {
	switch name {
	case copilotSessionStart:
		// It runs when the first message is sent, so the agent is at work
		// already.
		return Update{Status: Working, HasStatus: true}, true
	case copilotUserPromptSubmitted:
		return Update{Status: Working, HasStatus: true, TurnStarted: true, Text: h.Prompt}, true
	case copilotPreToolUse:
		// A question to the user is a tool like the others.
		if h.ToolName == "ask_user" {
			var args struct {
				Question string `json:"question"`
			}

			_ = json.Unmarshal(h.ToolArgs, &args)

			return Update{Status: NeedsInput, HasStatus: true, Question: strings.TrimSpace(args.Question)}, true
		}

		return Update{Status: Working, HasStatus: true, Tool: toolOf(h.ToolName, h.ToolArgs)}, true
	case copilotPostToolUse:
		return Update{Status: Working, HasStatus: true, File: h.edited()}, true
	case copilotPostToolUseFailure:
		return Update{Status: Working, HasStatus: true}, true
	case copilotNotification:
		message := h.Message
		if strings.TrimSpace(message) == "" {
			message = h.Title
		}

		return notification(h.NotificationType, message)
	case copilotErrorOccurred:
		// An error the agent recovers from is tried again: it is a sign of
		// life and nothing more. Any other ends the turn without an answer,
		// and what waits in the queue stays there.
		if h.Recoverable == nil || *h.Recoverable {
			return Update{}, true
		}

		return Update{Status: Idle, HasStatus: true, Failed: true}, true
	case copilotAgentStop:
		return Update{
			Status:    Idle,
			HasStatus: true,
			TurnEnded: true,
		}, true
	}

	return Update{}, false
}

// edited returns the file a tool changed, if it is one that writes a file.
func (h copilotHook) edited() string {
	if h.ToolName != "edit" && h.ToolName != "create" {
		return ""
	}

	var args struct {
		Path string `json:"path"`
	}

	_ = json.Unmarshal(h.ToolArgs, &args)

	return args.Path
}
