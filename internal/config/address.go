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

package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// The addresses a [[remote]] can have. The names and the query keys of the last
// two are those of BuildKit.
const (
	sshAddress    = "ssh://[user@]host[:port][/path]"
	dockerAddress = "docker-container://container[/path][?context=]"
	podAddress    = "kube-pod://pod[/path][?context=&namespace=&container=]"
)

const sshScheme = "ssh"

// atServer is what runs on the server.
var atServer = []string{"cicoria", "server", "connect"}

// findCicoria runs cicoria on a machine reached over ssh, where the PATH of a
// command often lacks the place install.sh puts it. sh, as the login shell can be
// any.
const findCicoria = `sh -c 'PATH="$PATH:$HOME/.local/bin"; exec cicoria server connect "$@"' sh`

// addressCommand returns the command line that reaches the server at address.
func addressCommand(address string) ([]string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}

	var form string

	switch u.Scheme {
	case sshScheme:
		form = sshAddress
	case "docker-container":
		form = dockerAddress
	case "kube-pod":
		form = podAddress
	default:
		return nil, fmt.Errorf("it is not one of %s, %s and %s", sshAddress, dockerAddress, podAddress)
	}

	argv, err := schemeCommand(u)
	if err != nil {
		return nil, fmt.Errorf("%w: write it as %s", err, form)
	}

	return argv, nil
}

func schemeCommand(u *url.URL) ([]string, error) {
	host := u.Hostname()

	switch {
	case host == "":
		return nil, errors.New("it names nothing to connect to")
	case strings.HasPrefix(host, "-"):
		return nil, fmt.Errorf("%q starts with a -", host)
	case u.Fragment != "":
		return nil, errors.New("it has a #")
	}

	if u.Scheme == sshScheme {
		return sshCommand(u, host)
	}

	if u.User != nil || u.Port() != "" {
		return nil, errors.New("it has a user or a port")
	}

	if strings.HasPrefix(u.Path, "/~") {
		return nil, errors.New("its path starts with ~, which only ssh:// can have")
	}

	// Where the command starts, as with no path.
	var dir []string
	if u.Path != "" && u.Path != "/" {
		dir = []string{u.Path}
	}

	connect := slices.Concat(atServer, dir)

	if u.Scheme == "docker-container" {
		q, err := query(u, "context")
		if err != nil {
			return nil, err
		}

		return slices.Concat([]string{"docker"}, option("--context", q["context"]),
			[]string{"exec", "-i", host}, connect), nil
	}

	q, err := query(u, "context", "namespace", "container")
	if err != nil {
		return nil, err
	}

	return slices.Concat([]string{"kubectl"}, option("--context", q["context"]), []string{"exec", "-i"},
		option("-n", q["namespace"]), []string{host}, option("-c", q["container"]), []string{"--"}, connect), nil
}

func sshCommand(u *url.URL, host string) ([]string, error) {
	if _, err := query(u); err != nil {
		return nil, err
	}

	if _, has := u.User.Password(); has {
		return nil, errors.New("it has a password: log in with a key")
	}

	user := u.User.Username()
	if strings.HasPrefix(user, "-") {
		return nil, fmt.Errorf("%q starts with a -", user)
	}

	if user != "" {
		host = user + "@" + host
	}

	run := findCicoria

	switch home, inHome := strings.CutPrefix(u.Path+"/", "/~/"); {
	case inHome:
		run += " ~/" + quote(strings.TrimSuffix(home, "/"))
	case strings.HasPrefix(u.Path, "/~"):
		return nil, errors.New("its path is in the home directory of another user")
	case u.Path != "" && u.Path != "/":
		run += " " + quote(u.Path)
	}

	// cicoria cannot show a question of ssh, such as for a password.
	return slices.Concat([]string{"ssh", "-o", "BatchMode=yes"}, option("-p", u.Port()), []string{host, run}), nil
}

// query returns the query of an address, which can have these keys.
func query(u *url.URL, keys ...string) (map[string]string, error) {
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, err
	}

	q := map[string]string{}

	for key, v := range values {
		switch {
		case !slices.Contains(keys, key):
			return nil, fmt.Errorf("it cannot have %q", key)
		case len(v) > 1:
			return nil, fmt.Errorf("it has %q twice", key)
		case v[0] == "":
			return nil, fmt.Errorf("its %q is empty", key)
		case strings.HasPrefix(v[0], "-"):
			return nil, fmt.Errorf("its %q starts with a -", key)
		}

		q[key] = v[0]
	}

	return q, nil
}

func option(name, value string) []string {
	if value == "" {
		return nil
	}

	return []string{name, value}
}

// quote makes one word of s for a shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
