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

// Package remote is the connection between cicoria on the user's PC and a
// "cicoria server" elsewhere: the server listens on a unix socket, "cicoria
// server connect" joins its stdin and stdout to it, and a Link runs the
// command that reaches that, over ssh or whatever the user has.
//
// Each side sends one line of JSON, the hello and its reply, then frames as
// those of package keep: [u8 type][u32 length][payload].
package remote

import (
	"io"
	"sync"
	"time"

	"github.com/henomis/cicoria/internal/keep"
)

// Version is the protocol version: it changes whenever the frames do.
const Version = 1

// Frame types, after the hello and its reply. Any other ends the connection.
const (
	framePing  byte = 1 // PC to server: answer me; empty
	framePong  byte = 2 // server to PC: the answer; empty
	frameTaken byte = 3 // server to PC, the last one: the name of the PC that took over

	// Of terminals. The payloads are JSON, but for that of an ack: it is empty.
	frameSubscribe byte = 4 // PC to server: subscribeMsg
	frameInput     byte = 5 // PC to server: inputMsg
	frameLeave     byte = 6 // PC to server: leaveMsg
	frameAck       byte = 7 // PC to server: the oldest screen or state not acked yet was taken
	frameScreen    byte = 8 // server to PC: screenMsg
	frameEnd       byte = 9 // server to PC: endMsg

	// Of sessions, in JSON too.
	frameState byte = 10 // server to PC: stateMsg
	frameAsk   byte = 11 // PC to server: askMsg
	frameReply byte = 12 // server to PC: replyMsg, one for each askMsg

	// Of files: see Query.
	frameQuery byte = 13 // PC to server: queryMsg, in JSON
	frameDrop  byte = 14 // PC to server: leaveMsg, in JSON: nobody waits for the answer to that query
	framePart  byte = 15 // server to PC: a part of the answer to a query, see sendParts
	frameTook  byte = 16 // PC to server: a part was taken; empty
)

// Why a server refuses a hello.
const (
	whyVersion = "version"
	whyBusy    = "busy"
)

const (
	pingEvery = 10 * time.Second
	// deadAfter is how long either side waits for the other to say something
	// before it takes the connection for dead.
	deadAfter = 30 * time.Second
	// lastWait is how long a peer has to read the last frame it is sent.
	lastWait = 5 * time.Second
	// maxQueued is how far behind a peer may be before it is dropped.
	maxQueued = 4 << 20
	// maxUnacked is how many bytes of screens and states may be on their way
	// to a PC before the next one waits: it is then of how things are by that time.
	maxUnacked = 64 << 10
	// maxViews is how many terminals a PC may be subscribed to.
	maxViews = 256
	// maxFrame is the largest payload that keep.ReadFrame takes.
	maxFrame = 1 << 20
	// partSize is the bytes of an answer in a frame, and maxParts how many of
	// those may be on their way to a PC: a screen waits for no more than them.
	partSize = 16 << 10
	maxParts = 2
	// gather is how long changes are gathered before a screen is sent.
	gather = 8 * time.Millisecond
)

// hello is the first line, from the PC. V stays in every version.
type hello struct {
	V int `json:"v"`
	// ID is the same for each connection of one link of one run of cicoria.
	ID       string `json:"id"`
	From     string `json:"from"`
	Takeover bool   `json:"takeover,omitempty"`

	// addr is where the PC connects from, as Connect told it: "" when not known.
	addr string
}

// who names the PC in the log. It is what the PC says of itself, and what whoever
// can log in as the user of the server can make up: of use to trace, no proof.
func (h hello) who() []any {
	who := []any{"from", h.From}
	if h.addr != "" {
		who = append(who, "addr", h.addr)
	}

	return who
}

// reply is the server's answer to a hello. V and Why stay in every version.
type reply struct {
	V   int    `json:"v"`
	OK  bool   `json:"ok"`
	Why string `json:"why,omitempty"`
	// By and Since are the PC that is connected, when busy.
	By    string    `json:"by,omitempty"`
	Since time.Time `json:"since,omitzero"`
}

// peer writes to the other side from a goroutine of its own, so that nobody
// who sends waits for the network.
type peer struct {
	w io.WriteCloser

	mu     sync.Mutex
	buf    []byte // not written yet
	last   bool   // to be closed once buf is written
	closed bool
	wake   chan struct{}
}

func newPeer(w io.WriteCloser) *peer {
	p := &peer{w: w, wake: make(chan struct{}, 1)}

	go p.run()

	return p
}

// queue adds data to what is to be written. A peer more than maxQueued behind
// is closed: a frame left out would make nonsense of those after it, while a
// new connection starts afresh.
func (p *peer) queue(data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.last || p.closed {
		return
	}

	if len(p.buf)+len(data) > maxQueued {
		p.shut()
		return
	}

	p.buf = append(p.buf, data...)
	p.poke()
}

func (p *peer) frame(t byte, payload []byte) { p.queue(keep.AppendFrame(nil, t, payload)) }

// finish closes the peer once what is queued is written, or after lastWait.
func (p *peer) finish() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.last || p.closed {
		return
	}

	p.last = true
	p.poke()
	time.AfterFunc(lastWait, p.close)
}

// close closes the peer now.
func (p *peer) close() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.shut()
}

// shut is close, called with p.mu held.
func (p *peer) shut() {
	if !p.closed {
		p.closed, p.buf = true, nil
		_ = p.w.Close() // ends a write under way too
		p.poke()
	}
}

func (p *peer) poke() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *peer) run() {
	defer p.close()

	for range p.wake {
		p.mu.Lock()
		buf, end := p.buf, p.last || p.closed
		p.buf = nil
		p.mu.Unlock()

		if len(buf) > 0 {
			if _, err := p.w.Write(buf); err != nil {
				return
			}
		}

		if end {
			return
		}
	}
}
