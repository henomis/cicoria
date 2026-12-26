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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/config"
)

func TestRenderSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	long := strings.Repeat("echo alert; ", 30) + "END-OF-COMMAND"
	file := "prefix = \"ctrl+b\"\nnotify = true\nnotify_command = [\"sh\", \"-c\", \"" + long + "\"]\n" +
		"[agents.aider]\ncommand = [\"no-such-aider\"]\nacp = true\n" +
		"[[remote]]\nname = \"devbox\"\ncommand = [\"ssh\", \"box\"]\n" +
		"[[remote]]\nname = \"pod\"\naddress = \"kube-pod://cicoria-0\"\n"

	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	m := &Model{width: 160, height: 80, cfg: cfg, adapters: cfg.Adapters(), muted: true, showIgnored: cfg.IgnoredFiles}
	m.openSettings()
	m.settings.found = map[string]string{"claude": "/bin/claude"}

	screen := func() string { return ansi.Strip(strings.Join(m.renderSettings(), "\n")) }

	got := screen()
	for _, want := range []string{
		"settings  " + path + " · 6 set in the file",
		"setting", "type", "default", "meaning", "boolean", "list needs-input|failed|done",
		"prefix", `"ctrl+b"`, `"ctrl+a"`,
		"notify", "true", "off in this run: ctrl+b N turns notifications on again",
		"timeline.keep_days", "30", "default",
		"[[remote]]", "devbox · ssh box", "pod · kube-pod://cicoria-0", "aider", "yours acp", "no-such-aider", "not found on PATH", "guessed from the screen",
		"claude", "built in", "/bin/claude", "reported, answers questions",
		"In this run: \"ctrl+b\". Default: \"ctrl+a\".", "Allowed: a key", "In config.toml:  prefix = \"ctrl+b\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the page lacks %q:\n%s", want, got)
		}
	}

	// Muted, every notification setting says so.
	if n := strings.Count(got, "off in this run: ctrl+b N"); n != 4 {
		t.Errorf("%d rows say notifications are off, want the four notify keys:\n%s", n, got)
	}

	// The box under a long command shows all of it, wrapped.
	for m.settings.cursor = 0; m.settings.cursor < 40; m.settings.cursor++ {
		if strings.Contains(screen(), "─ notify_command") {
			break
		}
	}

	if got = screen(); !strings.Contains(got, "─ notify_command") || !strings.Contains(got, "END-OF-COMMAND") {
		t.Errorf("the box does not show the whole command:\n%s", got)
	}

	item := remoteItem(cfg.Remotes[1])
	if got = strings.Join(item.detail, "\n"); !strings.Contains(got, "kubectl exec -i cicoria-0 -- cicoria server connect") ||
		!strings.Contains(got, `address = "kube-pod://cicoria-0"`) {
		t.Errorf("the box of an address:\n%s", got)
	}

	m.settings.cursor = 0

	// Only what the file sets.
	m.settingsKey(tea.KeyPressMsg{Code: 'a', Text: "a"})

	if got = screen(); strings.Contains(got, "timeline.keep_days") || !strings.Contains(got, "prefix") || strings.Contains(got, "codex") {
		t.Errorf("a should leave only what is set:\n%s", got)
	}

	// An edit read back shows what changes at the next start.
	m.settings.file.Prefix = "ctrl+x"

	if got = screen(); !strings.Contains(got, `the file now says "ctrl+x": cicoria uses it at the next start`) ||
		!strings.Contains(got, "1 change(s) at the next start") {
		t.Errorf("no note of the change:\n%s", got)
	}

	m.settings.err = errors.New(path + ": timeline text is \"all\"")

	if got = screen(); !strings.Contains(got, "not read") || !strings.Contains(got, "The file was not read") {
		t.Errorf("no banner for a bad file:\n%s", got)
	}
}
