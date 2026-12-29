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

	"github.com/henomis/cicoria/internal/ipc"
)

// ACP runs an agent that speaks the Agent Client Protocol. Such an agent
// draws nothing: "cicoria acp" runs in the pane, starts the agent, draws the
// chat and reports what the agent does.
type ACP struct {
	name string
	argv []string
}

// NewACP returns an adapter for the ACP agent argv starts.
func NewACP(name string, argv []string) *ACP { return &ACP{name: name, argv: argv} }

// Name implements Adapter.
func (a *ACP) Name() string { return a.name }

// Command implements Adapter.
func (a *ACP) Command(o LaunchOpts) *exec.Cmd {
	argv := []string{o.Self, "acp"} //nolint:goconst // the subcommand
	if o.Resume != "" {
		argv = append(argv, "-resume", o.Resume)
	}

	if o.Usage {
		argv = append(argv, "-usage")
	}

	if o.Light {
		argv = append(argv, "-light")
	}

	if command, args, ok := mcpServer(o); ok {
		// As the protocol writes a server.
		//nolint:errchkjson,goconst // strings only; keys of the protocol
		b, _ := json.Marshal(map[string]any{"name": mcpName, "command": command, "args": args, "env": []string{}})
		argv = append(argv, "-mcp", string(b))
	}

	return baseCommand(o, append(append(argv, "--"), a.argv...))
}

// ReportsStatus implements Adapter.
func (a *ACP) ReportsStatus() bool { return true }

// ReportsReady implements Adapter.
func (a *ACP) ReportsReady() bool { return true }

// ReportsAnswer implements Adapter.
func (a *ACP) ReportsAnswer() bool { return true }

// Mention implements Adapter.
func (a *ACP) Mention(path string) string { return path + " " }

// ACPSubmit is the key cicoria types to send what it pasted in the chat. It
// is not enter, which would answer a question that opened in the meantime.
const ACPSubmit = "\n"

// ACPAnswer is the key cicoria types, ctrl+y, to take the choice under the
// cursor of the chat. Enter waits there while the user is typing.
const ACPAnswer = "\x19"

// What an ACPEvent can tell.
const (
	// ACPReady says the agent waits for a message.
	ACPReady = "ready"
	// ACPTurn says a turn starts for the message Text.
	ACPTurn = "turn"
	// ACPWork says the agent works, with Tool when it uses one.
	ACPWork = "work"
	// ACPFile says File was changed.
	ACPFile = "file"
	// ACPAsk says the agent asks Text, to use Tool.
	ACPAsk = "ask"
	// ACPEnd says the turn ended with the answer Text.
	ACPEnd = "end"
	// ACPCancelled says the user stopped the turn.
	ACPCancelled = "cancelled"
	// ACPFailed says the turn ended with no answer.
	ACPFailed = "failed"
	// ACPSaid says Text is a message of the agent, or a part of one, as it
	// comes during the turn.
	ACPSaid = "said"
	// ACPGone says the agent is no longer there, and Text why. Failed says
	// it was in a turn, and Lost that it ended as it opened the conversation
	// to continue.
	ACPGone = "gone"
	// ACPUsage says Used of the Size tokens of the context are in use.
	ACPUsage = "usage"
)

// ACPEvent is what "cicoria acp" reports to cicoria.
type ACPEvent struct {
	Event        string `json:"acp"`
	Conversation string `json:"conversation,omitempty"`
	Text         string `json:"text,omitempty"`
	Tool         Tool   `json:"tool,omitzero"`
	File         string `json:"file,omitempty"`
	Failed       bool   `json:"failed,omitempty"`
	Lost         bool   `json:"lost,omitempty"`
	// Choice is the answer the user gave to the question that closed.
	Choice string `json:"choice,omitempty"`
	Used   int64  `json:"used,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// MapEvent implements Adapter.
func (a *ACP) MapEvent(ev ipc.Event) (Update, bool) {
	var e ACPEvent
	if err := json.Unmarshal(ev.Payload, &e); err != nil {
		return Update{}, false
	}

	u := Update{HasStatus: true, Conversation: e.Conversation, Choice: e.Choice}

	switch e.Event {
	case ACPReady:
		u.Status = Idle
	case ACPTurn:
		u.Status, u.TurnStarted, u.Text = Working, true, e.Text
	case ACPWork:
		u.Status, u.Tool = Working, e.Tool
	case ACPFile:
		// It can come while another tool waits for an answer, or after the
		// turn: it says nothing of the status.
		u.HasStatus, u.File = false, e.File
	case ACPSaid:
		// The turn may be over by the time it comes: it says nothing of the
		// status.
		u.HasStatus, u.Said = false, e.Text
	case ACPAsk:
		u.Status, u.Tool, u.Question = NeedsInput, e.Tool, e.Text
	case ACPEnd:
		u.Status, u.TurnEnded, u.Answer = Idle, true, e.Text
	case ACPCancelled:
		u.Status, u.Interrupted = Idle, true
	case ACPFailed:
		u.Status, u.Failed = Idle, true
	case ACPGone:
		// Not idle, or a queued message would be sent to no one.
		u.Status, u.Question, u.Failed, u.Lost = NeedsInput, e.Text, e.Failed, e.Lost
	case ACPUsage:
		if e.Size <= 0 {
			return Update{}, false
		}

		u.HasStatus = false
		u.Usage = &Usage{Context: float64(max(e.Used, 0)) / float64(e.Size) * 100, Window: int(e.Size)} //nolint:mnd // %
	default:
		return Update{}, false
	}

	return u, true
}
