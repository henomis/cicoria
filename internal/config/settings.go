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
	"fmt"
	"reflect"
	"strings"
)

// Setting describes one key of the config file, for the settings page.
type Setting struct {
	// Key is the key as written in the file; a dot separates a table and
	// its key, as in "timeline.text".
	Key     string
	Group   string
	Meaning string
	Allowed string
	// Type is the TOML type, then the format or the values a string takes
	// when they are not free, as in "string host:port".
	Type string
}

// Groups of the settings page, in order.
const (
	GroupScreen        = "keys and screen"
	GroupSessions      = "sessions and agents"
	GroupNotifications = "notifications"
	GroupWeb           = "web cockpit and ports"
	GroupWorktrees     = "worktrees"
	GroupHistory       = "history"
)

const allowedBool = "true or false"

// Types shown in the settings page's type column.
const (
	typeBool   = "boolean"
	typeNumber = "number"
	typePath   = "string path"
)

// Settings lists every key of the file but the [agents] and [[worktree]]
// tables, which the settings page shows apart.
//
//nolint:lll // one row per setting reads best
var Settings = []Setting{
	{"prefix", GroupScreen, "The key that starts a command", "a key, such as \"ctrl+a\" or \"ctrl+b\"", "string key"},
	{"left_panel", GroupScreen, "Open with sessions and files shown", allowedBool, typeBool},
	{"right_panel", GroupScreen, "Open with changes and the queue shown", allowedBool, typeBool},
	{"ignored_files", GroupScreen, "Open with the files git ignores in the files panel", allowedBool, typeBool},
	{"changes", GroupScreen, "What the changes panel counts when cicoria opens", "\"uncommitted\" or \"session\"", "string uncommitted|session"},
	{"animations", GroupScreen, "ASCII art when cicoria opens and quits, and a session starts or ends", allowedBool, typeBool},
	{"update_check", GroupScreen, "Say on the status line when a newer cicoria is out; asks GitHub at start", allowedBool, typeBool},
	{"health.meter", GroupScreen, "Show the load meter under the files panel", allowedBool, typeBool},
	{"default_agent", GroupSessions, "The agent of the first session of a new workspace", "claude, copilot, codex, shell or an agent of yours", "string agent name"},
	{"keep_alive", GroupSessions, "Keep cicoria and its agents running when its terminal goes away", allowedBool, typeBool},
	{"keep_alive_stop_after", GroupSessions, "With keep-alive on, stop cicoria and its agents after that long with no terminal", "a duration such as \"30m\", or \"\" for never", "string duration"},
	{"close_on_exit", GroupSessions, "Close a session when its agent's process ends", allowedBool, typeBool},
	{"agent_messages", GroupSessions, "Give agents the tools to message or ask other sessions", allowedBool, typeBool},
	{"usage", GroupSessions, "Show how full a Claude Code session is, in place of your own status line", allowedBool, typeBool},
	{"dictate_command", GroupSessions, "The program that turns your voice into text", "a command line, such as [\"dictate\", \"en\"]", "list"},
	{"health.warn_agents", GroupSessions, "Warn when a new session makes this many agents work at once", "0 for never, or more", typeNumber},
	{"notify", GroupNotifications, "A notice when a session not on screen needs input, or as notify_on says", allowedBool, typeBool},
	{"notify_via", GroupNotifications, "How the notice of notify reaches you", "\"desktop\", \"terminal\" (works over SSH) or \"bell\"", "string desktop|terminal|bell"},
	{"notify_on", GroupNotifications, "What notify and notify_command are for", "a list of \"needs-input\", \"failed\" and \"done\"", "list needs-input|failed|done"},
	{"notify_command", GroupNotifications, "A command run then too, even with notify off, to send the alert elsewhere", "a command line, such as [\"ntfy\", \"publish\", \"topic\"]", "list"},
	{"web_address", GroupWeb, "Where the web cockpit listens; port 0 picks a free one", "a host and a port, such as \"127.0.0.1:0\"", "string host:port"},
	{"web_cert", GroupWeb, "A certificate for the web cockpit, which then uses https", "\"\" for none, or the path of a PEM file", typePath},
	{"web_key", GroupWeb, "The key of web_cert", "\"\" for none, or the path of a PEM file", typePath},
	{"port_base", GroupWeb, "The first port given to sessions, in CICORIA_PORT", "0 for none, or a port from 1024", typeNumber},
	{"ports_per_session", GroupWeb, "How many ports each session has to itself", "1 or more", typeNumber},
	{"worktree_dir", GroupWorktrees, "Where worktrees go, as <worktree_dir>/<repository>/<session>", "\"\" for next to the repository, or a path", typePath},
	{"timeline.text", GroupHistory, "What the timeline keeps of what you send and agents answer", "\"none\", \"preview\" or \"full\"", "string none|preview|full"},
	{"timeline.keep_days", GroupHistory, "How many days of history are kept", "1 or more", typeNumber},
}

// Value returns the value of key in c as it would be written in the file,
// and false when there is no such key.
func (c Config) Value(key string) (string, bool) {
	v := reflect.ValueOf(c)
	for part := range strings.SplitSeq(key, ".") {
		f, ok := field(v, part)
		if !ok {
			return "", false
		}

		v = f
	}

	return format(v), true
}

// field returns the field of struct v whose toml tag is name.
func field(v reflect.Value, name string) (reflect.Value, bool) {
	if v.Kind() != reflect.Struct {
		return reflect.Value{}, false
	}

	for i := range v.NumField() {
		if v.Type().Field(i).Tag.Get("toml") == name {
			return v.Field(i), true
		}
	}

	return reflect.Value{}, false
}

// format writes a value as TOML does.
func format(v reflect.Value) string {
	switch v.Kind() {
	case reflect.String:
		return fmt.Sprintf("%q", v.String())
	case reflect.Slice:
		words := make([]string, v.Len())
		for i := range words {
			words[i] = format(v.Index(i))
		}

		return "[" + strings.Join(words, ", ") + "]"
	default:
		return fmt.Sprint(v.Interface())
	}
}
