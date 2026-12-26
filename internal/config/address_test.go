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
	"os/exec"
	"strings"
	"testing"
)

func TestAddress(t *testing.T) {
	// The words of each command are between bars.
	for address, want := range map[string]string{
		"ssh://box":                          "ssh|-o|BatchMode=yes|box|" + findCicoria,
		"ssh://box/":                         "ssh|-o|BatchMode=yes|box|" + findCicoria,
		"ssh://me@box:2222/srv/src":          "ssh|-o|BatchMode=yes|-p|2222|me@box|" + findCicoria + " '/srv/src'",
		"ssh://me@box/~/src":                 "ssh|-o|BatchMode=yes|me@box|" + findCicoria + " ~/'src'",
		"ssh://box/~":                        "ssh|-o|BatchMode=yes|box|" + findCicoria + " ~/''",
		"ssh://[::1]:22/~/a%20b":             "ssh|-o|BatchMode=yes|-p|22|::1|" + findCicoria + " ~/'a b'",
		"docker-container://my_box":          "docker|exec|-i|my_box|cicoria|server|connect",
		"docker-container://b/srv/a b":       "docker|exec|-i|b|cicoria|server|connect|/srv/a b",
		"docker-container://box?context=far": "docker|--context|far|exec|-i|box|cicoria|server|connect",
		"kube-pod://cicoria-0":               "kubectl|exec|-i|cicoria-0|--|cicoria|server|connect",
		"kube-pod://p/srv?context=home&namespace=dev&container=c": "kubectl|--context|home|exec|-i|-n|dev|p|-c|c|--|" +
			"cicoria|server|connect|/srv",
	} {
		got, err := addressCommand(address)
		if err != nil || strings.Join(got, "|") != want {
			t.Errorf("%s:\n got %q, %v\nwant %q", address, got, err, want)
		}
	}
}

func TestAddressRefused(t *testing.T) {
	for address, want := range map[string]string{
		"box":                              "it is not one of ssh://",
		"docker://box":                     "docker-container://",
		"k8s://box":                        "kube-pod://",
		"ssh://":                           "names nothing",
		"ssh:box":                          "names nothing",
		"ssh:///srv":                       "names nothing",
		"docker-container://":              "names nothing",
		"kube-pod://?context=a":            "names nothing",
		"ssh://-oProxyCommand=x":           "starts with a -",
		"ssh://-oProxyCommand=x@box":       "starts with a -",
		"ssh://%2DoProxyCommand=x@box":     "starts with a -",
		"ssh://%2Dbox":                     "invalid URL escape",
		"docker-container://-box":          "starts with a -",
		"kube-pod://-pod":                  "starts with a -",
		"kube-pod://p?namespace=%2D-all":   "starts with a -",
		"docker-container://b?context=-x":  "starts with a -",
		"ssh://me:secret@box":              "password",
		"ssh://box?context=a":              `cannot have "context"`,
		"ssh://box#a":                      "#",
		"ssh://box/~you/src":               "another user",
		"docker-container://b?namespace=a": `cannot have "namespace"`,
		"docker-container://b?context=":    "empty",
		"kube-pod://p?context=a&context=b": "twice",
		"kube-pod://p?pod=a":               podAddress,
		"docker-container://me@b":          "user or a port",
		"kube-pod://p:80":                  "user or a port",
		"docker-container://b/~/src":       "only ssh://",
	} {
		if got, err := addressCommand(address); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %q, %v; want an error with %q", address, got, err, want)
		}
	}
}

// What a remote shell makes of the path is the path.
func TestAddressQuoting(t *testing.T) {
	const path = `it's $(x) "a" \ *`

	home := t.TempDir()
	cmd := exec.Command("sh", "-c", "printf %s ~/"+quote(path))
	cmd.Env = []string{"HOME=" + home}

	if out, err := cmd.Output(); err != nil || string(out) != home+"/"+path {
		t.Errorf("the shell read %q, %v", out, err)
	}
}

func TestLoadAddress(t *testing.T) {
	cfg, err := Load(write(t, "[[remote]]\nname = \"box\"\naddress = \"docker-container://b\""))
	if err != nil || len(cfg.Remotes[0].Command) == 0 || cfg.Remotes[0].Command[0] != "docker" {
		t.Errorf("remotes = %+v, %v", cfg.Remotes, err)
	}

	for _, keys := range []string{"", "address = \"ssh://b\"\ncommand = [\"x\"]", "address = \"ssh://b\"\ncommand = []", "address = \"tcp://b\""} {
		if _, err = Load(write(t, "[[remote]]\nname = \"box\"\n"+keys)); err == nil || !strings.Contains(err.Error(), `"box"`) {
			t.Errorf("%q: %v", keys, err)
		}
	}
}
