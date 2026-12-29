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
	"reflect"
	"slices"
	"testing"

	"github.com/henomis/cicoria/internal/ipc"
)

func TestACPMapEvent(t *testing.T) {
	tool := Tool{Name: "run", Detail: "ls"}
	tests := []struct {
		event ACPEvent
		want  Update
	}{
		{ACPEvent{Event: ACPReady}, Update{Status: Idle, HasStatus: true}},
		{ACPEvent{Event: ACPTurn, Text: "hi", Conversation: "c"}, Update{Status: Working, HasStatus: true, TurnStarted: true, Text: "hi", Conversation: "c"}},
		{ACPEvent{Event: ACPWork, Tool: tool}, Update{Status: Working, HasStatus: true, Tool: tool}},
		{ACPEvent{Event: ACPWork, Choice: "Yes"}, Update{Status: Working, HasStatus: true, Choice: "Yes"}},
		// A file changed says nothing of the status.
		{ACPEvent{Event: ACPFile, File: "/p/a"}, Update{File: "/p/a"}},
		{ACPEvent{Event: ACPAsk, Text: "ls", Tool: tool}, Update{Status: NeedsInput, HasStatus: true, Tool: tool, Question: "ls"}},
		{ACPEvent{Event: ACPEnd, Text: "Done."}, Update{Status: Idle, HasStatus: true, TurnEnded: true, Answer: "Done."}},
		{ACPEvent{Event: ACPCancelled}, Update{Status: Idle, HasStatus: true, Interrupted: true}},
		{ACPEvent{Event: ACPFailed}, Update{Status: Idle, HasStatus: true, Failed: true}},
		{ACPEvent{Event: ACPGone, Text: "ended", Failed: true}, Update{Status: NeedsInput, HasStatus: true, Question: "ended", Failed: true}},
		{ACPEvent{Event: ACPGone, Text: "ended", Lost: true}, Update{Status: NeedsInput, HasStatus: true, Question: "ended", Lost: true}},
		{ACPEvent{Event: ACPUsage, Used: 50, Size: 200}, Update{Usage: &Usage{Context: 25, Window: 200}}},
	}

	a := NewACP("acme", []string{"acme-acp"})

	for _, tt := range tests {
		payload, err := json.Marshal(tt.event)
		if err != nil {
			t.Fatal(err)
		}

		if got, ok := a.MapEvent(ipc.Event{Payload: payload}); !ok || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("MapEvent(%s) = %+v, %v; want %+v", payload, got, ok, tt.want)
		}
	}

	// What another agent's hook would say is not an event of the bridge.
	for _, payload := range []string{`{"hook_event_name":"Stop"}`, `{"acp":"other"}`, `{"acp":"usage","used":5}`, `garbage`} {
		if got, ok := a.MapEvent(ipc.Event{Payload: json.RawMessage(payload)}); ok {
			t.Errorf("MapEvent(%s) = %+v", payload, got)
		}
	}
}

func TestACPCommand(t *testing.T) {
	cmd := NewACP("acme", []string{"acme-acp", "-v"}).Command(LaunchOpts{Self: "/bin/cicoria", SessionID: "abc", Dir: "/p"})
	if want := []string{"/bin/cicoria", "acp", "--", "acme-acp", "-v"}; !slices.Equal(cmd.Args, want) || cmd.Dir != "/p" {
		t.Errorf("args = %v in %s, want %v", cmd.Args, cmd.Dir, want)
	}

	if !slices.Contains(cmd.Env, "CICORIA_SESSION=abc") {
		t.Error("the session is not in the environment")
	}

	cmd = NewACP("acme", []string{"acme-acp"}).Command(LaunchOpts{
		Self: "/bin/cicoria", SessionID: "abc", Key: "k", Socket: "/s", Resume: "conv", Usage: true, Light: true, Messages: true,
	})

	want := []string{
		"/bin/cicoria", "acp", "-resume", "conv", "-usage", "-light", "-mcp",
		`{"args":["mcp","-session","abc","-key","k","-socket","/s"],"command":"/bin/cicoria","env":[],"name":"cicoria"}`,
		"--", "acme-acp",
	}
	if !slices.Equal(cmd.Args, want) {
		t.Errorf("args = %q, want %q", cmd.Args, want)
	}
}
