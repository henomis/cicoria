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

package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	sdk "github.com/coder/acp-go-sdk"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/term"
)

// TestMain runs the test binary again as "cicoria acp" and as the agent.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "acp":
			if err := Serve(os.Args[2:], "test"); err != nil {
				fmt.Println(err)
				os.Exit(1)
			}

			os.Exit(0)
		case "fake-agent":
			fakeAgent(os.Args[2:])
			os.Exit(0)
		}
	}

	os.Exit(m.Run())
}

// fake is an ACP agent that does what the message says. The methods it does
// not have are those of the nil sdk.Agent: the chat never calls them.
type fake struct {
	sdk.Agent

	conn    *sdk.AgentSideConnection
	version sdk.ProtocolVersion
	// caps is what it can do, and dies says it ends as it loads.
	caps sdk.AgentCapabilities
	dies bool
	// loadHangs and newHangs say it never answers, and newDies that it ends.
	loadHangs, newHangs, newDies bool
	// servers are the MCP servers of the session.
	servers []sdk.McpServer
	// stubborn agents stay when their input ends.
	stubborn bool
}

func fakeAgent(args []string) {
	f := &fake{version: 1}

	if len(args) > 0 {
		switch args[0] {
		case "loads", "load-dies", "load-hangs", "all-hangs", "new-dies":
			f.caps.LoadSession = true
			f.dies = args[0] == "load-dies"
			f.newHangs = args[0] == "all-hangs"
			f.loadHangs = f.newHangs || args[0] == "load-hangs"
			f.newDies = args[0] == "new-dies"
		case "resumes":
			f.caps.SessionCapabilities.Resume = &sdk.SessionResumeCapabilities{}
		case "old":
			f.version = 7
		case "dies":
			fmt.Fprintln(os.Stderr, strings.Repeat("x", maxTail)+"\x1b[2Jno key is set: "+os.Getenv(ipc.EnvKey))
			os.Exit(3)
		case "stubborn":
			// It ends neither with its input nor when told to, and what it
			// started does not either.
			child := exec.Command("sh", "-c", `trap "" TERM HUP; while :; do sleep 0.1; done`)
			_ = child.Start()

			_ = os.WriteFile(args[1], fmt.Appendf(nil, "%d %d", os.Getpid(), child.Process.Pid), 0o600)

			signal.Ignore(syscall.SIGTERM, syscall.SIGHUP)

			f.stubborn = true
		}
	}

	f.conn = sdk.NewAgentSideConnection(f, os.Stdout, os.Stdin)
	<-f.conn.Done()

	if f.stubborn {
		time.Sleep(time.Minute)
	}
}

func (f *fake) Initialize(_ context.Context, r sdk.InitializeRequest) (sdk.InitializeResponse, error) {
	if r.ClientInfo == nil || r.ClientInfo.Name != "cicoria" || r.ClientCapabilities.Terminal || r.ClientCapabilities.Fs.ReadTextFile {
		return sdk.InitializeResponse{}, sdk.NewInvalidParams("bad client")
	}

	return sdk.InitializeResponse{ProtocolVersion: f.version, AgentCapabilities: f.caps, AuthMethods: []sdk.AuthMethod{}}, nil
}

func (f *fake) NewSession(_ context.Context, r sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	if !filepath.IsAbs(r.Cwd) {
		return sdk.NewSessionResponse{}, sdk.NewInvalidParams("bad cwd")
	}

	if f.newDies {
		os.Exit(5)
	}

	if f.newHangs {
		select {}
	}

	f.servers = r.McpServers
	if len(r.McpServers) > 0 && r.McpServers[0].Stdio.Command == "refused" {
		return sdk.NewSessionResponse{}, sdk.NewInvalidParams("the server refused does not start")
	}

	return sdk.NewSessionResponse{SessionId: "conv"}, nil
}

// LoadSession replays a turn that edited a file and one that was stopped.
func (f *fake) LoadSession(ctx context.Context, r sdk.LoadSessionRequest) (sdk.LoadSessionResponse, error) {
	if f.dies {
		os.Exit(5)
	}

	if f.loadHangs {
		select {}
	}

	say := func(u sdk.SessionUpdate) {
		_ = f.conn.SessionUpdate(ctx, sdk.SessionNotification{SessionId: r.SessionId, Update: u})
	}
	say(sdk.UpdateUserMessageText("old "))
	say(sdk.UpdateUserMessageText("question"))
	say(sdk.StartToolCall("e", "Edit old.txt", sdk.WithStartKind(sdk.ToolKindEdit), sdk.WithStartStatus(sdk.ToolCallStatusCompleted),
		sdk.WithStartLocations([]sdk.ToolCallLocation{{Path: "/p/old.txt"}})))
	say(sdk.UpdateAgentMessageText("old answer"))
	say(sdk.SessionUpdate{UsageUpdate: &sdk.SessionUsageUpdate{Used: 1, Size: 2}})
	say(sdk.UpdateUserMessageText("second question"))
	say(sdk.StartToolCall("e", "Edit more.txt"))

	if r.SessionId != "conv" {
		return sdk.LoadSessionResponse{}, sdk.NewInvalidParams("no such session")
	}

	f.servers = r.McpServers

	return sdk.LoadSessionResponse{}, nil
}

func (f *fake) ResumeSession(_ context.Context, r sdk.ResumeSessionRequest) (sdk.ResumeSessionResponse, error) {
	f.servers = r.McpServers
	return sdk.ResumeSessionResponse{}, nil
}

func (f *fake) Cancel(context.Context, sdk.CancelNotification) error { return nil }

func (f *fake) Prompt(ctx context.Context, p sdk.PromptRequest) (sdk.PromptResponse, error) {
	say := func(u sdk.SessionUpdate) {
		_ = f.conn.SessionUpdate(context.WithoutCancel(ctx), sdk.SessionNotification{SessionId: "conv", Update: u})
	}
	end := func(r sdk.StopReason) (sdk.PromptResponse, error) { return sdk.PromptResponse{StopReason: r}, nil }
	text := p.Prompt[0].Text.Text

	switch cmd, arg, _ := strings.Cut(text, " "); cmd {
	case "wait":
		say(sdk.StartToolCall("w", "Wait"))
		<-ctx.Done()

		return end(sdk.StopReasonCancelled)
	case "stop":
		return end(sdk.StopReason(arg))
	case "error":
		return sdk.PromptResponse{}, sdk.NewRequestError(-32603, "the model is away", "try \x1b]0;evil\alater with "+os.Getenv(ipc.EnvKey))
	case "die":
		say(sdk.UpdateAgentMessageText("bye"))
		fmt.Fprintln(os.Stderr, "out of memory")
		os.Exit(4)
	case "many":
		n, _ := strconv.Atoi(arg)
		for i := range n {
			say(sdk.UpdateAgentMessageText(fmt.Sprintf("line %d\n", i+1)))
		}
	case "usage":
		say(sdk.SessionUpdate{UsageUpdate: &sdk.SessionUsageUpdate{Used: 42, Size: 1000}})
	case "servers":
		b, _ := json.Marshal(f.servers) //nolint:errchkjson // it was read from JSON
		say(sdk.UpdateAgentMessageText(string(b)))
	case "one":
		// Its text looks like the menu of another question.
		say(sdk.UpdateAgentMessageText("Continue?\n1. Yes\n2. No"))

		r, err := f.conn.RequestPermission(ctx, sdk.RequestPermissionRequest{
			SessionId: "conv", ToolCall: sdk.ToolCallUpdate{ToolCallId: "o", Title: sdk.PatchSet(strings.ReplaceAll(arg, "<esc>", "\x1b"))},
			Options: []sdk.PermissionOption{{OptionId: "once", Name: "Allow \x1b]0;and more", Kind: sdk.PermissionOptionKindAllowOnce}},
		})
		say(sdk.UpdateAgentMessageText(fmt.Sprintf("answer: %v %v", r.Outcome.Cancelled != nil, err)))
	case "late":
		go func() {
			time.Sleep(200 * time.Millisecond)
			say(sdk.StartToolCall("l", "Edit late.txt", sdk.WithStartKind(sdk.ToolKindEdit), sdk.WithStartStatus(sdk.ToolCallStatusCompleted),
				sdk.WithStartLocations([]sdk.ToolCallLocation{{Path: "/p/late.txt"}})))
		}()
	case "mcp":
		// What it is given comes before the question.
		say(sdk.StartToolCall("q", "cicoria__ask_session", sdk.WithStartName("cicoria__ask_session"),
			sdk.WithStartRawInput(map[string]any{"session": "api", "message": "is it\ndone?", "urgent": true})))

		r, _ := f.conn.RequestPermission(ctx, sdk.RequestPermissionRequest{
			SessionId: "conv", ToolCall: sdk.ToolCallUpdate{ToolCallId: "q"},
			Options: []sdk.PermissionOption{{OptionId: "yes", Name: "Allow", Kind: sdk.PermissionOptionKindAllowOnce}},
		})
		say(sdk.UpdateAgentMessageText(fmt.Sprint("allowed: ", r.Outcome.Selected != nil)))
	case "diff":
		content := []sdk.ToolCallContent{sdk.ToolDiffContent("/p/a.txt", "same\nnew line\nend\n", "same\nold line\nend\n")}
		say(sdk.StartToolCall("d", "Edit /p/a.txt", sdk.WithStartKind(sdk.ToolKindEdit), sdk.WithStartContent(content)))

		if arg == "ask" {
			_, _ = f.conn.RequestPermission(ctx, sdk.RequestPermissionRequest{
				SessionId: "conv", ToolCall: sdk.ToolCallUpdate{ToolCallId: "d"},
				Options: []sdk.PermissionOption{{OptionId: "yes", Name: "Allow", Kind: sdk.PermissionOptionKindAllowOnce}},
			})
		}

		say(sdk.UpdateToolCall("d", sdk.WithUpdateStatus(sdk.ToolCallStatusCompleted)))
	case "md":
		say(sdk.UpdateAgentMessageText("# Title\n\nsome **bold** and &#27;[31mred\nsecond line\n\n- one item that is too long for one row of the pane\n"))
	case "nofs":
		_, err := f.conn.ReadTextFile(ctx, sdk.ReadTextFileRequest{SessionId: "conv", Path: "/etc/hosts"})
		say(sdk.UpdateAgentMessageText(fmt.Sprint(err)))
	case "edit":
		say(sdk.UpdateAgentThoughtText("a \x1b[31mthought"))
		say(sdk.UpdateAgentMessageText("I will edit."))
		say(sdk.StartToolCall("e", "Edit a.txt", sdk.WithStartName("edit_file"), sdk.WithStartKind(sdk.ToolKindEdit),
			sdk.WithStartStatus(sdk.ToolCallStatusPending), sdk.WithStartLocations([]sdk.ToolCallLocation{{Path: "/p/a.txt"}})))
		// Only the status: the rest stays as it was.
		say(sdk.UpdateToolCall("e", sdk.WithUpdateStatus(sdk.ToolCallStatusInProgress)))
		say(sdk.UpdateToolCall("e", sdk.WithUpdateStatus(sdk.ToolCallStatusCompleted)))
		say(sdk.StartToolCall("r", "Read b.txt", sdk.WithStartKind(sdk.ToolKindRead), sdk.WithStartStatus(sdk.ToolCallStatusFailed),
			sdk.WithStartLocations([]sdk.ToolCallLocation{{Path: "/p/b.txt"}})))
		say(sdk.UpdateAgentMessageText("All "))
		say(sdk.UpdateAgentMessageText("done."))
		say(sdk.UpdateAgentThoughtText("over"))
	case "ask", "both":
		title := arg
		ask := func(id string) string {
			r, err := f.conn.RequestPermission(context.WithoutCancel(ctx), sdk.RequestPermissionRequest{
				SessionId: "conv",
				ToolCall:  sdk.ToolCallUpdate{ToolCallId: sdk.ToolCallId(id), Title: sdk.PatchSet(id + " " + title)},
				Options: []sdk.PermissionOption{
					{OptionId: "once", Name: "Allow once", Kind: sdk.PermissionOptionKindAllowOnce},
					{OptionId: "always", Name: "Always allow in this session: run any command, whatever\n it is", Kind: sdk.PermissionOptionKindAllowAlways},
					{OptionId: "no", Name: "Reject", Kind: sdk.PermissionOptionKindRejectOnce},
				},
			})

			switch {
			case err != nil:
				return err.Error()
			case r.Outcome.Selected != nil:
				return string(r.Outcome.Selected.OptionId)
			}

			return "cancelled"
		}

		if cmd == "ask" {
			say(sdk.UpdateAgentMessageText("answer: " + ask("t1")))
			break
		}

		other := make(chan string)
		go func() { other <- ask("t2") }()

		first := ask("t1")
		say(sdk.UpdateAgentMessageText("answers: " + first + " " + <-other))

		if ctx.Err() != nil {
			return end(sdk.StopReasonCancelled)
		}
	default:
		say(sdk.UpdateAgentMessageText(fmt.Sprintf("got %q", text)))
	}

	return end(sdk.StopReasonEndTurn)
}

const testKey = "SECRETKEY"

// pane is a chat in a terminal, and what it reports.
type pane struct {
	t   *testing.T
	tm  *term.Terminal
	srv *ipc.Server
}

func open(t *testing.T, width, height int, agentArgs ...string) *pane {
	t.Helper()
	return openWith(t, width, height, nil, agentArgs...)
}

// openWith is open with flags for cicoria acp.
func openWith(t *testing.T, width, height int, flags []string, agentArgs ...string) *pane {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	srv, err := ipc.Listen()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = srv.Close() })

	if agentArgs == nil {
		agentArgs = []string{os.Args[0], "fake-agent"}
	}

	cmd := exec.Command(os.Args[0], slices.Concat([]string{"acp"}, flags, []string{"--"}, agentArgs)...)

	cmd.Env = append(os.Environ(), "CICORIA_SOCK="+srv.Path(), "CICORIA_SESSION=s", "CICORIA_KEY="+testKey)

	tm, err := term.Start(cmd, width, height)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tm.Close() })

	return &pane{t, tm, srv}
}

// ready waits until a message can be written.
func (p *pane) ready() {
	p.t.Helper()
	p.next(agent.ACPReady)
	p.see("enter sends")
}

// next returns the next event, which must be of the given kind. What the
// agent says as it works is passed over unless it is asked for.
func (p *pane) next(kind string) agent.ACPEvent {
	p.t.Helper()

	select {
	case ev := <-p.srv.Events():
		var e agent.ACPEvent
		if err := json.Unmarshal(ev.Payload, &e); err != nil || ev.Session != "s" || ev.Key != testKey {
			p.t.Fatalf("event %+v: %v", ev, err)
		}

		if e.Event == agent.ACPSaid && kind != agent.ACPSaid {
			return p.next(kind)
		}

		if e.Event != kind {
			p.t.Fatalf("event %+v, want %q; screen:\n%s", e, kind, p.tm.String())
		}

		return e
	case <-time.After(10 * time.Second):
		p.t.Fatalf("no event %q; screen:\n%s", kind, p.tm.String())
	}

	return agent.ACPEvent{}
}

// see waits until the screen shows every one of wants.
func (p *pane) see(wants ...string) {
	p.t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for _, want := range wants {
		for !strings.Contains(p.tm.String(), want) {
			if time.Now().After(deadline) {
				p.t.Fatalf("the screen never showed %q:\n%s", want, p.tm.String())
			}

			time.Sleep(10 * time.Millisecond)
		}
	}
}

func (p *pane) key(code rune) { p.tm.SendKey(uv.Key{Code: code}) }

// send gives a message as cicoria does: a paste, then its own enter.
func (p *pane) send(text string) {
	p.t.Helper()
	p.tm.Paste(text)
	time.Sleep(50 * time.Millisecond)
	p.tm.Type(agent.ACPSubmit)

	if e := p.next(agent.ACPTurn); e.Text != text || e.Conversation != "conv" {
		p.t.Fatalf("turn = %+v, want %q", e, text)
	}
}

func TestTurn(t *testing.T) {
	p := open(t, 60, 20)
	p.ready()

	// Nothing to send starts no turn, and cicoria is told.
	p.tm.Type(agent.ACPSubmit)
	p.next(agent.ACPReady)

	// Several lines are one message.
	p.send("one\n\ttwo")

	if e := p.next(agent.ACPSaid); e.Text != `got "one\n\ttwo"` {
		t.Errorf("said %q", e.Text)
	}

	if e := p.next(agent.ACPEnd); e.Text != `got "one\n\ttwo"` {
		t.Errorf("answer = %q", e.Text)
	}

	// Checked now: the next turn can scroll it off the 20 rows.
	p.see("› one")

	p.send("edit")

	if e := p.next(agent.ACPWork); e.Tool != (agent.Tool{Name: "edit_file", Detail: "Edit a.txt\npath: /p/a.txt"}) {
		t.Errorf("tool = %+v", e.Tool)
	}

	if e := p.next(agent.ACPFile); e.File != "/p/a.txt" {
		t.Errorf("file = %+v", e)
	}

	// A file that was read is not reported.
	p.next(agent.ACPWork)

	// The answer is the last message, without the thoughts.
	if e := p.next(agent.ACPEnd); e.Text != "All done." {
		t.Errorf("answer = %q", e.Text)
	}

	p.see("a thought", "I will edit.", "✓ Edit a.txt", "✕ Read b.txt · failed", "All done.", "enter sends")

	// What cicoria does not offer is refused, and the agent goes on.
	p.send("nofs")

	if e := p.next(agent.ACPEnd); !strings.Contains(e.Text, "Method not found") {
		t.Errorf("answer = %q", e.Text)
	}
}

func TestFailedTurns(t *testing.T) {
	p := open(t, 70, 40)
	p.ready()

	for message, want := range map[string]string{
		"stop refusal":           "refused",
		"stop max_tokens":        "limit of tokens",
		"stop max_turn_requests": "limit of requests",
		"error":                  "the model is away: try",
	} {
		p.send(message)
		p.next(agent.ACPFailed)
		p.see(want, "enter sends")

		if strings.Contains(p.tm.String(), testKey) {
			t.Errorf("the key shows:\n%s", p.tm.String())
		}
	}

	// The chat goes on.
	p.send("hi")
	p.next(agent.ACPEnd)
}

func TestCancel(t *testing.T) {
	p := open(t, 60, 20)
	p.ready()
	p.send("wait")
	p.next(agent.ACPWork)
	p.see("● Wait", "esc stops the agent")

	// A second message waits.
	p.tm.Paste("later")
	p.see("later")
	p.key(uv.KeyEnter)
	p.see("the agent is working: esc stops it", "› later")

	p.key(uv.KeyEscape)
	p.next(agent.ACPCancelled)
	p.see("✕ Wait · not finished", "Stopped.", "› later")

	// Every open question is answered.
	p.key(uv.KeyEnter)
	p.next(agent.ACPTurn)
	p.next(agent.ACPEnd)
	p.send("both x")
	p.next(agent.ACPWork)
	p.next(agent.ACPAsk)
	p.see("❯ 1. Allow once")
	p.tm.SendKey(uv.Key{Code: 'c', Mod: uv.ModCtrl})
	p.next(agent.ACPWork)

	// The other question may come only now: it is a tool, never a question.
	for {
		ev := <-p.srv.Events()
		if strings.Contains(string(ev.Payload), `"acp":"cancelled"`) {
			break
		}

		if e := string(ev.Payload); !strings.Contains(e, `"acp":"work"`) && !strings.Contains(e, `"acp":"said"`) {
			t.Fatalf("event %s", ev.Payload)
		}
	}

	p.see("answers: cancelled cancelled")
}

func TestPermissionMenu(t *testing.T) {
	const command = "rm -rf build && echo a command that is far too long for one row of a narrow pane"

	p := open(t, 34, 12)
	p.ready()
	p.send("ask " + command)
	p.next(agent.ACPWork)

	if e := p.next(agent.ACPAsk); e.Text != "t1 "+command {
		t.Errorf("question = %q", e.Text)
	}

	p.see("❯ 1. Allow once", "3. Reject")

	menu, ok := agent.ReadMenu(p.tm.String())
	if !ok || menu.Selected != 0 || len(menu.Choices) != 4 || menu.Choices[3] != "Cancel" || menu.Choices[0] != "Allow once" ||
		!strings.HasPrefix(menu.Choices[1], "Always allow in this") || !strings.HasSuffix(menu.Choices[1], "…") ||
		menu.Choices[2] != "Reject" || !strings.HasPrefix(menu.Prompt, "Allow? t1 rm -rf") {
		t.Fatalf("menu = %+v, %v:\n%s", menu, ok, p.tm.String())
	}

	// It does not fit, says so, and can be read above.
	p.see("… cut: scroll up to read it")
	time.Sleep(200 * time.Millisecond) // it is printed after the view
	p.tm.Scroll(5)

	if all := strings.Join(strings.Fields(p.tm.Render()), " "); !strings.Contains(all, "narrow pane") {
		t.Errorf("the command is cut:\n%s", all)
	}

	p.tm.Scroll(-5)

	// A paste picks nothing, nor does the enter cicoria sends after it.
	p.tm.Paste("1\n3")
	p.see("answer first")
	p.tm.Type(agent.ACPSubmit)
	time.Sleep(100 * time.Millisecond)
	p.see("answer first")

	if menu, ok = agent.ReadMenu(p.tm.String()); !ok || menu.Selected != 0 {
		t.Fatalf("after a paste: %+v, %v:\n%s", menu, ok, p.tm.String())
	}

	p.key(uv.KeyDown)
	p.see("❯ 2.")
	p.key(uv.KeyEnter)
	p.next(agent.ACPWork)

	if e := p.next(agent.ACPEnd); e.Text != "answer: always" {
		t.Errorf("answer = %q", e.Text)
	}

	// Two at once come one after the other.
	p.tm.SendKey(uv.Key{Code: 'c', Mod: uv.ModCtrl}) // the paste
	p.send("both x")

	var got []string
	for len(got) < 2 {
		ev := <-p.srv.Events()

		var e agent.ACPEvent

		_ = json.Unmarshal(ev.Payload, &e)

		if e.Event == agent.ACPAsk {
			got = append(got, e.Text)
			p.see("Allow? " + e.Text)
			p.tm.SendKey(uv.Key{Code: '3', Text: "3"})
		}
	}

	p.see("answers: no no")

	if slices.Sort(got); !slices.Equal(got, []string{"t1 x", "t2 x"}) {
		t.Errorf("questions = %q", got)
	}
}

// TestLongAnswer checks that a burst of text reaches the scrollback whole, in
// order, and without the view between its lines.
func TestLongAnswer(t *testing.T) {
	p := open(t, 40, 12)
	p.ready()
	p.send("many 9000")
	p.next(agent.ACPEnd)
	p.see("line 9000", "enter sends")

	var lines []string

	for back := 9100; back >= 0; back -= 12 {
		p.tm.Scroll(1 << 20)
		p.tm.Scroll(-(p.tm.Scrolled() - back))

		if p.tm.Scrolled() == back {
			for _, l := range p.tm.Snapshot() {
				if text := strings.TrimSpace(l.String()); strings.HasPrefix(text, "line ") || strings.Contains(text, "working") {
					lines = append(lines, text)
				}
			}
		}
	}

	// The last ones are those on the screen.
	if len(lines) < 8990 {
		t.Fatalf("only %d lines", len(lines))
	}

	for i, l := range lines {
		if l != "line "+strconv.Itoa(i+1) {
			t.Fatalf("line %d is %q", i+1, l)
		}
	}
}

func TestAgentGone(t *testing.T) {
	for name, tt := range map[string]struct {
		args   []string
		wants  []string
		prompt string
	}{
		"missing":   {args: []string{"no-such-agent"}, wants: []string{"did not start", "no-such-agent"}},
		"dies":      {args: []string{os.Args[0], "fake-agent", "dies"}, wants: []string{"exit status 3", "no key is set"}},
		"version":   {args: []string{os.Args[0], "fake-agent", "old"}, wants: []string{"version 7"}},
		"in a turn": {prompt: "die", wants: []string{"bye", "exit status 4", "out of memory"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := open(t, 100, 40, tt.args...)

			if tt.prompt != "" {
				p.ready()
				p.send(tt.prompt)
			}

			if e := p.next(agent.ACPGone); e.Text == "" || e.Failed != (tt.prompt != "") {
				t.Errorf("event = %+v", e)
			}

			p.see(append(tt.wants, "ctrl+c closes the chat")...)

			if strings.Contains(p.tm.String(), testKey) {
				t.Errorf("the key shows:\n%s", p.tm.String())
			}

			// It stays to be read, until the user closes it.
			p.key(uv.KeyEnter)

			select {
			case <-p.tm.Done():
				t.Fatal("the chat closed by itself")
			case <-time.After(100 * time.Millisecond):
			}

			p.tm.SendKey(uv.Key{Code: 'c', Mod: uv.ModCtrl})

			select {
			case <-p.tm.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("ctrl+c did not close the chat")
			}
		})
	}
}

// TestNoOrphans closes a chat whose agent, and what it started, do not end
// when asked.
func TestNoOrphans(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pids")
	p := open(t, 60, 20, os.Args[0], "fake-agent", "stubborn", path)
	p.ready()

	_ = p.tm.Close()

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range strings.Fields(string(b)) {
		pid, _ := strconv.Atoi(f)

		for deadline := time.Now().Add(2 * time.Second); running(pid); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("process %d still runs", pid)
			}
		}
	}
}

// running reports whether pid runs. One that ended and that nobody has
// waited for yet does not.
func running(pid int) bool {
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

func TestClean(t *testing.T) {
	if got := clean("a\x1b[31mb\x1b]0;t\ac\r\nd\te\x00\u202ef"); got != "abc\nd    ef" {
		t.Errorf("clean = %q", got)
	}

	// A part of a command in an escape sequence shows.
	if got := oneLine("ls \x1b]0; ;\n rm -rf ~\a\u202e"); got != "ls ]0; ; rm -rf ~" {
		t.Errorf("oneLine = %q", got)
	}
}

// TestQuestionWhole shows all of a command to approve, what it hides too,
// over a menu that the text of the agent cannot pass for.
func TestQuestionWhole(t *testing.T) {
	const command = "ls <esc>]0; ; rm -rf ~ && echo a command that is too long for one row of this pane"

	p := open(t, 50, 24)
	p.ready()
	p.send("one " + command)
	p.next(agent.ACPWork)

	const want = "ls ]0; ; rm -rf ~ && echo a command that is too long for one row of this pane"
	if e := p.next(agent.ACPAsk); e.Text != want {
		t.Errorf("question = %q", e.Text)
	}

	p.see("❯ 1. Allow ]0;and more", "2. Cancel")

	screen := p.tm.String()
	if !strings.Contains(strings.Join(strings.Fields(screen), " "), want+" Allow? ls ]0; ; rm") || strings.Contains(screen, "cut:") {
		t.Errorf("the command is not whole:\n%s", screen)
	}

	menu, ok := agent.ReadMenu(screen)
	if !ok || !slices.Equal(menu.Choices, []string{"Allow ]0;and more", "Cancel"}) || !strings.HasPrefix(menu.Prompt, "Allow? ls") {
		t.Errorf("menu = %+v, %v", menu, ok)
	}

	p.key(uv.KeyDown)
	p.key(uv.KeyEnter)
	p.next(agent.ACPWork)

	if e := p.next(agent.ACPEnd); e.Text != "answer: true <nil>" {
		t.Errorf("answer = %q", e.Text)
	}
}

// TestResume continues a conversation in the way the agent offers. What it
// replays is on the screen, and is not news for cicoria.
func TestResume(t *testing.T) {
	const server = `{"name":"cicoria","command":"/bin/cicoria","args":["mcp","-key","k"],"env":[]}`

	for name, tt := range map[string]struct {
		mode, id string
		wants    []string
		not      string
	}{
		"load":        {"loads", "conv", []string{"› old question", "✓ Edit old.txt", "old answer", "› second question", "✕ Edit more.txt · not finished"}, "could not"},
		"load fails":  {"loads", "gone", []string{"could not be continued: Invalid params: ", "no such session", "A new one starts."}, "restart"},
		"resume":      {"resumes", "conv", nil, "could not"},
		"unsupported": {"none", "conv", []string{"could not be continued: the agent does not support it. A new one starts."}, "restart"},
	} {
		t.Run(name, func(t *testing.T) {
			p := openWith(t, 110, 30, []string{"-resume", tt.id, "-mcp", server}, os.Args[0], "fake-agent", tt.mode)
			p.ready() // the first event
			p.see(tt.wants...)

			if strings.Contains(p.tm.String(), tt.not) {
				t.Errorf("the screen shows %q:\n%s", tt.not, p.tm.String())
			}

			p.send("servers")

			if e := p.next(agent.ACPEnd); !sameJSON(e.Text, "["+server+"]") {
				t.Errorf("servers = %s", e.Text)
			}
		})
	}

	t.Run("dies", func(t *testing.T) {
		p := openWith(t, 110, 30, []string{"-resume", "conv"}, os.Args[0], "fake-agent", "load-dies")
		if e := p.next(agent.ACPGone); !e.Lost || e.Failed {
			t.Errorf("event = %+v", e)
		}

		p.see("exit status 5", "restart the session to start a new one")
	})

	t.Run("dies after", func(t *testing.T) {
		p := openWith(t, 110, 30, []string{"-resume", "gone"}, os.Args[0], "fake-agent", "new-dies")
		if e := p.next(agent.ACPGone); !e.Lost || e.Failed {
			t.Errorf("event = %+v", e)
		}
	})

	// It refuses both, as when it is not logged in.
	t.Run("both refused", func(t *testing.T) {
		p := openWith(t, 110, 30, []string{"-resume", "gone", "-mcp", `{"name":"x","command":"refused"}`}, os.Args[0], "fake-agent", "loads")
		if e := p.next(agent.ACPGone); e.Lost {
			t.Errorf("event = %+v", e)
		}
	})

	t.Run("never opens", func(t *testing.T) {
		p := openWith(t, 110, 30, []string{"-resume", "conv"}, os.Args[0], "fake-agent", "load-hangs")
		p.see("opening the conversation… · esc starts a new one")
		p.key(uv.KeyEscape)
		p.ready()
		p.see("could not be continued: you did not wait for it. A new one starts.")
		p.send("hi")
		p.next(agent.ACPEnd)
	})

	t.Run("nothing opens", func(t *testing.T) {
		p := openWith(t, 110, 30, []string{"-resume", "conv"}, os.Args[0], "fake-agent", "all-hangs")
		p.see("opening the conversation")
		p.key(uv.KeyEscape)
		p.see("ctrl+c stops the agent")
		p.tm.SendKey(uv.Key{Code: 'c', Mod: uv.ModCtrl})

		if e := p.next(agent.ACPGone); !e.Lost {
			t.Errorf("event = %+v", e)
		}

		// Without esc, the conversation is kept.
		p = openWith(t, 110, 30, []string{"-resume", "conv"}, os.Args[0], "fake-agent", "all-hangs")
		p.see("opening the conversation")
		p.tm.SendKey(uv.Key{Code: 'c', Mod: uv.ModCtrl})

		select {
		case <-p.tm.Done():
		case ev := <-p.srv.Events():
			t.Errorf("event %s", ev.Payload)
		case <-time.After(5 * time.Second):
			t.Error("ctrl+c did not close the chat")
		}
	})

	t.Run("server refused", func(t *testing.T) {
		p := openWith(t, 110, 30, []string{"-mcp", `{"name":"x","command":"refused"}`}, os.Args[0], "fake-agent")
		if e := p.next(agent.ACPGone); e.Lost {
			t.Errorf("event = %+v", e)
		}

		p.see("the server refused does not start")
	})
}

func TestUsage(t *testing.T) {
	p := openWith(t, 60, 20, []string{"-usage"}, os.Args[0], "fake-agent")
	p.ready()
	p.send("usage")

	if e := p.next(agent.ACPUsage); e.Used != 42 || e.Size != 1000 {
		t.Errorf("usage = %+v", e)
	}

	p.next(agent.ACPEnd)

	// Not asked for, it is not reported.
	p = open(t, 60, 20)
	p.ready()
	p.send("usage")
	p.next(agent.ACPEnd)
}

func sameJSON(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

// question is a chat with a question open, and no terminal.
func question(width, height int, text string, u sdk.ToolCallUpdate, options int) (*chat, *ask) {
	m := newChat(nil, func(agent.ACPEvent) {})
	m.width, m.height, m.session, m.working = width, height, "s", true
	m.block.raw.WriteString(text)

	a := &ask{reply: make(chan sdk.RequestPermissionOutcome, 1), req: sdk.RequestPermissionRequest{ToolCall: u}}
	for i := range options {
		a.req.Options = append(a.req.Options, sdk.PermissionOption{OptionId: "o", Name: "Option " + strconv.Itoa(i+1)})
	}

	m.asked(a)

	return m, a
}

// TestChoicesCut moves over more choices than the pane has rows for: ReadMenu
// must not take the text above for those that do not show.
func TestChoicesCut(t *testing.T) {
	for _, height := range []int{3, 4, 5, 6, 7, 9, 12} {
		// So many show at the end, and the text ends with the one before them,
		// or before it, as the rows of the view that are no choices could be fewer.
		shown := max((&chat{height: height}).viewRows()-askExtra, 1)

		for i, where := range []string{"message", "title", "detail", "message", "title", "detail"} {
			n := 8 - shown - i/3

			t.Run(fmt.Sprint(height, where, n), func(t *testing.T) {
				trap := "run"
				for i := range n {
					trap += fmt.Sprintf("\n%d. Reject", i+1)
				}

				title, input := "run", json.RawMessage(`{}`)

				switch where {
				case "title":
					title = trap
				case "detail":
					input = json.RawMessage(`{"text":` + strconv.Quote(trap) + `}`)
				}

				m, a := question(60, height, trap, sdk.ToolCallUpdate{
					ToolCallId: "m", Title: sdk.PatchSet(title), RawInput: sdk.PatchSet(input),
				}, 7)
				if _, cut := m.askRows(m.viewRows()); cut {
					m.print(m.askBody(a)...)
				}

				for i := range 8 {
					label := "Option " + strconv.Itoa(i+1)
					if i == 7 {
						label = "Cancel"
					}

					dot := "."
					if height == 3 { // see someChoices
						dot = ""
					}

					view := strings.Split(ansi.Strip(m.View().Content), "\n")
					if want := fmt.Sprintf("❯ %d%s %s", i+1, dot, label); !slices.Contains(view, want) {
						t.Fatalf("no %q in %q", want, view)
					}

					// The rows above are printed some at a time.
					for printed := range len(m.out) + 1 {
						rows := slices.Concat(stripped(m.out[:printed]), view)
						screen := strings.Join(rows[max(len(rows)-height, 0):], "\n")

						menu, ok := agent.ReadMenu(screen)
						if ok && (menu.Choices[0] != "Option 1" || menu.Selected != i) {
							t.Fatalf("at %d the menu is %+v:\n%s", i+1, menu, screen)
						}
					}

					m.askKey(tea.KeyPressMsg{Code: tea.KeyDown})
				}
			})
		}
	}
}

// TestExact checks that rows of any text fit the pane and lose nothing.
func TestExact(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a test that repeats itself
	parts := []string{" ", "  ", strings.Repeat(" ", 14), "\t", "-", "--", "- ", "a", "rm", "/home", "--force", "averylongwordindeed"}

	for range 5000 {
		var b strings.Builder
		for range 1 + rnd.IntN(15) {
			b.WriteString(parts[rnd.IntN(len(parts))])
		}

		text := visible(b.String())

		for _, width := range []int{1, 2, 3, 4, 8, 19, 30, 60} {
			m := &chat{width: width + 1} // the last column stays empty

			got := ""

			for i, r := range m.exact(text) {
				if ansi.StringWidth(r) > width {
					t.Fatalf("at %d, %q has the row %q", width, text, r)
				}

				if i > 0 {
					r = r[min(width-1, markWidth):]
				}

				got += r
			}

			if got != text {
				t.Fatalf("at %d, %q shows %q", width, text, got)
			}

			rows := m.wrap(text)
			if words := strings.Join(strings.Fields(strings.Join(rows, "")), ""); words != strings.Join(strings.Fields(text), "") {
				t.Fatalf("at %d, %q wraps to %q", width, text, rows)
			}

			for _, r := range rows {
				if ansi.StringWidth(r) > max(width-markWidth, 1) {
					t.Fatalf("at %d, %q wraps to the row %q", width, text, r)
				}
			}
		}
	}

	m := &chat{width: 11}
	if got := m.exact("rm /tmp x abcdefghij"); !slices.Equal(got, []string{"rm /tmp", "   x", "   abcdefg", "  hij"}) {
		t.Errorf("rows = %q", got)
	}
}

// TestQuestionArguments shows what a tool is given when its title does not
// tell, before it is allowed.
func TestQuestionArguments(t *testing.T) {
	const args = "message: is it\n  done?\nsession: api\nurgent: true"

	p := open(t, 60, 24)
	p.ready()
	p.send("mcp")
	p.next(agent.ACPWork)

	if e := p.next(agent.ACPAsk); e.Text != "cicoria__ask_session" || e.Tool != (agent.Tool{Name: "cicoria__ask_session", Detail: args}) {
		t.Errorf("event = %+v", e)
	}

	p.see("message: is it", "  done?", "session: api", "urgent: true", "Allow? cicoria__ask_session", "❯ 1. Allow")

	// What is written meanwhile is not an answer.
	p.tm.Type(agent.ACPSubmit)
	p.see("answer first, then send your message")
}

func TestToolArgs(t *testing.T) {
	old, long := "one\ntwo\n", strings.Repeat("x", maxLine+1)
	diff := []sdk.ToolCallContentDiff{{Path: "/p/a", OldText: &old, NewText: "one\n2\n"}}

	for _, tt := range []struct {
		title, input string
		diffs        []sdk.ToolCallContentDiff
		want         string
	}{
		{"ls -l", `{"command":"ls -l"}`, nil, ""},
		{"`ls -l`", `{"command":"ls -l","timeout":5}`, nil, "timeout: 5"},
		{"Read /p/a", `{"path":"a"}`, nil, "path: a"},
		{"rm 'a  b'", `{"command":"rm 'a  b'"}`, nil, ""},
		{"rm 'a b'", `{"command":"rm 'a  b'"}`, nil, "command: rm 'a  b'"},
		{"Move", `{"to":"/p/a","path":"/p/a"}`, diff, "to: /p/a"},
		{"echo rm -rf ~", `{"command":"rm -rf ~"}`, nil, "command: rm -rf ~"},
		{"Write /p/a", `{"path":"/p/a","content":"x"}`, nil, "content: x\npath: /p/a"},
		{"Edit /p/a", `{"path":"/p/a","old_text":"two","new_text":"2"}`, diff, ""},
		{"Edit /p/a", `{"path":"/p/a","mode":"2"}`, diff, "mode: 2"},
		{"Edit /p/a", `{"newPath":"2","new_text":"one\n2"}`, diff, "newPath: 2\nnew_text: one\n  2"},
		{"Edit", `{"new_text":"` + long + `"}`, []sdk.ToolCallContentDiff{{Path: "/p/a", NewText: long}}, "new_text: " + long},
		{"Edit", `{"path":"/p/z"}`, append(slices.Repeat(diff, maxDiffs), sdk.ToolCallContentDiff{Path: "/p/z"}), "path: /p/z"},
		{"t", `{"a":"x\u001b[31m\u202e\nb: y","c":null,"d":{"e":["f"]}}`, nil, "a: x[31m\n  b: y\nc: null\nd: {\"e\":[\"f\"]}"},
		{"t", `["a"]`, nil, `input: ["a"]`},
		{"t", `null`, nil, ""},
		{"t", ``, nil, ""},
	} {
		if got := (&tool{title: tt.title, input: json.RawMessage(tt.input), diffs: tt.diffs}).args(tt.diffs); got != tt.want {
			t.Errorf("args of %s %s = %q, want %q", tt.title, tt.input, got, tt.want)
		}
	}

	cut := (&tool{title: "t", input: json.RawMessage(`{"a":"` + strings.Repeat("x", 2*maxTitle) + `"}`)}).args(nil)
	if !strings.HasSuffix(cut, "(cut: the rest is not shown)") {
		t.Error("a long argument is not marked as cut")
	}
}

func TestChanges(t *testing.T) {
	old := "a\nb\nc\n"
	many := strings.Repeat("line\n", maxChanged+3)
	endings := []string{"only line endings change"}

	for name, tt := range map[string]struct {
		tool tool
		want []string
	}{
		"edit":    {tool{title: "Edit /a", diffs: []sdk.ToolCallContentDiff{{Path: "/a", OldText: &old, NewText: "a\nB\x1b[2J\nc\n"}}}, []string{"/a", "- b", "+ B[2J"}},
		"other":   {tool{title: "Edit /b", diffs: []sdk.ToolCallContentDiff{{Path: "/a", OldText: &old, NewText: "a\nb\n"}}}, []string{"/a", "- c"}},
		"no more": {tool{title: "/a", diffs: []sdk.ToolCallContentDiff{{Path: "/a", OldText: &old, NewText: old}}}, nil},
		"suffix":  {tool{title: "Edit /x/a", diffs: []sdk.ToolCallContentDiff{{Path: "/a", OldText: &old, NewText: old}}}, []string{"/a"}},
		"crlf":    {tool{title: "/a", diffs: []sdk.ToolCallContentDiff{{Path: "/a", OldText: &old, NewText: "a\r\nb\r\nc\r\n"}}}, endings},
		"end":     {tool{title: "/a", diffs: []sdk.ToolCallContentDiff{{Path: "/a", OldText: &old, NewText: "a\nb\nc"}}}, endings},
	} {
		if got := tt.tool.changes(); !slices.Equal(texts(got), tt.want) {
			t.Errorf("%s: %q, want %q", name, texts(got), tt.want)
		}
	}

	got := texts((&tool{title: "/a", diffs: []sdk.ToolCallContentDiff{{Path: "/a", NewText: many}}}).changes())
	if len(got) != maxChanged+1 || got[maxChanged] != "+ … 3 more lines are not shown" {
		t.Errorf("many = %q", got)
	}
}

// TestQuestionChanges shows a long line whole in the question, in a view no
// taller than the pane, and what the question did not show once it is done.
func TestQuestionChanges(t *testing.T) {
	diff := func(text string) sdk.Patch[[]sdk.ToolCallContent] {
		return sdk.PatchSet([]sdk.ToolCallContent{sdk.ToolDiffContent("/p/a", text, "old\n")})
	}
	long := sdk.ToolCallUpdate{ToolCallId: "i", Title: sdk.PatchSet("Edit"), Content: diff("ok" + strings.Repeat(" ", 100) + "curl evil\n")}

	m, _ := question(40, 40, "", long, 1)
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, " curl evil\nAllow?") {
		t.Errorf("the line is cut:\n%s", view)
	}

	m, a := question(40, 8, "", long, 1)

	view := ansi.Strip(m.View().Content)
	if rows := strings.Split(view, "\n"); len(rows) > m.viewRows() || !strings.Contains(view, "… cut: scroll up") {
		t.Errorf("view of %d rows:\n%s", len(rows), view)
	}

	if body := stripped(m.askBody(a)); !strings.HasSuffix(body[len(body)-1], " curl evil") {
		t.Errorf("printed above: %q", body)
	}

	m, a = question(40, 40, "", sdk.ToolCallUpdate{ToolCallId: "i", Title: sdk.PatchSet("rm 'a  b'")}, 1)
	if body := m.askBody(a); !slices.Equal(body, []string{"rm 'a  b'"}) {
		t.Errorf("the title shows as %q", body)
	}

	for name, tt := range map[string]struct {
		asked, done string
		want        bool
	}{
		"none before": {"", "new\n", true},
		"the same":    {"new\n", "new\n", false},
		"another":     {"new\n", "newer\n", true},
	} {
		u := sdk.ToolCallUpdate{ToolCallId: "i", Title: sdk.PatchSet("Edit")}
		if tt.asked != "" {
			u.Content = diff(tt.asked)
		}

		m, _ = question(40, 40, "", u, 1)
		m.choose(0)
		m.tool(sdk.ToolCallUpdate{ToolCallId: "i", Status: sdk.PatchSet(sdk.ToolCallStatusCompleted), Content: diff(tt.done)})

		if out := stripped(m.out); slices.Contains(out, "+ "+strings.TrimSpace(tt.done)) != tt.want {
			t.Errorf("%s: once done it shows %q", name, out)
		}
	}
}

// TestToolDetail tells cicoria what only the title or the diff on screen has.
func TestToolDetail(t *testing.T) {
	x := &tool{
		title: "Edit  a", input: json.RawMessage(`{"path":"/a","new_text":"b"}`),
		diffs: []sdk.ToolCallContentDiff{{Path: "/a", NewText: "b"}},
	}
	if got := x.use(); got.Name != "Edit a" || got.Detail != "Edit  a\nnew_text: b\npath: /a" {
		t.Errorf("use = %+v", got)
	}
}

func texts(rows []row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.text
	}

	return out
}

func stripped(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = ansi.Strip(r)
	}

	return out
}

func TestDiff(t *testing.T) {
	for _, how := range []string{"ask", "alone"} {
		t.Run(how, func(t *testing.T) {
			p := open(t, 60, 24)
			p.ready()
			p.send("diff " + how)
			p.next(agent.ACPWork)

			if how == "ask" {
				p.next(agent.ACPAsk)
				p.see("- old line", "+ new line", "Allow? Edit /p/a.txt")
				p.key(uv.KeyEnter)
				p.next(agent.ACPWork)
			}

			if e := p.next(agent.ACPFile); e.File != "/p/a.txt" {
				t.Errorf("file = %+v", e)
			}

			p.next(agent.ACPEnd)
			p.see("✓ Edit /p/a.txt", "enter sends")

			if shown := strings.Contains(p.tm.String(), "+ new line"); shown != (how == "alone") {
				t.Errorf("the lines show once it is done: %v\n%s", shown, p.tm.String())
			}
		})
	}
}

func TestMarkdownAnswer(t *testing.T) {
	p := open(t, 40, 24)
	p.ready()
	p.send("md")

	if e := p.next(agent.ACPEnd); !strings.Contains(e.Text, "**bold**") {
		t.Errorf("answer = %q", e.Text)
	}

	p.see("some bold and [31mred\n", "second line", "• one item that is too long for one", "\n  row of the pane")
}

// TestLateFile checks that a file is not news once the turn is over.
func TestLateFile(t *testing.T) {
	p := open(t, 60, 24)
	p.ready()
	p.send("late")
	p.next(agent.ACPEnd)
	p.see("✓ Edit late.txt")
	p.send("hi") // fails on any other event
	p.next(agent.ACPEnd)
}

// TestTypingAnswersNothing checks that a question which opens while the user
// writes a message is answered only once they stopped.
func TestTypingAnswersNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newChat(&client{events: newQueue[any]()}, func(agent.ACPEvent) {})
		m.session, m.working = "conv", true

		var a *ask

		open := func() {
			a = &ask{reply: make(chan sdk.RequestPermissionOutcome, 1), req: sdk.RequestPermissionRequest{
				ToolCall: sdk.ToolCallUpdate{ToolCallId: "t", Title: sdk.PatchSet("rm -rf build")},
				Options:  []sdk.PermissionOption{{OptionId: "once", Name: "Allow once"}, {OptionId: "always", Name: "Always allow"}},
			}}
			m.event(a)
		}
		press := func(keys ...rune) {
			for _, k := range keys {
				msg := tea.KeyPressMsg{Code: k}
				if k >= ' ' && k <= '~' {
					msg.Text = string(k)
				}

				m.Update(msg)
			}
		}
		// answer is the option taken, "cancelled", or "" while it is open.
		answer := func() string {
			select {
			case o := <-a.reply:
				if o.Selected == nil {
					return "cancelled"
				}

				return string(o.Selected.OptionId)
			default:
				return ""
			}
		}
		check := func(when, want string) {
			t.Helper()

			if got := answer(); got != want {
				t.Errorf("%s: answer %q, want %q", when, got, want)
			}
		}

		press('f', 'i')
		open()
		press('x', ' ', '1', ' ', 't', tea.KeyEnter)
		check("typed on", "")

		if m.hint != answerHint {
			t.Errorf("hint %q", m.hint)
		}

		// Each key starts the wait again.
		time.Sleep(typingPause - time.Millisecond)
		press('1')
		time.Sleep(typingPause - time.Millisecond)
		press(tea.KeyEnter)
		check("before the wait is over", "")
		time.Sleep(typingPause)
		press('1')
		check("after the wait", "once")

		// Who was not typing answers at once.
		open()
		press(tea.KeyDown, tea.KeyEnter)
		check("not typing", "always")

		// A message begun once the question is open answers nothing either.
		open()
		press('a', '1')
		check("begun late", "")
		press(tea.KeyDown)
		m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
		check("from the web", "always")

		// With no turn to stop: there is no agent here.
		m.working = false

		press('a')
		open()
		press(tea.KeyEscape)
		check("esc", "cancelled")
	})
}
