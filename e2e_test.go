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
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/term"
)

// fakeAgent stands in for Claude Code: it prints what it is told, and
// reports hook events through "cicoria hook" the way the real agent would.
const fakeAgent = `
hook() { printf '%s' "$1" | "$CICORIA_BIN" hook; }
echo "agent ready"
hook '{"hook_event_name":"SessionStart"}'
while read -r cmd arg; do
  case "$cmd" in
    work) hook '{"hook_event_name":"UserPromptSubmit"}' ;;
    ask)  hook '{"hook_event_name":"Notification","notification_type":"permission_prompt"}' ;;
    menu) hook '{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"rm build"}}'
          printf 'Do you want to proceed?\n\342\235\257 1. Yes\n  2. No, and tell me what to do (esc)\n'
          hook '{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"May I run Bash?"}'
          read -r ans
          printf 'answer %s\n' "$ans" | cat -v
          hook '{"hook_event_name":"PostToolUse"}' ;;
    field) hook '{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"Which?"}'
          printf 'Which colour?\n\342\235\257 1. Blue\n  2. Type something else\n'
          read -r ans
          printf 'colour %s\n' "$ans" | cat -v
          hook '{"hook_event_name":"PostToolUse"}' ;;
    days) hook '{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"Which days?"}'
          printf 'Which days?\n\342\235\257 1. [ ] Mon\n  2. [ ] Tue\n     Next\n'
          read -r tick
          printf 'Which days?\n  1. [ ] Mon\n\342\235\257 2. [\342\234\224] Tue\n     Next\n'
          read -r go
          printf 'ticked %s then %s\n' "$tick" "$go" | cat -v
          hook '{"hook_event_name":"PostToolUse"}' ;;
    stop) hook '{"hook_event_name":"Stop"}' ;;
    delay) (sleep 1; hook '{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"May I push?"}') & ;;
    after) (sleep 2; hook "$arg") & ;;
    sub)  hook '{"hook_event_name":"UserPromptSubmit","session_id":"conv-1","agent_id":"a1","agent_type":"general-purpose","prompt":"look around"}'
          echo "subagent told" ;;
    report) hook '{"hook_event_name":"UserPromptSubmit","session_id":"conv-1","prompt_id":"p2","prompt":"<agent-message from=\"a1\">\n[Subagent hand-back] all clear\n</agent-message>"}' ;;
    turn) hook "{\"hook_event_name\":\"UserPromptSubmit\",\"session_id\":\"$arg\"}" ;;
    args) prev=; resume=none; how=resume
          for a in "$@"; do [ "$prev" = --resume ] && resume=$a; [ "$a" = --session-id ] && resume=fixed-id; [ "$a" = --fork-session ] && how=fork; prev=$a; done
          echo "$how $resume" ;;
    exit) exit 0 ;;
    reply) hook "{\"hook_event_name\":\"Stop\",\"last_assistant_message\":\"$arg\"}" ;;
    speak)  hook "{\"hook_event_name\":\"MessageDisplay\",\"message_id\":\"m1\",\"index\":${arg%% *},\"delta\":\"${arg#* }\\n\"}" ;;
    fail) hook '{"hook_event_name":"StopFailure"}' ;;
    interrupt) hook '{"hook_event_name":"Interrupt","source":"user","reason":"stop"}' ;;
    news) hook '{"hook_event_name":"Notification","notification_type":"auth_success"}' ;;
    edit) echo "hello from the agent" > "$arg"
          hook "{\"hook_event_name\":\"PostToolUse\",\"tool_input\":{\"file_path\":\"$PWD/$arg\"}}" ;;
    branch) git switch -q -c "$arg" ;;
    size) echo "size $(stty size)" ;;
    pwd)  echo "in $PWD" ;;
    id)   echo "session=$CICORIA_SESSION" ;;
    forge) printf '%s' '{"hook_event_name":"UserPromptSubmit"}' | CICORIA_SESSION="$arg" "$CICORIA_BIN" hook
          printf '%s' '{"hook_event_name":"UserPromptSubmit"}' | CICORIA_SESSION="$arg" CICORIA_KEY= "$CICORIA_BIN" hook
          echo "forged $?" ;;
    many) seq 1 100 ;;
    usage) printf '{"model":{"display_name":"Opus 5.5"},"effort":{"level":"medium"},"context_window":{"context_window_size":200000,"used_percentage":62},"rate_limits":{"five_hour":{"used_percentage":95,"resets_at":4102444800}}}' |
          "$CICORIA_BIN" hook statusline
          echo "status line exit $?" ;;
    *)    echo "got $cmd $arg" ;;
  esac
done
`

// fakeCopilot stands in for Copilot CLI: its hooks say their name on the
// command line, and none runs before the first message.
const fakeCopilot = `
hook() { printf '%s' "$2" | "$CICORIA_BIN" hook "$1"; }
echo "copilot ready"
while read -r cmd arg; do
  case "$cmd" in
    work) hook userPromptSubmitted '{"prompt":"work"}'
          hook sessionStart '{"source":"new"}' ;;
    ask)  hook notification '{"notification_type":"permission_prompt"}' ;;
    stop) hook agentStop '{"stopReason":"end_turn"}' ;;
    edit) echo "hello from copilot" > "$arg"
          hook postToolUse "{\"toolName\":\"create\",\"toolArgs\":{\"path\":\"$PWD/$arg\"}}" ;;
    *)    echo "got $cmd" ;;
  esac
done
`

// fakeCodex stands in for Codex CLI: its payloads say which hook they are
// from, and none runs before the first message.
const fakeCodex = `
hook() { printf '{"hook_event_name":"%s","cwd":"%s",%s}' "$1" "$PWD" "$2" | "$CICORIA_BIN" hook; }
echo "codex ready"
while read -r cmd arg; do
  case "$cmd" in
    work) hook SessionStart '"source":"startup"'
          hook UserPromptSubmit '"prompt":"work"' ;;
    sub)  hook UserPromptSubmit '"agent_id":"a1","agent_type":"default","prompt":"look around"'
          echo "subagent told" ;;
    ask)  hook PermissionRequest '"tool_name":"Bash"' ;;
    stop) hook Stop '"last_assistant_message":"done"' ;;
    edit) echo "hello from codex" > "$arg"
          hook PostToolUse "\"tool_name\":\"apply_patch\",\"tool_input\":{\"command\":\"*** Begin Patch\\n*** Add File: $arg\\n+hello\\n*** End Patch\"}" ;;
    *)    echo "got $cmd" ;;
  esac
done
`

// fakeGrok stands in for Grok CLI: its hooks come from the agent file it is
// given, and it stops once more as it exits.
const fakeGrok = `
hook() { printf '{"hookEventName":"%s","hook_event_name":"%s","session_id":"%s",%s}' "$1" "$1" "$conv" "$2" | "$CICORIA_BIN" hook; }
conv=conv resume=none
prev=; for a in "$@"; do [ "$prev" = --agent ] && [ -f "$a" ] && echo "agent file found"; [ "$prev" = --resume ] && resume=$a; prev=$a; done
echo "grok ready"
hook SessionStart '"source":"startup"'
while read -r cmd arg; do
  case "$cmd" in
    work) hook UserPromptSubmit '"promptId":"p1","prompt":"work"' ;;
    sub)  conv=child
          hook UserPromptSubmit '"promptId":"p2","prompt":"look around","subagentType":"general-purpose","agent_type":"general-purpose"'
          conv=conv
          echo "subagent told" ;;
    substop) conv=child
          hook Stop '"promptId":"p2","reason":"end_turn","last_assistant_message":"all clear","agent_type":"general-purpose"'
          conv=conv
          echo "subagent done" ;;
    report) hook UserPromptSubmit '"promptId":"subagent-completed-child","prompt":"<system-reminder>\nWhile you were idle, 1 background subagent completed:\n"' ;;
    args) echo "resume $resume" ;;
    ask)  hook Notification '"notification_type":"permission_prompt","message":"May I run it?"' ;;
    stop) hook Stop '"reason":"end_turn","last_assistant_message":"Done."' ;;
    shutdown) hook Stop '"reason":"shutdown"'
          echo "shut down" ;;
    edit) echo "hello from grok" > "$arg"
          hook PostToolUse "\"cwd\":\"$PWD\",\"tool_name\":\"write\",\"tool_input\":{\"file_path\":\"$arg\"}" ;;
    *)    echo "got $cmd" ;;
  esac
done
`

// fakeACP is an agent that speaks the Agent Client Protocol: one line of JSON
// for each message, and nothing on a screen.
const fakeACP = `
send() { printf '{"jsonrpc":"2.0",%s}\n' "$1"; }
update() { send "\"method\":\"session/update\",\"params\":{\"sessionId\":\"conv\",\"update\":{\"sessionUpdate\":$1}}"; }
say() { update "\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"$1\"}"; }
end() { send "\"id\":$turn,\"result\":{\"stopReason\":\"$1\"}"; }
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/^{"jsonrpc":"2.0","id":\([0-9]*\),.*/\1/p')
  case "$line" in
    *'"method":"initialize"'*) send "\"id\":$id,\"result\":{\"protocolVersion\":1,\"agentCapabilities\":{\"loadSession\":true},\"authMethods\":[]}" ;;
    *'"method":"session/new"'*) send "\"id\":$id,\"result\":{\"sessionId\":\"conv\"}" ;;
    *'"method":"session/load"'*)
      update '"user_message_chunk","content":{"type":"text","text":"old question"}'
      update "\"tool_call\",\"toolCallId\":\"o\",\"title\":\"Write main.go\",\"kind\":\"edit\",\"status\":\"completed\",\"locations\":[{\"path\":\"$PWD/main.go\"}]"
      say "old answer"
      send "\"id\":$id,\"result\":{}" ;;
    *'"method":"session/cancel"'*) end cancelled ;;
    *'"method":"session/prompt"'*)
      turn=$id
      text=$(printf '%s' "$line" | sed -n 's/.*"text":"\([^"]*\)".*/\1/p')
      case "$text" in
        work) say "on it" ;;
        edit) update '"tool_call","toolCallId":"t","title":"Write notes.txt","kind":"edit","status":"pending"'
              send '"id":99,"method":"session/request_permission","params":{"sessionId":"conv","toolCall":{"toolCallId":"t"},"options":[{"optionId":"yes","name":"Allow once","kind":"allow_once"},{"optionId":"no","name":"Reject","kind":"reject_once"}]}' ;;
        usage) update '"usage_update","used":42000,"size":1000000'; end end_turn ;;
        fail) send "\"id\":$turn,\"error\":{\"code\":-32603,\"message\":\"the model is away\"}" ;;
        *)    say "got $text"; end end_turn ;;
      esac ;;
    *'"optionId":"yes"'*)
      echo "hello from acp" > notes.txt
      update "\"tool_call_update\",\"toolCallId\":\"t\",\"status\":\"completed\",\"locations\":[{\"path\":\"$PWD/notes.txt\"}]"
      say "Written."; sleep 1; end end_turn ;;
  esac
done
`

// workspace is a cicoria instance running in a PTY against a scratch project.
type workspace struct {
	t   *testing.T
	tm  *term.Terminal
	env []string
	bin string
	dir string
}

// buildBinary compiles cicoria into a temporary directory.
func buildBinary(t *testing.T) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "cicoria")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	return bin
}

// newWorkspace prepares a git project and a config whose "claude" is the
// fake agent, with all state kept under temporary directories.
func newWorkspace(t *testing.T) *workspace {
	t.Helper()
	bin := buildBinary(t)
	home := t.TempDir()
	dir := filepath.Join(home, "project")

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "api"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "api", "auth.go"), []byte("package api\n"), 0o644))
	// A second project, which is not a git repository.
	must(os.MkdirAll(filepath.Join(home, "other"), 0o755))
	must(os.WriteFile(filepath.Join(home, "other", "elsewhere.txt"), []byte("hi\n"), 0o644))

	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init"},
	} {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	config := fmt.Sprintf("notify = false\nanimations = false\n\n[agents.claude]\ncommand = [\"sh\", \"-c\", %q, \"fake-claude\"]\n", fakeAgent)
	config += fmt.Sprintf("\n[agents.copilot]\ncommand = [\"sh\", \"-c\", %q, \"fake-copilot\"]\n", fakeCopilot)
	// Any other command line, which is offered a worktree as an agent is.
	config += "\n[agents.aider]\ncommand = [\"sh\"]\n"
	config += fmt.Sprintf("\n[agents.codex]\ncommand = [\"sh\", \"-c\", %q, \"fake-codex\"]\n", fakeCodex)
	config += fmt.Sprintf("\n[agents.grok]\ncommand = [\"sh\", \"-c\", %q, \"fake-grok\"]\n", fakeGrok)
	config += fmt.Sprintf("\n[agents.acme]\ncommand = [\"sh\", \"-c\", %q, \"fake-acp\"]\nacp = true\n", fakeACP)
	must(os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o644))
	must(os.MkdirAll(filepath.Join(home, "run"), 0o700))

	return &workspace{
		t:   t,
		bin: bin,
		dir: dir,
		env: append(os.Environ(),
			"CICORIA_BIN="+bin,
			"XDG_STATE_HOME="+filepath.Join(home, "state"),
			"XDG_RUNTIME_DIR="+filepath.Join(home, "run"),
			"CLAUDE_CONFIG_DIR="+filepath.Join(home, "claude"),
			"COPILOT_HOME="+filepath.Join(home, "copilot"),
			"CODEX_HOME="+filepath.Join(home, "codex"),
			"XDG_CACHE_HOME="+filepath.Join(home, "cache"),
			"SHELL=/bin/sh",
		),
	}
}

// set adds a line to the settings cicoria is launched with.
func (w *workspace) set(line string) {
	w.t.Helper()
	path := filepath.Join(filepath.Dir(w.dir), "config.toml")

	old, err := os.ReadFile(path)
	if err == nil {
		// Before the tables at the end of the file.
		err = os.WriteFile(path, append([]byte(line+"\n"), old...), 0o644)
	}

	if err != nil {
		w.t.Fatal(err)
	}
}

// launch starts cicoria on the project.
func (w *workspace) launch(width, height int) {
	w.t.Helper()
	cmd := exec.Command(w.bin, "-config", filepath.Join(filepath.Dir(w.dir), "config.toml"), w.dir)
	cmd.Env = w.env

	tm, err := term.Start(cmd, width, height)
	if err != nil {
		w.t.Fatal(err)
	}

	w.tm = tm
	w.t.Cleanup(func() { _ = tm.Close() })
}

// see waits until the screen shows every one of the given texts.
// plain is a screen, or a text looked for on it, without the unread dot
// of the changes panel, which sits where a space is: "M•api.go" is read as
// "M api.go", and a row gone is gone in both forms.
func plain(s string) string { return strings.ReplaceAll(s, "•", " ") }

func (w *workspace) see(wants ...string) {
	w.t.Helper()

	deadline := time.After(10 * time.Second)
	// The status lines seen while waiting, so a failure shows a message
	// that came and went, not only the last screen.
	var status []string

	for {
		screen := plain(w.tm.String())
		missing := ""

		lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); len(status) == 0 || status[len(status)-1] != last {
			status = append(status, last)
		}

		for _, want := range wants {
			if !strings.Contains(screen, plain(want)) {
				missing = want
				break
			}
		}

		if missing == "" {
			return
		}

		select {
		case <-w.tm.Updates():
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			w.t.Fatalf("screen never showed %q; status lines seen, oldest first:\n  %s\ngot:\n%s",
				missing, strings.Join(status, "\n  "), screen)
		}
	}
}

// title waits until the window title is want.
func (w *workspace) title(want string) {
	w.t.Helper()

	deadline := time.After(10 * time.Second)

	for w.tm.Title() != want {
		select {
		case <-w.tm.Updates():
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			w.t.Fatalf("window title never became %q; it is %q", want, w.tm.Title())
		}
	}
}

// gone waits until the screen no longer shows text.
func (w *workspace) gone(text string) {
	w.t.Helper()

	deadline := time.After(10 * time.Second)

	for strings.Contains(plain(w.tm.String()), plain(text)) {
		select {
		case <-w.tm.Updates():
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			w.t.Fatalf("screen still shows %q:\n%s", text, w.tm.String())
		}
	}
}

// at returns the column and row where text is on the screen.
func (w *workspace) at(text string) (int, int) {
	w.t.Helper()

	for y, line := range strings.Split(plain(w.tm.String()), "\n") {
		if i := strings.Index(line, plain(text)); i >= 0 {
			return ansi.StringWidth(line[:i]), y
		}
	}

	w.t.Fatalf("%q is not on the screen:\n%s", text, w.tm.String())

	return 0, 0
}

// openMain opens the file main in the full-screen view.
func (w *workspace) openMain() {
	w.t.Helper()

	const name = "main"

	w.prefix('/')
	w.see("file ›")
	w.typeText(name)
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  " + name)
	w.gone("file ›")
}

// typeText types characters; line also presses enter.
func (w *workspace) typeText(text string) {
	for _, r := range text {
		w.tm.SendKey(uv.Key{Code: r, Text: string(r)})
	}
}

func (w *workspace) line(text string) {
	w.typeText(text)
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
}

// prefix presses the prefix key followed by a command key.
func (w *workspace) prefix(key rune) {
	w.tm.SendKey(uv.Key{Code: 'a', Mod: uv.ModCtrl})
	w.typeText(string(key))
}

// quit leaves cicoria and waits for it to end.
func (w *workspace) quit() {
	w.t.Helper()
	w.prefix('q')

	select {
	case <-w.tm.Done():
	case <-time.After(5 * time.Second):
		w.t.Fatalf("did not quit; screen:\n%s", w.tm.String())
	}
}

func TestVersion(t *testing.T) {
	out, err := exec.Command(buildBinary(t), "-version").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	if got := string(out); !strings.HasPrefix(got, "cicoria ") || len(strings.Fields(got)) != 2 {
		t.Errorf("cicoria -version printed %q", got)
	}
}

func TestWorkspace(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)

	// The agent runs in the centre pane, between the side panels.
	w.see("Sessions", "Files · project", "working tree clean", "agent ready", "claude-1 · claude · idle")
	// The pane is headed by the directory and the branch it is on.
	w.see("project · main ─")
	w.see("▸ api/", "main.go")
	w.line("ping")
	w.see("got ping")
	// 140 columns less the panels (32 + 32) and the border; 40 rows less the
	// status bar and the border.
	w.line("size")
	w.see("size 37 74")

	// Hook events drive the status.
	w.line("work")
	w.see("claude-1 · claude · working")
	w.line("ask")
	w.see("claude-1 · claude · needs input")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	// News that asks for nothing is not a request, and a turn that fails is
	// over.
	w.line("work")
	w.see("claude-1 · claude · working")
	w.line("news")
	w.line("pong")
	w.see("got pong", "claude-1 · claude · working")
	w.line("fail")
	w.see("claude-1 · claude · idle", "claude-1: the turn ended on an error")

	// A file the agent writes shows up as a change.
	w.line("edit notes.txt")
	w.see("Changes (1)", "? notes.txt", "+1", "claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	// A branch the agent moves to is shown without asking.
	w.line("branch feature/login")
	w.see("project · feature/login ─")

	// Its diff opens on the whole screen and closes back to the workspace.
	w.prefix('g')
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("diff  notes.txt", "+hello from the agent")
	w.gone("Sessions")
	w.typeText("d")
	w.see("file  notes.txt", "1 hello from the agent")
	w.typeText("q")
	w.see("Sessions", "agent ready")

	// A file opens from the tree the same way.
	w.prefix('f')
	w.typeText("j") // api/, then main.go
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  main.go", "3 func main() {}")
	w.typeText("q")
	w.see("Sessions")

	// And by name, through the file finder.
	w.prefix('/')
	w.see("file ›")
	w.typeText("auth")
	w.see("api/auth.go")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  api/auth.go", "1 package api")
	w.typeText("q")
	w.see("Sessions")

	// A second session, then back to the first by number.
	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle")
	// Two sessions in one directory cannot be told apart by their changes.
	w.see("claude-1 already works in this directory")
	w.line("second")
	w.see("got second")
	w.prefix('1')
	w.see("claude-1 · claude · idle", "got ping")
	w.gone("got second")

	// A background session that blocks is announced in the status bar.
	w.prefix('2')
	w.line("work")
	w.see("claude-2 · claude · working")
	w.prefix('1')
	w.see("claude-1 · claude")
	w.prefix('2')
	w.line("ask")
	w.prefix('1')
	w.see("▲ claude-2 needs input")
	// The window title tells it too, for a terminal in the background.
	w.title("▲ claude-2 · claude-1 · idle · cicoria")
	w.prefix('a')
	w.see("claude-2 · claude · needs input")
	w.title("claude-2 · needs input · cicoria")
	w.line("stop")
	w.see("claude-2 · claude · idle")
	w.title("claude-2 · idle · cicoria")

	// Sessions are remembered across runs.
	w.quit()
	w.launch(140, 40)
	w.see("claude-1", "claude-2", "claude-2 · claude · idle")

	// A session can work in another project: the directory is asked for,
	// with completion, and the side panels follow the session on screen.
	w.prefix('c')
	w.see("agent ›")
	w.typeText("shell")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("shell in directory: ")
	w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
	w.typeText("../oth")
	w.tm.SendKey(uv.Key{Code: uv.KeyTab})
	w.see("shell in directory: ../other/")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: shell-1")
	w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
	w.typeText("scratch")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("scratch · shell", "Files · other", "elsewhere.txt", "not a git repository")
	// Outside a repository the pane is headed by the directory alone.
	w.see("/other ─")
	w.gone("main.go")
	w.line("pwd")
	w.see(filepath.Join(filepath.Dir(w.dir), "other"))
	w.prefix('1')
	w.see("Files · project", "main.go", "Changes (1)")
	w.gone("elsewhere.txt")

	// A directory that does not exist is created only when the user says so.
	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.typeText("/nope")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("does not exist: create it?")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.gone("does not exist: create it?")

	// The directory of each session is remembered too.
	w.quit()
	w.launch(140, 40)
	w.see("claude-1", "claude-2", "scratch")
	w.prefix('3')
	w.see("scratch · shell", "Files · other", "elsewhere.txt")
	w.prefix('2')
	w.see("claude-2 · claude · idle", "Files · project")

	// Closing a session asks first.
	w.prefix('x')
	w.see("close claude-2 and stop its agent?")
	w.typeText("y")
	w.gone("claude-2")
	// The session that takes its place comes on screen, with its project.
	w.see("scratch · shell", "Files · other")
	w.quit()
}

// sameTree turns down the worktree offered to a session that is created in
// the work tree of another one.
func (w *workspace) sameTree() {
	w.t.Helper()
	w.see("give this session a worktree of its own?")
	w.typeText("n")
}

// newShell opens a shell session with the name it is offered. A shell is
// not offered a worktree.
func (w *workspace) newShell() {
	w.t.Helper()
	w.prefix('c')
	w.see("agent ›")
	w.typeText("shell")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("shell in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: shell-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("shell-1 · shell")
}

// A file is handed to the system's opener from the files panel.
// TestNotifyCommand checks that a session not on screen that starts to need
// input runs notify_command, told about it in its environment, and that a
// hold stops it.
func TestNotifyCommand(t *testing.T) {
	w := newWorkspace(t)
	out := filepath.Join(filepath.Dir(w.dir), "notified")
	w.set(fmt.Sprintf(`notify_command = ["sh", "-c", "env >> \"$0\"", %q]`, out))
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle")

	runs := func() string {
		b, _ := os.ReadFile(out)
		return string(b)
	}

	// claude-2 asks a second later, once claude-1 is on screen.
	w.line("delay")
	w.prefix('1')
	w.see("▲ claude-2 needs input")

	deadline := time.Now().Add(10 * time.Second)
	for strings.Count(runs(), "CICORIA_EVENT=") < 1 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}

	env := runs()
	for _, want := range []string{"CICORIA_EVENT=needs-input", "CICORIA_NAME=claude-2", "CICORIA_AGENT=claude", "CICORIA_TEXT=claude-2 needs input", "CICORIA_QUESTION=May I push?"} {
		if !strings.Contains(env, want+"\n") {
			t.Errorf("notify_command was not given %q:\n%s", want, env)
		}
	}

	if strings.Contains(env, "CICORIA_SESSION=") {
		t.Errorf("notify_command was given CICORIA_SESSION:\n%s", env)
	}

	// Under a hold, a session that starts to need input runs nothing.
	w.prefix('2')
	w.see("claude-2 · claude · needs input")
	w.line("stop")
	w.see("claude-2 · claude · idle")
	w.line("delay")
	w.prefix('1')
	w.prefix('z')
	w.see("on hold since")
	time.Sleep(2 * time.Second)
	// The first enter leaves the note empty, the second ends the hold.
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.gone("what's in your head?")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("▲ claude-2 needs input")

	if n := strings.Count(runs(), "CICORIA_EVENT="); n != 1 {
		t.Errorf("notify_command ran %d times, want 1 (none under the hold)", n)
	}

	// Turned off, notifications run nothing either, until turned on again.
	w.see("◉ notify")
	w.prefix('2')
	w.line("stop")
	w.see("claude-2 · claude · idle")
	w.line("delay")
	w.prefix('1')
	w.prefix('N')
	w.see("○ notify", "notifications off")
	w.see("▲ claude-2 needs input")
	time.Sleep(time.Second)

	if n := strings.Count(runs(), "CICORIA_EVENT="); n != 1 {
		t.Errorf("notify_command ran %d times, want 1 (none while off)", n)
	}

	w.prefix('N')
	w.see("◉ notify", "notifications on")
}

// TestNotifyOn checks that a turn of a session not on screen that ends on
// an error runs notify_command when notify_on lists "failed", and that a
// turn that ends well runs nothing when it does not list "done".
func TestNotifyOn(t *testing.T) {
	w := newWorkspace(t)
	out := filepath.Join(filepath.Dir(w.dir), "notified")
	w.set(fmt.Sprintf(`notify_command = ["sh", "-c", "env >> \"$0\"", %q]`, out))
	w.set(`notify_on = ["failed"]`)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle")

	runs := func() string {
		b, _ := os.ReadFile(out)
		return string(b)
	}

	// The turn of claude-2 ends two seconds later, once claude-1 is on screen.
	w.line("work")
	w.see("claude-2 · claude · working")
	w.line(`after {"hook_event_name":"Stop"}`)
	w.prefix('1')
	w.see("claude-1 · claude · idle")
	time.Sleep(4 * time.Second)

	if r := runs(); r != "" {
		t.Fatalf("notify_command ran for a turn that ended well:\n%s", r)
	}

	w.prefix('2')
	w.see("claude-2 · claude · idle")
	w.line("work")
	w.see("claude-2 · claude · working")
	w.line(`after {"hook_event_name":"StopFailure"}`)
	w.prefix('1')
	w.see("claude-2: the turn ended on an error")

	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(runs(), "CICORIA_EVENT=") && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}

	env := runs()
	for _, want := range []string{"CICORIA_EVENT=failed", "CICORIA_NAME=claude-2", "CICORIA_TEXT=claude-2: the turn ended on an error"} {
		if !strings.Contains(env, want+"\n") {
			t.Errorf("notify_command was not given %q:\n%s", want, env)
		}
	}
}

// TestDoneAfterBackground checks that a turn that ends with a subagent still
// at work is not notified as done, and that the one Claude Code ends once the
// subagent has reported back is.
func TestDoneAfterBackground(t *testing.T) {
	w := newWorkspace(t)
	out := filepath.Join(filepath.Dir(w.dir), "notified")
	w.set(fmt.Sprintf(`notify_command = ["sh", "-c", "echo $CICORIA_EVENT >> \"$0\"", %q]`, out))
	w.set(`notify_on = ["done"]`)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.newShell()
	w.prefix('1')
	w.see("claude-1 · claude · idle")

	runs := func() string {
		b, _ := os.ReadFile(out)
		return string(b)
	}

	w.line("work")
	w.see("claude-1 · claude · working")
	w.line(`after {"hook_event_name":"Stop","background_tasks":[{"id":"a","type":"subagent","status":"running"}]}`)
	w.prefix('2')
	w.see("○ claude-1", "1 in background")
	// Longer than a status must hold to be notified.
	time.Sleep(2 * time.Second)

	if r := runs(); r != "" {
		t.Fatalf("notified with a subagent at work: %q", r)
	}

	w.prefix('0')
	w.see("Working (1)", "idle · 1 in background")
	w.prefix('0')

	// The subagent is done: Claude Code starts a turn by itself, and ends it.
	w.prefix('1')
	w.see("claude-1 · claude · idle · 1 in background")
	w.line("work")
	w.see("claude-1 · claude · working")
	w.line(`after {"hook_event_name":"Stop","background_tasks":[]}`)
	w.prefix('2')
	w.see("✓ claude-1")
	w.gone("in background")

	deadline := time.Now().Add(10 * time.Second)
	for runs() == "" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}

	if r := runs(); r != "done\n" {
		t.Errorf("notified %q, want one done", r)
	}

	w.quit()
}

func TestWorkTreeLeftAloneWhileAway(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("working tree clean", "agent ready")

	// A terminal that is not in front has nobody looking at its panels.
	w.tm.Type("\x1b[O")
	time.Sleep(200 * time.Millisecond)

	if err := os.WriteFile(filepath.Join(w.dir, "away.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	time.Sleep(3 * time.Second)

	if strings.Contains(w.tm.String(), "away.txt") {
		t.Fatalf("the work tree was looked at while away:\n%s", w.tm.String())
	}

	// Coming back looks at once.
	w.tm.Type("\x1b[I")
	w.see("Changes (1)", "? away.txt")
}

func TestOpenWithTheSystem(t *testing.T) {
	w := newWorkspace(t)
	// A stand-in for the opener, which records what it was asked for.
	bin := t.TempDir()
	log := filepath.Join(bin, "opened")

	// On WSL the path comes as ./main.go, which is the same file.
	script := fmt.Sprintf("#!/bin/sh\necho \"$PWD ${1#./}\" >> %q\n", log)
	for _, name := range []string{"xdg-open", "open", "explorer.exe"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// wslpath -w PATH, leaving the path as it is.
	if err := os.WriteFile(filepath.Join(bin, "wslpath"), []byte("#!/bin/sh\necho \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	w.env = append(w.env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	w.launch(140, 40)
	w.see("▸ api/", "main.go")

	w.prefix('f')
	w.typeText("j") // api/, then main.go
	w.typeText("o")
	w.see("opening main.go")

	want := w.dir + " main.go\n"
	deadline := time.Now().Add(5 * time.Second)

	for {
		got, _ := os.ReadFile(log)
		if string(got) == want {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the opener was asked for %q, not %q", got, want)
		}

		time.Sleep(20 * time.Millisecond)
	}

	w.quit()
}

// A session goes with its agent, unless the agent ends as soon as it starts.
func TestSessionClosesWithItsAgent(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude")

	// A shell that ends at once stays, and can be restarted.
	w.newShell()
	w.line("exit")
	w.see("shell-1 exited — ctrl+a r restarts it")
	w.prefix('r')
	w.gone("shell-1 exited")

	// One that has been running takes its session with it.
	time.Sleep(4 * time.Second)
	w.line("exit")
	w.gone("shell-1")
	w.see("claude-1 · claude")
	w.quit()
}

// Quitting right after a session was closed still waits for its agent, and
// kills one that does not end when told to.
func TestQuitWhileSessionCloses(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude")

	// A command that stays when its terminal goes, and does not read from it.
	w.newShell()
	pidFile := filepath.Join(filepath.Dir(w.dir), "pid")
	w.line(fmt.Sprintf("trap '' HUP; echo $$ > %s; exec sleep 300", pidFile))

	var pid int

	deadline := time.Now().Add(5 * time.Second)
	for pid == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the command never said which process it is")
		}

		time.Sleep(20 * time.Millisecond)

		out, _ := os.ReadFile(pidFile)
		_, _ = fmt.Sscanf(string(out), "%d", &pid)
	}

	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	w.prefix('x')
	w.see("close shell-1 and stop its shell?")
	w.typeText("y")
	w.gone("shell-1")
	w.quit()

	// A process that is gone cannot be signalled, once it has been reaped.
	deadline = time.Now().Add(2 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatal("the command outlived cicoria")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// What has left the agent's screen comes back with page up and the wheel.
func TestScrollBack(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude")
	w.line("many")
	w.see("100")
	w.gone("agent ready")

	w.tm.SendKey(uv.Key{Code: uv.KeyPgUp})
	w.see("lines back")
	w.tm.SendKey(uv.Key{Code: uv.KeyPgUp})
	w.tm.SendKey(uv.Key{Code: uv.KeyPgUp})
	w.see("agent ready")
	w.tm.SendKey(uv.Key{Code: uv.KeyPgDown})
	w.gone("agent ready")

	// Typing goes back to the end.
	w.line("pwd")
	w.gone("lines back")

	// The wheel does the same over the agent's pane.
	w.tm.SendMouse(uv.MouseWheelEvent{X: 70, Y: 10, Button: uv.MouseWheelUp})
	w.see("3 lines back")
	w.tm.SendMouse(uv.MouseWheelEvent{X: 70, Y: 10, Button: uv.MouseWheelDown})
	w.gone("lines back")
	w.see("in " + w.dir)
	w.quit()
}

// Text dragged over on the agent's screen goes back to it as a quote, with
// a message about it.
func TestQuote(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.line("pwd")
	w.see("in " + w.dir)

	w.prefix('>')
	w.see("drag over the text to quote")
	x, y := w.at("in " + w.dir)
	end := x + len("in "+w.dir) - 1
	w.tm.SendMouse(uv.MouseClickEvent{X: x, Y: y, Button: uv.MouseLeft})
	w.tm.SendMouse(uv.MouseMotionEvent{X: end, Y: y, Button: uv.MouseLeft})
	w.tm.SendMouse(uv.MouseReleaseEvent{X: end, Y: y, Button: uv.MouseLeft})
	w.see("about the quote:")
	w.line("why here")
	w.see("got > in "+w.dir, "got why here")
	w.gone("drag over the text")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()
}

// The settings can keep a session whose agent has exited.
func TestSessionKeptAfterItsAgent(t *testing.T) {
	w := newWorkspace(t)
	w.set("close_on_exit = false")
	w.launch(140, 40)
	w.see("claude-1 · claude")

	w.newShell()
	time.Sleep(4 * time.Second)
	w.line("exit")
	w.see("shell-1 exited — ctrl+a r restarts it")
	w.quit()
}

// TestResume continues, when cicoria opens again, the conversation a turn
// of the agent reported. An agent that ends at once starts a new one.
func TestResume(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "agent ready")

	// Claude Code names a new conversation itself.
	w.line("args")
	w.see("resume none")
	w.line("turn conv-1")
	w.see("claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()

	w.launch(140, 40)
	w.see("agent ready")
	w.line("args")
	w.see("resume conv-1")

	// It could not continue it: the next start is a new conversation.
	w.line("exit")
	w.see("claude-1 could not continue its conversation: restart it to start a new one")
	w.prefix('r')
	w.see("agent ready")
	w.line("args")
	w.see("resume none")
	w.quit()
}

// TestRestartRunning restarts agents that run: each is stopped first, and a
// new one goes on with the conversation, when there is one.
func TestRestartRunning(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "agent ready")
	w.line("turn conv-1")
	w.see("claude-1 · claude · working")
	w.prefix('r')
	w.see("claude-1 is working: stop it and restart?")
	w.typeText("n")
	w.gone("stop it and restart?")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	// Past the time in which an exit is taken for a failed start.
	time.Sleep(4 * time.Second)
	w.line("many")
	w.see("100")
	w.gone("agent ready")
	w.prefix('r')
	w.see("restart claude-1? It continues its conversation")
	w.typeText("y")
	w.see("agent ready", "claude-1 · claude · idle")
	w.line("args")
	w.see("resume conv-1")

	w.newShell()
	w.line("X=kept; echo x=$X")
	w.see("x=kept")
	w.prefix('r')
	w.see("restart shell-1? It starts afresh")
	w.typeText("n")
	w.gone("restart shell-1?")
	w.line("clear; echo still=$X")
	w.see("still=kept")
	w.prefix('r')
	w.see("restart shell-1? It starts afresh")
	w.typeText("y")
	w.gone("still=kept")
	w.see("shell-1 · shell")
	w.line("echo now=[$X]")
	w.see("now=[]")
	w.quit()
}

// TestSubagentReport has a subagent of Claude Code report back: the agent goes
// to work by itself, and nothing of it is a message the user typed.
func TestSubagentReport(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "agent ready")

	w.line("sub")
	w.see("subagent told")
	time.Sleep(time.Second) // long enough for the hook to show
	w.see("claude-1 · claude · idle")

	w.line("report")
	w.see("claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()

	w.ownTurn("look around", "all clear", `"k":"prompt_typed"`)
}

// TestFork starts a session from a copy of the conversation of another, and
// resumes the fork's own conversation once it has one.
func TestFork(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "agent ready")

	w.prefix('C')
	w.see("claude-1 has no conversation to fork yet")

	w.line("turn conv-1")
	w.see("claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	w.prefix('C')
	w.see("give this session a worktree of its own?")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle")
	w.line("args")
	w.see("fork conv-1")

	w.line("turn conv-2")
	w.see("claude-2 · claude · working")
	w.line("stop")
	w.see("claude-2 · claude · idle")
	w.quit()

	w.launch(140, 40)
	w.see("claude-2 · claude · idle")
	w.line("args")
	w.see("resume conv-2")
	w.quit()
}

// Sessions belong to the directory cicoria was opened on. Opened on another
// one, it says where they are and goes there when asked.
func TestOtherWorkspaces(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("agent ready", "claude-1 · claude · idle")
	w.prefix('w')
	w.see("no other workspace is saved")

	// A session of this workspace that works in another directory.
	w.prefix('c')
	w.see("agent ›")
	w.typeText("shell")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("shell in directory: ")
	w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
	w.typeText("../other")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: shell-1")
	w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
	w.typeText("scratch")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("scratch · shell", "Files · other")
	w.quit()

	// Opened on that directory, cicoria has no session of its own to show,
	// and points at the one that works there.
	w.dir = filepath.Join(filepath.Dir(w.dir), "other")
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "scratch works here from the workspace")
	w.prefix('w')
	w.see("workspace ›", "project", "scratch works here")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("scratch · shell", "claude-1", "Files · other")
	w.prefix('1')
	w.see("claude-1 · claude · idle", "Files · project", "main.go")

	// The way back is there too.
	w.prefix('w')
	w.see("workspace ›", "other", "1 session(s)")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.gone("workspace ›")
	w.quit()
}

// A workspace that another cicoria has open is asked about before its agents
// are started a second time.
func TestWorkspaceOpenTwice(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "agent ready")
	first := w.tm

	// Anything but a yes leaves it to the one that has it.
	w.launch(140, 40)
	w.see("is open in another cicoria, and its agents would run twice. open it here too?")

	if screen := w.tm.String(); strings.Contains(screen, "agent ready") {
		t.Fatalf("an agent was started before the answer:\n%s", screen)
	}

	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})

	select {
	case <-w.tm.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("did not quit; screen:\n%s", w.tm.String())
	}

	w.launch(140, 40)
	w.see("open it here too?")
	w.typeText("y")
	w.see("claude-1 · claude · idle", "agent ready")
	w.quit()

	w.tm = first
	w.see("claude-1 · claude · idle")
	w.quit()
}

// Unless the settings say otherwise, the changes are what is not committed,
// and what a session did since it started is one key away.
func TestChangesAreUncommittedByDefault(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("agent ready", "working tree clean")

	w.line("edit notes.txt")
	w.see("Changes (1)", "? notes.txt", "claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "notes"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", w.dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	w.see("working tree clean")
	w.gone("? notes.txt")

	w.prefix('g')
	w.typeText("s")
	w.see("everything since it started", "Changes (1) · 1 commit", "A notes.txt")
	w.quit()
}

// ignore makes git ignore a file and a folder of the project.
func (w *workspace) ignore() {
	w.t.Helper()

	for name, content := range map[string]string{
		".gitignore":    "secret.env\nbuild/\n",
		"secret.env":    "KEY=1\n",
		"build/out.bin": "x\n",
	} {
		path := filepath.Join(w.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			w.t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
}

// What git ignores is in the files panel too, an ignored folder with what
// it holds once it is open, and one key hides it all.
func TestIgnoredFiles(t *testing.T) {
	w := newWorkspace(t)
	w.ignore()
	w.launch(140, 40)
	w.see("agent ready", "main.go", "secret.env", "▸ build/")

	// Folders come first: api, then build.
	w.prefix('f')
	w.typeText("jl")
	w.see("▾ build/", "out.bin")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.gone("out.bin")

	w.typeText("i")
	w.see("ignored files hidden")
	w.gone("secret.env")
	w.gone("build/")
	w.typeText("i")
	w.see("ignored files shown", "secret.env", "▸ build/")
	w.quit()
}

// The settings can leave what git ignores out until it is asked for.
func TestIgnoredFilesHiddenBySetting(t *testing.T) {
	w := newWorkspace(t)
	w.ignore()
	w.set(`ignored_files = false`)
	w.launch(140, 40)
	w.see("agent ready", "main.go", ".gitignore")
	w.gone("secret.env")

	w.prefix('f')
	w.typeText("i")
	w.see("ignored files shown", "secret.env", "▸ build/")
	w.quit()
}

// Claude Code runs cicoria as its status line: the box shows the usage it
// reports. The status line the user set is not run.
func TestUsage(t *testing.T) {
	w := newWorkspace(t)

	settings := filepath.Join(filepath.Dir(w.dir), "claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(settings, []byte(`{"statusLine":{"type":"command","command":"echo my-own-status"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	w.launch(140, 40)
	w.see("agent ready")
	w.gone("─ Usage ─")

	w.line("usage")
	w.see("status line exit 0", "─ Usage ─", "Opus 5.5 · medium", "ctx", "62% · 124k/200k", "5h", "95% · ")
	w.gone("my-own-status")
	w.quit()
}

// The changes of a session can be counted from where it started, so that
// work the agent commits is still there to review.
func TestReviewSinceTheStart(t *testing.T) {
	w := newWorkspace(t)
	w.set(`changes = "session"`)
	w.launch(140, 40)
	w.see("agent ready", "working tree clean")

	w.line("edit notes.txt")
	w.see("Changes (1)", "? notes.txt", "claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "notes"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", w.dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	w.see("Changes (1) · 1 commit", "A notes.txt")

	// Its diff is against the start, not against the commit.
	w.prefix('g')
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("diff  notes.txt", "+hello from the agent")
	w.typeText("q")
	w.see("Sessions")

	// What is not committed is one key away, and back.
	w.typeText("s")
	w.see("what is not committed", "working tree clean")
	w.gone("A notes.txt")
	w.typeText("s")
	w.see("everything since it started", "Changes (1) · 1 commit")

	// Once it has been looked at, the count starts again, and stays so.
	w.prefix('h')
	w.see("counted from here", "working tree clean")
	w.gone("1 commit")
	w.quit()
	w.launch(140, 40)
	w.see("agent ready", "working tree clean")
	w.gone("1 commit")
	w.quit()
}

// The status bar names the keys of the side panel that has the focus.
func TestPanelHints(t *testing.T) {
	w := newWorkspace(t)
	w.launch(160, 40)
	w.see("agent ready", "ctrl+a ? help")

	for _, c := range []struct {
		key  rune
		hint string
	}{
		{'s', "enter go · , rename"},
		{'f', "enter open · d diff"},
		{'g', "enter diff · v view · s all ⇄ uncommitted"},
	} {
		w.prefix(c.key)
		w.see(c.hint)
		w.gone("ctrl+a ? help")
	}

	w.typeText("q")
	w.see("ctrl+a ? help")
	w.quit()
}

// The commits made since a session started are listed under its changes,
// and the changes can be narrowed to one of them.
func TestCommitsPanel(t *testing.T) {
	w := newWorkspace(t)
	w.set(`changes = "session"`)
	w.launch(140, 40)
	w.see("agent ready", "working tree clean")
	w.gone("Commits (")

	commit := func(subject string) {
		t.Helper()

		for _, args := range [][]string{
			{"add", "-A"},
			{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", subject},
		} {
			if out, err := exec.Command("git", append([]string{"-C", w.dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}

	w.line("edit notes.txt")
	w.see("? notes.txt")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	commit("write the notes")
	w.line("edit later.txt")
	w.see("? later.txt")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	commit("write later")
	w.see("Changes (2) · 2 commits", "Commits (2)", "write later", "write the notes")

	// The older commit narrows the changes to its own file.
	w.prefix('l')
	w.see("enter narrow · d diff")
	w.typeText("j")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("changes of", "A notes.txt")
	w.see("Changes (1) · ")
	w.gone("A later.txt")

	// d shows the whole commit, which takes no notes, and enter on the
	// commit again shows all the changes.
	w.prefix('l')
	w.typeText("d")
	w.see("write the notes", "+++ b/notes.txt", "+hello from the agent", "tab next file")
	w.gone("later.txt")
	w.typeText("c")
	w.see("this is the whole commit")
	w.typeText("q")
	w.see("Commits (2)")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Changes (2) · 2 commits", "A later.txt")

	// The commits stay listed with what is not committed, and narrowing to
	// one goes back to everything since the session started.
	w.prefix('g')
	w.typeText("s")
	w.see("what is not committed", "working tree clean", "Commits (2)")
	w.prefix('l')
	w.typeText("k")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Changes (1) · ", "A later.txt")
	w.gone("A notes.txt")
	w.prefix('l')
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Changes (2) · 2 commits")

	// Once it has been looked at, the list starts again.
	w.prefix('h')
	w.see("counted from here")
	w.gone("Commits (")
	w.quit()
}

// Notes are written on lines of a diff or a file and reach the agent as one
// message, at once or through the queue.
func TestNotes(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("agent ready")
	w.line("edit notes.txt")
	w.see("Changes (1)", "claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	// In a diff, the lines of the file can carry a note; its headers cannot.
	w.prefix('g')
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("diff  notes.txt", "+hello from the agent")
	w.typeText("c")
	w.see("no line of the file here")
	w.typeText("Gc")
	w.see("note on notes.txt:1:")
	w.line("say hi properly")
	w.see("1 note(s)", "*▌+hello from the agent")
	// The prefix works in the view too: ctrl+a g leaves it for the changes
	// panel, where g alone would go to the top.
	w.prefix('g')
	w.see("Sessions")

	// In a file, several lines are selected first.
	w.prefix('/')
	w.see("file ›")
	w.typeText("main")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  main.go")
	w.typeText("vjjc")
	w.see("note on main.go:1-3:")
	w.line("add a doc comment")
	w.see("2 note(s)", "* 1 package main", "*▌3 func main() {}")

	// Leaving the question of how to send them goes back to the file.
	w.typeText("t")
	w.see("send 2 note(s) to claude-1", "Send to the agent now", "Add to the queue")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.see("file  main.go", "2 note(s)")
	w.gone("Send to the agent now")

	// Sent at once, the agent gets one message with every note.
	w.typeText("t")
	w.see("Send to the agent now")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("got Review", "got notes.txt:1", "got say", "got main.go:1-3", "got add")
	w.gone("note(s)")

	// Through the queue, they wait for the end of the turn. A note can be
	// rewritten and deleted before it goes.
	w.prefix('/')
	w.see("file ›")
	w.typeText("main")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  main.go")
	w.typeText("jjc")
	w.see("note on main.go:3:")
	w.line("too short")
	w.see("1 note(s)")
	w.typeText("x")
	w.gone("note(s)")
	w.typeText("c")
	w.line("too short")
	w.typeText("c")
	w.see("note on main.go:3: too short")
	w.line("ly named")
	w.see("1 note(s)")
	w.typeText("t")
	w.see("Add to the queue")
	w.tm.SendKey(uv.Key{Code: uv.KeyDown})
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Queue (1)", "▸ Review notes: …")
	w.line("stop")
	w.see("got main.go:3", "too shortly named", "got too")
	w.gone("Queue (")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()
}

func TestMarkdown(t *testing.T) {
	w := newWorkspace(t)

	guide := "# Guide\n\nRead **this** first.\n\n## Setup\n\n- run `make`\n\n" +
		"| Tool | Use |\n|---|---|\n| make | " + strings.Repeat("build ", 30) + "TAIL |\n"
	if err := os.WriteFile(filepath.Join(w.dir, "guide.md"), []byte(guide), 0o644); err != nil {
		t.Fatal(err)
	}

	w.launch(140, 40)
	w.see("agent ready", "Changes (1)")

	// A Markdown file opens as the document it describes.
	w.prefix('/')
	w.see("file ›")
	w.typeText("guide")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("rendered  guide.md", "Read this first.", "• run make")
	w.gone("## Setup")

	// A table wider than the screen keeps its shape and scrolls sideways.
	w.see("make │ build build", "›")
	w.gone("TAIL")
	w.typeText("ll")
	w.see("TAIL", "column ")
	w.typeText("hh")
	w.gone("TAIL")
	w.gone("column ")

	// Notes are for its text, which m shows at the same place.
	w.typeText("c")
	w.see("notes are written on the text of the file")
	w.typeText("]")
	w.see("▌Setup")
	w.typeText("m")
	w.see("file  guide.md", "3 Read **this** first.", "▌ 5 ## Setup")
	w.typeText("c")
	w.see("note on guide.md:5:")
	w.line("name the tools")
	w.see("1 note(s)", "*▌ 5 ## Setup")

	// The document shows where the notes are, and the choice of the text
	// is kept for the next file.
	w.typeText("m")
	w.see("rendered  guide.md", "*▌Setup")
	w.typeText("mq")
	w.see("Sessions")
	w.prefix('/')
	w.see("file ›")
	w.typeText("guide")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  guide.md", "5 ## Setup")
	w.typeText("mq")
	w.see("Sessions")

	// What is reviewed is the text.
	w.prefix('g')
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("diff  guide.md", "+## Setup")
	w.typeText("d")
	w.see("file  guide.md", "5 ## Setup")
	w.typeText("q")
	w.see("Sessions")
	w.quit()
}

func TestNarrowTerminalHidesPanels(t *testing.T) {
	w := newWorkspace(t)
	w.launch(60, 20)
	w.see("agent ready")
	w.line("size")
	w.see("size 19 60")

	if strings.Contains(w.tm.String(), "Sessions") {
		t.Errorf("panels shown in a narrow terminal:\n%s", w.tm.String())
	}

	w.quit()
}

func TestHidePanelsBySide(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("agent ready", "Sessions", "Changes")

	w.prefix('[')
	w.gone("Sessions")
	w.see("Changes")
	// The agent gets the room of the left panels: 140 less 32 and the border.
	w.line("size")
	w.see("size 37 106")

	w.prefix(']')
	w.gone("Changes")
	// Asking for a panel brings its side back, and only that one.
	w.prefix('g')
	w.see("Changes")

	if strings.Contains(w.tm.String(), "Sessions") {
		t.Errorf("left panels came back with the right ones:\n%s", w.tm.String())
	}
	// With one side on screen, b hides it; again, and both are back.
	w.prefix('b')
	w.gone("Changes")
	w.prefix('b')
	w.see("Sessions", "Changes")
	w.quit()
}

func TestAnimations(t *testing.T) {
	w := newWorkspace(t)
	path := filepath.Join(filepath.Dir(w.dir), "config.toml")

	config, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	config = []byte(strings.Replace(string(config), "animations = false", "animations = true", 1))
	if err = os.WriteFile(path, config, 0o644); err != nil {
		t.Fatal(err)
	}

	// The chicory grows over the name while the agent starts under it.
	w.launch(140, 40)
	w.see("─ cicoria ", "c i c o r i a", "( @ )")
	w.see("agent ready")

	// A new session lifts off, and a key brings the agent forward.
	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("launching claude-2", "|[]|")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.gone("launching claude-2")
	w.see("claude-2 · claude", "agent ready")

	// A closed session goes in a puff.
	w.prefix('x')
	w.see("close claude-2")
	w.typeText("y")
	w.see("claude-2 closed", "*poof*")
	w.see("claude-1 · claude")

	w.prefix('q')
	w.see("─ ciao ", "c i a o !")

	select {
	case <-w.tm.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("did not quit; screen:\n%s", w.tm.String())
	}
}

// A side that does not fit next to the one on screen stays hidden, and
// leaves the other where it is.
func TestNarrowTerminalKeepsTheSideOnScreen(t *testing.T) {
	w := newWorkspace(t)
	path := filepath.Join(filepath.Dir(w.dir), "config.toml")

	config, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(path, append([]byte("left_panel = false\n"), config...), 0o644); err != nil {
		t.Fatal(err)
	}

	// 70 columns have room for the agent and one side, not both.
	w.launch(70, 20)
	w.see("agent ready", "Changes")
	w.prefix('s')
	w.see("too narrow", "Changes")

	if strings.Contains(w.tm.String(), "Sessions") {
		t.Errorf("the left panels are on screen:\n%s", w.tm.String())
	}
	// The agent still has the keys, and its size.
	w.line("size")
	w.see("size 17 42")
	w.quit()
}

// TestCopilot runs a Copilot CLI session: its hooks name themselves, and
// the first of them comes with the first message.
func TestCopilot(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	w.prefix('c')
	w.see("agent ›")
	w.typeText("copilot")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("copilot in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: copilot-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})

	// It says nothing when it starts: it is ready once its screen is quiet.
	w.see("copilot ready", "copilot-1 · copilot · idle")

	w.line("work")
	w.see("copilot-1 · copilot · working")
	w.line("ask")
	w.see("copilot-1 · copilot · needs input")
	w.line("edit notes.txt")
	w.see("copilot-1 · copilot · working", "? notes.txt")

	// The end of a turn sends what waits in the queue.
	w.queue("next")
	w.see("Queue (1)")
	w.line("stop")
	w.see("got next", "copilot-1 · copilot · working")
	w.line("stop")
	w.see("copilot-1 · copilot · idle")

	// It does not tell what it said, so it cannot be asked a question.
	w.prefix('1')
	w.see("claude-1 · claude · idle")
	w.prefix('k')
	w.see("message for ›", "copilot-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Send a message", "not supported by copilot")
	w.tm.SendKey(uv.Key{Code: uv.KeyDown})
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("asking is not supported by copilot")
	w.quit()
}

// TestInterrupt stops a turn of Claude Code, which then sends no Stop: the
// session is idle, what waited stays in the queue, and the next message goes.
func TestInterrupt(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	w.line("work")
	w.see("claude-1 · claude · working")
	w.queue("first")
	w.see("Queue (1)")
	w.line("interrupt")
	w.see("claude-1 · claude · idle", "Queue (1)")

	w.queue("second")
	w.see("got first", "claude-1 · claude · working", "Queue (1)")
	w.line("stop")
	w.see("got second", "claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()
}

// TestCodex runs a Codex CLI session: the first of its hooks comes with the
// first message, and a patch names the file it wrote.
func TestCodex(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	w.prefix('c')
	w.see("agent ›")
	w.typeText("codex")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("codex in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: codex-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})

	// It says nothing when it starts: it is ready once its screen is quiet.
	w.see("codex ready", "codex-1 · codex · idle")

	w.line("work")
	w.see("codex-1 · codex · working")
	w.line("ask")
	w.see("codex-1 · codex · needs input")
	w.line("edit notes.txt")
	w.see("codex-1 · codex · working", "? notes.txt")

	// The end of a turn sends what waits in the queue.
	w.queue("next")
	w.see("Queue (1)")
	w.line("stop")
	w.see("got next", "codex-1 · codex · working")
	w.line("stop")
	w.see("codex-1 · codex · idle")

	// What the agent asks of a subagent is no message of the user.
	w.line("sub")
	w.see("subagent told")
	time.Sleep(time.Second) // long enough for the hook to show
	w.see("codex-1 · codex · idle")
	w.quit()

	if strings.Contains(w.ledger(), "look around") {
		t.Error("the prompt of a subagent is in the ledger")
	}
}

// TestGrok runs a Grok CLI session: its hooks come from the agent file it is
// given, and the Stop it sends as it exits ends no turn.
func TestGrok(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	w.prefix('c')
	w.see("agent ›")
	w.typeText("grok")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("grok in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: grok-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})

	w.see("agent file found", "grok ready", "grok-1 · grok · idle")

	w.line("work")
	w.see("grok-1 · grok · working")
	w.line("ask")
	w.see("grok-1 · grok · needs input")
	w.line("edit notes.txt")
	w.see("grok-1 · grok · working", "? notes.txt")

	// The Stop of an exit ends no turn: what waits in the queue stays.
	w.queue("next")
	w.see("Queue (1)")
	w.line("shutdown")
	w.see("shut down", "grok-1 · grok · working", "Queue (1)")
	w.line("stop")
	w.see("got next", "grok-1 · grok · working")

	// A subagent's own turn is not the session's.
	w.line("substop")
	w.see("subagent done")
	time.Sleep(time.Second) // long enough for the hook to show
	w.see("grok-1 · grok · working")
	w.line("stop")
	w.see("grok-1 · grok · idle")
	w.line("sub")
	w.see("subagent told")
	time.Sleep(time.Second)
	w.see("grok-1 · grok · idle")
	w.quit()

	// Nor is its conversation the one to resume.
	w.launch(140, 40)
	w.see("grok ready", "grok-1 · grok · idle")
	w.line("args")
	w.see("resume conv")

	// Its report starts a turn of the agent's own.
	w.line("report")
	w.see("grok-1 · grok · working")
	w.line("stop")
	w.see("grok-1 · grok · idle")
	w.quit()

	w.ownTurn("look around", "background subagent completed")
}

// ownTurn checks, once cicoria has ended, that the ledger has one turn the
// agent started by itself, and none of the texts.
func (w *workspace) ownTurn(texts ...string) {
	w.t.Helper()

	ledger := w.ledger()
	if n := strings.Count(ledger, `"k":"turn_start","v":"agent"`); n != 1 {
		w.t.Errorf("%d turns of the agent's own in the ledger, want 1:\n%s", n, ledger)
	}

	for _, text := range texts {
		if strings.Contains(ledger, text) {
			w.t.Errorf("%q is in the ledger", text)
		}
	}
}

// TestACP runs an agent that speaks the Agent Client Protocol: cicoria draws
// the chat, and its status comes from the protocol.
func TestACP(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.newACP()

	// esc stops a turn, and what waits in the queue stays.
	w.line("work")
	w.see("› work", "on it", "acme-1 · acme · working")
	w.queue("next")
	w.see("Queue (1)")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.see("Stopped.", "acme-1 · acme · idle", "Queue (1)")

	// The end of a turn sends it. Before that, the agent asks and edits.
	w.line("edit")
	w.see("Allow? Write notes.txt", "❯ 1. Allow once", "acme-1 · acme · needs input")
	// The chat takes no answer within a second of the last key typed.
	time.Sleep(1100 * time.Millisecond)
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("✓ Write notes.txt", "acme-1 · acme · working", "? notes.txt")
	w.see("Written.", "› next", "got next", "acme-1 · acme · idle")
	w.gone("Queue (1)")

	w.line("fail")
	w.see("the model is away", "acme-1 · acme · idle", "acme-1: the turn ended on an error")

	w.gone("─ Usage ─")
	w.line("usage")
	w.see("─ Usage ─", "4% · 42k/1M", "acme-1 · acme · idle")

	// An enter the chat does not take for an answer is not recorded as one.
	w.line("edit")
	w.see("❯ 1. Allow once", "acme-1 · acme · needs input")
	w.typeText("hello")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("answer first, then send your message")
	time.Sleep(1100 * time.Millisecond)
	w.tm.SendKey(uv.Key{Code: uv.KeyDown})
	w.see("❯ 2. Reject")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("acme-1 · acme · working")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.see("acme-1 · acme · idle")
	w.quit()

	if got, want := w.answers(), []string{"Allow once", "Reject"}; !slices.Equal(got, want) {
		t.Errorf("answers in the ledger: %q, want %q", got, want)
	}

	turns := w.turns()

	// The conversation goes on when cicoria opens again. What the agent did
	// before is on the screen, and is not taken for a turn.
	w.launch(140, 40)
	w.see("› old question", "✓ Write main.go", "old answer", "enter sends", "acme-1 · acme · idle")

	w.quit()

	if now := w.turns(); turns == 0 || now != turns {
		t.Errorf("events of turns in the ledger: %d before, %d after", turns, now)
	}
}

// turns counts the events of turns in the ledger, once cicoria has ended.
func (w *workspace) turns() int {
	w.t.Helper()

	return strings.Count(w.ledger(), `"k":"turn_`)
}

// answers are the answers in the ledger, once cicoria has ended.
func (w *workspace) answers() []string {
	w.t.Helper()

	var out []string

	for line := range strings.Lines(w.ledger()) {
		var e session.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			w.t.Fatal(err)
		}

		if e.K == session.KindAnswer {
			out = append(out, e.V)
		}
	}

	return out
}

// ledger is the text of the ledger.
func (w *workspace) ledger() string {
	w.t.Helper()

	var all strings.Builder

	err := filepath.WalkDir(filepath.Join(filepath.Dir(w.dir), "state"), func(path string, _ os.DirEntry, err error) error {
		if err != nil || filepath.Base(path) != "events.jsonl" {
			return err
		}

		b, err := os.ReadFile(path)
		all.Write(b)

		return err
	})
	if err != nil {
		w.t.Fatal(err)
	}

	return all.String()
}

// newACP adds a session of the ACP agent, and waits until it is ready.
func (w *workspace) newACP() {
	w.t.Helper()
	w.see("claude-1 · claude · idle")

	w.prefix('c')
	w.see("agent ›")
	w.typeText("acme")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("acme in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: acme-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("enter sends", "acme-1 · acme · idle")
}

// TestACPAnswersSession sends a question to an ACP agent from another
// session, which gets what it says.
func TestACPAnswersSession(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.newACP()

	w.prefix('1')
	w.see("agent ready")
	w.prefix('k')
	w.see("message for ›", "acme-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Ask, and get the answer here")
	w.tm.SendKey(uv.Key{Code: uv.KeyDown})
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("ask acme-1:")
	w.line("ping")
	w.see("then tell claude-1 (optional):")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("acme-1 answered claude-1", `got I asked the session "acme-1":`, "got > got ping")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()
}

// TestACPFromTheWeb answers a permission from the page, which can send
// nothing while the agent is in a turn.
func TestACPFromTheWeb(t *testing.T) {
	w := newWorkspace(t)
	w.set(`web_address = "127.0.0.1:0"`)
	w.launch(160, 50)
	w.newACP()

	_, snapshot, _, ask := w.openWeb()

	w.line("edit")
	snapshot(`"status":"needs input"`, `"question":"Write notes.txt"`, `"prompt":"Allow? Write notes.txt"`,
		`"choices":["Allow once","Reject","Cancel"]`)

	if code := ask("send", `{"text":"hello"}`); code != http.StatusConflict {
		t.Errorf("send while it asks: %d", code)
	}

	if code := ask("choose", `{"text":"Allow once","index":0}`); code != http.StatusNoContent {
		t.Errorf("choose: %d", code)
	}

	w.see("✓ Write notes.txt", "Written.")
	snapshot(`"status":"idle"`, `"answer":"Written."`)

	w.line("edit")
	snapshot(`"status":"needs input"`, `"choices":["Allow once","Reject","Cancel"]`)

	// Cancel is reached with the arrows.
	if code := ask("choose", `{"text":"Cancel","index":2}`); code != http.StatusNoContent {
		t.Errorf("choose: %d", code)
	}

	snapshot(`"status":"working"`)

	if code := ask("send", `{"text":"hello"}`); code != http.StatusConflict {
		t.Errorf("send while it works: %d", code)
	}

	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.see("acme-1 · acme · idle")
	w.quit()
}

// TestRealAgent embeds the real Claude Code and checks that its hooks reach
// cicoria. It is a manual check, since it needs a logged-in Claude Code and a
// folder it already trusts: set CICORIA_E2E_REAL to that folder. No prompt is
// sent to the agent.
func TestRealAgent(t *testing.T) {
	dir := os.Getenv("CICORIA_E2E_REAL")
	if dir == "" {
		t.Skip("CICORIA_E2E_REAL not set")
	}

	w := &workspace{t: t, bin: buildBinary(t), dir: dir}

	// The stock configuration, so that "claude" is the real one.
	cmd := exec.Command(w.bin, "-config", filepath.Join(t.TempDir(), "none.toml"), dir)
	cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+t.TempDir())

	tm, err := term.Start(cmd, 150, 40)
	if err != nil {
		t.Fatal(err)
	}

	w.tm = tm
	defer func() { _ = tm.Close() }()

	// The SessionStart hook is what moves the session out of "starting".
	w.see("claude-1 · claude · idle", "Claude Code")
	t.Logf("screen:\n%s", tm.String())
	w.quit()
}

// queue adds messages to the queue of the session on screen.
func (w *workspace) queue(messages ...string) {
	w.t.Helper()

	for _, msg := range messages {
		w.prefix('m')
		w.see("queue for ")
		w.typeText(msg)
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		// One message is asked for at a time.
		w.gone("queue for ")
	}
}

// TestDictate shows what the user says, and sends it to the agent on enter.
func TestDictate(t *testing.T) {
	w := newWorkspace(t)
	pidFile := filepath.Join(filepath.Dir(w.dir), "pid")
	w.set(fmt.Sprintf(`dictate_command = ["sh", "-c", "trap 'echo stop now; exit' INT; echo $$ > \"$0\"; while :; do sleep 0.05; done", %q]`, pidFile))
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	// listens starts a dictation and returns the process of its program.
	listens := func() int {
		_ = os.Remove(pidFile)

		w.prefix('V')
		w.see("● listening", "enter stops · esc drops it")

		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			pid := 0
			out, _ := os.ReadFile(pidFile)

			if _, err := fmt.Sscanf(string(out), "%d\n", &pid); err == nil {
				t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
				return pid
			}

			if time.Now().After(deadline) {
				t.Fatal("dictate_command did not run")
			}
		}
	}

	w.line("work")
	w.see("claude-1 · claude · working")
	listens()
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("to claude-1 · enter sends", "stop now", "claude-1 · claude · working")
	// Enter does nothing until the text could be read.
	time.Sleep(time.Second)
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("sent to claude-1", "claude-1 · claude · idle")

	// Closing the terminal closes cicoria, and the microphone with it.
	pid := listens()
	_ = w.tm.Close()

	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("dictate_command outlived cicoria")
		}
	}
}

// TestAskSession sends a message from one session to another, with and
// without its answer coming back.
func TestAskSession(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	// With one session there is nobody to send to.
	w.prefix('k')
	w.see("there is no other session")

	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle")
	w.line("work")
	w.see("claude-2 · claude · working")

	// A question from the first session waits in the queue of the second,
	// which says where it is from.
	w.prefix('1')
	w.see("claude-1 · claude · idle")
	w.prefix('k')
	w.see("message for ›", "claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Send a message", "Ask, and get the answer here")
	w.tm.SendKey(uv.Key{Code: uv.KeyDown})
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("ask claude-2:")
	w.line("ping")
	w.see("then tell claude-1 (optional):")
	w.line("carry on")
	w.prefix('2')
	w.see("Queue (1)", "▸ from claude-1: ping")

	// The turn that was going on is not the answer; the one the question
	// starts is.
	w.line("reply early")
	w.see("got ping")
	w.gone("Queue (")
	w.line("work")
	w.line("reply pong")
	w.see("claude-2 answered claude-1")
	w.prefix('1')
	w.see(`got I asked the session "claude-2":`, "got > ping", "got > pong", "got carry on")

	if strings.Contains(w.tm.String(), "early") {
		t.Fatal("the answer of another turn was sent back")
	}

	// A turn that gives way to another message was cut short, and has no
	// answer.
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.prefix('k')
	w.see("message for ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Send a message")
	w.tm.SendKey(uv.Key{Code: uv.KeyDown})
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("ask claude-2:")
	w.line("again")
	w.see("then tell claude-1 (optional):")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.prefix('2')
	w.see("got again")
	w.line("work")
	w.line("work")
	w.see("claude-2 did not finish its turn: no answer for claude-1")
	w.line("reply late")
	w.see("claude-2 · claude · idle")
	w.prefix('1')
	w.see("claude-1 · claude · idle")

	if strings.Contains(w.tm.String(), "late") {
		t.Fatal("the answer of a turn that was cut short was sent back")
	}

	// A message that is only sent brings nothing back.
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.prefix('k')
	w.see("message for ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Send a message")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("queue for claude-2:")
	w.line("hello")
	w.prefix('2')
	w.see("got hello")
	w.line("reply unasked")
	w.see("claude-2 · claude · idle")
	w.prefix('1')
	w.see("claude-1 · claude · idle")

	if strings.Contains(w.tm.String(), "unasked") {
		t.Fatal("an answer nobody asked for was sent back")
	}

	w.quit()
}

// An agent that reports events as another session, with its own key or
// none, changes nothing there.
func TestForgedSession(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.line("id")
	w.see("session=")

	id := regexp.MustCompile(`session=([0-9a-f-]{36})`).FindStringSubmatch(w.tm.String())
	if id == nil {
		t.Fatalf("no session id on screen:\n%s", w.tm.String())
	}

	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle")
	w.line("forge " + id[1])
	w.see("forged 0")
	// Its own events still count, and come after the forged ones.
	w.line("work")
	w.see("claude-2 · claude · working")

	w.line("stop")
	w.see("claude-2 · claude · idle")

	w.prefix('1')
	w.see("claude-1 · claude · idle")
	w.quit()
}

// A click on a session goes to it, and the panels keep following the work
// tree afterwards.
func TestClickOnSession(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "working tree clean")
	w.tm.SendMouse(uv.MouseClickEvent{X: 5, Y: 1, Button: uv.MouseLeft})
	w.prefix('1')
	w.line("edit clicked.txt")
	w.see("? clicked.txt", "claude-1 · claude · working")
	// A session left working would be asked about before quitting.
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()
}

// TestSessionsPanelKeys renames and restarts from the sessions panel: the
// session under the cursor, not the one on screen.
func TestSessionsPanelKeys(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.newShell()
	w.prefix('s')
	w.typeText("k")
	w.typeText(",")
	w.see("rename session: claude-1")
	w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
	w.line("first-agent")
	w.see("first-agent", "shell-1 · shell")
	w.typeText("r")
	w.see("restart first-agent? It starts afresh")
	w.typeText("n")
	w.gone("restart first-agent?")

	// Over a full-screen file the cursor of the panel is not on screen: the
	// commands are for the session the file is shown for.
	w.prefix('/')
	w.see("file ›")
	w.typeText("main")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  main.go")
	w.prefix(',')
	w.see("rename session: shell-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.gone("rename session")

	// Closing it asks over the file, and the file goes with the session.
	w.prefix('x')
	w.see("close shell-1", "file  main.go")
	w.typeText("y")
	w.see("first-agent · claude")
	w.gone("file  main.go")
	w.quit()
}

// TestDescription describes a session in the editor: while the sessions
// panel has the keys, the description of the session under the cursor is
// shown in place of the files, and it is there the next time.
func TestDescription(t *testing.T) {
	w := newWorkspace(t)
	next := filepath.Join(filepath.Dir(w.dir), "next.txt")

	editor := filepath.Join(filepath.Dir(w.dir), "editor.sh")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\ncat "+next+" > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	w.env = append(w.env, "VISUAL="+editor)
	write := func(text string) {
		t.Helper()

		if err := os.WriteFile(next, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "Files · project")
	w.newShell()

	// With no description, the files stay.
	w.prefix('s')
	w.see("e describe", "Files · project")

	// The session under the cursor is described, not the one on screen.
	write("Retry the webhooks\n\nthat failed overnight\n")
	w.typeText("k")
	w.typeText("e")
	w.see("│ Retry the webhooks", "│ that failed overnight", "shell-1 · shell", "described claude-1")
	w.gone("Files · project")
	w.typeText("j")
	w.see("no description · e adds one")
	w.gone("Retry the webhooks")
	w.typeText("k")
	w.see("Retry the webhooks")
	// It stays until the panel is left.
	time.Sleep(5 * time.Second)
	w.see("Retry the webhooks")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.see("Files · project")
	w.gone("Retry the webhooks")

	// Going to the session from the panel leaves it.
	w.prefix('s')
	w.see("no description · e adds one")
	w.typeText("k")
	w.see("Retry the webhooks")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-1 · claude · idle", "Files · project")
	w.gone("Retry the webhooks")

	// A click on a waiting session describes it, with its question in sight.
	w.line("ask")
	w.see("claude-1 · claude · needs input")
	w.tm.SendMouse(uv.MouseClickEvent{X: 8, Y: 1, Button: uv.MouseLeft})
	w.see("Retry the webhooks", "agent ready", "claude-1 · claude · needs input")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.see("Files · project")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	// On the board, where e is the timeline, E describes.
	w.prefix('0')
	w.see("Backlog (0)", "○ claude-1")
	w.typeText("llll")
	w.see("E describe")
	write("Another matter\n")
	w.typeText("E")
	w.see("described claude-1", "Backlog (0)")

	if screen := w.tm.String(); strings.Contains(screen, "Another matter") {
		t.Fatalf("the board shows the description:\n%s", screen)
	}

	w.typeText("q")
	w.gone("Backlog (0)")
	w.prefix('s')
	w.see("│ Another matter")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.gone("Another matter")
	// The palette describes the session on screen.
	write("From the palette\n")
	w.prefix(' ')
	w.see("› ")
	w.typeText("describe")
	w.see("Describe session")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.gone("Describe session")
	w.prefix('s')
	w.see("│ From the palette")
	w.quit()

	w.launch(140, 40)
	w.see("claude-1 · claude")
	w.prefix('s')
	w.see("│ From the palette")
	// Emptied, there is none.
	write("")
	w.typeText("e")
	w.gone("From the palette")
	w.quit()
}

// The agent pane is split in two, and the keys go from one session to the
// other.
func TestSplit(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	// With one session there is nothing to show below.
	w.prefix('-')
	w.see("there is no other session")
	w.tm.SendKey(uv.Key{Code: 'a', Mod: uv.ModCtrl})
	w.tm.SendKey(uv.Key{Code: uv.KeyTab})
	w.see("one session on screen")

	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle")

	w.prefix('-')
	w.see("show below ›", "claude-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle", "claude-1 · claude · idle")
	// The 39 rows above the status bar are shared: 20 above and 19 below,
	// borders included.
	w.line("size")
	w.see("size 18 74")

	// The keys go to the pane below, and back by the number of the session.
	w.tm.SendKey(uv.Key{Code: 'a', Mod: uv.ModCtrl})
	w.tm.SendKey(uv.Key{Code: uv.KeyTab})
	w.line("size")
	w.see("size 17 74")
	w.line("work")
	w.see("claude-1 · claude · working", "claude-2 · claude · idle")
	w.prefix('2')
	w.line("work")
	w.see("claude-1 · claude · working", "claude-2 · claude · working")

	// Without the side panels the two are still told apart.
	w.prefix('b')
	w.gone("Sessions")
	w.see("claude-1 · claude · working", "claude-2 · claude · working")
	w.line("size")
	w.see("size 18 138")
	w.prefix('b')
	w.see("Sessions")

	// The same command goes back to one pane.
	w.prefix('-')
	w.gone("claude-1 · claude")
	w.line("size")
	w.see("size 37 74")

	// A session that is closed leaves its pane to the other.
	w.prefix('-')
	w.see("show below ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-1 · claude · working")
	w.tm.SendKey(uv.Key{Code: 'a', Mod: uv.ModCtrl})
	w.tm.SendKey(uv.Key{Code: uv.KeyTab})
	// Closed from a full-screen file, the file goes with it.
	w.openMain()
	w.prefix('x')
	w.see("close claude-1 and stop its agent?", "file  main.go")
	w.typeText("y")
	w.gone("claude-1")
	w.gone("file  main.go")
	w.see("claude-2 · claude · working")
	// Quitting asks over the file.
	w.openMain()
	w.prefix('q')
	w.see("still working", "file  main.go")
	w.typeText("y")

	select {
	case <-w.tm.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("did not quit; screen:\n%s", w.tm.String())
	}
}

// A terminal that is too short for two panes keeps one.
func TestSplitNeedsRoom(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 12)
	w.see("claude-1 · claude · idle")
	w.prefix('c')
	w.see("agent ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.sameTree()
	w.see("session name: claude-2")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude-2 · claude · idle")
	w.prefix('-')
	w.see("show below ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("the terminal is too short for two sessions")
	w.quit()
}

func TestQueue(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	// To an idle agent the message goes at once. It counts as working from
	// then on, until it says that its turn is over.
	w.queue("one")
	w.see("got one", "claude-1 · claude · working")
	w.gone("Queue (")

	// While the agent works, messages wait; each end of turn sends one.
	w.queue("two", "three")
	w.see("Queue (2)", "▸ two", "three", "⋯2", "queue 2")

	if strings.Contains(w.tm.String(), "got two") {
		t.Fatal("a message was sent while the agent was working")
	}

	w.line("stop")
	w.see("got two", "Queue (1)", "▸ three")

	if strings.Contains(w.tm.String(), "got three") {
		t.Fatal("two messages were sent for one end of turn")
	}

	w.line("stop")
	w.see("got three")
	w.gone("Queue (")

	// Nothing is sent to an agent that waits for a permission.
	w.queue("four")
	w.line("ask")
	w.see("claude-1 · claude · needs input", "Queue (1)")

	if strings.Contains(w.tm.String(), "got four") {
		t.Fatal("a message was sent to an agent that needs input")
	}

	w.line("stop")
	w.see("got four")

	// A paused queue holds its messages through the end of a turn, and
	// sends when it is released.
	w.queue("five")
	w.prefix('u')
	w.typeText("p")
	w.see("Queue (1) · paused", "queue 1 paused")
	w.typeText("q") // leaves the panel
	w.line("stop")
	w.see("claude-1 · claude · idle")

	if strings.Contains(w.tm.String(), "got five") {
		t.Fatal("a paused queue sent a message")
	}

	w.prefix('u')
	w.typeText("p")
	w.see("got five")
	w.gone("Queue (")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	// Messages can be reordered and deleted before they go.
	w.line("work")
	w.see("claude-1 · claude · working")
	w.queue("six", "seven", "eight")
	w.see("Queue (3)", "▸ six")
	w.prefix('u')
	w.typeText("K") // already first: stays
	w.typeText("J") // six goes below seven
	w.see("▸ seven")
	w.typeText("x") // deletes six, which the cursor followed
	w.see("Queue (2)", "▸ seven", "eight")
	w.gone("six")
	w.typeText("d") // deletes nothing: d is for diffs
	w.typeText("m") // adds, as ctrl+a m does
	w.see("queue for ")
	w.line("nine")
	w.see("Queue (3)", "nine")
	w.typeText("q")
	w.line("stop")
	w.see("got seven")
	w.line("stop")
	w.see("got eight")
	w.line("stop")
	w.see("got nine")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	// An agent that does not report its status gets a message only when
	// asked to. The message prints 42x when the shell runs it.
	w.prefix('c')
	w.see("agent ›")
	w.typeText("shell")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("shell in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("shell-1 · shell")
	w.queue("echo $((6*7))x")
	w.see("Queue (1) · manual")
	time.Sleep(2 * time.Second) // long enough for the shell to look idle

	if strings.Contains(w.tm.String(), "42x") {
		t.Fatal("a message was sent unasked to an agent that does not report its status")
	}

	w.prefix('u')
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("42x")
	w.gone("Queue (")

	// A queue left behind is restored, held back.
	w.prefix('1')
	w.line("work")
	w.see("claude-1 · claude · working")
	w.queue("later")
	w.see("Queue (1)")
	w.prefix('q')
	w.see("still working")
	w.typeText("y")

	select {
	case <-w.tm.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("did not quit; screen:\n%s", w.tm.String())
	}

	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "Queue (1) · paused", "▸ later")

	if strings.Contains(w.tm.String(), "got later") {
		t.Fatal("a restored queue sent a message by itself")
	}

	w.prefix('u')
	w.typeText("p")
	w.see("got later")
}

// TestSessionsPanelScrolls keeps the cursor of a list too long for its
// panel in sight, and a click picks the session shown.
func TestSessionsPanelScrolls(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 14)
	w.see("claude-1 · claude · idle")

	for i := 1; i <= 4; i++ {
		w.prefix('c')
		w.see("agent ›")
		w.typeText("shell")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("shell in directory: ")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see(fmt.Sprintf("session name: shell-%d", i))
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see(fmt.Sprintf("shell-%d · shell", i))
	}
	// Four rows: the panel follows the session on screen, the last one.
	w.gone("claude-1")
	w.prefix('s')
	w.typeText("kkkk")
	w.see("claude-1")
	x, y := w.at("shell-2")
	w.tm.SendMouse(uv.MouseClickEvent{X: x, Y: y, Button: uv.MouseLeft})
	w.see("shell-2 · shell")
	w.quit()
}

// TestHelpScrolls scrolls a help screen longer than the terminal, and
// closes it with any other key.
func TestHelpScrolls(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 20)
	w.see("claude-1 · claude · idle")
	w.prefix('?')
	w.see("starts a command:")
	w.gone("a note is a remark")
	w.typeText("G")
	w.see("a note is a remark", "message with the file, the lines")
	w.gone("starts a command:")
	w.typeText("g")
	w.see("starts a command:", "any other key closes")
	x, y := w.at("starts a command:")
	w.tm.SendMouse(uv.MouseWheelEvent{X: x, Y: y, Button: uv.MouseWheelDown})
	w.gone("starts a command:")
	w.typeText("g")
	w.see("starts a command:")
	w.typeText("jj") // past the blank line and the heading
	w.gone("starts a command:")
	w.typeText("z")
	w.see("claude-1 · claude · idle")
	w.gone("any other key closes")
	w.quit()
}

// TestKeptCommandsInView restarts, queues and reviews from a full-screen
// file, which stays on screen or gives way to the diff.
func TestKeptCommandsInView(t *testing.T) {
	w := newWorkspace(t)
	w.set("close_on_exit = false")
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.line("edit kept.txt")
	w.see("claude-1 · claude · working")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	w.newShell()
	w.line("exit")
	w.see("shell-1 exited")
	w.openMain()
	w.prefix('r')
	w.see("restarting shell-1", "file  main.go")
	w.typeText("q")
	w.gone("file  main.go")
	w.gone("exited")

	// To an idle agent a message queued from the file goes at once.
	w.prefix('1')
	w.see("claude-1 · claude · idle")
	w.openMain()
	w.prefix('m')
	w.see("queue for claude-1:")
	w.line("now")
	w.see("sent to claude-1", "file  main.go")
	w.typeText("q")
	w.see("got now")
	w.line("stop")
	w.see("claude-1 · claude · idle")

	w.line("work")
	w.see("claude-1 · claude · working")
	w.openMain()
	w.prefix('m')
	w.see("queue for claude-1:")
	w.line("later")
	w.see("queued for claude-1", "file  main.go")

	w.prefix('d')
	w.see("diff  kept.txt")
	w.typeText("q")
	w.line("stop")
	w.see("got later")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()
}

// TestFilePaletteOnceFilesShow opens the file palette only once the files
// panel lists the project. If this passes where TestPrefixInView fails, as on
// macOS, the palette opened before the files were read.
func TestFilePaletteOnceFilesShow(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "main.go")
	w.prefix('/')
	w.see("file ›")
	w.typeText("main")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  main.go")
	w.quit()
}

// TestPrefixInView runs commands from a full-screen file: help and the
// palettes open over it and go back to it, a reply keeps the file on screen,
// and the commands that show the workspace leave it.
func TestPrefixInView(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	// enter picks a file only once the palette lists it.
	w.see("claude-1 · claude · idle", "main.go")
	w.prefix('/')
	w.see("file ›")
	w.typeText("main")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  main.go")

	w.prefix('?')
	w.see("starts a command:")
	w.typeText("z")
	w.see("file  main.go")
	w.gone("starts a command:")

	w.prefix(' ')
	w.typeText("find")
	// The palette is drawn over the file, whose status stays below.
	w.see("Find a file by name", "file  main.go", "esc back")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.see("file  main.go")
	w.gone("Find a file by name")

	// A command picked in the palette runs as from the prefix.
	w.prefix(' ')
	w.typeText("find a file")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file ›")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.see("file  main.go")
	w.gone("file ›")

	// A command that only replies, or asks for a line, keeps the file on
	// screen.
	w.prefix('a')
	w.see("no session needs input", "file  main.go")
	w.prefix(',')
	w.see("rename session: claude-1", "file  main.go")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.gone("rename session")
	w.see("file  main.go")

	// Review from here changes what the changes panel counts: it is shown.
	w.prefix('h')
	w.see("counted from here", "Sessions")
	w.prefix('/')
	w.see("file ›")
	w.typeText("main")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("file  main.go")

	// The prefix pressed twice goes to the agent, which is shown first.
	w.tm.SendKey(uv.Key{Code: 'a', Mod: uv.ModCtrl})
	w.tm.SendKey(uv.Key{Code: 'a', Mod: uv.ModCtrl})
	w.see("Sessions")
	w.quit()
}

// TestClickInScrolledQueue clicks a message of a queue too long for its
// panel, scrolled down to the last one.
func TestClickInScrolledQueue(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 20)
	w.see("claude-1 · claude · idle")
	w.line("work")
	w.see("claude-1 · claude · working")
	w.queue("msg-a", "msg-b", "msg-c", "msg-d", "msg-e", "msg-f")
	w.see("Queue (6)")
	w.prefix('u')
	w.see("msg-d")
	w.gone("msg-e")

	// The bottom border is no message: the cursor stays on the first.
	x, y := w.at("msg-d")
	w.tm.SendMouse(uv.MouseClickEvent{X: x, Y: y + 1, Button: uv.MouseLeft})
	w.typeText("x")
	w.see("Queue (5)", "msg-e")
	w.gone("msg-a")

	// Scrolled down to the last message, a click picks the message shown.
	w.typeText("jjjj")
	w.see("msg-f")
	w.gone("msg-b")
	x, y = w.at("msg-c")
	w.tm.SendMouse(uv.MouseClickEvent{X: x, Y: y, Button: uv.MouseLeft})
	w.typeText("x")
	w.see("Queue (4)")
	w.gone("msg-c")

	// The wheel moves the cursor: up to the first message.
	x, y = w.at("msg-d")
	w.tm.SendMouse(uv.MouseWheelEvent{X: x, Y: y, Button: uv.MouseWheelUp})
	w.typeText("x")
	w.see("Queue (3)", "msg-d")
	w.gone("msg-b")
	w.typeText("p")
	w.typeText("q")
	w.line("stop")
	w.see("claude-1 · claude · idle")
	w.quit()
}

// A session created where another one works can have a git worktree of its
// own, which is offered for removal when the session is closed.
func TestWorktree(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	tree := filepath.Join(w.dir+".worktrees", "aider-1")
	git := func(dir string, args ...string) string {
		t.Helper()

		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}

		return strings.TrimSpace(string(out))
	}
	// Of the files git ignores, the ones the include file names go into a
	// worktree.
	for name, content := range map[string]string{".gitignore": ".env\n*.key\n", ".worktreeinclude": ".env\n", ".env": "SECRET=1\n", "local.key": "x\n"} {
		if err := os.WriteFile(filepath.Join(w.dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	git(w.dir, "add", "-A")
	git(w.dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "include")
	head := git(w.dir, "rev-parse", "--short", "HEAD")

	create := func() {
		t.Helper()
		w.prefix('c')
		w.see("agent ›")
		w.typeText("aider")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("aider in directory: ")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("claude-1 already works in this repository: give this session a worktree of its own?")
		w.typeText("y")
		w.see("session name: aider-1")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		// It works there, on the commit of the project and on no branch.
		w.see("aider-1 · aider", "project.worktrees/aider-1", head)
	}
	create()

	if _, err := os.Stat(filepath.Join(tree, "main.go")); err != nil {
		t.Fatal(err)
	}

	if st, err := os.Stat(filepath.Join(tree, ".env")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf(".env in the worktree: %v, %v", st, err)
	}

	if _, err := os.Stat(filepath.Join(tree, "local.key")); err == nil {
		t.Error("a file the include file does not name is in the worktree")
	}

	// What is changed there is not a change of the first session.
	w.line("echo draft > draft.txt")
	w.see("Changes (1)")
	w.prefix('1')
	w.see("claude-1 · claude · idle")
	w.gone("draft.txt")

	// The worktree comes back with the session.
	w.quit()
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.prefix('2')
	w.see("aider-1 · aider", head)

	// One with work that is not committed outlives its session, unless it
	// is removed anyway.
	w.prefix('x')
	w.see("close aider-1 and stop its agent?")
	w.typeText("y")
	w.see("remove the worktree aider-1 anyway? it has changes that are not committed, lost with it")
	w.typeText("n")
	w.see("worktree kept at", "it has changes that are not committed")

	if _, err := os.Stat(tree); err != nil {
		t.Fatal(err)
	}

	// Its name is taken: another one is offered, and no session is made on
	// top of it.
	w.prefix('c')
	w.see("agent ›")
	w.typeText("aider")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("aider in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("a worktree of its own?")
	w.typeText("y")
	w.see("session name: aider-2")
	w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
	w.typeText("aider-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("already exists")
	w.gone("aider-1 · aider")

	// A clean one is removed when its session is closed, and no branch is
	// made or left behind.
	git(w.dir, "worktree", "remove", "--force", tree)
	create()
	w.prefix('x')
	w.see("close aider-1 and stop its agent?")
	w.typeText("y")
	w.see("remove the worktree")
	w.typeText("y")
	w.see("removed the worktree")

	if _, err := os.Stat(tree); err == nil {
		t.Error("the worktree is still there")
	}

	if got := git(w.dir, "branch", "--list"); strings.Count(got, "\n") != 0 {
		t.Errorf("branches: %q", got)
	}

	// One whose commits are on no branch outlives its session, so that they
	// are not lost with it.
	create()

	if err := os.WriteFile(filepath.Join(tree, "work.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	git(tree, "add", "-A")
	git(tree, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "work")
	w.prefix('x')
	w.see("close aider-1 and stop its agent?")
	w.typeText("y")
	w.see("remove the worktree aider-1 anyway? it has commits that are on no branch, lost with it")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("worktree kept at", "it has commits that are on no branch")

	if _, err := os.Stat(tree); err != nil {
		t.Fatal(err)
	}

	w.quit()
}

// A worktree of a repository the settings give a setup for gets a shell
// session that runs it, next to the agent. One that works closes, however
// soon; one that fails stays as a shell in the worktree.
func TestWorktreeSetup(t *testing.T) {
	w := newWorkspace(t)
	w.set("close_on_exit = false")
	home := filepath.Dir(w.dir)
	// The setup fails once there is a file named fail next to the project.
	script := "test -e ../../fail && exit 3; echo ok > setup.txt"

	f, err := os.OpenFile(filepath.Join(home, "config.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}

	_, err = fmt.Fprintf(f, "\n[[worktree]]\nrepo = %q\nsetup = [\"sh\", \"-c\", %q]\n", w.dir, script)
	if cerr := f.Close(); err == nil {
		err = cerr
	}

	if err != nil {
		t.Fatal(err)
	}

	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	create := func(name string) {
		t.Helper()
		w.prefix('c')
		w.see("agent ›")
		w.typeText("aider")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("aider in directory: ")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("a worktree of its own?")
		w.typeText("y")
		w.see("session name: ")
		w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
		w.typeText(name)
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see(name + " · aider")
	}

	create("first")
	w.see("first-setup exited")
	w.gone("first-setup")

	tree := filepath.Join(w.dir+".worktrees", "first")
	if out, readErr := os.ReadFile(filepath.Join(tree, "setup.txt")); readErr != nil || string(out) != "ok\n" {
		t.Errorf("setup.txt = %q, %v", out, readErr)
	}

	if err = os.WriteFile(filepath.Join(home, "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	create("second")
	w.see("second-setup")
	w.prefix('4')
	w.see("cicoria: the setup failed with status 3; this shell is in the worktree")
	w.line("pwd")
	w.see("project.worktrees/second")
	w.quit()
}

// quietPorts returns the first of n free ports below those Linux and macOS
// hand out by themselves, which another program could be given meanwhile.
func quietPorts(t *testing.T, n int) int {
	t.Helper()

next:
	for base := 21000; base+n <= 32768; base += n {
		for p := base; p < base+n; p++ {
			l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
			if err != nil {
				continue next
			}

			_ = l.Close()
		}

		return base
	}

	t.Fatalf("no %d free ports in a row", n)

	return 0
}

// Each session has ports of its own, kept across restarts, which the setup
// of its worktree shares. The teardown runs before a worktree is removed,
// and one that fails keeps it. A setup that failed closes with its session.
func TestWorktreePorts(t *testing.T) {
	w := newWorkspace(t)
	home := filepath.Dir(w.dir)

	base := quietPorts(t, 4)

	w.set(fmt.Sprintf("port_base = %d\nports_per_session = 2", base))
	// Out of the worktree, which a file it does not ignore would keep.
	setup := "test -e ../../setupfail && exit 3; echo $CICORIA_PORT > ../../port.txt"
	down := "test -e ../../fail && { echo containers still up; exit 4; }; pwd > ../../torn.txt"

	f, err := os.OpenFile(filepath.Join(home, "config.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}

	_, err = fmt.Fprintf(f, "\n[[worktree]]\nrepo = %q\nsetup = [\"sh\", \"-c\", %q]\nteardown = [\"sh\", \"-c\", %q]\n", w.dir, setup, down)
	if cerr := f.Close(); err == nil {
		err = cerr
	}

	if err != nil {
		t.Fatal(err)
	}

	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	// claude-1 has the first two ports, so a new session has the next.
	port := fmt.Sprintf("port=%d", base+2)
	create := func(name string) string {
		t.Helper()
		w.prefix('c')
		w.see("agent ›")
		w.typeText("aider")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("aider in directory: ")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("a worktree of its own?")
		w.typeText("y")
		w.see("session name: ")
		w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
		w.typeText(name)
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see(name + " · aider")
		w.see(name + "-setup exited")
		w.gone(name + "-setup")

		tree := filepath.Join(w.dir+".worktrees", name)
		if out, readErr := os.ReadFile(filepath.Join(home, "port.txt")); readErr != nil || "port="+strings.TrimSpace(string(out)) != port {
			t.Errorf("the setup had port %q, %v; want %s", out, readErr, port)
		}

		w.line("echo port=$((CICORIA_PORT))")
		w.see(port)

		return tree
	}
	closeIt := func(name string) {
		t.Helper()
		w.prefix('x')
		w.see("close " + name + " and stop its agent?")
		w.typeText("y")
		w.see("remove the worktree")
		w.typeText("y")
	}

	tree := create("first")
	// A restart keeps the ports of a session.
	w.quit()
	w.launch(140, 40)
	w.see("first · aider")
	w.prefix('2')
	w.line("clear; echo port=$((CICORIA_PORT))")
	w.see(port)
	closeIt("first")
	w.see("removed the worktree")

	if out, readErr := os.ReadFile(filepath.Join(home, "torn.txt")); readErr != nil || strings.TrimSpace(string(out)) != tree {
		t.Errorf("the teardown ran in %q, %v; want %s", out, readErr, tree)
	}

	// The ports of a closed session are free again. A teardown that fails
	// keeps the worktree.
	if err = os.WriteFile(filepath.Join(home, "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	tree = create("second")

	closeIt("second")
	w.see("open a shell in the worktree second? it is kept: its teardown failed: exit status 4: containers still up")
	w.typeText("n")
	// The end of the reason can go past the status line when the path is
	// long, as under macOS's /private/tmp.
	w.see("worktree kept at", "its teardown failed: exit status 4")

	if _, err = os.Stat(tree); err != nil {
		t.Error(err)
	}

	// A setup that failed stays as a shell in the worktree, which does not
	// keep the worktree once its session closes: the shell goes with it.
	if err = os.Remove(filepath.Join(home, "fail")); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(home, "setupfail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	w.prefix('c')
	w.see("agent ›")
	w.typeText("aider")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("aider in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("a worktree of its own?")
	w.typeText("y")
	w.see("session name: ")
	w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
	w.typeText("third")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("third · aider", "third-setup")
	w.prefix('x')
	w.see("close third and stop its agent and the setup of its worktree?")
	w.typeText("y")
	w.see("remove the worktree")
	w.typeText("y")
	w.see("removed the worktree")
	w.gone("third-setup")
	w.quit()
}

// With worktree_dir set, worktrees go there, under the name of their
// repository. The list of worktrees tells which can go, and acts on one.
func TestOldWorktrees(t *testing.T) {
	w := newWorkspace(t)
	trees := filepath.Join(filepath.Dir(w.dir), "trees")
	w.set(fmt.Sprintf("worktree_dir = %q", trees))
	w.launch(160, 40)
	w.see("claude-1 · claude · idle")

	create := func(name string) {
		t.Helper()
		w.prefix('c')
		w.see("agent ›")
		w.typeText("aider")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("aider in directory: ")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("a worktree of its own?")
		w.typeText("y")
		w.see("session name: ")
		w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
		w.typeText(name)
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see(name+" · aider", "trees/project/"+name)
	}

	// One a session works in, one with work not committed, and one that
	// can go.
	create("busy")
	create("dirty")
	w.line("echo x > x.txt")
	w.see("Changes (1)")
	w.prefix('x')
	w.see("close dirty and stop its agent?")
	w.typeText("y")
	w.see("remove the worktree dirty anyway?")
	w.typeText("n")
	w.see("worktree kept at")
	create("spare")
	w.prefix('x')
	w.see("close spare and stop its agent?")
	w.typeText("y")
	w.see("remove the worktree")
	w.typeText("n")
	w.gone("remove the worktree")

	w.prefix('o')
	w.see("worktree ›", "spare can be removed", "dirty kept: has changes that are not committed", "busy busy works there")
	w.typeText("spare")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("spare ›", "New session there", "Shell there", "Remove")
	w.typeText("Remove")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("remove the worktree")
	w.typeText("y")
	w.see("removed the worktree")

	if _, err := os.Stat(filepath.Join(trees, "project", "spare")); err == nil {
		t.Error("the worktree is still there")
	}

	// One a session works in can be gone to, not removed.
	w.prefix('o')
	w.see("worktree ›")
	w.gone("spare")
	w.typeText("busy")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("busy ›", "Go to busy")
	w.gone("Remove")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.gone("busy ›")

	// One kept for its work is removed only anyway, once that is said.
	w.prefix('o')
	w.see("worktree ›")
	w.typeText("dirty")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("dirty ›", "Remove anyway", "has changes that are not committed, lost with it")
	w.typeText("anyway")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("remove the worktree dirty anyway?")
	w.typeText("n")
	w.see("worktree kept at", "it has changes that are not committed")

	if _, err := os.Stat(filepath.Join(trees, "project", "dirty")); err != nil {
		t.Error(err)
	}

	w.quit()
}

// A worktree its session leaves with work in it can be removed anyway once
// its agent has ended, and one with files that cannot be deleted is offered
// a shell there.
func TestWorktreeKeptOnClose(t *testing.T) {
	w := newWorkspace(t)
	w.launch(160, 40)
	w.see("claude-1 · claude · idle")

	newTree := func(name string) string {
		t.Helper()
		w.prefix('c')
		w.see("agent ›")
		w.typeText("claude")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("claude in directory: ")
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("give this session a worktree of its own?")
		w.typeText("y")
		w.see("session name: ")
		w.tm.SendKey(uv.Key{Code: 'u', Mod: uv.ModCtrl})
		w.typeText(name)
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see(name+" · claude · idle", "project.worktrees/"+name)

		return filepath.Join(w.dir+".worktrees", name)
	}

	// Work that is not committed goes with it, once that is said.
	tree := newTree("work")
	if err := os.WriteFile(filepath.Join(tree, "work.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	w.prefix('x')
	w.see("close work and stop its agent?")
	w.typeText("y")
	w.see("remove the worktree work anyway? it has changes that are not committed, lost with it")
	w.typeText("y")
	w.see("removed the worktree")

	if _, err := os.Stat(tree); err == nil {
		t.Error("the worktree is still there")
	}

	// Removing it anyway would not delete a file that cannot be: a shell
	// there can.
	tree = newTree("locked")

	locked := filepath.Join(tree, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "d"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	if err := os.WriteFile(filepath.Join(w.dir, ".git", "info", "exclude"), []byte("locked/\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	w.prefix('x')
	w.see("close locked and stop its agent?")
	w.typeText("y")
	w.see("open a shell in the worktree locked? it is kept: it has files you cannot delete")
	w.typeText("y")
	w.see("session name: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("· shell", "project.worktrees/locked")
	w.quit()
}

// Enter answers a question with no, which is what it offers.
func TestWorktreeTurnedDownWithEnter(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	w.prefix('c')
	w.see("agent ›")
	w.typeText("aider")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("aider in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("a worktree of its own?")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: aider-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("aider-1 · aider", "their changes will be mixed")

	if _, err := os.Stat(w.dir + ".worktrees"); err == nil {
		t.Error("a worktree was made")
	}

	// A question with nothing to do on no is only put away.
	w.prefix('x')
	w.see("close aider-1 and stop its agent?")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.gone("close aider-1 and stop its agent?")
	w.see("aider-1 · aider")
	w.quit()
}

// A shell is a way to run a command, not a session at work: it is neither
// offered a worktree nor a reason to offer one.
func TestShellIsNotAtWork(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.newShell()
	w.gone("their changes will be mixed")

	w.prefix('1')
	w.see("claude-1 · claude · idle")
	w.prefix('x')
	w.see("close claude-1 and stop its agent?")
	w.typeText("y")
	w.gone("claude-1")

	w.prefix('c')
	w.see("agent ›")
	w.typeText("aider")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("aider in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: aider-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("aider-1 · aider")
	w.gone("their changes will be mixed")
	w.quit()
}

// openWeb opens the web cockpit, which shares the session on screen, and
// returns its address, a wait for a snapshot of that session, another for its
// conversation, and a way to ask something of it.
func (w *workspace) openWeb() (
	base string, snapshot func(wants ...string) string, conversation func(wants ...string),
	ask func(kind, body string) int,
) {
	t := w.t
	t.Helper()

	w.prefix('v')
	w.see("Web cockpit", "[x]", "only this machine can open it", "http://127.0.0.1:")

	link := regexp.MustCompile(`http://127\.0\.0\.1:\d+/#t=[0-9a-f]{32}`).FindString(w.tm.String())
	if link == "" {
		t.Fatalf("no link on the screen:\n%s", w.tm.String())
	}

	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.gone("Web cockpit")
	w.see("↗", "web")

	u, _ := url.Parse(link)
	token := strings.TrimPrefix(u.Fragment, "t=")
	base = "http://" + u.Host

	get, _ := http.NewRequest(http.MethodGet, base+"/events", nil)
	get.Header.Set("Authorization", "Bearer "+token)

	events, err := http.DefaultClient.Do(get)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = events.Body.Close() })

	stream := bufio.NewScanner(events.Body)
	stream.Buffer(nil, 1<<20)

	var id string
	// snapshot waits for an event that has every one of the texts.
	snapshot = func(wants ...string) string {
		t.Helper()

		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) && stream.Scan() {
			data, ok := strings.CutPrefix(stream.Text(), "data: ")
			if !ok {
				continue
			}

			if id == "" {
				id = regexp.MustCompile(`"id":"([^"]+)"`).FindStringSubmatch(data)[1]
			}

			found := true
			for _, want := range wants {
				found = found && strings.Contains(data, want)
			}

			if found {
				return data
			}
		}

		t.Fatalf("no event had %q", wants)

		return ""
	}
	ask = func(kind, body string) int {
		t.Helper()

		req, _ := http.NewRequest(http.MethodPost, base+"/api/sessions/"+id+"/"+kind, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)

		r, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}

		_ = r.Body.Close()

		return r.StatusCode
	}

	// conversation looks at the session until its conversation has had every
	// one of the texts, in order.
	conversation = func(wants ...string) {
		t.Helper()

		req, _ := http.NewRequest(http.MethodGet, base+"/events?watch="+id, nil)
		req.Header.Set("Authorization", "Bearer "+token)

		r, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		defer func() { _ = r.Body.Close() }()

		stop := time.AfterFunc(10*time.Second, func() { _ = r.Body.Close() })
		defer stop.Stop()

		lines := bufio.NewScanner(r.Body)
		lines.Buffer(nil, 1<<20)

		got := ""

		for lines.Scan() {
			if lines.Text() != "event: thread" || !lines.Scan() {
				continue
			}

			got += lines.Text()

			rest, all := got, true
			for _, want := range wants {
				_, after, found := strings.Cut(rest, want)
				rest, all = after, all && found
			}

			if all {
				return
			}
		}

		t.Fatalf("the conversation lacks one of %q:\n%s", wants, got)
	}

	return base, snapshot, conversation, ask
}

// TestWebCockpit opens the web cockpit, follows a session from a client
// that opened its link, and directs the agent from there.
func TestWebCockpit(t *testing.T) {
	w := newWorkspace(t)
	w.set(`web_address = "127.0.0.1:0"`)
	w.launch(160, 50)
	w.see("claude-1 · claude · idle")

	base, snapshot, conversation, ask := w.openWeb()
	post := func(kind, body string) {
		t.Helper()

		if code := ask(kind, body); code != http.StatusNoContent {
			t.Fatalf("%s: %d", kind, code)
		}
	}

	snapshot(`"name":"claude-1"`, `"status":"idle"`)

	// A message queued from the web goes to the idle agent at once.
	post("queue", `{"text":"hello web"}`)
	w.see("got hello web", "from the web: a message queued for claude-1")
	snapshot(`"status":"working"`)

	// What the agent says at the end of its turn reaches the page.
	post("send", `{"text":"reply all-done"}`)
	snapshot(`"answer":"all-done"`, `"status":"idle"`)

	// What it says as it works joins the conversation, its pieces in order
	// however they come.
	w.line("speak 1 Found it.")
	w.line("speak 0 Looking.")
	conversation(`"kind":"user","text":"hello web"`, `"html":"\u003cp\u003eall-done\u003c/p\u003e\n"`,
		`"html":"\u003cp\u003eLooking.\nFound it.\u003c/p\u003e\n"`)

	// A question drawn as a menu is answered with one of its choices, and
	// only if it is still the one on the screen.
	w.line("menu")
	snapshot(`"status":"needs input"`, `"lane":"needs"`, `"question":"May I run Bash?"`, `"tool":{"name":"Bash","detail":"rm build"}`,
		`"prompt":"Do you want to proceed?"`, `"choices":["Yes","No, and tell me what to do"]`)

	if code := ask("choose", `{"text":"Maybe","index":1}`); code != http.StatusConflict {
		t.Errorf("a choice not on the screen: %d", code)
	}
	// A message typed into the menu could pick a choice: it waits for the
	// answer.
	if code := ask("send", `{"text":"hello"}`); code != http.StatusConflict {
		t.Errorf("send while a menu is on the screen: %d", code)
	}

	post("choose", `{"text":"No, and tell me what to do","index":1}`)
	w.see("answer ^[[B")
	snapshot(`"status":"working"`)
	w.line("stop")
	snapshot(`"status":"idle"`)

	// A choice that is a field takes the words of the page, and needs them.
	w.line("field")
	snapshot(`"choices":["Blue","Type something else"]`)

	if code := ask("choose", `{"text":"Type something else","index":1}`); code != http.StatusConflict {
		t.Errorf("a field with no words: %d", code)
	}

	post("choose", `{"text":"Type something else","index":1,"words":"Violet\nlike chicory"}`)
	w.see("colour ^[[BViolet like chicory")
	w.line("stop")
	snapshot(`"status":"idle"`)

	// Of several answers one is ticked, which answers nothing yet, and then
	// what is ticked is sent.
	w.line("days")
	snapshot(`"choices":["[ ] Mon","[ ] Tue","Next"]`)
	post("choose", `{"text":"[ ] Tue","index":1}`)
	snapshot(`"choices":["[ ] Mon","[x] Tue","Next"]`)
	post("choose", `{"text":"Next","index":2}`)
	w.see("ticked ^[[B then ^[[B")
	conversation(`"kind":"answer","text":"Violet like chicory"`, `"kind":"answer","text":"Tue"`)
	w.line("stop")
	snapshot(`"status":"idle"`)

	// A session shared to watch takes no message at once, nor keys: only
	// what is queued.
	w.prefix('v')
	w.see("Web cockpit")
	w.typeText("w")
	w.see("[w]")
	snapshot(`"control":false`)

	if code := ask("send", `{"text":"hello"}`); code != http.StatusForbidden {
		t.Errorf("send while watching: %d", code)
	}

	if code := ask("interrupt", ``); code != http.StatusForbidden {
		t.Errorf("interrupt while watching: %d", code)
	}

	// A queued message can be taken back from the page.
	w.typeText("q")
	w.gone("Web cockpit")
	// Nothing is sent to an agent that needs input, so the message waits.
	w.line("ask")
	snapshot(`"status":"needs input"`)
	post("queue", `{"text":"later please"}`)
	snapshot(`"queue":["later please"]`)
	post("unqueue", `{"text":"later please","index":0}`)
	snapshot(`"queue":[]`)
	w.see("taken back from claude-1")

	// Stopping the cockpit takes the link with it.
	w.prefix('v')
	w.see("Web cockpit")
	w.typeText("x")
	w.see("stopped the web cockpit")

	if r, getErr := http.Get(base + "/"); getErr == nil {
		_ = r.Body.Close()
		t.Errorf("the cockpit still answers: %s", r.Status)
	}
}

// TestBoard writes cards in the backlog, starts one as a session, and shows
// the sessions in the columns of what they need.
func TestBoard(t *testing.T) {
	w := newWorkspace(t)
	// The editor writes in the card what the test put in next.txt.
	next := filepath.Join(filepath.Dir(w.dir), "next.txt")

	editor := filepath.Join(filepath.Dir(w.dir), "editor.sh")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\ncat "+next+" > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	w.env = append(w.env, "VISUAL="+editor)
	write := func(text string) {
		t.Helper()

		if err := os.WriteFile(next, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	w.launch(140, 40)
	w.see("claude-1 · claude · idle")

	w.prefix('0')
	w.see("Backlog (0)", "c writes a card", "○ Settled (1)", "claude-1")

	// A card is written in the editor: its title, then its prompt.
	write("Write the docs!\n\nhello from-card\n")
	w.typeText("c")
	w.see("Backlog (1)", "□ Write the docs!", "hello from-card")
	write("Second card\n")
	w.typeText("c")
	w.see("Backlog (2)", "□ Second card")
	// Emptied, a card is kept as it was.
	write("")
	w.typeText("e")
	w.see("kept as it was", "□ Second card")
	// The order is the user's.
	above := func(a, b string) bool {
		_, ya := w.at(a)
		_, yb := w.at(b)

		return ya < yb
	}
	order := func(first, second string) {
		t.Helper()

		deadline := time.Now().Add(5 * time.Second)
		for !above(first, second) {
			if time.Now().After(deadline) {
				t.Fatalf("%q never came above %q:\n%s", first, second, w.tm.String())
			}

			time.Sleep(20 * time.Millisecond)
		}
	}

	w.typeText("K")
	order("Second card", "Write the docs!")
	w.typeText("J")
	order("Write the docs!", "Second card")
	w.typeText("g")

	// The backlog comes back with the workspace, and nothing starts by
	// itself.
	w.typeText("q")
	w.quit()
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.prefix('0')
	w.see("Backlog (2)", "□ Write the docs!", "□ Second card")

	if strings.Count(w.tm.String(), "claude") > 2 {
		t.Fatalf("a session was started from a card:\n%s", w.tm.String())
	}

	// Started, a card becomes a session, named after it, whose agent gets
	// its prompt once it says it is ready.
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("agent for Write the docs! ›")
	w.typeText("claude")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	// For a card, enter takes the worktree.
	w.see("claude-1 already works in this repository: give this session a worktree of its own? [Y/n]")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: write-the-docs")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	// The board stays, the card left the backlog, and the cursor is on its
	// session, at work.
	w.see("started write-the-docs", "Backlog (1)", "● Working (1)", "write-the-docs", "claude · wt", "○ Settled (1)")
	w.gone("□ Write the docs!")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("write-the-docs · claude", "orktrees/write-the-docs", "got hello from-card")

	// A session that asks for something needs the user; one that ended its
	// turn while the user was away is to review.
	w.line("ask")
	w.see("write-the-docs · claude · needs input")
	w.prefix('0')
	w.see("▲ Needs you (1)", "1 wait for you")
	w.prefix('1')
	w.line("edit notes.txt")
	w.line("stop")
	w.see("claude-1 · claude · idle", "notes.txt")
	w.prefix('0')
	w.see("✓ To review (1)", "1 file", "▲ Needs you (1)", "2 wait for you")

	// space shows the end of its screen over the board.
	w.typeText(" ")
	w.see("write-the-docs · claude · any key closes", "got hello from-card")
	w.typeText("j")
	w.gone("any key closes")

	// enter goes to the session under the cursor, which starts on what
	// needs the user.
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("write-the-docs · claude · needs input")
	w.gone("Backlog (")

	// A card goes when the user says so.
	w.prefix('0')
	w.typeText("h")
	w.typeText("x")
	w.see("delete the card Second card?")
	w.typeText("y")
	w.see("Backlog (0)")
	w.prefix('0')
	w.gone("Backlog (")
}

// TestBoardNarrow shows the columns of a narrow board one under the other.
func TestBoardNarrow(t *testing.T) {
	w := newWorkspace(t)
	w.launch(80, 24)
	w.see("agent ready")
	// The board is opened once the agent is idle: had it stopped while the
	// board was open, it would be waiting to be reviewed.
	w.title("claude-1 · idle · cicoria")
	w.prefix('0')
	w.see("── Backlog (0)", "── ○ Settled (1)", "○ claude-1")

	if strings.Contains(w.tm.String(), "Working (") {
		t.Fatalf("an empty column is listed:\n%s", w.tm.String())
	}
	// The lanes that are not listed are skipped: from the backlog, the next
	// one is the session's.
	w.see("h/l column · c new card")
	w.typeText("l")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.gone("── Backlog")
}

// TestBoardCardForQuietAgent starts a card with an agent that says nothing
// when it starts: it gets the prompt once its screen is quiet.
func TestBoardCardForQuietAgent(t *testing.T) {
	w := newWorkspace(t)

	editor := filepath.Join(filepath.Dir(w.dir), "editor.sh")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\nprintf 'quiet\\n\\nhowdy partner\\n' > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	w.env = append(w.env, "VISUAL="+editor)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.prefix('0')
	w.typeText("c")
	w.see("□ quiet", "howdy partner")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("agent for quiet ›")
	w.typeText("copilot")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("copilot in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("give this session a worktree of its own?")
	w.typeText("n")
	w.see("session name: quiet")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("started quiet", "● Working (1)")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("copilot ready", "got howdy")
	// The session has the text of its card.
	w.prefix('s')
	w.see("╭─ quiet ─", "│ quiet", "│ howdy partner")
}

// TestBoardCardGivenUp gives up on starting a card at each step, which
// keeps it, then starts it with an agent that cannot start: its session
// keeps the prompt, and needs the user.
func TestBoardCardGivenUp(t *testing.T) {
	w := newWorkspace(t)

	editor := filepath.Join(filepath.Dir(w.dir), "editor.sh")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\nprintf 'keep me\\n' > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	w.env = append(w.env, "VISUAL="+editor)
	config := filepath.Join(filepath.Dir(w.dir), "config.toml")

	f, err := os.OpenFile(config, os.O_APPEND|os.O_WRONLY, 0)
	if err == nil {
		_, err = f.WriteString("\n[agents.broken]\ncommand = [\"" + filepath.Join(w.dir, "no-such-agent") + "\"]\n")
		_ = f.Close()
	}

	if err != nil {
		t.Fatal(err)
	}

	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.prefix('0')
	w.typeText("c")
	w.see("Backlog (1)", "□ keep me")
	// What was asked goes, before the next key: esc and enter close
	// together read as alt+enter.
	esc := func(asked string) {
		t.Helper()
		w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
		w.gone(asked)
		w.see("Backlog (1)", "□ keep me")
	}
	pick := func(agent string) {
		t.Helper()
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see("agent for keep me ›")
		w.typeText(agent)
		w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
		w.see(agent + " in directory: ")
	}

	// At the agent, the directory, the worktree question and the name.
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("agent for keep me ›")
	esc("agent for keep me ›")
	pick("claude")
	esc("claude in directory: ")
	pick("claude")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("give this session a worktree of its own?")
	esc("give this session a worktree of its own?")
	pick("claude")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("give this session a worktree of its own?")
	w.typeText("n")
	w.see("session name: keep-me")
	esc("session name: keep-me")

	pick("broken")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("give this session a worktree of its own?")
	w.typeText("n")
	w.see("session name: keep-me")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("Backlog (0)", "▲ Needs you (1)", "keep-me", "⋯1", "could not start")
}

// TestBoardCardAlone offers the session of a card a worktree even when no
// other session works in the repository.
func TestBoardCardAlone(t *testing.T) {
	w := newWorkspace(t)

	editor := filepath.Join(filepath.Dir(w.dir), "editor.sh")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\nprintf 'alone\\n' > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	w.env = append(w.env, "VISUAL="+editor)
	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.prefix('x')
	w.see("close claude-1 and stop its agent?")
	w.typeText("y")
	w.see("no sessions")

	w.prefix('0')
	w.typeText("c")
	w.see("□ alone")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("agent for alone ›")
	w.typeText("claude")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("claude in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("give this session a worktree of its own? [Y/n]")

	if strings.Contains(w.tm.String(), "already works") {
		t.Fatalf("no session works in the repository:\n%s", w.tm.String())
	}

	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("session name: alone")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("started alone", "claude · wt")

	if _, err := os.Stat(filepath.Join(w.dir+".worktrees", "alone", "main.go")); err != nil {
		t.Fatal(err)
	}
}

// The run box runs a command in the session's directory, tells how it
// ended, shows its output, and offers it again.
func TestRunBox(t *testing.T) {
	w := newWorkspace(t)
	w.launch(140, 40)
	w.see("claude-1 · claude")

	w.prefix('!')
	w.see("run in claude-1:")
	w.line("echo hello-run; test -f main.go && exit 2")
	w.see("✕ echo hello-run; test -f main.go && exit 2: exit 2")

	w.prefix('.')
	w.see("hello-run", "q back")
	w.typeText("q")
	w.gone("hello-run")

	w.prefix('!')
	w.see("run in claude-1:")
	w.tm.SendKey(uv.Key{Code: uv.KeyUp})
	w.see("run in claude-1: echo hello-run")
	w.tm.SendKey(uv.Key{Code: uv.KeyEscape})
	w.gone("run in claude-1:")
	w.quit()
}

// A saved session of an agent taken out of the settings is not opened, but
// kept: it comes back once the agent is set up again.
func TestSessionOfMissingAgentKept(t *testing.T) {
	w := newWorkspace(t)
	path := filepath.Join(filepath.Dir(w.dir), "config.toml")

	setAider := func(on bool) {
		t.Helper()

		config, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		const aider = "\n[agents.aider]\ncommand = [\"sh\"]\n"

		text := strings.Replace(string(config), aider, "", 1)
		if on {
			text += aider
		}

		if err = os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	w.launch(140, 40)
	w.see("claude-1 · claude · idle")
	w.prefix('c')
	w.see("agent ›")
	w.typeText("aider")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("aider in directory: ")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("give this session a worktree of its own?")
	w.typeText("n")
	w.see("session name: aider-1")
	w.tm.SendKey(uv.Key{Code: uv.KeyEnter})
	w.see("aider-1 · aider")
	w.quit()

	setAider(false)
	w.launch(140, 40)
	w.see("1 saved session(s) not opened, and kept: no agent aider in the settings")
	w.gone("aider-1")
	w.quit()

	setAider(true)
	w.launch(140, 40)
	w.see("claude-1", "aider-1")
	w.quit()
}

// The settings page shows what the file sets, and reads the file again when
// the editor is closed: a wrong file is said, a right one waits for the next
// start.
func TestSettingsPage(t *testing.T) {
	w := newWorkspace(t)
	home := filepath.Dir(w.dir)
	path := filepath.Join(home, "config.toml")
	next := filepath.Join(home, "next.toml")
	editor := filepath.Join(home, "edit.sh")

	if err := os.WriteFile(editor, []byte("#!/bin/sh\ncp \""+next+"\" \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	config, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	w.env = append(w.env, "VISUAL=", "EDITOR="+editor)
	w.launch(140, 80)
	w.see("claude-1 · claude · idle")
	w.prefix('S')
	w.see("settings  "+path, "animations", "aider", "yours", "e edit config.toml")

	// A wrong value is shown as Load says it, and changes nothing.
	if err = os.WriteFile(next, append(config, "\n[timeline]\ntext = \"all\"\n"...), 0o644); err != nil {
		t.Fatal(err)
	}

	w.typeText("e")
	w.see("· not read", `timeline text is "all"`, "The file was not read")

	// A right one is used at the next start.
	if err = os.WriteFile(next, []byte(strings.Replace(string(config), "animations = false", "animations = true", 1)), 0o644); err != nil {
		t.Fatal(err)
	}

	w.typeText("e")
	w.see("1 change(s) at the next start", "the file now says true: cicoria uses it at the next start")
	w.gone("The file was not read")
	w.typeText("q")
	w.see("claude-1 · claude · idle")
	w.quit()
}

// launchKeep starts cicoria with keep-alive on, as "cicoria -keep" does.
func (w *workspace) launchKeep() {
	w.t.Helper()
	cmd := exec.Command(w.bin, "-keep", "-config", filepath.Join(filepath.Dir(w.dir), "config.toml"), w.dir)
	cmd.Env = w.env

	tm, err := term.Start(cmd, 140, 40)
	if err != nil {
		w.t.Fatal(err)
	}

	w.tm = tm
	w.t.Cleanup(func() { _ = tm.Close() })
}

// keepSocket is the holder's socket, or "" when there is none.
func (w *workspace) keepSocket() string {
	socks, _ := filepath.Glob(filepath.Join(filepath.Dir(w.dir), "state", "cicoria", "*", "keep.sock"))
	if len(socks) == 0 {
		return ""
	}

	return socks[0]
}

// ls is what "cicoria ls" prints.
func (w *workspace) ls() string {
	w.t.Helper()
	cmd := exec.Command(w.bin, "ls")
	cmd.Env = w.env

	out, err := cmd.Output()
	if err != nil {
		w.t.Fatalf("cicoria ls: %v", err)
	}

	return string(out)
}

// keepLog is the holder's log, or "".
func (w *workspace) keepLog() string {
	logs, _ := filepath.Glob(filepath.Join(filepath.Dir(w.dir), "state", "cicoria", "*", "keep.log"))
	if len(logs) == 0 {
		return ""
	}

	data, _ := os.ReadFile(logs[0])

	return string(data)
}

// noSocket waits until the holder's socket is gone.
func (w *workspace) noSocket() {
	w.t.Helper()

	for deadline := time.Now().Add(5 * time.Second); w.keepSocket() != ""; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatalf("the holder's socket is still there; its log:\n%s", w.keepLog())
		}
	}
}

// done waits for the cicoria on screen to end.
func (w *workspace) done() {
	w.t.Helper()

	select {
	case <-w.tm.Done():
	case <-time.After(5 * time.Second):
		w.t.Fatalf("did not end; screen:\n%s", w.tm.String())
	}
}

// stopHeld stops what a test left of a held cicoria: the holder and the
// cicoria it runs, found by the test's own binary, then anything left.
func stopHeld(t *testing.T, bin string) {
	t.Helper()

	pids := func() []string {
		out, _ := exec.Command("pgrep", "-f", bin).Output()
		return strings.Fields(string(out))
	}

	for _, sig := range []string{"-TERM", "-KILL"} {
		for _, pid := range pids() {
			_ = exec.Command("kill", sig, pid).Run()
		}

		for deadline := time.Now().Add(3 * time.Second); len(pids()) > 0 && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// With keep-alive on, closing the terminal leaves cicoria and its agents
// running; another terminal shows them again, takes the screen over after
// asking, detaches with ctrl+a D, and ctrl+a q stops everything.
func TestKeepAlive(t *testing.T) {
	w := newWorkspace(t)
	t.Cleanup(func() { stopHeld(t, w.bin) })

	// (e) Without -keep, no holder starts.
	w.launch(140, 40)
	w.see("claude-1 · claude · idle", "agent ready")

	if sock := w.keepSocket(); sock != "" {
		t.Fatalf("a holder listens without -keep: %s", sock)
	}

	w.quit()

	// (a) Closing the terminal leaves the holder and the agent running.
	w.launchKeep()
	w.see("claude-1 · claude · idle", "agent ready")
	w.line("first")
	w.see("got first")

	detached := strings.Count(w.keepLog(), "detached:")
	_ = w.tm.Close()

	// The next terminal would be asked to take over until the holder sees it go.
	for deadline := time.Now().Add(5 * time.Second); strings.Count(w.keepLog(), "detached:") == detached; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the holder did not see its terminal go:\n%s", w.keepLog())
		}
	}

	if w.keepSocket() == "" {
		t.Fatal("the holder went with its terminal")
	}

	w.launchKeep()
	w.see("claude-1 · claude · idle", "got first")
	w.line("again")
	w.see("got again")

	if out := w.ls(); !strings.Contains(out, "project") || !strings.Contains(out, "attached: ") {
		t.Fatalf("ls while held:\n%s", out)
	}

	// (b) A second terminal asks: ctrl+c ends it with a status, not a signal,
	// which ssh would report as a dropped connection.
	first := w.tm
	w.launchKeep()
	w.see("Take it over?")
	w.tm.SendKey(uv.Key{Code: 'c', Mod: uv.ModCtrl})
	w.done()

	var exit *exec.ExitError
	if err := w.tm.Err(); !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("ctrl+c at the question ended with %v, want status 130", err)
	}

	// On yes the first one ends.
	w.launchKeep()
	w.see("Take it over?")
	w.line("y")
	w.see("claude-1 · claude · idle", "got again")

	w.tm, first = first, w.tm
	w.done()
	w.see("taken over by another terminal")
	w.tm = first

	// (c) ctrl+a D gives the terminal back and leaves cicoria running.
	w.prefix('D')
	w.done()
	w.see("cicoria is still running. Run cicoria -keep in ")

	if w.keepSocket() == "" {
		t.Fatal("the holder went with a detach")
	}

	if out := w.ls(); !strings.Contains(out, "project") || !strings.Contains(out, "detached since ") {
		t.Fatalf("ls after a detach:\n%s", out)
	}

	// With keep-alive off, plain cicoria runs in place: it asks before
	// opening a second one, and n leaves the held one alone.
	w.launch(140, 40)
	w.see("cicoria is kept alive here. Run cicoria -keep to see it. Open a second one anyway?")
	w.typeText("n")
	w.done()

	if w.keepSocket() == "" {
		t.Fatal("the holder went when a second cicoria was declined")
	}

	// (d) cicoria -keep shows the held one; ctrl+a q stops it, the client
	// ends well, and the holder and its socket go.
	w.launchKeep()
	w.see("claude-1 · claude · idle", "got again")
	w.quit()

	if err := w.tm.Err(); err != nil || strings.Contains(w.tm.String(), "lost the connection") {
		t.Fatalf("quit ended the client with %v:\n%s", err, w.tm.String())
	}

	w.noSocket()

	if out := w.ls(); out != "No cicoria is kept alive.\n" {
		t.Fatalf("ls after quit:\n%s", out)
	}

	if out, _ := exec.Command("pgrep", "-f", w.bin+" keep").Output(); len(out) > 0 {
		t.Fatalf("a holder runs after quit: %s", out)
	}

	// With keep_alive_stop_after, a cicoria with no terminal stops.
	w.set(`keep_alive_stop_after = "1s"`)
	w.launchKeep()
	w.see("claude-1 · claude · idle")
	w.prefix('D')
	w.done()
	w.noSocket()

	// -keep=false wins over keep_alive = true: cicoria runs in place.
	w.set(`keep_alive = true`)

	cmd := exec.Command(w.bin, "-keep=false", "-config", filepath.Join(filepath.Dir(w.dir), "config.toml"), w.dir)
	cmd.Env = w.env

	tm, err := term.Start(cmd, 140, 40)
	if err != nil {
		t.Fatal(err)
	}

	w.tm = tm

	t.Cleanup(func() { _ = tm.Close() })
	w.see("claude-1 · claude · idle")

	if sock := w.keepSocket(); sock != "" {
		t.Fatalf("a holder listens with -keep=false: %s", sock)
	}

	w.quit()
}

// fakeSSH stands in for ssh: the server is this machine, with the test's
// home. It fails once, saying nothing, when the file "silent" is there, and
// a remote client that is killed is a connection that dropped.
//
// The remote cicoria needs a terminal on its output, which ssh -t gives it:
// here it gets the test's own, and one byte goes through ssh's output.
const fakeSSH = `#!/bin/sh
opts=" "
while [ "$1" != -- ]; do
  [ $# -gt 0 ] || { echo "no -- before the host"; exit 64; }
  opts="$opts$1 "
  shift
done
[ "$2" = me@server ] || { echo "host $2"; exit 64; }
cd "$HOME" || exit 64
echo "$opts" >> attempts
[ -e silent ] && rm silent && exit 255
case "$3" in
  *"'-keep'"*) ;;
  *) exec sh -c "$3" ;;
esac
case "$opts" in
  *" -t -e none "*" ControlPath=none "*) ;;
  *) echo "options $opts"; exit 64 ;;
esac
printf '\r'
tty=$(stty -g)
sh -c "echo \$\$ > client.pid; $3" > /dev/tty
status=$?
stty "$tty"
[ $status = 137 ] && exit 255
exit $status
`

// A workspace on a server opens over ssh, detaches with ctrl+a D and is
// listed there. A connection that drops is made again until ctrl+c; one that
// never worked is not.
func TestRemote(t *testing.T) {
	w := newWorkspace(t)
	home := filepath.Dir(w.dir)
	local := filepath.Join(home, ".local", "bin")
	settings := filepath.Join(home, ".config", "cicoria")

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(local, 0o755))
	must(os.MkdirAll(settings, 0o755))
	must(os.MkdirAll(filepath.Join(home, "bin"), 0o755))
	must(os.WriteFile(filepath.Join(home, "bin", "ssh"), []byte(fakeSSH), 0o755))
	must(os.Rename(filepath.Join(home, "config.toml"), filepath.Join(settings, "config.toml")))
	// The PATH set here keeps out a cicoria installed on this machine.
	must(os.WriteFile(filepath.Join(home, ".profile"), []byte("PATH=/usr/bin:/bin\n"), 0o600))

	// Moved, not linked: the holder runs from this path, and stopHeld looks for it.
	bin := filepath.Join(local, "cicoria")
	must(os.Rename(w.bin, bin))
	w.bin = bin
	w.env = append(w.env, "CICORIA_BIN="+bin, "HOME="+home, "XDG_CONFIG_HOME=",
		"PATH="+filepath.Join(home, "bin")+":/usr/bin:/bin")

	t.Cleanup(func() { stopHeld(t, w.bin) })

	open := func() {
		t.Helper()

		cmd := exec.Command(w.bin, "me@server:project")
		cmd.Env = w.env

		tm, err := term.Start(cmd, 140, 40)
		must(err)

		w.tm = tm

		t.Cleanup(func() { _ = tm.Close() })
	}
	attempts := func(want int) {
		t.Helper()

		data, _ := os.ReadFile(filepath.Join(home, "attempts"))
		if got := strings.Count(string(data), "\n"); got != want {
			t.Fatalf("ssh ran %d times, want %d; screen:\n%s", got, want, w.tm.String())
		}
	}
	silent := filepath.Join(home, "silent")
	drop := func() {
		t.Helper()

		data, err := os.ReadFile(filepath.Join(home, "client.pid"))
		must(err)

		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		must(err)
		must(syscall.Kill(pid, syscall.SIGKILL))
		// The workspace leaves the screen: the terminal was put back.
		w.gone("claude-1 · claude · idle")
	}

	// A login that never works ends with the status of ssh.
	must(os.WriteFile(silent, nil, 0o600))
	open()
	w.done()

	var exit *exec.ExitError
	if err := w.tm.Err(); !errors.As(err, &exit) || exit.ExitCode() != 255 {
		t.Fatalf("a failed login ended with %v, want status 255", err)
	}

	attempts(1)

	// ctrl+a D ends it well, with no reconnect.
	open()
	w.see("claude-1 · claude · idle", "agent ready")
	w.prefix('D')
	w.done()
	w.see("cicoria is still running. Run cicoria me@server:project to see it again.")

	// The variable that says so stops at the client.
	holder, _ := exec.Command("pgrep", "-f", w.bin+" keep").Output()
	for _, pid := range strings.Fields(string(holder)) {
		if env, _ := os.ReadFile("/proc/" + pid + "/environ"); strings.Contains(string(env), "CICORIA_REMOTE=") {
			t.Fatal("the holder has CICORIA_REMOTE")
		}
	}

	if err := w.tm.Err(); err != nil {
		t.Fatalf("a detach ended with %v", err)
	}

	attempts(2)

	ls := exec.Command(w.bin, "ls", "me@server")
	ls.Env = w.env

	out, err := ls.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "~/project") || !strings.Contains(string(out), "detached since ") {
		t.Fatalf("ls me@server: %v\n%s", err, out)
	}

	attempts(3)

	// After a drop, an attempt that says nothing is followed by another.
	open()
	w.see("claude-1 · claude · idle")
	must(os.WriteFile(silent, nil, 0o600))
	drop()
	w.see("the connection to me@server was lost")
	w.line("early")

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err = os.Stat(silent); err != nil {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("no new attempt after a drop; screen:\n%s", w.tm.String())
		}
	}

	w.see("claude-1 · claude · idle")
	attempts(6)
	w.line("back")
	w.see("got back")

	// What was typed during the wait went nowhere.
	if screen := w.tm.String(); strings.Contains(screen, "got early") {
		t.Fatalf("keys typed during the wait reached the server:\n%s", screen)
	}

	// ctrl+c while it waits ends it.
	drop()
	w.tm.SendKey(uv.Key{Code: 'c', Mod: uv.ModCtrl})
	w.done()
	attempts(6)
}
