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

// Package agent describes how to launch a coding agent and how to read what
// it reports. Everything specific to one agent lives behind Adapter.
package agent

import (
	"encoding/json"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/henomis/cicoria/internal/ipc"
)

// Status is what a session is doing, as far as it can be known.
type Status int

// Session statuses.
const (
	Starting Status = iota
	Working
	NeedsInput
	Idle
	Exited
)

func (s Status) String() string {
	switch s {
	case Starting:
		return "starting"
	case Working:
		return "working"
	case NeedsInput:
		return "needs input"
	case Idle:
		return "idle"
	case Exited:
		return "exited"
	}

	return "unknown"
}

// LaunchOpts is what an adapter needs to build the agent's command line.
type LaunchOpts struct {
	// SessionID identifies the session. It is a UUID, stable across restarts.
	SessionID string
	// Key is the secret of this launch, which the agent's events carry.
	Key string
	// Dir is the directory the agent works in.
	Dir string
	// Resume is the agent's own name for the conversation to continue, if
	// the user sent a message in one. Empty, a new one is started.
	Resume string
	// Fork, with Resume, starts a new conversation from a copy of Resume,
	// which is left as it is. Only a Forker takes it.
	Fork bool
	// Self is the path of the cicoria binary, for agents that call it back.
	Self string
	// Socket is where hook events are reported.
	Socket string
	// Port is the first of the ports the session has to itself, or 0 when
	// it has none.
	Port int
	// Messages gives the agent cicoria's MCP server, through which it can
	// send a message to another session, or ask it a question.
	Messages bool
	// Usage asks the agent to report how full its context is and how much
	// of its usage limits is used, where it can.
	Usage bool
	// Light says the terminal has a light background, for the chat cicoria
	// draws itself.
	Light bool
}

// mcpServer returns the command and arguments that start cicoria's MCP
// server for the session, or false when the agent is not to have it. The
// session, its key and the socket are arguments, not the environment, as
// Codex CLI does not hand the environment to the servers it starts.
func mcpServer(o LaunchOpts) (string, []string, bool) {
	if !o.Messages || o.Self == "" || o.Socket == "" || o.SessionID == "" {
		return "", nil, false
	}

	return o.Self, []string{"mcp", "-session", o.SessionID, "-key", o.Key, "-socket", o.Socket}, true
}

// mcpJSON returns the configuration of cicoria's MCP server as Claude Code
// and Copilot CLI read it, with extra fields in the server's entry.
func mcpJSON(command string, args []string, extra map[string]any) string {
	server := map[string]any{"command": command, "args": args} //nolint:goconst // a key of the MCP config
	maps.Copy(server, extra)
	b, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{mcpName: server}}) //nolint:errchkjson // strings only

	return string(b)
}

// mcpName is the name agents know cicoria's MCP server by.
const mcpName = "cicoria"

// The names of the agents cicoria knows, as the settings give them.
const (
	NameClaude  = "claude"
	NameCodex   = "codex"
	NameCopilot = "copilot"
	NameGrok    = "grok"
)

// hookTypeCommand is the type of a hook that runs a command.
const hookTypeCommand = "command"

// Hook events of Claude Code and Codex CLI, which share their names.
const (
	hookSessionStart      = "SessionStart"
	hookUserPromptSubmit  = "UserPromptSubmit"
	hookPreToolUse        = "PreToolUse"
	hookPostToolUse       = "PostToolUse"
	hookPermissionRequest = "PermissionRequest"
	hookNotification      = "Notification"
	hookMessageDisplay    = "MessageDisplay"
	hookStop              = "Stop"
	hookStopFailure       = "StopFailure"
	hookInterrupt         = "Interrupt"
)

// EnvPort tells the agent the first of the ports its session has to itself.
const EnvPort = "CICORIA_PORT"

// Update is what an adapter learned from one event.
type Update struct {
	// Status is the new status, when HasStatus is set.
	Status    Status
	HasStatus bool
	// TurnStarted says the agent took a message and begins to answer it.
	TurnStarted bool
	// Own says the agent started this turn by itself, such as when a subagent
	// reports back, and not for a message. An adapter that sets it leaves Text
	// empty.
	Own bool
	// Prompt is the agent's own name for the message a turn is for, when it
	// tells: the start and the end of one turn have the same.
	Prompt string
	// Text is the message a turn that starts is for, when the agent tells.
	Text string
	// Interrupted says the user stopped the turn before it had an answer.
	Interrupted bool
	// TurnEnded says the agent finished answering and waits for the next
	// message.
	TurnEnded bool
	// Background is how many subagents and workflows still run in the
	// background when the turn ends, when the agent tells: it goes on by
	// itself once they report back.
	Background int
	// Answer is what the agent said last in the turn that ended, if known.
	Answer string
	// Said is a piece of what the agent says as it works, in Markdown,
	// SaidID its own name for the message the piece is part of, and SaidN
	// the place of the piece in it, from 0.
	Said   string
	SaidID string
	SaidN  int
	// Failed says the turn ended on an error instead of an answer.
	Failed bool
	// Conversation is the agent's own name for the conversation it is in,
	// when it tells. An agent can start a new one in the same process.
	Conversation string
	// Lost says the conversation that was to continue cannot be: the next
	// start begins a new one.
	Lost bool
	// File is a file the agent just changed, if any.
	File string
	// Tool is what the agent is about to do, when it is about to use a
	// tool: what a question for permission is about.
	Tool Tool
	// Question is the agent's own words for what it asks, when it reports
	// that it needs input and tells why.
	Question string
	// Choice is the answer the user gave to a question, when the agent tells.
	Choice string
	// Usage is how full the context is and how much of the usage limits
	// is used, when the agent reports it.
	Usage *Usage
}

// Usage is how full an agent's context is and how much of its usage
// limits is used.
type Usage struct {
	// Context is the percent of the context window in use, and Window its
	// size in tokens.
	Context float64
	Window  int
	// Limits are the usage limits the agent reports, if any.
	Limits []Limit
	// Model and Effort are the model the agent uses and its effort level,
	// empty when not reported.
	Model, Effort string
}

// Limit is one usage limit: the percent used and when it resets.
type Limit struct {
	Label   string
	Percent float64
	Resets  time.Time
}

// Tool is one use of a tool: its name, and the detail that says what it does
// with it, such as the command it runs or the file it writes.
type Tool struct {
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
}

// toolDetails are the inputs that say best what a tool does, in the order
// they are looked for.
var toolDetails = []string{
	"command",
	"file_path",
	"notebook_path",
	"path",
	"url",
	"pattern",
	"query",
	"question",
	"prompt",
	"description",
}

// maxToolDetail bounds the detail of a tool: a command is shown whole, a
// file written is not.
const maxToolDetail = 2000

// toolOf describes the use of a tool from its name and its input, which is
// an object for most tools and a string for some.
func toolOf(name string, input json.RawMessage) Tool {
	t := Tool{Name: name}
	if name == "" {
		return t
	}

	var fields map[string]any
	if json.Unmarshal(input, &fields) == nil {
		for _, k := range toolDetails {
			if v, ok := fields[k].(string); ok && strings.TrimSpace(v) != "" {
				t.Detail = v
				break
			}
		}
	} else {
		var text string
		if json.Unmarshal(input, &text) == nil {
			t.Detail = text
		}
	}

	t.Detail = strings.TrimSpace(t.Detail)
	if r := []rune(t.Detail); len(r) > maxToolDetail {
		t.Detail = string(r[:maxToolDetail]) + "…"
	}

	return t
}

// Adapter knows one kind of agent.
type Adapter interface {
	// Name is how the agent is listed and referred to in saved sessions.
	Name() string
	// Command builds the process to run. Launching a session that ran before
	// continues its conversation when the agent supports that.
	Command(o LaunchOpts) *exec.Cmd
	// ReportsStatus says whether the agent reports its status through events.
	// When it does not, status is guessed from terminal activity.
	ReportsStatus() bool
	// ReportsReady says whether the agent reports that it has started and
	// waits for a message. When it does not, it is taken to be ready once
	// its screen goes quiet.
	ReportsReady() bool
	// ReportsAnswer says whether the agent tells what it said at the end of
	// a turn, which is what the question of another session is answered with.
	ReportsAnswer() bool
	// Mention returns the text to type at the agent's prompt to refer to a
	// file of the project.
	Mention(path string) string
	// MapEvent interprets an event the agent reported.
	MapEvent(ev ipc.Event) (Update, bool)
}

// Forker is an Adapter whose agent can start a new conversation from a copy
// of another: see LaunchOpts.Fork.
type Forker interface {
	Forks()
}

// baseCommand builds a command that runs in the project directory and knows
// which session it belongs to.
func baseCommand(o LaunchOpts, argv []string) *exec.Cmd {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = o.Dir

	// The keep-alive socket lets its holder be told to detach: it is cicoria's alone.
	env := slices.DeleteFunc(cmd.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "CICORIA_KEEP=") })

	cmd.Env = append(env,
		ipc.EnvSocket+"="+o.Socket,
		ipc.EnvSession+"="+o.SessionID,
		ipc.EnvKey+"="+o.Key,
		ipc.EnvSelf+"="+o.Self,
	)
	if o.Port != 0 {
		cmd.Env = append(cmd.Env, EnvPort+"="+strconv.Itoa(o.Port))
	}

	return cmd
}
