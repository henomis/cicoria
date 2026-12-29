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

// Package keep keeps cicoria running when its terminal goes away: a holder
// runs cicoria on a terminal of its own, and a client relays the user's
// terminal to it over a unix socket.
package keep

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/henomis/cicoria/internal/session"
)

// Version is the protocol version: it changes only when the frames do.
const Version = 1

// Frame types, after the hello and its reply.
const (
	frameInput  byte = 1 // client to holder: bytes read from the terminal
	frameOutput byte = 2 // holder to client: bytes to write to the terminal
	frameResize byte = 3 // client to holder: u16 columns, u16 rows
	frameDetach byte = 4 // either: u8 reason
	frameExit   byte = 5 // holder to client: u8 exit status of cicoria
)

// Reasons of a detach frame.
const (
	detachAsked    byte = 0
	detachTakeover byte = 1
	// 2, stopped for being idle, is reserved: the holder stops only with no client.
	noDetach byte = 0xff // relay ended without a detach
)

// whyStopping is the reply of a holder whose cicoria has ended.
const whyStopping = "stopping"

// EnvSocket names the holder's socket in the environment of the cicoria it
// runs, and only there.
const EnvSocket = "CICORIA_KEEP"

// EnvRemote holds the "[user@]server:path" the user typed on the machine
// this client was started from over SSH.
const EnvRemote = "CICORIA_REMOTE"

// maxFrame is the largest payload a frame carries.
const maxFrame = 1 << 20

const (
	headLen   = 5        // a frame's type and length
	resizeLen = 4        // a resize frame's payload
	bufSize   = 32 << 10 // what one read takes from a terminal
	opAttach  = "attach"
	opDetach  = "detach" // from the cicoria the holder runs
	opInfo    = "info"   // from anyone: what the holder holds, read-only
)

// maxSocketPath is the longest socket path macOS takes.
const maxSocketPath = 104

// hello is the first line a client sends.
type hello struct {
	V        int               `json:"v"`
	Op       string            `json:"op"`
	Cols     int               `json:"cols"`
	Rows     int               `json:"rows"`
	TTY      string            `json:"tty"`
	From     string            `json:"from"`
	Takeover bool              `json:"takeover"`
	Env      map[string]string `json:"env"`
}

// reply is the holder's answer to a hello.
type reply struct {
	V   int    `json:"v"`
	OK  bool   `json:"ok"`
	Why string `json:"why,omitempty"`
	By  string `json:"by,omitempty"`
}

// Info is the holder's answer to an info hello. Since is when the client
// attached, or when the last one left, or when the holder started. OK
// false is a holder of another version, which refused the hello.
type Info struct {
	V        int       `json:"v"`
	OK       bool      `json:"ok"`
	Dir      string    `json:"dir"`
	Attached bool      `json:"attached"`
	TTY      string    `json:"tty,omitempty"`
	From     string    `json:"from,omitempty"`
	Since    time.Time `json:"since"`
}

// helloEnv are the variables a client passes on, for the child it starts.
var helloEnv = []string{"TERM", "COLORTERM", "TERM_PROGRAM", "NO_COLOR"}

// SocketPath is the holder's socket for the workspace on dir, next to its
// saved state.
func SocketPath(dir string) (string, error) {
	state := session.StatePath(dir)
	if state == "" {
		return "", errors.New("no state directory for keep-alive")
	}

	sock := filepath.Join(filepath.Dir(state), "keep.sock")
	if len(sock) > maxSocketPath {
		return "", fmt.Errorf("the keep-alive socket path %s is longer than %d bytes", sock, maxSocketPath)
	}

	return sock, nil
}

func logPath(sock string) string { return filepath.Join(filepath.Dir(sock), "keep.log") }

// writeFrame writes one frame: [u8 type][u32 length][payload].
func writeFrame(w io.Writer, t byte, p []byte) error {
	if len(p) > maxFrame {
		return fmt.Errorf("frame of %d bytes is too long", len(p))
	}

	_, err := w.Write(appendFrame(nil, t, p))

	return err
}

// appendFrame appends a frame to buf; p is at most maxFrame long.
func appendFrame(buf []byte, t byte, p []byte) []byte {
	buf = append(buf, t)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(p))) //nolint:gosec // bounded by maxFrame

	return append(buf, p...)
}

// readFrame reads one frame written by writeFrame.
func readFrame(r io.Reader) (byte, []byte, error) {
	var head [headLen]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}

	n := binary.BigEndian.Uint32(head[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("frame of %d bytes is too long", n)
	}

	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, err
	}

	return head[0], p, nil
}

func resizePayload(cols, rows int) []byte {
	p := make([]byte, resizeLen)
	binary.BigEndian.PutUint16(p, uint16(cols))     //nolint:gosec // terminal sizes fit
	binary.BigEndian.PutUint16(p[2:], uint16(rows)) //nolint:gosec // terminal sizes fit

	return p
}

// peer is one end of a connection; writes from several goroutines take turns.
type peer struct {
	net.Conn

	mu      sync.Mutex
	timeout time.Duration // writeTimeout when 0; tests shorten it
}

// deadline is when a read or write that started now has taken too long.
func (p *peer) deadline() time.Time {
	if p.timeout == 0 {
		return time.Now().Add(writeTimeout)
	}

	return time.Now().Add(p.timeout)
}

// send writes a frame. A peer that takes more than writeTimeout to take
// it is treated as gone, so that it cannot stop the other side.
func (p *peer) send(t byte, payload []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	_ = p.SetWriteDeadline(p.deadline())

	return writeFrame(p.Conn, t, payload)
}

const writeTimeout = 5 * time.Second
