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

package keep

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/henomis/cicoria/internal/session"
)

// reset puts the terminal back however the client ends: end synchronized
// output, leave the alternate screen, mouse, focus reports and bracketed
// paste off, pop the keyboard protocol, show the cursor, reset colours and
// pop the title pushed at attach.
const reset = "\x1b[?2026l\x1b[?1049l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l" +
	"\x1b[?1004l\x1b[?2004l\x1b[<u\x1b[?25h\x1b[0m\x1b[23;0t"

// interrupted is the status of a program that ctrl+c ended, as shells have it.
const interrupted = 130

const pushTitle = "\x1b[22;0t"

const (
	startWait = 5 * time.Second       // how long a new holder has to listen
	startPoll = 50 * time.Millisecond // how often its socket is tried meanwhile
	logTail   = 2000                  // bytes of its log shown when it does not

	firstAttachWait = 2 * startWait // how long a holder waits to start cicoria
)

// Attach is "cicoria" with keep-alive on: it attaches the terminal to the
// workspace's holder, starting one with args when there is none, and
// returns cicoria's exit status.
func Attach(dir string, args []string) (int, error) {
	again := "cicoria -keep in " + dir
	if remote := os.Getenv(EnvRemote); remote != "" {
		again = "cicoria " + remote
		// The holder and its agents may be started from here.
		_ = os.Unsetenv(EnvRemote)
	}

	sock, err := SocketPath(dir)
	if err != nil {
		return 1, err
	}

	in, out := os.Stdin.Fd(), os.Stdout.Fd()

	cols, rows, err := term.GetSize(out)
	if err != nil {
		return 1, fmt.Errorf("keep-alive needs a terminal: %w", err)
	}

	hi := hello{V: Version, Op: opAttach, Cols: cols, Rows: rows, Env: map[string]string{}}
	hi.TTY, _ = os.Readlink("/proc/self/fd/0") // shortcut: Linux only, empty elsewhere; use ttyname when macOS needs it
	hi.TTY = strings.TrimPrefix(hi.TTY, "/dev/")
	hi.From, _ = os.Hostname()

	for _, k := range helloEnv {
		hi.Env[k] = os.Getenv(k)
	}

	// Raw before the hello: the child it starts asks the terminal questions,
	// and the answers must not be echoed.
	state, err := term.MakeRaw(in)
	if err != nil {
		return 1, err
	}

	defer func() { _ = term.Restore(in, state) }()

	p, r, err := connect(sock, args, hi)

	stdin := bufio.NewReader(os.Stdin)

	var b busy
	for errors.As(err, &b) {
		_ = term.Restore(in, state)

		if !askTakeover(stdin, b.by) {
			return 0, nil
		}

		if _, err = term.MakeRaw(in); err != nil {
			return 1, err
		}

		hi.Takeover = true
		p, r, err = connect(sock, args, hi)
	}

	if err != nil {
		return 1, err
	}

	defer func() { _ = p.Close() }()

	fmt.Print(pushTitle)

	status, why, err := relay(p, r, stdin, out)

	// Stop sending what the terminal types, then throw away what it sent
	// meanwhile, so that no late reply lands in the shell.
	_ = p.Close()

	fmt.Print(reset)

	_ = term.Restore(in, state)
	_ = flushInput(in)

	switch why {
	case detachTakeover:
		fmt.Println("cicoria was taken over by another terminal; it is still running.")
	case detachAsked:
		fmt.Printf("cicoria is still running. Run %s to see it again.\n", again)
	}

	return status, err
}

// askTakeover asks whether to take cicoria over from the terminal by.
// ctrl+c ends the client with a status: over SSH, a death by signal would
// look like a dropped connection.
func askTakeover(stdin *bufio.Reader, by string) bool {
	intr := make(chan os.Signal, 1)
	signal.Notify(intr, os.Interrupt)

	go func() {
		if _, ok := <-intr; ok {
			fmt.Println()
			os.Exit(interrupted)
		}
	}()

	fmt.Printf("cicoria is open in another terminal (%s). Take it over? [y/N] ", by)

	answer, _ := stdin.ReadString('\n')

	signal.Stop(intr)
	close(intr)

	answer = strings.TrimSpace(strings.ToLower(answer))

	return answer == "y" || answer == "yes"
}

// relay copies the terminal to the holder and back until the holder says
// goodbye or goes. It returns cicoria's status and the reason of a detach,
// or noDetach.
func relay(p *peer, r, stdin *bufio.Reader, out uintptr) (int, byte, error) {
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)

	defer signal.Stop(winch)

	go func() {
		for range winch {
			if c, r, err := term.GetSize(out); err == nil {
				_ = p.send(frameResize, resizePayload(c, r))
			}
		}
	}()

	go func() {
		buf := make([]byte, bufSize)

		for {
			n, err := stdin.Read(buf)
			if n > 0 && p.send(frameInput, buf[:n]) != nil {
				return
			}

			if err != nil {
				return
			}
		}
	}()

	for {
		t, payload, err := readFrame(r)
		if err != nil {
			return 1, noDetach, errors.New("lost the connection to the keep-alive holder")
		}

		switch t {
		case frameOutput:
			if _, err = os.Stdout.Write(payload); err != nil {
				return 1, noDetach, err
			}
		case frameExit:
			if len(payload) == 1 {
				return int(payload[0]), noDetach, nil
			}

			return 1, noDetach, nil
		case frameDetach:
			if len(payload) == 1 {
				return 0, payload[0], nil
			}

			return 0, detachAsked, nil
		}
	}
}

// connect attaches to the holder on sock, starting one with args, at most
// once, when none answers. A holder whose cicoria just ended refuses: then
// the next one is started.
func connect(sock string, args []string, hi hello) (*peer, *bufio.Reader, error) {
	started := false

	for deadline := time.Now().Add(startWait); ; time.Sleep(startPoll) {
		conn, err := net.Dial("unix", sock)

		switch {
		case err == nil:
		case !started:
			started = true

			if conn, err = startHolder(sock, args); err != nil {
				return nil, nil, err
			}
		case time.Now().After(deadline):
			return nil, nil, err
		default:
			continue
		}

		p, r, err := hand(conn, hi)

		switch {
		case !errors.Is(err, errStopping):
			return p, r, err
		case time.Now().After(deadline):
			return nil, nil, err
		}
	}
}

var errStopping = errors.New("the keep-alive holder is stopping")

// Held says whether a holder answers for the workspace on dir, other than
// the one that runs this cicoria.
func Held(dir string) bool {
	sock, err := SocketPath(dir)
	if err != nil || sock == os.Getenv(EnvSocket) {
		return false
	}

	_, err = askInfo(sock)

	return err == nil
}

// Kept asks every holder on this machine what it holds, sorted by dir.
// A holder that does not answer within a second is left out. One that
// refuses, of another version, comes with OK false and its state dir.
func Kept() []Info {
	state := session.StatePath(".")
	if state == "" {
		return nil
	}

	// One directory per workspace under the state root, as SocketPath has it.
	socks, _ := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(state)), "*", "keep.sock"))

	var kept []Info

	for _, sock := range socks {
		if in, err := askInfo(sock); err == nil {
			kept = append(kept, in)
		}
	}

	slices.SortFunc(kept, func(a, b Info) int { return strings.Compare(a.Dir, b.Dir) })

	return kept
}

// askInfo sends an info hello to the holder on sock and reads its answer.
func askInfo(sock string) (Info, error) {
	var in Info

	conn, err := net.DialTimeout("unix", sock, infoTimeout)
	if err != nil {
		return in, err
	}
	defer func() { _ = conn.Close() }()

	_ = conn.SetDeadline(time.Now().Add(infoTimeout))

	data, err := json.Marshal(hello{V: Version, Op: opInfo})
	if err != nil {
		return in, err
	}

	if _, err = conn.Write(append(data, '\n')); err != nil {
		return in, err
	}

	line, err := bufio.NewReader(conn).ReadSlice('\n')
	if err == nil {
		err = json.Unmarshal(line, &in)
	}

	if err == nil && !in.OK && in.Dir == "" {
		in.Dir = filepath.Dir(sock)
	}

	return in, err
}

const infoTimeout = time.Second

// ResetTerminal puts the terminal back after a connection that dropped
// before the client on the other side could.
func ResetTerminal() {
	fmt.Print(reset)
	DropInput()
}

// DropInput throws away what was typed and not read yet.
func DropInput() { _ = flushInput(os.Stdin.Fd()) }

// busy is the holder's answer when another terminal has the screen.
type busy struct{ by string }

func (b busy) Error() string { return "cicoria is open in another terminal: " + b.by }

// hand sends the hello on conn and reads the reply.
func hand(conn net.Conn, hi hello) (*peer, *bufio.Reader, error) {
	p := &peer{Conn: conn}

	data, err := json.Marshal(hi)
	if err == nil {
		_, err = conn.Write(append(data, '\n'))
	}

	r := bufio.NewReader(conn)

	var line []byte
	if err == nil {
		line, err = r.ReadSlice('\n')
	}

	var rep reply
	if err == nil {
		err = json.Unmarshal(line, &rep)
	}

	switch {
	case err != nil:
	case rep.OK:
		return p, r, nil
	case rep.Why == "busy":
		err = busy{by: rep.By}
	case rep.Why == whyStopping:
		err = errStopping
	case rep.Why == "version":
		err = errors.New("the keep-alive holder runs another version of cicoria: quit it first")
	default:
		err = errors.New("the keep-alive holder refused: " + rep.Why)
	}

	_ = conn.Close()

	return nil, nil, err
}

// startHolder starts "cicoria keep" in a session of its own and waits for
// its socket.
func startHolder(sock string, args []string) (net.Conn, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(exe, append([]string{"keep"}, args...)...) //nolint:gosec // our own binary
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	// What the holder says before its own log is open lands in the log too.
	if err = os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		return nil, err
	}

	logFile, err := os.OpenFile(logPath(sock), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}

	cmd.Stdout, cmd.Stderr = logFile, logFile
	err = cmd.Start()
	_ = logFile.Close()

	if err != nil {
		return nil, err
	}

	_ = cmd.Process.Release()

	for deadline := time.Now().Add(startWait); time.Now().Before(deadline); time.Sleep(startPoll) {
		if conn, dialErr := net.Dial("unix", sock); dialErr == nil {
			return conn, nil
		}
	}

	msg := "the keep-alive holder did not start"

	if data, readErr := os.ReadFile(logPath(sock)); readErr == nil {
		if len(data) > logTail {
			data = data[len(data)-logTail:]
		}

		msg += "; the end of " + logPath(sock) + ":\n" + string(data)
	}

	return nil, errors.New(msg)
}

// Detach asks the holder on sock to let its terminal go, leaving cicoria
// running. It is sent by the cicoria the holder runs.
func Detach(sock string) error {
	conn, err := net.DialTimeout("unix", sock, writeTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	data, err := json.Marshal(hello{V: Version, Op: opDetach})
	if err != nil {
		return err
	}

	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = conn.Write(append(data, '\n'))

	return err
}
