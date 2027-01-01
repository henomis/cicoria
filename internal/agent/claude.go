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
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"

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
		argv = []string{NameClaude}
	}

	return &Claude{argv: argv}
}

// Name implements Adapter.
func (c *Claude) Name() string { return NameClaude }

// ReportsStatus implements Adapter.
func (c *Claude) ReportsStatus() bool { return true }

// ReportsReady implements Adapter.
func (c *Claude) ReportsReady() bool { return true }

// ReportsAnswer implements Adapter.
func (c *Claude) ReportsAnswer() bool { return true }

// Forks implements Forker.
func (c *Claude) Forks() {}

// Mention implements Adapter.
func (c *Claude) Mention(path string) string { return "@" + path + " " }

// claudeHookEvents are the hooks cicoria listens to. MessageDisplay is known
// since Claude Code 2.1.152 and Interrupt since 2.1.335; an older one says it
// ignored them.
var claudeHookEvents = []string{
	hookSessionStart, hookUserPromptSubmit, hookPreToolUse, hookPostToolUse, hookNotification, hookStop, hookStopFailure,
	hookMessageDisplay, hookInterrupt,
}

// hookSettings returns Claude Code settings that run command on every hook
// cicoria listens to and, with usage, as the status line too, whose input is
// the only place Claude Code tells its usage limits. It takes the place of
// the user's own status line, which is not run.
func hookSettings(command string, usage bool) string {
	settings := map[string]any{"hooks": hookMatchers(claudeHookEvents, command)}
	if usage {
		settings["statusLine"] = hook{Type: hookTypeCommand, Command: command + " " + StatusLineEvent}
	}

	b, _ := json.Marshal(settings) //nolint:errchkjson // strings only

	return string(b)
}

// hook is one command a hook runs, as Claude Code and Grok CLI write it.
type hook struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

// hookMatcher is a group of hooks for one event.
type hookMatcher struct {
	Hooks []hook `json:"hooks"`
}

// hookMatchers returns hooks that run command on each of events, in the
// shape Claude Code and Grok CLI read.
func hookMatchers(events []string, command string) map[string][]hookMatcher {
	hooks := map[string][]hookMatcher{}
	for _, name := range events {
		hooks[name] = []hookMatcher{{Hooks: []hook{{Type: hookTypeCommand, Command: command}}}}
	}

	return hooks
}

// Command implements Adapter.
func (c *Claude) Command(o LaunchOpts) *exec.Cmd {
	argv := append([]string{}, c.argv...)

	// A conversation the user sent a message in is resumed: after /clear it
	// is another one, under an ID of its own. Otherwise Claude Code names a
	// new one, and the first turn reports it: given the session's ID, it
	// would refuse to start when it already has a conversation under it.
	if o.Resume != "" {
		argv = append(argv, "--resume", o.Resume)
		if o.Fork {
			argv = append(argv, "--fork-session")
		}
	}

	// The option takes several values: given with "=", it takes only this
	// one.
	if command, args, ok := mcpServer(o); ok {
		argv = append(argv, "--mcp-config="+mcpJSON(command, args, nil))
	}

	if o.Self != "" && o.Socket != "" {
		argv = append(argv, "--settings", hookSettings(strconv.Quote(o.Self)+" hook", o.Usage))
	}

	return baseCommand(o, argv)
}

// claudeHook is the part of a Claude Code hook payload cicoria reads.
type claudeHook struct {
	Event      string `json:"hook_event_name"`
	SessionID  string `json:"session_id"`
	PromptID   string `json:"prompt_id"`
	PromptText string `json:"prompt"`
	// AgentID is set when the hook comes from a subagent.
	AgentID          string `json:"agent_id"`
	NotificationType string `json:"notification_type"`
	Message          string `json:"message"`
	LastMessage      string `json:"last_assistant_message"`
	// MessageID, Index and Delta are a piece of what the agent says.
	MessageID string `json:"message_id"`
	Index     int    `json:"index"`
	Delta     string `json:"delta"`
	// Reason is why a turn stopped, as Grok CLI tells.
	Reason string `json:"reason"`
	// Cwd is the directory the agent works in.
	Cwd      string `json:"cwd"`
	ToolName string `json:"tool_name"`
	// ToolInput is an object for most tools, but not for all of them.
	ToolInput json.RawMessage `json:"tool_input"`
	// Tasks are what still runs in the background when a turn stops. Read
	// apart, so that another shape of it does not lose the stop.
	Tasks json.RawMessage `json:"background_tasks"`
}

// inBackground counts the subagents and workflows among the background
// tasks. A shell does not count: a dev server may never end.
func inBackground(tasks json.RawMessage) int {
	var list []struct {
		Type string `json:"type"`
	}

	_ = json.Unmarshal(tasks, &list)

	n := 0

	for _, t := range list {
		if t.Type == "subagent" || t.Type == "workflow" {
			n++
		}
	}

	return n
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
	Model struct {
		Name string `json:"display_name"`
	} `json:"model"`
	Effort struct {
		Level string `json:"level"`
	} `json:"effort"`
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

	u := &Usage{Window: st.Context.Size, Model: plain(st.Model.Name), Effort: plain(st.Effort.Level)}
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

// plain drops escape sequences and control characters from a name the
// agent reports, which would act on the terminal or break the box's row.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}

		return r
	}, ansi.Strip(s))
}

// resetsAt reads when a limit resets, given as Unix seconds or as an
// RFC 3339 time; zero when it is neither.
func resetsAt(raw json.RawMessage) time.Time {
	var (
		secs float64
		text string
	)
	switch {
	case json.Unmarshal(raw, &secs) == nil && secs > 0:
		return time.Unix(int64(secs), 0)
	case json.Unmarshal(raw, &text) == nil:
		t, _ := time.Parse(time.RFC3339, text)
		return t
	}

	return time.Time{}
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

	// The main agent wrote it to a subagent, not the user: just a sign of
	// life. The agent_type says nothing: a main agent can have one too.
	if h.Event == hookUserPromptSubmit && h.AgentID != "" {
		return Update{}, true
	}

	u, ok := c.mapHook(h)
	if ok {
		u.Conversation, u.Prompt = h.SessionID, h.PromptID
		// Here and not in mapHook, which Grok CLI's hooks go through too.
		if u.TurnEnded {
			u.Background = inBackground(h.Tasks)
		}
		// Claude Code starts a turn by itself when work in the background ends
		// or a subagent reports back.
		// shortcut: a message the user types that starts with such a tag is
		// taken for one too, use the origin of the prompt once the hook tells it.
		if u.TurnStarted && (strings.HasPrefix(u.Text, "<task-notification>") ||
			strings.HasPrefix(u.Text, `<agent-message from="`)) {
			u.Own, u.Text = true, ""
		}
	}

	return u, ok
}

func (c *Claude) mapHook(h claudeHook) (Update, bool) {
	switch h.Event {
	case hookSessionStart:
		//
		return Update{Status: Idle, HasStatus: true}, true
	case hookUserPromptSubmit:
		return Update{Status: Working, HasStatus: true, TurnStarted: true, Text: h.PromptText}, true
	case hookMessageDisplay:
		return Update{Said: h.Delta, SaidID: h.MessageID, SaidN: h.Index}, true
	case hookPreToolUse:
		return Update{
			Status: Working, HasStatus: true, Tool: toolOf(h.ToolName, h.ToolInput), Said: shows(h.ToolName, h.ToolInput),
		}, true
	case hookPostToolUse:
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
	case hookNotification:
		return notification(h.NotificationType, h.Message)
	case hookInterrupt:
		// No Stop comes for a turn the user stopped: there is no answer to
		// follow up on, and what waits in the queue stays there.
		return Update{Status: Idle, HasStatus: true, Interrupted: true}, true
	case hookStop, hookStopFailure:
		// A turn that ended on an error is over, but there is no answer to
		// follow up on: what waits in the queue stays there.
		failed := h.Event == hookStopFailure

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

// shows returns what a tool that asks the user puts in front of them, as
// Markdown: the plan to approve, or the questions with what each choice
// means. It is empty for the other tools.
func shows(tool string, input json.RawMessage) string {
	var in struct {
		Plan      string `json:"plan"`
		Questions []struct {
			Question string `json:"question"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}

	if json.Unmarshal(input, &in) != nil {
		return ""
	}

	switch tool {
	case "ExitPlanMode":
		return in.Plan
	case "AskUserQuestion", "ask_user_question":
		var b strings.Builder

		for _, q := range in.Questions {
			b.WriteString("**" + q.Question + "**\n\n")

			for _, o := range q.Options {
				b.WriteString("- " + o.Label)

				if o.Description != "" {
					b.WriteString(": " + o.Description)
				}

				b.WriteString("\n")
			}

			b.WriteString("\n")
		}

		return b.String()
	}

	return ""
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
