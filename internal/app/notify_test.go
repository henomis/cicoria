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

package app

import (
	"slices"
	"strings"
	"testing"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
)

func TestNotifier(t *testing.T) {
	// A name can hold anything: it must reach the system as text.
	text := `"; do shell script "x" -- needs input`
	for _, goos := range []string{"linux", "darwin"} {
		argv := notifier(goos, text)
		if argv[len(argv)-1] != text {
			t.Errorf("%s: the text is not the last argument: %q", goos, argv)
		}

		if i := slices.IndexFunc(argv[:len(argv)-1], func(a string) bool { return strings.Contains(a, "shell script") }); i >= 0 {
			t.Errorf("%s: the text is part of argument %d: %q", goos, i, argv)
		}
	}

	if got := notifier("darwin", text)[0]; got != "osascript" {
		t.Errorf("darwin notifies with %q", got)
	}

	if got := notifier("linux", text)[0]; got != "notify-send" {
		t.Errorf("linux notifies with %q", got)
	}
}

func TestNotifyEnv(t *testing.T) {
	s := session.New("s1", "api", "/w", agent.NewClaude(nil))
	s.Question = "Run `rm x`?"
	env := notifyEnv([]string{"PATH=/bin", "CICORIA_SESSION=s9", "CICORIA_SOCK=/sock", "CICORIA_PORT=1"}, s, "api needs input")

	for _, kv := range []string{
		"PATH=/bin", "CICORIA_EVENT=needs-input", "CICORIA_NAME=api", "CICORIA_AGENT=claude",
		"CICORIA_DIR=/w", "CICORIA_TEXT=api needs input", "CICORIA_QUESTION=Run `rm x`?",
	} {
		if !slices.Contains(env, kv) {
			t.Errorf("env lacks %q: %q", kv, env)
		}
	}

	for _, kv := range env {
		if strings.HasPrefix(kv, "CICORIA_SESSION=") || strings.HasPrefix(kv, "CICORIA_SOCK=") || strings.HasPrefix(kv, "CICORIA_PORT=") {
			t.Errorf("env keeps %q", kv)
		}
	}
}
