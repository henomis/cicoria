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

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/henomis/cicoria/internal/keep"
)

// remoteScript runs cicoria on the server. A command given to ssh does not
// get the PATH of a login shell, so sh runs as one (-l), and the installer's
// directory is added.
//
// shortcut: what only ~/.bashrc or ~/.zshrc sets, such as nvm, is not seen;
// run the user's own shell when someone needs it.
const remoteScript = `PATH="$PATH:$HOME/.local/bin"; exec cicoria "$@"`

// notFound is the status of a shell that did not find the command.
const notFound = 127

// sshFailed is the status of ssh when the connection failed or dropped.
const sshFailed = 255

// retryWait is the wait before connecting again after a drop.
//
// shortcut: always the same, make it grow when a server that stays down for
// long is a problem.
const retryWait = 5 * time.Second

// remoteTarget splits "[user@]server:path" as scp does: a colon with no
// slash before it. A path in the home on the server comes back with "./" in
// front, so that the cicoria there never takes it for a remote one.
//
// shortcut: no IPv6 address in brackets, add it when someone needs one that
// ~/.ssh/config cannot name.
func remoteTarget(arg string) (host, path string, ok bool) {
	host, path, ok = strings.Cut(arg, ":")
	if !ok || host == "" || strings.Contains(host, "/") {
		return "", "", false
	}

	if path == "~" {
		path = ""
	}

	if rest, home := strings.CutPrefix(path, "~/"); home || !strings.HasPrefix(path, "/") {
		path = "./" + rest
	}

	return host, path, true
}

// remoteCommand is the one string ssh hands to the login shell there. The
// cicoria there is told remote, what the user typed here.
func remoteCommand(remote string, args ...string) string {
	cmd := "exec env " + quote(keep.EnvRemote+"="+remote) + " sh -lc " + quote(remoteScript) + " cicoria"
	for _, a := range args {
		cmd += " " + quote(a)
	}

	return cmd
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// openRemote opens the workspace that arg names on a server, kept alive there.
// A connection that drops is made again until ctrl+c, which is not caught.
func openRemote(arg string) error {
	host, path, _ := remoteTarget(arg)

	if os.Getenv("CICORIA_SESSION") != "" {
		return errors.New("a workspace on another machine does not open from inside a cicoria session")
	}

	out := &output{}

	for {
		before := out.n

		// A shared connection uses the ServerAlive settings of its master, and a
		// dead link would go unnoticed: hence ControlPath=none. The "--" keeps a
		// host that starts with "-" from being read as an option. "-e none" leaves
		// a "~" typed after enter to the agent: ssh would take "~." to hang up.
		cmd := exec.Command("ssh", "-t", "-e", "none", "-o", "ControlPath=none", "-o", "ConnectTimeout=10",
			"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
			"--", host, remoteCommand(arg, "-keep", "--", path))
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, os.Stderr

		err := cmd.Run()

		// With nothing from the server so far, the login never worked.
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != sshFailed || out.n == 0 {
			return endSSH(err, host)
		}

		// A retry that never connected left nothing to put back.
		if out.n > before {
			keep.ResetTerminal()
		}

		fmt.Fprintf(os.Stderr, "cicoria: the connection to %s was lost. Trying again in %d seconds, ctrl+c stops.\n",
			host, retryWait/time.Second)
		time.Sleep(retryWait)

		// Keys typed during the wait must not answer the takeover question.
		keep.DropInput()
	}
}

// output is the terminal, counting what came from the server. That is how a
// connection that dropped is told from a login that never worked.
type output struct{ n int }

func (o *output) Write(p []byte) (int, error) {
	o.n += len(p)

	return os.Stdout.Write(p)
}

// listRemote is "cicoria ls HOST": what is kept alive on host.
func listRemote(host string) error {
	cmd := exec.Command("ssh", "-o", "ConnectTimeout=10", "--", host, remoteCommand(host, "ls"))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr

	return endSSH(cmd.Run(), host)
}

// endSSH ends cicoria as ssh ended, with err: a status other than 0 becomes
// cicoria's own.
func endSSH(err error, host string) error {
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("ssh is not installed on this machine")
	}

	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}

	if exit.ExitCode() == notFound {
		fmt.Fprintf(os.Stderr, "cicoria: cicoria was not found on %s: install it there first\n", host)
	}

	os.Exit(exit.ExitCode())

	return nil
}
