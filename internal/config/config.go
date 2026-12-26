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

// Package config loads the user's settings and builds the list of agents.
package config

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/henomis/cicoria/internal/agent"
)

// Config is the content of config.toml.
type Config struct {
	// Prefix is the key that starts an app command.
	Prefix string `toml:"prefix"`
	// DefaultAgent is the agent started when cicoria opens with no sessions.
	DefaultAgent string `toml:"default_agent"`
	// Notify enables the notice, delivered as NotifyVia says, of the events
	// of NotifyOn.
	Notify bool `toml:"notify"`
	// NotifyCommand, when set, is run on the events of NotifyOn, whether
	// Notify is on or off, with what happened in CICORIA_ environment
	// variables.
	NotifyCommand []string `toml:"notify_command"`
	// NotifyVia is how the notice of Notify is delivered: "desktop",
	// "terminal" (an escape sequence to cicoria's terminal) or "bell".
	NotifyVia string `toml:"notify_via"`
	// NotifyOn lists the events that Notify and NotifyCommand are for:
	// "needs-input", "failed" and "done".
	NotifyOn []string `toml:"notify_on"`
	// LeftPanel and RightPanel say whether cicoria opens with the panels on
	// that side shown: sessions and files on the left, changes and the queue
	// on the right.
	LeftPanel  bool `toml:"left_panel"`
	RightPanel bool `toml:"right_panel"`
	// Changes says what the changes of a session are when cicoria opens:
	// ChangesUncommitted or ChangesSession.
	Changes string `toml:"changes"`
	// IgnoredFiles says whether the files panel opens with the files git
	// ignores shown.
	IgnoredFiles bool `toml:"ignored_files"`
	// CloseOnExit closes a session when its agent's process ends. Without
	// it the session stays, to be restarted or closed by hand.
	CloseOnExit bool `toml:"close_on_exit"`
	// Animations enables the ASCII art that plays when cicoria opens and
	// quits and when a session is created or closed.
	Animations bool `toml:"animations"`
	// AgentMessages gives the agents cicoria's MCP server, through which
	// they send a message to another session, or ask it a question, when
	// told to.
	AgentMessages bool `toml:"agent_messages"`
	// Usage shows how full the context of a Claude Code session is, and
	// how much of its usage limits is used. It makes cicoria Claude Code's
	// status line in place of the user's own, which is not shown.
	Usage bool `toml:"usage"`
	// UpdateCheck asks GitHub, when a released cicoria starts, whether a
	// newer release is out, and says so on the status line.
	UpdateCheck bool `toml:"update_check"`
	// KeepAlive keeps cicoria, and so its agents, running when its terminal
	// goes away: "cicoria" in the same directory shows it again.
	KeepAlive bool `toml:"keep_alive"`
	// KeepAliveStopAfter stops cicoria, and so its agents, after that long
	// with no terminal attached, as in "30m"; "" never does.
	KeepAliveStopAfter string `toml:"keep_alive_stop_after"`
	// WebAddress is the address the web cockpit listens on, host and port.
	// Port 0 picks a free one.
	WebAddress string `toml:"web_address"`
	// WebCert and WebKey are the files of a certificate and its key. When
	// both are set, the web cockpit is served over HTTPS. Load expands a
	// leading ~.
	WebCert string `toml:"web_cert"`
	WebKey  string `toml:"web_key"`
	// PortBase is the first of the ports given to sessions, PortsPerSession
	// to each: a session has its own range, whose first port it is told in
	// CICORIA_PORT. A PortBase of 0 gives sessions no ports.
	PortBase        int `toml:"port_base"`
	PortsPerSession int `toml:"ports_per_session"`
	// Agents are command lines to offer as agents, by name. An entry named
	// "claude", "copilot", "codex" or "grok" changes how Claude Code,
	// Copilot CLI, Codex CLI or Grok CLI is started.
	Agents map[string]AgentConfig `toml:"agents"`
	// WorktreeDir is where the worktrees made for sessions go, each in a
	// directory named after its repository. "" puts them next to the
	// repository, in <repository>.worktrees. Load makes it absolute.
	WorktreeDir string `toml:"worktree_dir"`
	// Worktrees say what to do in a worktree made for a session, by the
	// repository it is made from.
	Worktrees []WorktreeConfig `toml:"worktree"`
	// Remotes are the servers whose sessions cicoria shows next to its own.
	Remotes []RemoteConfig `toml:"remote"`
	// Timeline is how the history of the workspace is kept.
	Timeline TimelineConfig `toml:"timeline"`
	// Health is what the load meter looks at.
	Health HealthConfig `toml:"health"`

	// Path is the file the settings were read from, and Set the keys it
	// sets, as "timeline.text" or "agents.aider".
	Path string          `toml:"-"`
	Set  map[string]bool `toml:"-"`
}

// HealthConfig is what the load meter and the health view look at.
type HealthConfig struct {
	// Meter shows the load meter under the files panel.
	Meter bool `toml:"meter"`
	// WarnAgents is how many agents working at once a new session is
	// warned of: 0 never warns.
	WarnAgents int `toml:"warn_agents"`
}

// TimelineConfig is how the history the timeline shows is kept.
type TimelineConfig struct {
	// Text is how much of what the user sends is kept: "none", "preview"
	// or "full".
	Text string `toml:"text"`
	// KeepDays is how many days of history are kept.
	KeepDays int `toml:"keep_days"`
}

// WorktreeConfig is what to do in the worktrees made from one repository.
type WorktreeConfig struct {
	// Repo is the main work tree of the repository. ~ stands for the home
	// directory.
	Repo string `toml:"repo"`
	// Setup is the command line run in each new worktree, as dependencies
	// are installed.
	Setup []string `toml:"setup"`
	// Teardown is the command line run in a worktree before it is removed,
	// as containers started there are stopped.
	Teardown []string `toml:"teardown"`
}

// RemoteConfig is one server cicoria connects to.
type RemoteConfig struct {
	// Name is what the server is called on screen.
	Name string `toml:"name"`
	// Address is where the server is, such as ssh://me@box/~/src. Load makes
	// Command from it.
	Address string `toml:"address"`
	// Command is the command line that joins its input and output to the
	// server: "cicoria server connect", through ssh or kubectl exec. The
	// settings have it or Address.
	Command []string `toml:"command"`
}

// What the changes panel can show.
const (
	// ChangesUncommitted is what is not committed.
	ChangesUncommitted = "uncommitted"
	// ChangesSession is everything since the session started, committed
	// or not.
	ChangesSession = "session"
)

// How the notice of notify comes, as notify_via says.
const (
	NotifyDesktop  = "desktop"
	NotifyTerminal = "terminal"
	NotifyBell     = "bell"
)

// The events notify_on can list, as CICORIA_EVENT names them.
const (
	EventNeedsInput = "needs-input"
	EventFailed     = "failed"
	EventDone       = "done"
)

// AgentConfig describes one agent.
type AgentConfig struct {
	Command []string `toml:"command"`
	// ACP says the agent speaks the Agent Client Protocol, and cicoria draws
	// the chat with it. An agent cicoria knows by name cannot have it.
	ACP bool `toml:"acp"`
}

// Defaults of the numbers in the settings.
const (
	defaultPortBase        = 20000
	defaultPortsPerSession = 10
	defaultKeepDays        = 30
	defaultWarnAgents      = 4
)

// Default returns the settings used when there is no config file.
func Default() Config {
	return Config{
		Prefix:          "ctrl+a",
		DefaultAgent:    agent.NameClaude,
		Notify:          true,
		NotifyVia:       NotifyDesktop,
		NotifyOn:        []string{EventNeedsInput},
		LeftPanel:       true,
		RightPanel:      true,
		Changes:         ChangesUncommitted,
		IgnoredFiles:    true,
		CloseOnExit:     true,
		Animations:      true,
		AgentMessages:   true,
		Usage:           true,
		UpdateCheck:     true,
		WebAddress:      "0.0.0.0:0",
		PortBase:        defaultPortBase,
		PortsPerSession: defaultPortsPerSession,
		Timeline:        TimelineConfig{Text: "preview", KeepDays: defaultKeepDays},
		Health:          HealthConfig{Meter: true, WarnAgents: defaultWarnAgents},
	}
}

// Path returns where the config file is looked for: under $XDG_CONFIG_HOME
// or ~/.config, on every system.
func Path() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}

		dir = filepath.Join(home, ".config")
	}

	path := filepath.Join(dir, "cicoria", "config.toml")

	// It used to be looked for where the system keeps settings, which on
	// macOS is another place: a file left there is still read.
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if userDir, dirErr := os.UserConfigDir(); dirErr == nil {
			old := filepath.Join(userDir, "cicoria", "config.toml")
			if _, err = os.Stat(old); err == nil {
				return old
			}
		}
	}

	return path
}

// Load reads the config file at path. A missing file gives the defaults.
func Load(path string) (Config, error) {
	cfg := Default()
	cfg.Path, cfg.Set = path, map[string]bool{}

	if path == "" {
		return cfg, nil
	}

	md, err := toml.DecodeFile(path, &cfg)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}

	if err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}

	if u := md.Undecoded(); len(u) > 0 {
		return cfg, fmt.Errorf("%s: unknown setting %q", path, u[0].String())
	}

	for _, k := range md.Keys() {
		cfg.Set[k.String()] = true
	}

	if !slices.ContainsFunc(cfg.Adapters(), func(a agent.Adapter) bool { return a.Name() == cfg.DefaultAgent }) {
		return cfg, fmt.Errorf("%s: default_agent is %q: it is claude, copilot, codex, shell or an agent under [agents]",
			path, cfg.DefaultAgent)
	}

	if cfg.Changes != ChangesUncommitted && cfg.Changes != ChangesSession {
		return cfg, fmt.Errorf("%s: changes is %q: it can be %q or %q", path, cfg.Changes, ChangesUncommitted, ChangesSession)
	}

	if err = checkKeep(path, &cfg); err != nil {
		return cfg, err
	}

	if err = checkNotify(path, &cfg); err != nil {
		return cfg, err
	}

	if err = checkWeb(path, &cfg); err != nil {
		return cfg, err
	}

	if t := cfg.Timeline.Text; t != "none" && t != "preview" && t != "full" {
		return cfg, fmt.Errorf("%s: timeline text is %q: it can be \"none\", \"preview\" or \"full\"", path, t)
	}

	if cfg.Timeline.KeepDays < 1 {
		return cfg, fmt.Errorf("%s: timeline keep_days is %d: it is at least 1", path, cfg.Timeline.KeepDays)
	}

	if cfg.Health.WarnAgents < 0 {
		return cfg, fmt.Errorf("%s: health warn_agents is %d: it is 0 or more", path, cfg.Health.WarnAgents)
	}

	if err = errors.Join(checkAgents(path, &cfg), checkRemotes(path, &cfg)); err != nil {
		return cfg, err
	}

	if cfg.PortsPerSession < 1 {
		return cfg, fmt.Errorf("%s: ports_per_session is %d: it is at least 1", path, cfg.PortsPerSession)
	}

	if cfg.PortBase != 0 && (cfg.PortBase < 1024 || cfg.PortBase+cfg.PortsPerSession-1 > 65535) {
		return cfg, fmt.Errorf("%s: port_base is %d: it is 0, or a port from 1024 that leaves room for ports_per_session",
			path, cfg.PortBase)
	}

	if cfg.WorktreeDir != "" {
		cfg.WorktreeDir = expandHome(cfg.WorktreeDir)
		if !filepath.IsAbs(cfg.WorktreeDir) {
			return cfg, fmt.Errorf("%s: worktree_dir is %q: it is an absolute path, or one that starts with ~",
				path, cfg.WorktreeDir)
		}

		cfg.WorktreeDir = filepath.Clean(cfg.WorktreeDir)
	}

	for _, w := range cfg.Worktrees {
		if w.Repo == "" {
			return cfg, fmt.Errorf("%s: a worktree has no repo", path)
		}

		if len(w.Setup) == 0 && len(w.Teardown) == 0 {
			return cfg, fmt.Errorf("%s: the worktree of %q has no setup and no teardown", path, w.Repo)
		}
	}

	return cfg, nil
}

// Worktree returns what to do in the worktrees of the repository whose
// main work tree is main: nothing when the settings do not name it.
func (c Config) Worktree(main string) WorktreeConfig {
	for _, w := range c.Worktrees {
		if samePath(expandHome(w.Repo), main) {
			return w
		}
	}

	return WorktreeConfig{}
}

// checkAgents checks the entries under [agents].
func checkAgents(path string, cfg *Config) error {
	for name, a := range cfg.Agents {
		if a.ACP && BuiltIn(name) {
			return fmt.Errorf("%s: agent %q is built in and cannot have acp = true: give yours another name", path, name)
		}

		if len(a.Command) == 0 {
			return fmt.Errorf("%s: agent %q has no command", path, name)
		}
	}

	return nil
}

// checkRemotes checks the [[remote]] entries, and makes a command of each address.
func checkRemotes(path string, cfg *Config) error {
	seen := map[string]bool{}

	for i := range cfg.Remotes {
		r := &cfg.Remotes[i]

		switch {
		case r.Name == "":
			return fmt.Errorf("%s: a remote has no name", path)
		case r.Address != "" && r.Command != nil:
			return fmt.Errorf("%s: remote %q has an address and a command: it takes one of them", path, r.Name)
		case r.Address == "" && (len(r.Command) == 0 || r.Command[0] == ""):
			return fmt.Errorf("%s: remote %q has no address and no command: it takes one of them", path, r.Name)
		case seen[r.Name]:
			return fmt.Errorf("%s: two remotes are named %q", path, r.Name)
		}

		seen[r.Name] = true

		if r.Address == "" {
			continue
		}

		argv, err := addressCommand(r.Address)
		if err != nil {
			return fmt.Errorf("%s: the address of remote %q: %w", path, r.Name, err)
		}

		r.Command = argv
	}

	return nil
}

// checkKeep checks keep_alive_stop_after, a duration or "" for never.
func checkKeep(path string, cfg *Config) error {
	if d := cfg.KeepAliveStopAfter; d != "" {
		if v, err := time.ParseDuration(d); err != nil || v <= 0 {
			return fmt.Errorf("%s: keep_alive_stop_after is %q: it is a duration such as \"30m\", or \"\" for never", path, d)
		}
	}

	return nil
}

// checkNotify checks notify_via and notify_on.
func checkNotify(path string, cfg *Config) error {
	if v := cfg.NotifyVia; v != NotifyDesktop && v != NotifyTerminal && v != NotifyBell {
		return fmt.Errorf("%s: notify_via is %q: it can be %q, %q or %q", path, v, NotifyDesktop, NotifyTerminal, NotifyBell)
	}

	for _, e := range cfg.NotifyOn {
		if e != EventNeedsInput && e != EventFailed && e != EventDone {
			return fmt.Errorf("%s: notify_on holds %q: it can hold %q, %q and %q",
				path, e, EventNeedsInput, EventFailed, EventDone)
		}
	}

	return nil
}

// checkWeb checks the settings of the web cockpit, and expands a leading ~
// in the paths of its certificate and key.
func checkWeb(path string, cfg *Config) error {
	_, port, err := net.SplitHostPort(cfg.WebAddress)
	if err != nil {
		return fmt.Errorf("%s: web_address is %q: it is a host and a port, like %q",
			path, cfg.WebAddress, "0.0.0.0:7777")
	}

	if n, nErr := strconv.Atoi(port); nErr != nil || n < 0 || n > 65535 {
		return fmt.Errorf("%s: web_address is %q: the port is a number up to 65535", path, cfg.WebAddress)
	}

	cfg.WebCert, cfg.WebKey = expandHome(cfg.WebCert), expandHome(cfg.WebKey)
	if (cfg.WebCert == "") != (cfg.WebKey == "") {
		return fmt.Errorf("%s: web_cert and web_key go together: set both, or neither", path)
	}

	if cfg.WebCert != "" {
		if _, tlsErr := tls.LoadX509KeyPair(cfg.WebCert, cfg.WebKey); tlsErr != nil {
			return fmt.Errorf("%s: web_cert and web_key: %w", path, tlsErr)
		}
	}

	return nil
}

// expandHome replaces a leading ~ with the home directory.
func expandHome(path string) string {
	rest, ok := strings.CutPrefix(path, "~")
	if !ok || rest != "" && rest[0] != '/' {
		return path
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}

	return filepath.Join(home, rest)
}

// samePath reports whether a and b name one directory, through symbolic
// links too.
func samePath(a, b string) bool {
	resolve := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}

		return filepath.Clean(p)
	}

	return resolve(a) == resolve(b)
}

// Shell is the name of the plain shell, which is always offered.
const Shell = "shell"

// BuiltIn reports whether name is that of an agent offered without settings.
func BuiltIn(name string) bool {
	switch name {
	case agent.NameClaude, agent.NameCopilot, agent.NameCodex, agent.NameGrok, Shell:
		return true
	}

	return false
}

// Adapters returns the agents to offer: Claude Code, Copilot CLI, Codex CLI
// and Grok CLI first, then the configured ones by name, then a plain shell.
func (c Config) Adapters() []agent.Adapter {
	// A nil command line is the agent's own.
	adapters := []agent.Adapter{
		agent.NewClaude(c.Agents[agent.NameClaude].Command),
		agent.NewCopilot(c.Agents[agent.NameCopilot].Command),
		agent.NewCodex(c.Agents[agent.NameCodex].Command),
		agent.NewGrok(c.Agents[agent.NameGrok].Command),
	}

	names := make([]string, 0, len(c.Agents))
	for name := range c.Agents {
		if !BuiltIn(name) {
			names = append(names, name)
		}
	}

	slices.Sort(names)

	for _, name := range names {
		if c.Agents[name].ACP {
			adapters = append(adapters, agent.NewACP(name, c.Agents[name].Command))
		} else {
			adapters = append(adapters, agent.NewGeneric(name, c.Agents[name].Command))
		}
	}

	shell := []string{os.Getenv("SHELL")}
	if a, ok := c.Agents[Shell]; ok {
		shell = a.Command
	} else if shell[0] == "" {
		shell[0] = "sh"
	}

	return append(adapters, agent.NewGeneric(Shell, shell))
}
