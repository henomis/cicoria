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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRemoteTarget tells a workspace on a server from a local directory.
func TestRemoteTarget(t *testing.T) {
	for _, c := range []struct {
		arg, host, path string
		ok              bool
	}{
		{"me@server:src/app", "me@server", "./src/app", true},
		{"me@server:~/src/app", "me@server", "./src/app", true},
		{"server:/srv/app", "server", "/srv/app", true},
		{"server:odd:name", "server", "./odd:name", true},
		{"server:", "server", "./", true},
		{"server:~", "server", "./", true},
		{"server:src/app", "server", "./src/app", true},
		{"./odd:name", "", "", false},
		{"/tmp/odd:name", "", "", false},
		{":name", "", "", false},
		{"src/app", "", "", false},
	} {
		host, path, ok := remoteTarget(c.arg)
		if host != c.host || path != c.path || ok != c.ok {
			t.Errorf("remoteTarget(%q) = %q, %q, %v, want %q, %q, %v", c.arg, host, path, ok, c.host, c.path, c.ok)
		}

		if _, _, again := remoteTarget(path); again {
			t.Errorf("the path %q of %q is remote again", path, c.arg)
		}
	}
}

// TestRemoteCommand runs the command as a server would: cicoria is found
// where the installer puts it, and gets its arguments as they were given.
func TestRemoteCommand(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")

	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}

	// The PATH set here keeps out a cicoria installed on this machine.
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("PATH=/usr/bin:/bin\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fake := "#!/bin/sh\nprintf '%s\\n' \"$CICORIA_REMOTE\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "cicoria"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}

	const remote = "me@server:it's $(echo no)"

	args := []string{"-keep", "--", "./a b", "./it's", "./$(echo no)", "-dash", "./odd:name"}
	cmd := exec.Command("sh", "-c", remoteCommand(remote, args...))

	cmd.Env = append(os.Environ(), "HOME="+home)

	out, err := cmd.CombinedOutput()
	if want := remote + "\n" + strings.Join(args, "\n") + "\n"; err != nil || string(out) != want {
		t.Errorf("got %q, %v, want %q", out, err, want)
	}
}

// TestRemoteRefused checks what a remote workspace does not take. No ssh is
// on the PATH, so nothing connects when a refusal is missing.
func TestRemoteRefused(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("CICORIA_SESSION", "")

	const remote = "me@server:src/app"

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"ssh://me@server/src/app"}, "[user@]server:path"},
		{[]string{"-config=x.toml", remote}, "-config does not work"},
		{[]string{"-keep=false", remote}, "-keep=false"},
		{[]string{remote, "more"}, "too many arguments"},
		{[]string{"-keep", remote}, "ssh is not installed"},
	} {
		if err := run(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("run(%q) = %v, want %q in it", c.args, err, c.want)
		}
	}

	t.Setenv("CICORIA_SESSION", "1")

	if err := run([]string{remote}); err == nil || !strings.Contains(err.Error(), "inside a cicoria session") {
		t.Errorf("run in a session = %v", err)
	}

	if err := listRemote("me@server"); err == nil || !strings.Contains(err.Error(), "ssh is not installed") {
		t.Errorf("listRemote in a session = %v", err)
	}
}
