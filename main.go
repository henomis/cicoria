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

// Command cicoria is a terminal workspace for supervising coding agents.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/henomis/cicoria/internal/acp"
	"github.com/henomis/cicoria/internal/app"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/mcp"
	"github.com/henomis/cicoria/internal/remote"
)

const usage = `cicoria — a terminal workspace for supervising coding agents

Usage:
  cicoria [flags] [directory]   open the workspace of a project (default: .)
  cicoria ls                    list the cicorias kept alive on this machine
  cicoria keep [-config PATH] [-stop-after DURATION] directory
                                hold cicoria for keep-alive (started by cicoria)
  cicoria server [-config PATH] [-log-format text|json]
                 [-log-level debug|info|warn|error] [directory]
                                run the workspace without a screen until it is
                                stopped with SIGTERM or ctrl+c; it logs to
                                stderr
  cicoria server connect [directory]
                                join stdin and stdout to the server running
                                there (run by the command of a [[remote]])
  cicoria acp -- command...     chat with an agent that speaks the Agent Client
                                Protocol (started by cicoria for an agent
                                with acp = true)
  cicoria hook [name]           report an agent hook event (used by agents)
  cicoria mcp -session ID -socket PATH
                                the MCP server through which an agent messages
                                other sessions (started by agents)

Flags:
`

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hook" {
		// A hook must never get in the agent's way: report what can be
		// reported and always succeed.
		name := ""
		if rest := os.Args[2:]; len(rest) > 0 {
			name = rest[0]
		}

		_ = ipc.Forward(name, os.Stdin)

		return
	}

	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := mcp.Serve(ctx, os.Args[2:], version())

		stop()

		if err != nil {
			fmt.Fprintln(os.Stderr, "cicoria:", err)
			os.Exit(1)
		}

		return
	}

	if len(os.Args) > 1 && os.Args[1] == "acp" {
		if err := acp.Serve(os.Args[2:], version()); err != nil {
			fmt.Fprintln(os.Stderr, "cicoria:", err)
			os.Exit(1)
		}

		return
	}

	if len(os.Args) > 1 && os.Args[1] == "ls" {
		listKept(os.Stdout, time.Now())
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "server" {
		do, args := serve, os.Args[2:]
		if len(args) > 0 && args[0] == "connect" {
			do, args = connect, args[1:]
		}

		if err := do(args); err != nil {
			fmt.Fprintln(os.Stderr, "cicoria:", err)
			os.Exit(1)
		}

		return
	}

	if len(os.Args) > 1 && os.Args[1] == "keep" {
		flags := flag.NewFlagSet("cicoria keep", flag.ExitOnError)
		configPath := flags.String("config", config.Path(), "path of the config file, passed on to cicoria")
		stopAfter := flags.Duration("stop-after", 0, "stop cicoria after that long with no terminal; 0 never")
		_ = flags.Parse(os.Args[2:])

		if flags.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "cicoria: keep needs one directory")
			os.Exit(1)
		}

		status, err := keep.Hold(flags.Arg(0), []string{"-config", *configPath, flags.Arg(0)}, *stopAfter)
		if err != nil {
			fmt.Fprintln(os.Stderr, "cicoria:", err)
		}

		os.Exit(status)
	}

	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "cicoria:", err)
		os.Exit(1)
	}
}

// workspaceDir is the directory named in args, "." when none, as the real
// path agents see, so that it matches what they report.
func workspaceDir(args []string) (string, error) {
	dir := "."

	switch len(args) {
	case 0:
	case 1:
		dir = args[0]
	default:
		return "", errors.New("too many arguments")
	}

	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}

	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}

	if st, statErr := os.Stat(dir); statErr != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}

	return dir, nil
}

// attachKeep is cicoria with keep-alive on: the terminal attaches to the
// workspace's holder, and cicoria's exit status becomes this one's.
func attachKeep(dir, configPath, stopAfter string) error {
	if os.Getenv("CICORIA_SESSION") != "" {
		return errors.New("keep-alive does not attach from inside a cicoria session")
	}

	args := []string{"-config", configPath, dir}
	if stopAfter != "" {
		args = append([]string{"-stop-after", stopAfter}, args...)
	}

	status, err := keep.Attach(dir, args)
	if err == nil {
		os.Exit(status)
	}

	return err
}

// listKept is "cicoria ls": one line for each cicoria kept alive.
func listKept(w io.Writer, now time.Time) {
	kept := keep.Kept()
	if len(kept) == 0 {
		_, _ = fmt.Fprintln(w, "No cicoria is kept alive.")
		return
	}

	const gap = 3 // spaces between the dir and the rest

	home, _ := os.UserHomeDir()
	tw := tabwriter.NewWriter(w, 0, 0, gap, ' ', 0)

	for _, in := range kept {
		dir := in.Dir
		if rest, ok := strings.CutPrefix(dir, home); home != "" && ok && (rest == "" || rest[0] == '/') {
			dir = "~" + rest
		}

		since := in.Since.Local()

		at := since.Format("15:04")
		if y, m, d := since.Date(); y != now.Year() || m != now.Month() || d != now.Day() {
			at = since.Format("2006-01-02")
		}

		switch {
		case !in.OK:
			_, _ = fmt.Fprintf(tw, "%s\tkept by another version of cicoria\n", dir)
		case in.Attached:
			_, _ = fmt.Fprintf(tw, "%s\tattached: %s on %s since %s\n", dir, in.TTY, in.From, at)
		default:
			_, _ = fmt.Fprintf(tw, "%s\tdetached since %s\n", dir, at)
		}
	}

	_ = tw.Flush()
}

// released is the version of a released binary, set when it is built.
var released string

// version returns the version cicoria was built from: the tag of a release,
// or what the Go toolchain recorded, a tag when installed with "go install"
// and a commit otherwise.
func version() string {
	if released != "" {
		return released
	}

	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}

	return "(unknown)"
}

// connect is "cicoria server connect": stdin and stdout joined to the server
// that runs on a directory.
func connect(args []string) error {
	dir, err := workspaceDir(args)
	if err != nil {
		return err
	}

	return remote.Connect(dir, os.Stdin, os.Stdout)
}

// The size of the screen the agents of a server draw on.
const (
	serverWidth  = 160
	serverHeight = 48
)

// serve is "cicoria server". Once it knows how to log, what fails is logged too.
func serve(args []string) error {
	flags := flag.NewFlagSet("cicoria server", flag.ExitOnError)
	configPath := flags.String("config", config.Path(), "path of the config file")
	format := flags.String("log-format", "text", "how the log is written: text or json")

	var level slog.Level

	flags.TextVar(&level, "log-level", slog.LevelInfo, "the least that is logged: debug, info, warn or error")
	_ = flags.Parse(args)

	options := &slog.HandlerOptions{Level: level}

	switch *format {
	case "text":
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, options)))
	case "json":
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, options)))
	default:
		return fmt.Errorf("-log-format is %q: it can be text or json", *format)
	}

	if err := runServer(*configPath, flags.Args()); err != nil {
		slog.Error("server failed", "err", err)
		os.Exit(1)
	}

	return nil
}

// runServer runs the workspace without a screen, in the foreground, until a
// signal stops it.
func runServer(configPath string, args []string) error {
	dir, err := workspaceDir(args)
	if err != nil {
		return err
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}

	cfg.Animations = false

	// The terminal it was started from going away stops it cleanly too,
	// unless nohup asked for that to be ignored.
	stopOn := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		stopOn = append(stopOn, syscall.SIGHUP)
	}

	ctx, stop := signal.NotifyContext(context.Background(), stopOn...)
	defer stop()

	// Writing to stderr when its reader is gone, as after a lost SSH link, must
	// not kill the server. Caught, not ignored: the agents would inherit that.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)

	m, err := app.New(cfg, dir, true, false, true)
	if err != nil {
		return err
	}

	// app.New holds the workspace's lock until m.Close.
	srv, err := remote.Listen(dir)
	if err != nil {
		return errors.Join(err, m.Close())
	}

	m.Serve(srv)

	p := tea.NewProgram(m, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(),
		tea.WithoutSignalHandler(), tea.WithWindowSize(serverWidth, serverHeight))

	go func() {
		<-ctx.Done()
		slog.Info("server stopping", "why", context.Cause(ctx))
		p.Quit()
	}()

	slog.Info("server started", "version", version(), "dir", dir, "sessions", m.Sessions(), "pid", os.Getpid())

	_, err = p.Run()
	if err = errors.Join(err, srv.Close(), m.Close()); err == nil {
		slog.Info("server stopped")
	}

	return err
}

// pushTitle and popTitle save the terminal's window and icon titles and
// put them back, as xterm defines them; a terminal without the stack
// ignores both.
const (
	pushTitle = "\x1b[22;0t"
	popTitle  = "\x1b[23;0t"
)

func run(args []string) error {
	flags := flag.NewFlagSet("cicoria", flag.ExitOnError)
	configPath := flags.String("config", config.Path(), "path of the config file")
	showVersion := flags.Bool("version", false, "print the version and exit")
	keepAlive := flags.Bool("keep", false, "keep cicoria running when its terminal goes away; wins over keep_alive")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), usage)
		flags.PrintDefaults()
	}
	_ = flags.Parse(args)

	if *showVersion {
		fmt.Println("cicoria", version())
		return nil
	}

	dir, err := workspaceDir(flags.Args())
	if err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	// Inside a holder, CICORIA_KEEP is set and this is the interface itself.
	// With keep-alive off, cicoria runs here as it always did.
	// -keep given, true or false, wins over keep_alive.
	keepOn := cfg.KeepAlive

	flags.Visit(func(f *flag.Flag) {
		if f.Name == "keep" {
			keepOn = *keepAlive
		}
	})

	if os.Getenv(keep.EnvSocket) == "" && keepOn {
		return attachKeep(dir, *configPath, cfg.KeepAliveStopAfter)
	}

	dark := lipgloss.HasDarkBackground(os.Stdin, os.Stdout)
	// One workspace after the other, for as long as the user asks for another.
	// A workspace picked from inside cicoria was asked about there, when
	// another cicoria has it open.
	// The title cicoria sets is taken back when it quits: the terminal's own
	// is saved here and restored, where the terminal keeps a stack of them.
	fmt.Print(pushTitle)
	defer fmt.Print(popTitle)

	for agreed := false; dir != ""; agreed = true {
		// Another workspace is a new start: it reads the settings again,
		// or keeps those it had when the file is wrong.
		var loadErr error

		if agreed {
			var again config.Config
			if again, loadErr = config.Load(*configPath); loadErr == nil {
				cfg = again
			}
		}

		m, newErr := app.New(cfg, dir, dark, agreed, false)
		if newErr != nil {
			return newErr
		}

		if loadErr != nil {
			m.Say("the settings were not read again: " + loadErr.Error())
		}

		p := tea.NewProgram(m)

		// Once per start, and only a released binary has a version to compare.
		if !agreed && released != "" && cfg.UpdateCheck {
			go announceRelease(p)
		}

		_, err = p.Run()
		if err = errors.Join(err, m.Close()); err != nil {
			return err
		}

		dir = m.Next()
	}

	return nil
}
