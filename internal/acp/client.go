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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/henomis/cicoria/internal/ipc"
)

// What the client tells the chat, in the order it happened.
type (
	// loadingMsg says the agent opens a conversation to continue: what it
	// does until it is ready is from before.
	loadingMsg struct{ session sdk.SessionId }
	// notContinuedMsg says why the conversation is not continued. A new one
	// is opened.
	notContinuedMsg string
	// readyMsg says the agent has opened the session.
	readyMsg struct{ session sdk.SessionId }
	// updateMsg is something the agent did.
	updateMsg sdk.SessionNotification
	// withdrawnMsg says the agent no longer waits for an answer.
	withdrawnMsg struct{ ask *ask }
	// endMsg says the turn is over.
	endMsg struct {
		reason sdk.StopReason
		err    error
	}
	// goneMsg says there is no agent to talk to any more, and why.
	goneMsg struct {
		reason, stderr string
		// refused says the agent was there, and opened no session.
		refused bool
	}
)

// ask is a permission the agent waits for.
type ask struct {
	req   sdk.RequestPermissionRequest
	reply chan sdk.RequestPermissionOutcome
	// tool is what it is for, once the chat has the question, and title its
	// title then: the agent can change that of the tool while the user reads.
	tool  *tool
	title string
	// args and changes are those of the tool then.
	args    string
	changes []row
	// printed says all that is above the view too, where it is whole.
	printed bool
}

// client runs an agent and talks to it. It implements sdk.Client.
type client struct {
	cmd    *exec.Cmd
	stdin  io.Closer
	conn   *sdk.ClientSideConnection
	events *queue[any]
	stderr tail
	// giveUp ends the wait for the conversation to continue.
	giveUp context.CancelFunc
	// handled counts the updates the SDK passed on.
	handled atomic.Int64
	// exited is closed when the process has ended, after err is set.
	exited   chan struct{}
	err      error
	stopOnce sync.Once
}

// How long an agent has to end once its input is closed, and then once it
// is told to: together less than cicoria gives a session to close.
const (
	endGrace  = 800 * time.Millisecond
	termGrace = 400 * time.Millisecond
	// pipeGrace is how long what the agent started can hold its output open
	// after it.
	pipeGrace = 300 * time.Millisecond
)

// opening is how to open the session.
type opening struct {
	dir, version string
	// resume is the conversation to continue, or empty.
	resume  sdk.SessionId
	servers []sdk.McpServer
}

// start starts the agent and opens a session. What comes of it,
// failures too, is in the client's events.
func start(argv []string, o opening) *client {
	c := &client{cmd: exec.Command(argv[0], argv[1:]...), events: newQueue[any](), exited: make(chan struct{})}
	c.cmd.Dir = o.dir
	c.cmd.Stderr = &c.stderr
	c.cmd.WaitDelay = pipeGrace
	// A group of its own, so that what the agent starts ends with it.
	c.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	out, in := io.Pipe()
	c.cmd.Stdout = in

	stdin, err := c.cmd.StdinPipe()
	if err == nil {
		c.stdin = stdin
		c.conn = sdk.NewClientSideConnection(c, stdin, &pacer{r: bufio.NewReader(out), handled: &c.handled})
		// The SDK would log on the chat.
		c.conn.SetLogger(slog.New(slog.DiscardHandler))
		err = c.cmd.Start()
	}

	if err != nil {
		_ = in.Close()

		c.events.put(goneMsg{reason: "The agent did not start: " + err.Error()})

		return c
	}

	go func() {
		c.err = c.cmd.Wait()
		close(c.exited)

		_ = in.Close()
	}()
	go func() {
		<-c.conn.Done()

		// The connection ends with the process, or before it when the agent
		// closes its output or sends more than can be read.
		reason := "The agent closed the connection."

		select {
		case <-c.exited:
			reason = "The agent ended."
			if c.err != nil && !errors.Is(c.err, exec.ErrWaitDelay) {
				reason = "The agent ended: " + c.err.Error()
			}
		default:
			_ = out.Close()
		}

		c.stop()
		c.events.put(goneMsg{reason, c.stderr.String(), false})
	}()

	var ctx context.Context

	ctx, c.giveUp = context.WithCancel(context.Background())
	go c.open(ctx, o)

	return c
}

// open opens a session. A lost connection is not told here.
func (c *client) open(load context.Context, o opening) {
	session, err := c.openSession(load, o)

	select {
	case <-c.conn.Done():
		return
	default:
	}

	if err != nil {
		c.events.put(goneMsg{errorText(err), c.stderr.String(), true})
		c.stop()

		return
	}

	c.events.put(readyMsg{session})
}

func (c *client) openSession(load context.Context, o opening) (sdk.SessionId, error) {
	ctx := context.Background()

	r, err := c.conn.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersionNumber,
		ClientInfo:      &sdk.Implementation{Name: "cicoria", Version: o.version},
	})
	if err != nil {
		return "", err
	}

	if r.ProtocolVersion != sdk.ProtocolVersionNumber {
		return "", fmt.Errorf("the agent speaks version %d of the Agent Client Protocol, and cicoria version %d",
			r.ProtocolVersion, sdk.ProtocolVersionNumber)
	}

	if o.resume != "" {
		err = c.resume(load, o, r.AgentCapabilities)
		if err == nil {
			return o.resume, nil
		}

		select {
		case <-c.conn.Done():
			return "", err
		default:
		}

		why := errorText(err)
		if load.Err() != nil {
			why = "you did not wait for it"
		}

		c.events.put(notContinuedMsg(why))
	}

	s, err := c.conn.NewSession(ctx, sdk.NewSessionRequest{Cwd: o.dir, McpServers: o.servers})

	return s.SessionId, err
}

// resume opens the conversation to continue, in the way the agent offers.
func (c *client) resume(ctx context.Context, o opening, caps sdk.AgentCapabilities) error {
	var err error

	switch {
	case caps.LoadSession:
		c.events.put(loadingMsg{o.resume})
		_, err = c.conn.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: o.resume, Cwd: o.dir, McpServers: o.servers})
	case caps.SessionCapabilities.Resume != nil:
		c.events.put(loadingMsg{o.resume})
		_, err = c.conn.ResumeSession(ctx, sdk.ResumeSessionRequest{SessionId: o.resume, Cwd: o.dir, McpServers: o.servers})
	default:
		err = errors.New("the agent does not support it")
	}

	return err
}

// errorText is an error for the user: the words of the agent, when it is
// the agent's.
func errorText(err error) string {
	var re *sdk.RequestError
	if !errors.As(err, &re) {
		return err.Error()
	}

	if len(re.Data) == 0 || string(re.Data) == "null" {
		return re.Message
	}

	data := string(re.Data)

	var text string
	if json.Unmarshal(re.Data, &text) == nil {
		data = text
	}

	return re.Message + ": " + data
}

// prompt sends a message. An endMsg follows, unless the agent is lost.
func (c *client) prompt(session sdk.SessionId, text string) {
	go func() {
		r, err := c.conn.Prompt(context.Background(), sdk.PromptRequest{
			SessionId: session, Prompt: []sdk.ContentBlock{sdk.TextBlock(text)},
		})

		select {
		case <-c.conn.Done():
			if err != nil {
				return
			}
		default:
		}

		c.events.put(endMsg{r.StopReason, err})
	}()
}

// cancel asks the agent to end the turn.
func (c *client) cancel(session sdk.SessionId) {
	// It waits while the agent does not read.
	go func() { _ = c.conn.Cancel(context.Background(), sdk.CancelNotification{SessionId: session}) }()
}

// stop ends the agent and what it started, and waits for it.
func (c *client) stop() {
	c.stopOnce.Do(func() {
		if c.cmd.Process == nil {
			return
		}

		group := -c.cmd.Process.Pid

		// The end of its input tells an agent to end.
		_ = c.stdin.Close()

		if !c.ends(endGrace) {
			_ = syscall.Kill(group, syscall.SIGTERM)
			_ = c.ends(termGrace)
		}

		// What it started can outlive it.
		// shortcut: what it started in a process group of its own, as a shell
		// with job control does, is not reached; use a cgroup if agents leave such.
		_ = syscall.Kill(group, syscall.SIGKILL)
		_ = c.ends(pipeGrace)
	})
}

// ends reports whether the process ends within d.
func (c *client) ends(d time.Duration) bool {
	select {
	case <-c.exited:
		return true
	case <-time.After(d):
		return false
	}
}

// SessionUpdate implements sdk.Client.
func (c *client) SessionUpdate(_ context.Context, n sdk.SessionNotification) error {
	c.events.put(updateMsg(n))
	c.handled.Add(1)

	return nil
}

// RequestPermission implements sdk.Client.
func (c *client) RequestPermission(
	ctx context.Context, req sdk.RequestPermissionRequest,
) (sdk.RequestPermissionResponse, error) {
	a := &ask{req: req, reply: make(chan sdk.RequestPermissionOutcome, 1)}
	c.events.put(a)

	select {
	case o := <-a.reply:
		return sdk.RequestPermissionResponse{Outcome: o}, nil
	case <-ctx.Done():
		c.events.put(withdrawnMsg{a})
		return sdk.RequestPermissionResponse{}, ctx.Err()
	}
}

// The rest of sdk.Client is optional, and Initialize does not offer it.

// CompleteElicitation implements sdk.Client.
func (c *client) CompleteElicitation(context.Context, sdk.CompleteElicitationNotification) error {
	return sdk.NewMethodNotFound(sdk.ClientMethodElicitationComplete)
}

// CreateElicitation implements sdk.Client.
func (c *client) CreateElicitation(
	context.Context, sdk.CreateElicitationRequest,
) (r sdk.CreateElicitationResponse, err error) {
	return r, sdk.NewMethodNotFound(sdk.ClientMethodElicitationCreate)
}

// ReadTextFile implements sdk.Client.
func (c *client) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (r sdk.ReadTextFileResponse, err error) {
	return r, sdk.NewMethodNotFound(sdk.ClientMethodFsReadTextFile)
}

// WriteTextFile implements sdk.Client.
func (c *client) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (r sdk.WriteTextFileResponse, err error) {
	return r, sdk.NewMethodNotFound(sdk.ClientMethodFsWriteTextFile)
}

// CreateTerminal implements sdk.Client.
func (c *client) CreateTerminal(context.Context, sdk.CreateTerminalRequest) (r sdk.CreateTerminalResponse, err error) {
	return r, sdk.NewMethodNotFound(sdk.ClientMethodTerminalCreate)
}

// KillTerminal implements sdk.Client.
func (c *client) KillTerminal(context.Context, sdk.KillTerminalRequest) (r sdk.KillTerminalResponse, err error) {
	return r, sdk.NewMethodNotFound(sdk.ClientMethodTerminalKill)
}

// TerminalOutput implements sdk.Client.
func (c *client) TerminalOutput(context.Context, sdk.TerminalOutputRequest) (r sdk.TerminalOutputResponse, err error) {
	return r, sdk.NewMethodNotFound(sdk.ClientMethodTerminalOutput)
}

// ReleaseTerminal implements sdk.Client.
func (c *client) ReleaseTerminal(
	context.Context, sdk.ReleaseTerminalRequest,
) (r sdk.ReleaseTerminalResponse, err error) {
	return r, sdk.NewMethodNotFound(sdk.ClientMethodTerminalRelease)
}

// WaitForTerminalExit implements sdk.Client.
func (c *client) WaitForTerminalExit(
	context.Context, sdk.WaitForTerminalExitRequest,
) (r sdk.WaitForTerminalExitResponse, err error) {
	return r, sdk.NewMethodNotFound(sdk.ClientMethodTerminalWaitForExit)
}

// maxWaiting is how many updates may wait in the SDK, which drops the
// connection at 1024, and paceLimit how long to wait for it to pass them on.
const (
	maxWaiting = 256
	paceLimit  = 200 * time.Millisecond
)

// pacer hands the agent's output to the SDK line by line, no faster than the
// SDK passes the updates in it on.
// shortcut: an update whose line is over 4 KB, the buffer's size, with "method"
// after "params" is not counted; decode whole lines if an agent writes them so.
type pacer struct {
	r       *bufio.Reader
	handled *atomic.Int64
	// updates counts those handed on, and rest is what is left of the line.
	updates int64
	rest    []byte
	midLine bool
}

func (p *pacer) Read(b []byte) (int, error) {
	if len(p.rest) == 0 {
		// The buffer is full in a line that is longer: it goes on in parts.
		line, err := p.r.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && len(line) == 0 {
			return 0, err
		}

		if !p.midLine && bytes.Contains(line, []byte(sdk.ClientMethodSessionUpdate)) {
			p.updates++
			p.wait()
		}

		p.rest, p.midLine = line, err != nil
	}

	n := copy(b, p.rest)
	p.rest = p.rest[n:]

	return n, nil
}

// wait waits until few enough updates wait. One the SDK cannot read is never
// passed on: after a while the count starts again.
func (p *pacer) wait() {
	for end := time.Now().Add(paceLimit); p.updates-p.handled.Load() > maxWaiting; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			p.updates = p.handled.Load()
		}
	}
}

// maxTail is how much of the end of the agent's errors is kept, in bytes.
const maxTail = 2 << 10

// tail keeps the end of what is written to it.
type tail struct {
	mu   sync.Mutex
	kept []byte
	// cut says there was more.
	cut bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.kept = append(t.kept, p...)
	if n := len(t.kept) - maxTail; n > 0 {
		t.kept, t.cut = append(t.kept[:0], t.kept[n:]...), true
	}

	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	kept := t.kept
	if t.cut {
		// It can start in the middle of the session's key.
		kept = kept[min(len(os.Getenv(ipc.EnvKey)), len(kept)):]
	}

	return strings.ToValidUTF8(string(kept), "")
}
