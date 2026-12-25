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

// Package acp is "cicoria acp": a chat, drawn in a terminal, with an agent
// that speaks the Agent Client Protocol and draws nothing itself. Inside a
// cicoria session it also reports what the agent does.
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	tea "charm.land/bubbletea/v2"
	sdk "github.com/coder/acp-go-sdk"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/ipc"
)

// Serve runs the chat with the agent args name, until the user closes it.
func Serve(args []string, version string) error {
	fs := flag.NewFlagSet("acp", flag.ContinueOnError)
	resume := fs.String("resume", "", "the conversation to continue")
	mcp := fs.String("mcp", "", "an MCP server for the agent, in JSON")
	usage := fs.Bool("usage", false, "report how full the context is")

	light := fs.Bool("light", false, "the terminal has a light background")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() == 0 {
		return errors.New("acp: the command of the agent is missing: cicoria acp -- command")
	}

	dir, err := os.Getwd()
	if err != nil {
		return err
	}

	o := opening{dir: dir, version: version, resume: sdk.SessionId(*resume), servers: []sdk.McpServer{}}

	if *mcp != "" {
		var server sdk.McpServerStdio
		if err = json.Unmarshal([]byte(*mcp), &server); err != nil {
			return fmt.Errorf("acp: -mcp: %w", err)
		}

		o.servers = append(o.servers, sdk.McpServer{Stdio: &server})
	}

	// SIGHUP is how cicoria closes a session: the agent must end too.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM)
	defer stop()

	reports := newQueue[agent.ACPEvent]()
	go send(reports)

	c := start(fs.Args(), o)
	defer c.stop()

	chat := newChat(c, reports.put)
	chat.usage, chat.light = *usage, *light

	_, err = tea.NewProgram(chat, tea.WithContext(ctx)).Run()
	if ctx.Err() != nil {
		return nil
	}

	return err
}

// send reports events to the cicoria the environment names, one after the
// other. Without one it drops them.
func send(events *queue[agent.ACPEvent]) {
	socket, session, key := os.Getenv(ipc.EnvSocket), os.Getenv(ipc.EnvSession), os.Getenv(ipc.EnvKey)

	for {
		for _, e := range events.take() {
			if socket == "" || session == "" {
				continue
			}

			e.Text = clip(e.Text, maxReport)
			payload, _ := json.Marshal(e) //nolint:errchkjson // strings only
			// Request, not Send: it waits longer for cicoria to take the event,
			// so that the next one cannot overtake it. There is no reply.
			_, _ = ipc.Request(socket, ipc.Event{Session: session, Key: key, Payload: payload})
		}
	}
}

// maxReport bounds the text of an event, in bytes: cicoria drops an event
// that is too big, and the end of a turn must reach it.
const maxReport = 512 << 10

// clip cuts s to at most n bytes.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return strings.ToValidUTF8(s[:n], "") + "…"
}

// queue passes items on in order. Its putters never wait.
type queue[T any] struct {
	mu    sync.Mutex
	items []T
	wake  chan struct{}
}

func newQueue[T any]() *queue[T] { return &queue[T]{wake: make(chan struct{}, 1)} }

func (q *queue[T]) put(item T) {
	q.mu.Lock()
	q.items = append(q.items, item)
	q.mu.Unlock()

	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// take waits for items and returns all there are.
func (q *queue[T]) take() []T {
	<-q.wake

	q.mu.Lock()
	defer q.mu.Unlock()

	items := q.items
	q.items = nil

	return items
}
