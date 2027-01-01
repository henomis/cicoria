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
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/keep"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// command is something the user can ask for, by prefix key or by name.
type command struct {
	// key is empty for the commands only the palette offers.
	key  string
	name string
	run  func(m *Model) tea.Cmd
	// keepsView is true for the commands that run over the full-screen
	// view: those that open on top of it, and those that reply, ask or show
	// something in its place there, which leave it when they go elsewhere.
	keepsView bool
}

// commands lists what the prefix key and the command palette offer.
var commands []command

func init() {
	commands = []command{
		{"c", "New session", (*Model).askNewSession, false},
		{"C", "Fork session: a new one that goes on from a copy of its conversation", (*Model).askFork, false},
		{"n", "Next session", func(m *Model) tea.Cmd { return m.switchTo(m.active + 1) }, false},
		{"p", "Previous session", func(m *Model) tea.Cmd { return m.switchTo(m.active - 1) }, false},
		{"a", "Go to the next session that needs input", (*Model).nextAttention, true},
		{",", "Rename session", (*Model).askRename, true},
		{"", "Describe session: write what it is about", (*Model).askDescribe, true},
		{"", "Put session in a group", (*Model).askGroup, true},
		{"r", "Restart session: its agent stops first, when it runs", (*Model).restart, true},
		{"x", "Close session", (*Model).askClose, true},
		{"-", "Split: show another session below, or close the split", (*Model).askSplit, false},
		{keyTab, "Go to the other pane of the split", (*Model).focusOther, false},
		{"w", "Open another workspace…", (*Model).askWorkspace, false},
		{"o", "Worktrees: open a session in one, or remove it…", (*Model).askWorktrees, false},
		{"0", "Board: the backlog, and every session by what it needs", (*Model).openBoard, false},
		{"e", "Timeline: what happened, and what you did", (*Model).openTimeline, false},
		{"i", "Stats: how your work went, over days", (*Model).openStats, false},
		{"y", "Health: what is behind the load meter", (*Model).openHealth, false},
		{">", "Quote: select text on the agent's screen and send it back with a message", (*Model).startQuote, false},
		{"z", "Hold: pause queues, notifications and the web cockpit", (*Model).startHold, false},
		{"N", "Turn notifications off or on", (*Model).toggleNotify, true},
		{"S", "Settings: what is set, and what can be", (*Model).openSettings, false},
		{"v", "Web cockpit: share sessions with a phone or a browser…", (*Model).askWeb, false},
		{"s", "Focus sessions", func(m *Model) tea.Cmd { return m.setFocus(focusSessions) }, false},
		{"f", "Focus files", func(m *Model) tea.Cmd { return m.setFocus(focusFiles) }, false},
		{"g", "Focus changes", func(m *Model) tea.Cmd { return m.setFocus(focusChanges) }, false},
		{"l", "Focus commits", func(m *Model) tea.Cmd { return m.setFocus(focusCommits) }, false},
		{"m", "Queue a message for the agent", (*Model).askQueue, true},
		{"V", "Dictate: speak to the agent, read the text, then send it", (*Model).dictate, true},
		{"k", "Send a message to another session, or ask it", (*Model).askSession, false},
		{"u", "Focus queue", func(m *Model) tea.Cmd { return m.setFocus(focusQueue) }, false},
		{"d", "Review changes", (*Model).review, true},
		{"t", "Send review notes to the agent", (*Model).askSendNotes, true},
		{"h", "Review from here: count changes from the last commit", (*Model).rebase, false},
		{"/", "Find a file by name…", (*Model).askFile, true},
		{"!", "Run a command in the session's directory…", (*Model).askRun, true},
		{".", "Show the output of the last command run", (*Model).openOutput, true},
		{"b", "Show or hide side panels", (*Model).togglePanels, false},
		{"[", "Show or hide the left panels", func(m *Model) tea.Cmd { return m.toggleSide(&m.hideLeft) }, false},
		{"]", "Show or hide the right panels", func(m *Model) tea.Cmd { return m.toggleSide(&m.hideRight) }, false},
		{keySpace, "Command palette", (*Model).askCommand, true},
		{"?", "Help", func(m *Model) tea.Cmd { m.helpFrom, m.mode, m.helpTop = m.mode, modeHelp, 0; return nil }, true},
		{"q", "Quit", (*Model).askQuit, true},
	}

	// Only a cicoria held for keep-alive has a terminal to let go of.
	if os.Getenv(keep.EnvSocket) != "" {
		commands = append(commands, command{
			"D", "Detach: give the terminal back, and leave cicoria and its agents running", (*Model).detach, true,
		})
	}
}

// detach asks the keep-alive holder to let the terminal go; cicoria and its
// agents go on.
func (m *Model) detach() tea.Cmd {
	if err := keep.Detach(os.Getenv(keep.EnvSocket)); err != nil {
		m.say("cannot detach: " + err.Error())
	}

	return nil
}

// runPrefix runs the command bound to a key pressed after the prefix.
func (m *Model) runPrefix(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()
	if key == m.cfg.Prefix {
		// The agent that gets the key is shown, whatever the prefix is.
		return m.runCommand(false, func(m *Model) tea.Cmd { m.send(k); return nil })
	}

	if key == " " {
		key = keySpace
	}

	if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
		if i := int(key[0] - '1'); i < len(m.sessions) {
			return m.runCommand(false, func(m *Model) tea.Cmd { return m.switchTo(i) })
		}

		return nil
	}

	for _, c := range commands {
		if c.key != "" && c.key == key {
			return m.runCommand(c.keepsView, c.run)
		}
	}

	m.say(fmt.Sprintf("%s %s is not a command (%s ? for help)", m.cfg.Prefix, key, m.cfg.Prefix))

	return nil
}

// runCommand runs a command from the prefix or the palette. Over the
// full-screen view it is for the session on screen, and the view stays when
// the command keeps it; otherwise the workspace comes back first.
func (m *Model) runCommand(keepsView bool, run func(m *Model) tea.Cmd) tea.Cmd {
	m.commandFrom = m.mode
	defer func() { m.commandFrom = modeWorkspace }()
	// From the board and the timeline, every command is one of the
	// workspace.
	if m.mode == modeTimeline {
		m.closeTimeline()
	}

	if m.mode == modeStats {
		m.closeStats()
	}

	if m.mode == modeHealth {
		m.closeHealth()
	}

	if m.mode == modeSettings {
		m.mode = m.settings.back
	}

	if m.mode == modeBoard {
		m.closeBoard()
	}

	if m.mode == modeView {
		// The cursor of the sessions panel is not on screen.
		m.sessionCursor = m.rowOf(m.active)
		if !keepsView {
			m.closeView()
		}
	}

	return run(m)
}

// closeView goes back from the full-screen view to the workspace.
func (m *Model) closeView() {
	m.mode, m.view.back = modeWorkspace, modeWorkspace
	m.seen()
}

// switchTo puts session i on screen, wrapping around the list. The side
// panels follow it to its project. With the agent pane split, it takes the
// pane that has the keys, and the keys go to the other pane when it is there.
func (m *Model) switchTo(i int) tea.Cmd {
	if len(m.sessions) == 0 {
		return nil
	}

	i = (i + len(m.sessions)) % len(m.sessions)
	if s := m.other(); s != nil && s == m.sessions[i] {
		return m.focusOther()
	}

	was := m.current()

	m.active = i
	if m.splitWith() == nil {
		m.split, m.below = "", false
	}

	m.recordSwitch(was)

	return m.shownNow()
}

// shownNow follows a change of the session that has the keys.
func (m *Model) shownNow() tea.Cmd {
	// A session put on screen is not hidden in a closed group.
	if s := m.current(); s != nil {
		delete(m.closed, s.Group)
	}

	m.sessionCursor = m.rowOf(m.active)
	m.focus = focusAgent
	// The commits are those of the session on screen.
	m.commit, m.log, m.logCursor, m.logTop = "", nil, 0, 0
	// A session that came on screen takes the size of its pane.
	m.resize()
	m.seen()
	m.save()

	return m.showProject()
}

// split is the choice of a session to show in the other pane.
type split struct{ id string }

// askSplit asks which session to show below the one on screen, or goes back
// to one pane.
func (m *Model) askSplit() tea.Cmd {
	if m.splitWith() != nil {
		m.split, m.below = "", false
		m.resize()

		return nil
	}

	var items []ui.Item

	for i, s := range m.sessions {
		if i != m.active {
			items = append(items, ui.Item{Label: s.Name, Hint: s.Adapter.Name(), Value: split{s.ID}})
		}
	}

	if len(items) == 0 {
		m.say("there is no other session")
		return nil
	}

	m.openPalette("show below › ", items)

	return nil
}

// openSplit shows a session below the one on screen.
func (m *Model) openSplit(id string) tea.Cmd {
	m.split, m.below = id, false
	if m.other() == nil {
		m.split = ""
		m.say("the terminal is too short for two sessions")

		return nil
	}

	m.resize()
	m.seen()

	return nil
}

// focusOther gives the keys to the session in the other pane. The panes stay
// where they are.
func (m *Model) focusOther() tea.Cmd {
	s, was := m.other(), m.current()
	if s == nil {
		m.say(fmt.Sprintf("one session on screen — %s - shows another below", m.cfg.Prefix))
		return nil
	}

	_, m.active = m.byID(s.ID)
	m.split, m.below = was.ID, !m.below
	m.recordSwitch(was)

	return m.shownNow()
}

// showProject points the side panels at the project of the session on
// screen, emptying them until it has been read when it is another one.
func (m *Model) showProject() tea.Cmd {
	if m.project() != m.shown {
		m.shown = m.project()
		m.files, m.filesMore, m.changes, m.repo, m.loading = nil, false, nil, false, true
		m.branch = ""
		m.changeCursor, m.changeTop = 0, 0
	}

	return m.refresh()
}

func (m *Model) nextAttention() tea.Cmd {
	for step := 1; step <= len(m.sessions); step++ {
		i := (m.active + step) % len(m.sessions)
		if m.sessions[i].Status == agent.NeedsInput {
			if m.mode == modeView {
				m.closeView()
			}

			return m.switchTo(i)
		}
	}

	m.say("no session needs input")

	return nil
}

func (m *Model) setFocus(f focus) tea.Cmd {
	// A panel that is asked for comes back, with its side.
	hide, shown := &m.hideLeft, func() bool { return m.layout().left }
	if f == focusChanges || f == focusCommits || f == focusQueue {
		hide, shown = &m.hideRight, func() bool { return m.layout().right }
	}

	if !shown() {
		before := *hide
		*hide = false

		m.resize()

		if !shown() {
			// Asking for it took the room of the other side: leave things
			// as they were.
			*hide = before

			m.resize()
			m.say("the terminal is too narrow for the side panels")

			return nil
		}
	}

	if s := m.current(); f == focusQueue && (s == nil || len(s.Queue) == 0) {
		m.say(fmt.Sprintf("the queue is empty — %s m adds a message", m.cfg.Prefix))
		return nil
	}

	if s := m.current(); f == focusCommits && !m.showsLog() {
		switch {
		case s == nil:
			m.say(errNoSession.Error())
		case s.Base == "" || !m.repo:
			m.say("this session has no commit to count its changes from")
		default:
			m.say("no commits since " + s.Name + " started")
		}

		return nil
	}

	m.focus = f
	if f == focusSessions {
		m.sessionCursor = m.rowOf(m.active)
	}

	return nil
}

// notifies reports whether the settings ask for any notification.
func (m *Model) notifies() bool {
	return (m.cfg.Notify || len(m.cfg.NotifyCommand) > 0) && len(m.cfg.NotifyOn) > 0
}

func (m *Model) toggleNotify() tea.Cmd {
	if !m.notifies() {
		m.say("no notifications are set up: see notify, notify_on and notify_command in the settings (" +
			m.cfg.Prefix + " S)")

		return nil
	}

	m.muted = !m.muted
	m.say(map[bool]string{true: "notifications off", false: "notifications on"}[m.muted])

	return nil
}

func (m *Model) togglePanels() tea.Cmd {
	// With only one side on screen, both go.
	hide := !m.hideLeft || !m.hideRight
	m.hideLeft, m.hideRight = hide, hide
	m.focus = focusAgent
	m.resize()

	return nil
}

// toggleSide shows or hides the panels of one side.
func (m *Model) toggleSide(hide *bool) tea.Cmd {
	*hide = !*hide
	m.focus = focusAgent
	m.resize()

	return nil
}

// newSession creates a session of the given name for an agent working in
// dir and puts it on screen. With worktree, the session works in a git
// worktree of its own instead, made for it from the commit dir is on. With a
// card of the backlog, the session is the one it becomes: its agent gets the
// card's prompt first, and the card leaves the backlog.
func (m *Model) newSession(a agent.Adapter, name, dir string, worktree bool, card *session.Card) tea.Cmd {
	made, problem := "", ""

	var setup *session.Session

	if worktree {
		src := dir
		main, _ := git.Main(src)

		var err error
		if made, dir, err = addWorktree(m.cfg.WorktreeDir, name, dir); err != nil {
			m.say(err.Error())
			return nil
		}
		// The session starts without a file that could not be copied.
		if err = copyIncluded(src, made); err != nil {
			problem = err.Error()
		}

		setup = m.setupSession(name, main, made)
	}
	// One session to a directory is how the panels tell whose work is whose.
	// A shell does no work of its own.
	for _, other := range m.sessions {
		if isShell(a) || isShell(other.Adapter) {
			continue
		}

		if filepath.Clean(other.Dir) == filepath.Clean(dir) {
			m.say(other.Name + " already works in this directory: their changes will be mixed")
			break
		}
	}

	if problem != "" {
		m.say(problem)
	}

	s := session.New(session.NewID(), name, dir, a)
	s.ForkFrom, m.forkFrom = m.forkFrom, ""
	s.Group, m.newGroup = m.newGroup, ""
	s.Worktree = made
	s.Port = m.freePorts()
	s.Base, _ = git.Head(dir)
	s.Uncommitted = m.cfg.Changes != config.ChangesSession
	m.record(s, session.Event{K: session.KindSessionOpen, V: name, Src: session.FromTUI})

	if made != "" {
		m.record(s, session.Event{K: session.KindWorktreeAdd, V: made, Src: session.FromTUI})
	}

	if card != nil {
		// It goes out once the agent says it is ready for it.
		m.recordText(s, session.Event{K: session.KindCardStart, V: card.Title, Src: session.FromTUI}, card.Prompt)
		s.Enqueue(session.Message{Text: card.Prompt, From: fromCard})
		s.Description = card.Description()
		m.dropCard(card.ID)
	}

	m.place(s)
	cmds := []tea.Cmd{m.start(s)}
	// The agent does not wait for the setup: both are in sight.
	if setup != nil {
		// The setup has the agent's ports, to write the port where the
		// project reads it, and its group, to stay next to it.
		setup.Port, setup.Group = s.Port, s.Group
		m.place(setup)
		cmds = append(cmds, m.start(setup))
	}

	i := slices.Index(m.sessions, s)
	// The session list grew, which can change the size of the panes.
	m.resize()
	cmds = append(cmds, m.switchTo(i))
	// A card started from the board leaves the board on screen, with the
	// cursor on its session.
	if m.mode == modeBoard {
		m.boardCursorOn(s)
		m.say("started " + s.Name)

		return tea.Batch(cmds...)
	}

	m.play(ui.Liftoff, "launching "+s.Name, nil)

	return tea.Batch(cmds...)
}

// setupScript runs the command line it is given and, when it fails, leaves
// a shell where it ran, so that what went wrong can be read and fixed.
const setupScript = `"$@" || { ` +
	`printf '\ncicoria: the setup failed with status %s; this shell is in the worktree\n' "$?"; ` +
	`exec "${SHELL:-sh}"; }`

// setupSession returns a shell session, named after the session given the
// worktree at top, that runs there the setup the settings give for the
// worktrees of the repository whose main work tree is main. It is nil when
// they give none.
func (m *Model) setupSession(name, main, top string) *session.Session {
	argv := m.cfg.Worktree(main).Setup
	if argv == nil {
		return nil
	}

	a := agent.NewGeneric(config.Shell, append([]string{"sh", "-c", setupScript, "setup"}, argv...))
	s := session.New(session.NewID(), name+"-setup", top, a)
	s.Setup = true

	return s
}

// askDir asks where a new session for an agent should work, offering the
// project on screen, or the directory a card of the backlog was written for.
func (m *Model) askDir(a agent.Adapter, card *session.Card) tea.Cmd {
	if n := m.workingNow() + 1; m.cfg.Health.WarnAgents > 0 && n >= m.cfg.Health.WarnAgents && !isShell(a) {
		m.confirm = &confirm{
			question: fmt.Sprintf("%d agents would work at once: output drops from here. start anyway?", n),
			yes:      func() tea.Cmd { return m.askDirNow(a, card) },
			yesFirst: true,
		}

		return nil
	}

	return m.askDirNow(a, card)
}

// askDirNow is askDir without the warning.
func (m *Model) askDirNow(a agent.Adapter, card *session.Card) tea.Cmd {
	base := m.project()
	p := &prompt{
		input:    ui.Input{Prompt: a.Name() + " in directory: "},
		complete: func(text string) (string, []string) { return completeDir(base, text) },
	}
	p.input.Set(tilde(base))

	if card != nil && card.Dir != "" {
		p.input.Set(tilde(card.Dir))
	}

	p.done = func(text string) tea.Cmd {
		dir, err := resolveDir(base, text)
		if errors.Is(err, fs.ErrNotExist) {
			const ask = " does not exist: create it?"
			// A long path loses its start, so that the question still fits.
			path := tilde(dir)
			if room := m.width - len(" "+ask+" [y/N]"); ansi.StringWidth(path) > room && room > 1 {
				path = ansi.TruncateLeft(path, ansi.StringWidth(path)-room+1, "…")
			}

			m.confirm = &confirm{
				question: path + ask,
				yes:      func() tea.Cmd { return m.createDir(a, dir, card) },
			}

			return nil
		}

		if err != nil {
			m.say(err.Error())
			return nil
		}

		return m.askWorktree(a, dir, card)
	}
	m.prompt = p

	return nil
}

// createDir makes the directory the user agreed to create and goes on with
// the new session in it.
func (m *Model) createDir(a agent.Adapter, dir string, card *session.Card) tea.Cmd {
	//nolint:gosec // a directory of the user, as mkdir makes them
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		dir, err = resolveDir(dir, dir)
	}

	if err != nil {
		m.say(err.Error())
		return nil
	}

	return m.askWorktree(a, dir, card)
}

// askWorktree offers a new session a git worktree of its own when another
// session works in the work tree of dir, where their changes would be mixed.
// A shell is not offered one: it is there to look at the work of the others.
// The session of a card of the backlog is always offered one, which enter
// takes: a card is work of its own.
func (m *Model) askWorktree(a agent.Adapter, dir string, card *session.Card) tea.Cmd {
	other := m.sharing(dir)
	// A worktree starts from a commit.
	if _, ok := git.Head(dir); other == nil && card == nil || !ok || isShell(a) {
		return m.askName(a, dir, false, card)
	}

	question := "give this session a worktree of its own?"
	if other != nil {
		question = other.Name + " already works in this repository: " + question
	}

	m.confirm = &confirm{
		question: question,
		yes:      func() tea.Cmd { return m.askName(a, dir, true, card) },
		no:       func() tea.Cmd { return m.askName(a, dir, false, card) },
		yesFirst: card != nil,
	}

	return nil
}

// isShell tells the plain shell from an agent: it is a way to run a command
// without leaving cicoria, and not a session that changes the project.
func isShell(a agent.Adapter) bool {
	return a.Name() == config.Shell
}

// isACP tells an agent whose chat cicoria draws itself.
func isACP(a agent.Adapter) bool {
	_, ok := a.(*agent.ACP)
	return ok
}

// sharing returns a session that works in the git work tree of dir, if any.
// A shell is not one.
func (m *Model) sharing(dir string) *session.Session {
	root, ok := git.Root(dir)
	if !ok {
		return nil
	}

	for _, s := range m.sessions {
		if isShell(s.Adapter) {
			continue
		}

		if r, isRepo := git.Root(s.Dir); isRepo && r == root {
			return s
		}
	}

	return nil
}

var notSlug = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// slug turns the name of a session into one for a directory and a branch.
func slug(name string) string {
	return notSlug.ReplaceAllString(name, "-")
}

// worktreeOf returns where the worktree of a session of that name goes:
// in base, in a directory named after the main work tree of its repository,
// or next to that work tree when base is "".
func worktreeOf(base, main, name string) string {
	if base != "" {
		return filepath.Join(base, filepath.Base(main), slug(name))
	}

	return filepath.Join(main+".worktrees", slug(name))
}

// worktreeFree reports whether a session of that name can have a worktree
// in the repository of dir: one that was made before may still be there.
func worktreeFree(base, name, dir string) bool {
	main, ok := git.Main(dir)
	if !ok {
		return true
	}

	_, err := os.Stat(worktreeOf(base, main, name))

	return err != nil
}

// addWorktree makes a git worktree named after a session, where worktreeOf
// puts it, on the commit dir is on and on no branch. It returns the top of
// the worktree and the directory in it that stands for dir.
func addWorktree(base, name, dir string) (top, in string, err error) {
	root, ok := git.Root(dir)

	main, isMain := git.Main(dir)
	if !ok || !isMain {
		return "", "", errors.New("not a git repository")
	}

	top = worktreeOf(base, main, name)
	if _, err = os.Stat(top); err == nil {
		return "", "", fmt.Errorf("a worktree named %s already exists", slug(name))
	}

	if err = git.AddWorktree(dir, top); err != nil {
		return "", "", err
	}
	// A directory git does not know of is not in the worktree.
	in = top
	if rel, relErr := filepath.Rel(root, dir); relErr == nil {
		if st, statErr := os.Stat(filepath.Join(top, rel)); statErr == nil && st.IsDir() {
			in = filepath.Join(top, rel)
		}
	}

	return top, in, nil
}

// copyIncluded copies into the worktree at top the files git ignores that
// the work tree of dir names in its include file, such as .env: git does not
// put them in a worktree. They are copies, so the agent changes none of the
// originals. It goes on past a file it cannot copy, and names the first.
func copyIncluded(dir, top string) error {
	root, ok := git.Root(dir)
	if !ok {
		return nil
	}

	files, err := git.Included(root)
	if err != nil {
		return err
	}

	var first error
	for _, f := range files {
		if err = copyFile(filepath.Join(root, f), filepath.Join(top, f)); err != nil && first == nil {
			first = fmt.Errorf("could not copy %s into the worktree: %w", f, err)
		}
	}

	return first
}

// copyFile copies the file at src to dst, with its permissions, making the
// directories it goes in. A symbolic link is copied as one.
func copyFile(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}

	//nolint:gosec // a directory of the worktree, as git makes them
	if err = os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}

	if st.Mode()&os.ModeSymlink != 0 {
		target, linkErr := os.Readlink(src)
		if linkErr != nil {
			return linkErr
		}

		return os.Symlink(target, dst)
	}

	if !st.Mode().IsRegular() {
		return nil
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}

	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
	if err != nil {
		return err
	}

	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}

	return out.Close()
}

// askRemoveWorktree checks, once the agent of a closed session has ended,
// whether the worktree that was made for it can go. One another session
// works in is kept, and the status bar says so.
func (m *Model) askRemoveWorktree(path string) tea.Cmd {
	if _, err := os.Stat(path); path == "" || err != nil {
		return nil
	}

	if s := m.workingIn(path); s != nil {
		m.say("worktree kept at " + tilde(path) + ": " + s.Name + " works there")
		return nil
	}

	return func() tea.Msg { return checkWorktree(path) }
}

// offerRemoveWorktree asks whether to remove the worktree that was looked
// at, unless it must be kept. It is checked again once the answer is yes,
// for the question may wait a long time. One kept for work that removing it
// would lose can be removed anyway; one kept for anything else is offered a
// shell there, to fix that.
func (m *Model) offerRemoveWorktree(w worktreeMsg) {
	path := w.path
	switch {
	case m.workingIn(path) != nil:
		return
	case m.confirm != nil || m.dictating():
		// Another question is not pushed away, and what is typed in a
		// dictation answers none.
		m.say(keptAt(path, w.kept))
		return
	case w.lost:
		m.offerDiscardWorktree(path, w.kept)
		return
	case w.kept != "":
		m.confirm = &confirm{
			// The question comes first: the reason can go past the status bar.
			question: fmt.Sprintf("open a shell in the worktree %s? it is kept: %s", filepath.Base(path), w.kept),
			yes:      func() tea.Cmd { return m.askSessionIn(path, true) },
			no:       func() tea.Cmd { m.say(keptAt(path, w.kept)); return nil },
		}

		return
	}

	m.confirm = &confirm{
		question: fmt.Sprintf("remove the worktree %s?", tilde(path)),
		yes: func() tea.Cmd {
			cfg := m.cfg

			return func() tea.Msg {
				if found := checkWorktree(path); found.kept != "" {
					return found
				}

				if kept := teardown(cfg, path); kept != "" {
					return worktreeMsg{path: path, kept: kept}
				}

				return removedMsg{path, git.RemoveWorktree(path)}
			}
		},
	}
}

// keptAt says that the worktree at path is kept, and why when kept says.
func keptAt(path, kept string) string {
	if kept == "" {
		return "worktree kept at " + tilde(path)
	}

	return "worktree kept at " + tilde(path) + ": " + kept
}

// teardownTimeout is how long the teardown of a worktree can take before
// it is stopped, and the worktree kept.
var teardownTimeout = 2 * time.Minute

// teardown runs in the worktree at path the teardown cfg gives for the
// worktrees of its repository. It says why the worktree must be kept when
// the teardown fails, or "" when it worked or there is none.
func teardown(cfg config.Config, path string) string {
	main, _ := git.Main(path)

	argv := cfg.Worktree(main).Teardown
	if argv == nil {
		return ""
	}

	ctx, cancel := context.WithTimeout(context.Background(), teardownTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = path
	// It runs in a process group of its own, which is stopped as a whole:
	// a program it started would otherwise hold its output open, and the
	// wait with it, however long it hangs.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()

	if ctx.Err() != nil {
		return fmt.Sprintf("its teardown took more than %s and was stopped", teardownTimeout)
	}

	if err == nil {
		return ""
	}
	// The last line it wrote mostly tells what went wrong.
	if last := lastLine(string(out)); last != "" {
		err = fmt.Errorf("%w: %s", err, last)
	}

	return "its teardown failed: " + err.Error()
}

// lastLine returns the last line of out that is not blank.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// workingIn returns a session, other than those in except, that works in
// the worktree at path, or nil.
func (m *Model) workingIn(path string, except ...*session.Session) *session.Session {
	for _, s := range m.sessions {
		if rel, err := filepath.Rel(path, s.Dir); !slices.Contains(except, s) && err == nil && filepath.IsLocal(rel) {
			return s
		}
	}

	return nil
}

// setupsOf returns the sessions that run the setup of the worktree made for
// s. They go with it: they are there only to ready its worktree.
func (m *Model) setupsOf(s *session.Session) []*session.Session {
	if s.Worktree == "" {
		return nil
	}

	var setups []*session.Session

	for _, o := range m.sessions {
		if rel, err := filepath.Rel(s.Worktree, o.Dir); o.Setup && err == nil && filepath.IsLocal(rel) {
			setups = append(setups, o)
		}
	}

	return setups
}

// keepWorktree says why the worktree at path must be kept, or "" when it
// can go: when it holds work not committed, commits on no branch, or files
// that removing it would fail to delete.
func keepWorktree(path string) string {
	return checkWorktree(path).kept
}

// checkWorktree looks at whether the worktree at path can go, as
// keepWorktree does, and whether what keeps it is work that would be lost.
func checkWorktree(path string) worktreeMsg {
	if lost := unsaved(path); lost != "" {
		return worktreeMsg{path: path, kept: lost, lost: true}
	}

	if f := git.Undeletable(path); f != "" {
		return worktreeMsg{path: path, kept: "it has files you cannot delete, in " + tilde(f)}
	}

	return worktreeMsg{path: path}
}

// unsaved says what work removing the worktree at path would lose, or ""
// when there is none.
func unsaved(path string) string {
	if !git.Clean(path) {
		return "it has changes that are not committed"
	}

	if !git.OnBranch(path) {
		return "it has commits that are on no branch"
	}

	return ""
}

// askName asks what to call a new session, offering a name that is free:
// one made from the title of the card it starts from, if any. With
// worktree, the name is also that of the worktree made for it.
func (m *Model) askName(a agent.Adapter, dir string, worktree bool, card *session.Card) tea.Cmd {
	// The name of a worktree that is still there is not offered again.
	var free func(string) bool
	if worktree {
		free = func(name string) bool { return worktreeFree(m.cfg.WorktreeDir, name, dir) }
	}

	offer := m.newName(a, free)
	if card != nil {
		offer = m.cardName(a, card.Title, free)
	}

	label := "session name: "
	if m.newGroup != "" {
		label = "session name (in " + m.newGroup + "): "
	}

	p := &prompt{input: ui.Input{Prompt: label}}
	p.input.Set(offer)
	p.done = func(name string) tea.Cmd {
		if name == "" {
			name = offer
		}
		// A warning of newSession says more than this, so it goes first.
		if m.newGroup != "" {
			m.say("put in group " + m.newGroup + " · g in the sessions panel to change")
		}

		return m.newSession(a, name, dir, worktree, card)
	}
	m.prompt = p

	return nil
}

// askFork asks for a new session that goes on from a copy of the
// conversation of the one in sight, in its directory.
func (m *Model) askFork() tea.Cmd {
	s := m.target()
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	if _, ok := s.Adapter.(agent.Forker); !ok {
		m.say(s.Adapter.Name() + " cannot fork a conversation")
		return nil
	}

	if s.Conversation == "" {
		m.say(s.Name + " has no conversation to fork yet")
		return nil
	}

	m.forkFrom, m.newGroup = s.Conversation, s.Group

	return m.askWorktree(s.Adapter, s.Dir, nil)
}

func (m *Model) askNewSession() tea.Cmd {
	// It goes in the group that has the focus: the row under the cursor of
	// the Sessions panel, a group header included, or the session on screen.
	m.newGroup = ""
	if m.focus == focusSessions {
		m.newGroup = m.cursorRow().group
	} else if s := m.current(); s != nil {
		m.newGroup = s.Group
	}

	if len(m.adapters) == 1 {
		return m.askDir(m.adapters[0], nil)
	}

	prompt := "agent › "
	// A workspace opens with no session when its default agent is missing.
	if a := m.adapter(m.cfg.DefaultAgent); len(m.sessions) == 0 && a != nil && agentPath(a, m.cfg, m.dir) == "" {
		prompt = a.Name() + " is not found: pick an agent › "
	}

	m.pickAgent(prompt, m.adapters, func(a agent.Adapter) any { return a })

	return nil
}

func (m *Model) askCommand() tea.Cmd {
	var items []ui.Item

	for _, c := range commands {
		if c.key != keySpace {
			hint := ""
			if c.key != "" {
				hint = m.cfg.Prefix + " " + c.key
			}

			items = append(items, ui.Item{Label: c.name, Hint: hint, Value: c})
		}
	}

	m.openPalette("› ", items)

	return nil
}

// filePrompt heads the file palette.
const filePrompt = "file › "

func (m *Model) askFile() tea.Cmd {
	m.openPalette(filePrompt, m.fileItems())

	return nil
}

// fileItems lists the files of the project for the file palette.
func (m *Model) fileItems() []ui.Item {
	var items []ui.Item

	for _, f := range slices.Concat(m.files, m.ignored) {
		if !strings.HasSuffix(f, "/") {
			items = append(items, ui.Item{Label: f, Value: f})
		}
	}

	return items
}

func (m *Model) openPalette(prompt string, items []ui.Item) {
	m.palette = ui.NewPalette(prompt, items)
	// Leaving it without a choice goes back to where it was opened from.
	// A palette is never opened from another: choose puts back what was
	// under it first.
	m.paletteFrom, m.mode = m.mode, modePalette
}

// choose acts on the palette entry the user picked.
func (m *Model) choose(it ui.Item) tea.Cmd {
	// A command runs as from the prefix, over what the palette was opened on.
	m.mode, m.palette = m.paletteFrom, nil
	if c, ok := it.Value.(command); ok {
		return m.runCommand(c.keepsView, c.run)
	}

	if m.mode == modeView {
		m.closeView()
	}

	switch v := it.Value.(type) {
	case agent.Adapter:
		return m.askDir(v, nil)
	case cardAgent:
		return m.askDir(v.a, &v.card)
	case sendNotes:
		return m.sendReview(v.queue)
	case split:
		return m.openSplit(v.id)
	case ask:
		return m.askReply(v)
	case askHow:
		return m.askMessage(ask(v))
	case workspace:
		return m.askOpen(v)
	case oldWorktree:
		m.chooseWorktree(v)
	case worktreeAction:
		return v.run(m)
	case sessionIn:
		return m.askWorktree(v.a, v.dir, nil)
	case groupPick:
		if v.ask {
			return m.askGroupName(v.id)
		}

		m.setGroup(v.id, v.name)
	case string:
		m.tree().Reveal(v)
		m.showFile(v)
	}

	return nil
}

func (m *Model) askRename() tea.Cmd {
	s := m.target()
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	id := s.ID
	p := &prompt{input: ui.Input{Prompt: "rename session: "}}
	p.input.Set(s.Name)
	p.done = func(name string) tea.Cmd {
		if cur, _ := m.byID(id); cur != nil && name != "" {
			cur.Name = name
			m.record(cur, session.Event{K: session.KindRename, V: name, Src: session.FromTUI})
			m.save()
		}

		return nil
	}
	m.prompt = p

	return nil
}

func (m *Model) restart() tea.Cmd {
	s := m.target()
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	if m.restarting(s) || s.Status == agent.Exited {
		return m.restartNow(s.ID)
	}
	// The setup of a worktree is not for running twice at once.
	if s.Setup {
		m.say(s.Name + " is still running")
		return nil
	}

	fresh := s.Conversation == "" && s.ForkFrom == ""
	question := fmt.Sprintf("restart %s?", s.Name)

	switch {
	case atWork(s):
		question = s.Name + " is working: stop it and restart?"
	case !fresh:
		question += " It continues its conversation"
	}

	if fresh {
		question += " It starts afresh"
	}

	id := s.ID
	m.confirm = &confirm{question: question, yes: func() tea.Cmd { return m.restartNow(id) }}

	return nil
}

// restartNow starts the agent of a session again. One that runs is stopped
// first, away from the screen, and the new one waits for its end: two never
// share a conversation. Meanwhile the session has no terminal and no key, as
// if its agent had exited, so that nothing reaches the old one or comes from
// it.
func (m *Model) restartNow(id string) tea.Cmd {
	s, _ := m.byID(id)
	if s == nil {
		return nil
	}

	m.say("restarting " + s.Name)

	if m.restarting(s) {
		return nil
	}

	if s.Term == nil || s.Status == agent.Exited {
		return m.start(s)
	}

	old := &session.Session{ID: s.ID, Term: s.Term}
	m.stopping = append(m.stopping, old)
	s.Term, s.Key = nil, ""
	s.Exit(true)

	return func() tea.Msg {
		old.Close()
		return restartMsg{old}
	}
}

// restarting reports whether the old agent of a session that restarts is
// still ending.
func (m *Model) restarting(s *session.Session) bool {
	return slices.ContainsFunc(m.stopping, func(old *session.Session) bool { return old.ID == s.ID })
}

// atWork reports whether the agent of a session says it is working, or left
// work in the background. A status guessed from terminal output does not
// count: a shell printing a prompt would.
func atWork(s *session.Session) bool {
	return (s.Status == agent.Working || s.InBackground() != "") && s.Adapter.ReportsStatus()
}

// unsent says how many queued messages and notes the sessions hold, or ""
// when they hold none.
func unsent(sessions []*session.Session) string {
	queued, notes := 0, 0
	for _, s := range sessions {
		queued, notes = queued+len(s.Queue), notes+len(s.Notes)
	}

	var held []string
	if queued > 0 {
		held = append(held, fmt.Sprintf("%d queued message(s)", queued))
	}

	if notes > 0 {
		held = append(held, fmt.Sprintf("%d note(s)", notes))
	}

	return strings.Join(held, " and ")
}

func (m *Model) askClose() tea.Cmd {
	s := m.target()
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	id := s.ID

	closeIt := func() tea.Cmd {
		if cur, i := m.byID(id); cur != nil {
			return m.closeSession(i)
		}

		return nil
	}

	drop := unsent(append(m.setupsOf(s), s))
	if s.Status == agent.Exited && drop == "" {
		return closeIt()
	}
	// What keeps its worktree, if anything, is asked about once its agent
	// has ended.
	stop := "its agent"
	if isShell(s.Adapter) {
		stop = "its shell"
	}

	if len(m.setupsOf(s)) > 0 {
		stop += " and the setup of its worktree"
	}

	question := fmt.Sprintf("close %s, stop %s and drop %s?", s.Name, stop, drop)

	switch {
	case drop == "":
		question = fmt.Sprintf("close %s and stop %s?", s.Name, stop)
	case s.Status == agent.Exited:
		question = fmt.Sprintf("close %s and drop %s?", s.Name, drop)
	}

	m.confirm = &confirm{question: question, yes: closeIt}

	return nil
}

func (m *Model) closeSession(i int) tea.Cmd {
	// The file of a session that goes is not left on screen.
	if i == m.active && m.mode == modeView {
		m.closeView()
	}

	if i == m.active {
		m.play(ui.Burst, m.sessions[i].Name+" closed", nil)
	}

	closed := m.sessions[i]
	// An agent stopped for a restart may still be ending.
	ending := slices.Clone(m.stopping)
	ending = slices.DeleteFunc(ending, func(s *session.Session) bool { return s.ID != closed.ID })

	if m.message == "restarting "+closed.Name {
		m.message = ""
	}
	// The setup of its worktree goes with it, before its worktree is
	// looked at.
	setups := m.setupsOf(closed)
	for _, gone := range append(setups, closed) {
		m.record(gone, session.Event{K: session.KindSessionClose, V: gone.Name, Src: session.FromTUI})
		j := slices.Index(m.sessions, gone)

		m.sessions = slices.Delete(m.sessions, j, j+1)
		if m.active > j || m.active >= len(m.sessions) {
			m.active = max(m.active-1, 0)
		}
	}

	// The session left on screen is not hidden in a closed group.
	if s := m.current(); s != nil {
		delete(m.closed, s.Group)
	}

	m.sessionCursor = max(min(m.sessionCursor, len(m.sessionRows())-1), 0)
	// The session left on screen may be the one the pane was shared with.
	if m.splitWith() == nil {
		m.split, m.below = "", false
	}

	m.resize()
	m.seen()
	m.save()
	// The agent is given a moment to end, which is not for the screen to
	// wait for. Quitting in that moment waits for it. Its worktree is
	// looked at once it has ended, for it may still write there.
	m.stopping = append(m.stopping, closed)
	m.stopping = append(m.stopping, setups...)
	stop := func() tea.Msg {
		for _, s := range append(ending, setups...) {
			s.Close()
		}

		closed.Close()

		return stoppedMsg{closed, setups}
	}

	return tea.Batch(stop, m.showProject())
}

func (m *Model) askQuit() tea.Cmd {
	return m.askLeave("quit?", "")
}

// askLeave closes the workspace, asking first when that stops agents at
// work. With next, the workspace of that directory is opened in its place.
func (m *Model) askLeave(question, next string) tea.Cmd {
	working := 0

	for _, s := range m.sessions {
		if atWork(s) {
			working++
		}
	}
	// Any key cuts the goodbye short.
	quit := func() tea.Cmd {
		// The goodbye plays in the workspace.
		if m.mode == modeView {
			m.closeView()
		}

		m.next = next

		return m.play(ui.Wilt, "ciao", tea.Quit)
	}

	running := len(m.runs) + len(m.leftBehind)
	// The setup of a worktree is not saved, nor is what it holds.
	var setups []*session.Session

	for _, s := range m.sessions {
		if s.Setup {
			setups = append(setups, s)
		}
	}

	lost := unsent(setups)
	if working == 0 && running == 0 && lost == "" && m.dictation == nil {
		return quit()
	}

	var stopped []string
	if working > 0 {
		stopped = append(stopped, fmt.Sprintf("%d session(s) still working", working))
	}

	if running > 0 {
		stopped = append(stopped, fmt.Sprintf("%d command(s) still running", running))
	}

	var warnings []string
	if len(stopped) > 0 {
		warnings = append(warnings, strings.Join(stopped, " and ")+" will be stopped.")
	}

	if lost != "" {
		warnings = append(warnings, lost+" of a worktree setup will be lost.")
	}

	if m.dictation != nil {
		warnings = append(warnings, "the dictated text will be lost.")
	}

	m.confirm = &confirm{question: strings.Join(append(warnings, question), " "), yes: quit}

	return nil
}

// review opens the diff of the first changed file.
func (m *Model) review() tea.Cmd {
	if len(m.changes) == 0 {
		if m.repo {
			m.say("no changes to review")
		} else {
			m.say("not a git repository")
		}

		return nil
	}

	m.changeCursor = max(min(m.changeCursor, len(m.changes)-1), 0)
	m.openDiff(m.changes[m.changeCursor])

	return nil
}

// rebase makes the last commit the one the changes of the session on screen
// are counted from, once what came before has been looked at.
func (m *Model) rebase() tea.Cmd {
	s := m.current()
	if s == nil {
		m.say(errNoSession.Error())
		return nil
	}

	head, ok := git.Head(s.Dir)
	if !ok {
		m.say("no commit to count from")
		return nil
	}

	s.Base = head
	m.commit = ""
	m.save()
	m.say("changes of " + s.Name + " are counted from here")

	return m.refresh()
}

// mention types a reference to a file at the prompt of the agent on screen.
func (m *Model) mention(path string) {
	s := m.current()
	if path == "" || s == nil || s.Term == nil || s.Status == agent.Exited {
		return
	}

	s.Term.Type(s.Adapter.Mention(path))

	m.focus = focusAgent
}

// edit opens a file in the user's editor, which takes over the terminal
// until it is closed.
func (m *Model) edit(path string) tea.Cmd {
	if path == "" {
		return nil
	}

	return tea.ExecProcess(m.editor(path), func(err error) tea.Msg { return editorMsg{err} })
}

// editor returns the command that opens a file in the user's editor, in
// the project on screen.
func (m *Model) editor(path string) *exec.Cmd {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}

	if editor == "" {
		editor = "vi"
	}

	argv := append(strings.Fields(editor), path)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = m.project()

	return cmd
}

// open hands a file to the program the system opens it with, such as the
// image viewer or the browser, and leaves it running next to cicoria.
func (m *Model) open(path string) tea.Cmd {
	if path == "" {
		return nil
	}

	sys := system()
	if _, err := exec.LookPath(opener(sys)); err != nil && sys == sysWSL {
		// Windows programs cannot be run from here: open it as Linux does.
		sys = sysLinux
	}

	program, dir := opener(sys), m.project()
	m.say("opening " + path)

	return func() tea.Msg {
		target := path
		if sys == sysWSL {
			// explorer.exe takes the path as Windows writes it.
			if !filepath.IsAbs(target) {
				target = "./" + target
			}

			convert := exec.Command("wslpath", "-w", target)
			convert.Dir = dir

			out, err := convert.Output()
			if err != nil {
				return openedMsg{fmt.Errorf("wslpath %s: %w", path, err)}
			}

			target = strings.TrimSpace(string(out))
		}

		cmd := exec.Command(program, target)
		cmd.Dir = dir
		err := cmd.Run()
		// explorer.exe fails even when it has opened the file.
		var exit *exec.ExitError
		if sys == sysWSL && errors.As(err, &exit) {
			err = nil
		}

		if err != nil {
			return openedMsg{fmt.Errorf("%s %s: %w", program, path, err)}
		}

		return nil
	}
}
