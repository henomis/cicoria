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
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/term"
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
	env := notifyEnv([]string{"PATH=/bin", "CICORIA_SESSION=s9", "CICORIA_SOCK=/sock", "CICORIA_PORT=1"}, s, "needs-input", "api needs input")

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

func TestTerminalNotice(t *testing.T) {
	for _, c := range []struct {
		tmux bool
		text string
		want string
	}{
		{false, "api is done", "\x1b]9;api is done\x1b\\"},
		{true, "hi", "\x1bPtmux;\x1b\x1b]9;hi\x1b\x1b\\\x1b\\"},
		// A name cannot end the sequence or start another.
		{false, "a\x1b]0;x\ab\u009c\nc", "\x1b]9;a]0,xbc\x1b\\"},
		// Nor be read as a progress or other numbered OSC 9 command.
		{false, "4;1 is done", "\x1b]9;4,1 is done\x1b\\"},
	} {
		if got := terminalNotice(c.tmux, c.text); got != c.want {
			t.Errorf("tmux=%v %q = %q, want %q", c.tmux, c.text, got, c.want)
		}
	}
}

func TestNoticeEvent(t *testing.T) {
	for _, c := range []struct {
		now, before agent.Status
		u           agent.Update
		want        string
	}{
		{agent.NeedsInput, agent.Working, agent.Update{}, "needs-input"},
		{agent.NeedsInput, agent.NeedsInput, agent.Update{}, ""},
		{agent.Idle, agent.Working, agent.Update{Failed: true}, "failed"},
		{agent.Idle, agent.Working, agent.Update{TurnEnded: true}, "done"},
		{agent.Idle, agent.Working, agent.Update{TurnEnded: true, Background: 1}, ""},
		{agent.Idle, agent.Idle, agent.Update{TurnEnded: true}, ""},
		{agent.Idle, agent.Working, agent.Update{Interrupted: true}, ""},
		{agent.Working, agent.Idle, agent.Update{}, ""},
	} {
		if got := noticeEvent(c.now, c.before, c.u); got != c.want {
			t.Errorf("%v from %v by %+v = %q, want %q", c.now, c.before, c.u, got, c.want)
		}
	}
}

// leaves runs cmd and the commands of each batch it gives, and returns
// how many commands ran and what they gave.
func leaves(cmd tea.Cmd) (int, []tea.Msg) {
	if cmd == nil {
		return 0, nil
	}

	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		n, out := 0, []tea.Msg(nil)

		for _, c := range b {
			k, msgs := leaves(c)
			n, out = n+k, append(out, msgs...)
		}

		return n, out
	}

	return 1, []tea.Msg{msg}
}

// noticeModel is a model with session web, not on screen, which has just
// failed, and a notify_command that writes the event it is told of to the
// file it returns.
func noticeModel(t *testing.T) (*Model, *session.Session, string) {
	t.Helper()
	// No desktop notifier can be found, so none is raised.
	t.Setenv("PATH", "")
	t.Setenv("TMUX", "")

	m, _, web := callsModel(t)
	out := filepath.Join(t.TempDir(), "event")
	m.cfg.NotifyCommand = []string{"/bin/sh", "-c", `printf %s "$CICORIA_EVENT" > "$0"`, out}

	return m, web, out
}

// The keys combine as web/docs.html says: notify and notify_via give the
// built-in notice, notify_command runs whether notify is on or off.
func TestNoticeDelivery(t *testing.T) {
	for _, c := range []struct {
		name    string
		notify  bool
		via     string
		command bool
		cmds    int
		raw     string
	}{
		{"defaults", true, "desktop", false, 1, ""},
		{"terminal", true, "terminal", false, 1, "\x1b]9;web: the turn ended on an error\x1b\\"},
		{"bell", true, "bell", false, 1, "\a"},
		{"off with terminal", false, "terminal", false, 0, ""},
		{"off with a command", false, "bell", true, 1, ""},
		{"bell and a command", true, "bell", true, 2, "\a"},
	} {
		m, web, out := noticeModel(t)

		m.cfg.Notify, m.cfg.NotifyVia = c.notify, c.via
		if !c.command {
			m.cfg.NotifyCommand = nil
		}

		n, msgs := leaves(m.notice(noticeMsg{web.ID, "failed", web.Since}))
		if n != c.cmds {
			t.Errorf("%s: %d commands, want %d", c.name, n, c.cmds)
		}

		var raw string

		for _, msg := range msgs {
			if r, ok := msg.(tea.RawMsg); ok {
				raw = r.Msg.(string)
			}
		}

		if raw != c.raw {
			t.Errorf("%s: wrote %q to the terminal, want %q", c.name, raw, c.raw)
		}

		got, _ := os.ReadFile(out)
		if want := map[bool]string{true: "failed"}[c.command]; string(got) != want {
			t.Errorf("%s: notify_command was told %q, want %q", c.name, got, want)
		}
	}
}

// Nothing is notified when the status changed in the meantime, the
// session is on screen, or notifications are silenced.
func TestNoticeDropped(t *testing.T) {
	for name, change := range map[string]func(m *Model, web *session.Session){
		"status changed": func(_ *Model, web *session.Session) { web.Since = web.Since.Add(time.Second) },
		"on screen":      func(m *Model, _ *session.Session) { m.active = 1 },
		"hold":           func(m *Model, _ *session.Session) { m.hold = &hold{} },
		"muted":          func(m *Model, _ *session.Session) { m.muted = true },
		"closed":         func(m *Model, _ *session.Session) { m.sessions = m.sessions[:1] },
	} {
		m, web, out := noticeModel(t)
		n := noticeMsg{web.ID, "failed", web.Since}
		change(m, web)

		if cmd := m.notice(n); cmd != nil {
			t.Errorf("%s: something was notified", name)
		}

		if _, err := os.Stat(out); err == nil {
			t.Errorf("%s: notify_command ran", name)
		}
	}
}

// A turn that ends while a queued message waits is no news: the message
// goes out at once and the agent is working again.
func TestHookNoticeAfterQueuedSend(t *testing.T) {
	m, web, out := noticeModel(t)
	m.cfg.NotifyOn, web.Key = []string{"done"}, "k"

	tm, err := term.Start(exec.Command("/bin/cat"), 20, 3)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tm.Close() }()

	web.Term, web.Status = tm, agent.NeedsInput
	web.Enqueue(session.Message{Text: "next"})

	_, msgs := leaves(m.handleHook(ipc.Event{Session: web.ID, Key: "k", Payload: json.RawMessage(`{"hook_event_name":"Stop"}`)}))
	if web.Status != agent.Working {
		t.Fatalf("status = %v, want the queued message sent", web.Status)
	}

	for _, msg := range msgs {
		if n, ok := msg.(noticeMsg); ok && m.notice(n) != nil {
			t.Errorf("notified %q while the agent works", n.event)
		}
	}

	if _, err = os.Stat(out); err == nil {
		t.Error("notify_command ran")
	}
}

// A hook schedules a notice only for an event notify_on lists, of a
// session not on screen, while notifications are not silenced.
func TestHookSchedulesNotice(t *testing.T) {
	work := json.RawMessage(`{"hook_event_name":"UserPromptSubmit"}`)
	fail := json.RawMessage(`{"hook_event_name":"StopFailure"}`)

	for _, c := range []struct {
		name  string
		on    []string
		muted bool
		want  bool
	}{
		{"defaults", []string{"needs-input"}, false, false},
		{"failed", []string{"failed"}, false, true},
		{"done only", []string{"done"}, false, false},
		{"muted", []string{"failed"}, true, false},
	} {
		m, web, _ := noticeModel(t)
		m.cfg.NotifyOn, m.muted, web.Key = c.on, c.muted, "k"
		m.handleHook(ipc.Event{Session: web.ID, Key: "k", Payload: work})
		_, msgs := leaves(m.handleHook(ipc.Event{Session: web.ID, Key: "k", Payload: fail}))

		got := slices.ContainsFunc(msgs, func(msg tea.Msg) bool {
			n, ok := msg.(noticeMsg)
			return ok && n.id == web.ID && n.event == "failed" && n.since.Equal(web.Since)
		})
		if got != c.want {
			t.Errorf("%s: notice scheduled = %v, want %v", c.name, got, c.want)
		}
	}
}

// With no event in notify_on nothing can be notified: ctrl+a N has
// nothing to switch.
func TestToggleNotifyNeedsEvents(t *testing.T) {
	m := &Model{cfg: config.Default()}
	m.cfg.NotifyOn = []string{}

	m.toggleNotify()

	if m.muted || !strings.Contains(m.message, "no notifications are set up") {
		t.Errorf("muted = %v, message = %q", m.muted, m.message)
	}
}
