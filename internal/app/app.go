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

// Package app is the root model of the cicoria terminal UI.
package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/term"
	"github.com/henomis/cicoria/internal/ui"
	"github.com/henomis/cicoria/internal/web"
)

const (
	// coalesce is how long output is gathered before the screen is redrawn.
	coalesce = 8 * time.Millisecond
	// startupGrace is how long an agent has to run for its end to close its
	// session: one that ends sooner could not start, and says why.
	startupGrace = 3 * time.Second
	// tickEvery is how often time-based state is looked at.
	tickEvery = 500 * time.Millisecond
	// refreshTicks is how many ticks pass between looks at the work tree.
	refreshTicks = 4
	// messageFor is how long a status bar message stays.
	messageFor = 4 * time.Second
	// hintFor is how long the message about other workspaces stays.
	hintFor = 15 * time.Second
	// readyAfter is how long after an agent says it started the first
	// message of its queue is sent.
	readyAfter = time.Second
)

// focus is the part of the workspace that receives keys.
type focus int

const (
	focusAgent focus = iota
	focusSessions
	focusFiles
	focusChanges
	focusCommits
	focusQueue
)

// mode is what is on top of the workspace, if anything.
type mode int

const (
	modeWorkspace mode = iota
	modeView
	modePalette
	modeHelp
	modeWeb
	modeBoard
	modeTimeline
	modeStats
	modeHealth
	modeSettings
)

// Model is the root Bubble Tea model.
type Model struct {
	cfg config.Config
	// notifyFailed is set once notify_command has failed and been reported.
	notifyFailed bool
	// muted turns notifications off until cicoria closes; each run starts
	// from the settings.
	muted bool
	// unknown are the saved sessions of agents no longer configured. They
	// are saved back as they were, so that setting the agent up again
	// brings them back.
	unknown []session.Saved
	// dir is the directory cicoria was opened on: where new sessions start
	// by default, and what the saved workspace is filed under.
	dir      string
	self     string
	adapters []agent.Adapter
	ipc      *ipc.Server
	dark     bool
	// unlock gives up the mark that says this workspace is in use, and next
	// is the directory of the workspace to open once this one is closed.
	unlock func()
	next   string
	// headless says there is no screen, and nobody at it: "cicoria server".
	headless bool
	// twice says another cicoria had the workspace open when this one came:
	// its agents are not started before the user says so. declined says the
	// user did not, and the workspace is left as the other one keeps it.
	twice    bool
	declined bool

	sessions []*session.Session
	active   int
	// stopping are the closed sessions whose agents are still ending.
	stopping []*session.Session
	// split is the ID of the session shown in the other pane, when the agent
	// pane is split in two; below says the session with the keys is the
	// lower one.
	split string
	below bool

	width, height int
	started       bool
	blurred       bool
	prefix        bool
	// quote, when set, is a selection being made on an agent's screen.
	quote     *quote
	focus     focus
	mode      mode
	hideLeft  bool
	hideRight bool
	ticks     int

	// Left and right panels. The files and changes are those of the project
	// of the session on screen; shown is the directory they were read from.
	// sessionCursor is a row of sessionRows; closed are the groups of the
	// Sessions panel that are closed.
	sessionCursor int
	sessionTop    int
	closed        map[string]bool
	trees         map[string]*ui.Tree
	shown         string
	loading       bool
	files         []string
	// filesMore says files or ignored stopped at the cap of git.
	filesMore bool
	// changesMore says there are more changes than a server sends.
	changesMore bool
	// ignored are the files git ignores, listed when showIgnored is set.
	ignored     []string
	showIgnored bool
	changes     []git.Change
	// changesBase is the commit the changes are counted from, or empty when
	// they are what is not committed; commits is how many were made since.
	changesBase string
	commits     int
	// branch is the branch the project is on, or its commit when on none.
	branch       string
	changeCursor int
	changeTop    int
	// log is the commits made since changesBase, the newest first; commit is
	// the one the changes are narrowed to, or empty for all of them.
	log         []git.Commit
	logCursor   int
	logTop      int
	commit      string
	queueCursor int
	repo        bool
	// refreshing says a look at the project is under way, and stale that it
	// began before something it depends on changed.
	refreshing bool
	stale      bool
	// looks counts the looks. dropLook gives up the one under way at looking, a
	// session of a server, which may take long: it is nil for one of this PC.
	looks    int
	looking  *far
	dropLook func()

	// anim is the animation playing, if any; animating says its frames are
	// being asked for.
	anim      *animation
	animating bool

	view    fullView
	palette *ui.Palette
	// paletteFrom and helpFrom are what was on screen when the palette or
	// help was opened.
	paletteFrom, helpFrom mode
	// helpTop is the first line of help on screen.
	helpTop int

	// cards is the backlog: work written down for sessions not started yet,
	// in the order the user gave it. board is what the board shows.
	cards []session.Card
	board board
	// timeline is what the timeline shows.
	timeline timeline
	// stats is what Stats shows.
	stats stats
	// limits are the usage limits the agents reported last, each on its
	// own: they are the account's, the same for every session.
	limits []agent.Limit
	// health is the health view, meter the level the load meter
	// shows, and hold the hold, while it is on.
	health health
	meter  level
	hold   *hold
	// settings is the state of the settings page.
	settings settingsPage

	// runs are the commands of the run box still running, lastRun the
	// one whose output ctrl+a . shows, and runHistory the command lines
	// run, the last first.
	runs       []*run
	lastRun    *run
	runHistory []string
	// leftBehind are the commands that ended but left processes running.
	leftBehind []*run
	// commandFrom is what was on screen when the command that runs was
	// asked for, before it went back to the workspace.
	commandFrom mode

	// web is the web cockpit, while it runs; webQR is the code of its link,
	// and webCursor the session under the cursor of its box.
	web       *web.Server
	webQR     []string
	webCursor int

	// links are the connections to the servers of the settings, in their
	// order, and told the state of each the user was last told of.
	links []*remote.Link
	told  []remote.Status
	// far is what is known of each session of a server, which is in sessions
	// too, after those of this PC: see far.go. goTo is the ID of one just
	// created, to show once it is there if goKey still is the lastKey. strayed
	// is when the session on screen went by itself: see astray.
	far     map[*session.Session]*far
	goTo    string
	goKey   time.Time
	strayed time.Time
	// linkedAt is when the links were opened.
	linkedAt time.Time
	// server lets a PC show the sessions of a headless workspace.
	server *remote.Server
	// asker names in the log the PC whose action is being done, if any.
	asker []any
	// treeing says a worktree is being made or removed for a PC, and news is what
	// the PC is to be told of the status of each session. By session, closing are
	// the actions that closed those whose agent is still ending, and left the
	// worktrees of those that were closed.
	treeing bool
	news    map[string]noticeMsg
	closing map[string]*remote.Ask
	left    map[string]string

	// history is what happened in the workspace, for the timeline.
	// delivered is when cicoria last gave each session a message, turnFrom
	// when its turn started, and answered the question it was last
	// answered for, by session ID. lastKey is when the user last pressed a
	// key, and awayFrom when they went away before it.
	history   *session.Ledger
	delivered map[string]time.Time
	turnFrom  map[string]time.Time
	answered  map[string]time.Time
	lastKey   time.Time
	awayFrom  time.Time
	// activeFrom is when the user started acting in cicoria again after a
	// pause of shortestBreak or more.
	activeFrom time.Time
	// running says the run is recorded in the history: at once, or once
	// the user agreed to open a workspace another cicoria has open.
	running bool

	// One-line interactions in the status bar.
	prompt  *prompt
	confirm *confirm
	// forkFrom is the conversation the session being asked for forks, while
	// its questions are open.
	forkFrom string
	// newGroup is the group that had the focus when the user asked for a
	// new session, while its questions are open.
	newGroup  string
	message   string
	messageAt time.Time
	// pendingNotice waits for the status line to be free of a question.
	pendingNotice string
}

// prompt is a line of text being asked for in the status bar.
type prompt struct {
	input ui.Input
	// complete, when set, completes the text on tab, and returns the entries
	// that match when there are several.
	complete func(string) (string, []string)
	// ask does so on a server, for a session there; the answer comes later.
	ask func(string) tea.Cmd
	// matches are the entries the last tab found, shown above the prompt
	// until a key other than tab; from is the first one shown.
	matches []string
	from    int
	// done receives the text when the user confirms it.
	done func(string) tea.Cmd
	// history, when set, is what up and down go through, the last first;
	// hist is the entry shown, -1 for what is being typed, kept in draft.
	history []string
	hist    int
	draft   string
}

// step shows the entry of the history before (back) or after the one shown.
// Past the newest, what was being typed comes back.
func (p *prompt) step(back bool) {
	if len(p.history) == 0 {
		return
	}

	if p.hist == -1 {
		p.draft = p.input.Value()
	}

	switch {
	case back && p.hist < len(p.history)-1:
		p.hist++
	case !back && p.hist >= 0:
		p.hist--
	default:
		return
	}

	if p.hist == -1 {
		p.input.Set(p.draft)
		return
	}

	p.input.Set(p.history[p.hist])
}

// confirm is a yes/no question waiting for an answer.
type confirm struct {
	question string
	yes      func() tea.Cmd
	// no, when set, is what a plain no leads to; esc drops the question,
	// unless always says it must be answered: then any other key is a no.
	no     func() tea.Cmd
	always bool
	// yesFirst makes yes the answer enter gives.
	yesFirst bool
}

// Messages.
type (
	// outputMsg reports that an agent's screen changed.
	outputMsg struct {
		id   string
		term *term.Terminal
	}
	// exitMsg reports that an agent exited.
	exitMsg struct {
		id   string
		term *term.Terminal
	}
	// hookMsg carries an event reported by an agent.
	hookMsg ipc.Event
	// tickMsg marks the passing of time.
	tickMsg time.Time
	// refreshMsg carries a fresh look at the work tree.
	refreshMsg struct {
		// n tells the look from those before it.
		n   int
		dir string
		// f is the session of a server it is of, and err why it did not answer.
		f   *far
		err error
		// base is the commit the changes were to be counted from, since the
		// one the session started from, in both views, and commit the one the
		// changes were narrowed to.
		base, since, commit string
		// found has a List and a Work, but for what far keeps.
		found remote.Answer
	}
	// submitMsg is the time to press enter on a message that was pasted to
	// an agent.
	submitMsg struct {
		id   string
		term *term.Terminal
	}
	// editorMsg reports that the external editor was closed.
	editorMsg struct{ err error }
	// describedMsg reports that the editor the description of a session
	// was written in was closed.
	describedMsg struct {
		id, path string
		err      error
	}
	// cardEditedMsg reports that the editor a card was written in was
	// closed: id is the card's, or "" for a new one, and path the file.
	cardEditedMsg struct {
		id, path string
		err      error
	}
	// readyMsg is the time to look again at an agent that just said it is
	// ready, to send it what waits in its queue.
	readyMsg struct {
		id   string
		term *term.Terminal
	}
	// openedMsg reports that a file could not be opened outside cicoria.
	openedMsg struct{ err error }
	// notifyFailedMsg reports that notify_command failed.
	notifyFailedMsg struct{ err error }
	// removedMsg reports that the worktree of a closed session was removed,
	// or why it could not be.
	removedMsg struct {
		path string
		err  error
	}
	// stoppedMsg reports that the agent of a closed session has ended, and
	// the setups of its worktree that closed with it.
	stoppedMsg struct {
		s      *session.Session
		setups []*session.Session
	}
	// worktreeMsg reports why the worktree of a closed session must be
	// kept, or that it can go when kept is "". lost says that what keeps
	// it is work that removing it would lose. One on a server has on set, the name
	// of the server before its path, and in sum what stands for that work.
	worktreeMsg struct {
		path, kept string
		lost       bool
		on         *there
		sum        string
	}
)

// New returns a workspace opened on dir, with the sessions it had last time.
// One that another cicoria has open is asked about before its agents start,
// unless agreed says the user was asked already; headless, where nobody can
// answer, it is an error.
func New(cfg config.Config, dir string, dark, agreed, headless bool) (*Model, error) {
	srv, err := ipc.Listen()
	if err != nil {
		return nil, err
	}

	self, _ := os.Executable()

	unlock, held := session.Lock(dir)
	if held && headless {
		_ = srv.Close()
		return nil, errors.New(tilde(dir) + " is open in another cicoria: quit it first")
	}

	m := &Model{
		cfg:         cfg,
		hideLeft:    !cfg.LeftPanel,
		hideRight:   !cfg.RightPanel,
		showIgnored: cfg.IgnoredFiles,
		dir:         dir,
		self:        self,
		adapters:    cfg.Adapters(),
		ipc:         srv,
		dark:        dark,
		trees:       map[string]*ui.Tree{},
		closed:      map[string]bool{},
		unlock:      unlock,
		headless:    headless,
		blurred:     headless, // as a terminal that is never in front
		twice:       !agreed && held,
		delivered:   map[string]time.Time{},
		turnFrom:    map[string]time.Time{},
		answered:    map[string]time.Time{},
		closing:     map[string]*remote.Ask{},
		left:        map[string]string{},
	}

	st, err := session.LoadState(session.StatePath(dir))
	if err != nil && headless {
		// Going on would save over the file, with nobody to see it.
		unlock()

		_ = srv.Close()

		return nil, fmt.Errorf("could not read saved sessions: %w", err)
	}

	m.openHistory(!held)

	if err != nil {
		m.say("could not read saved sessions: " + err.Error())
	} else if len(st.Sessions) == 0 && !headless {
		m.hintWorkspaces()
	}

	if st.Version < session.StateVersion {
		m.conversationsFromHistory(st.Sessions)
	}

	m.restore(st.Sessions)
	m.sayUnknown()

	// A server waits for the user to pick a repository: dir may hold many.
	if len(m.sessions) == 0 && !headless {
		a := m.adapter(cfg.DefaultAgent)
		if a == nil {
			m.unlock()

			_ = srv.Close()

			return nil, fmt.Errorf("default agent %q is not configured", cfg.DefaultAgent)
		}

		s := session.New(session.NewID(), m.newName(a, nil), dir, a)
		s.Base, _ = git.Head(dir)
		s.Uncommitted = cfg.Changes != config.ChangesSession

		m.sessions = append(m.sessions, s)
		if !m.twice {
			m.record(s, session.Event{K: session.KindSessionOpen, V: s.Name})
		}
	}

	for _, s := range m.sessions {
		if s.Port == 0 {
			s.Port = m.freePorts()
		}
	}

	m.active = max(min(st.Active, len(m.sessions)-1), 0)
	for _, f := range st.Closed {
		m.closed[f] = true
	}

	m.sessionCursor = m.rowOf(m.active)
	m.cards = st.Cards
	m.runHistory = st.Runs

	return m, nil
}

// restore brings back the sessions saved last time, and keeps aside those of
// agents no longer configured.
func (m *Model) restore(all []session.Saved) {
	for _, saved := range all {
		if a := m.adapter(saved.Agent); a != nil {
			sdir := saved.Dir
			if sdir == "" {
				sdir = m.dir
			}

			s := session.New(saved.ID, saved.Name, sdir, a)
			s.Conversation, s.ForkFrom, s.Base, s.Notes = saved.Conversation, saved.ForkFrom, saved.Base, saved.Notes
			s.Worktree, s.Description, s.Group = saved.Worktree, saved.Description, saved.Group
			// A session keeps its ports, unless the settings changed since.
			if m.ownPorts(saved.Port) {
				s.Port = saved.Port
			}

			s.Uncommitted = m.cfg.Changes != config.ChangesSession
			// A queue left from last time waits for a go: opening cicoria
			// must not send messages by itself.
			s.Queue, s.Paused = saved.Queue, saved.Paused || len(saved.Queue) > 0
			m.sessions = append(m.sessions, s)
		} else {
			m.unknown = append(m.unknown, saved)
		}
	}
}

// adapter returns the agent with the given name, or nil.
func (m *Model) adapter(name string) agent.Adapter {
	for _, a := range m.adapters {
		if a.Name() == name {
			return a
		}
	}

	return nil
}

// newName returns an unused session name for an agent. With free, it is
// also one that free accepts.
func (m *Model) newName(a agent.Adapter, free func(name string) bool) string {
	for n := 1; ; n++ {
		name := fmt.Sprintf("%s-%d", a.Name(), n)

		taken := free != nil && !free(name)
		for _, s := range m.sessions {
			taken = taken || s.Name == name
		}

		if !taken {
			return name
		}
	}
}

// project returns the directory of the session on screen, which is what the
// file and change panels show. That of a session of a server is no path here.
func (m *Model) project() string {
	if s := m.current(); s != nil {
		return s.Dir
	}

	return m.dir
}

// home is project, or the directory of the workspace when the session on screen
// is one of a server.
func (m *Model) home() string {
	if s := m.current(); s != nil && s.Remote != "" {
		return m.dir
	}

	return m.project()
}

// tree returns the file tree of the project on screen. Each project keeps
// its own, so that open folders survive switching back and forth.
func (m *Model) tree() *ui.Tree {
	dir := m.project()
	if m.trees[dir] == nil {
		m.trees[dir] = ui.NewTree()
	}

	return m.trees[dir]
}

// current returns the session on screen, or nil when there is none.
func (m *Model) current() *session.Session {
	if m.active < 0 || m.active >= len(m.sessions) {
		return nil
	}

	return m.sessions[m.active]
}

// target returns the session a command on one session is for: the one
// under the cursor while the sessions panel has the keys, else the one on
// screen.
func (m *Model) target() *session.Session {
	// On the board, it is the card under the cursor.
	if m.mode == modeBoard {
		return m.boardItem().s
	}

	i := m.active
	if m.focus == focusSessions {
		i = m.cursorRow().i
	}

	if i < 0 || i >= len(m.sessions) {
		return nil
	}

	return m.sessions[i]
}

// byID returns a session and its position.
func (m *Model) byID(id string) (*session.Session, int) {
	for i, s := range m.sessions {
		if s.ID == id {
			return s, i
		}
	}

	return nil, -1
}

// splitWith returns the session the agent pane is shared with, or nil when
// it is not split.
func (m *Model) splitWith() *session.Session {
	if s, i := m.byID(m.split); s != nil && i != m.active {
		return s
	}

	return nil
}

// other returns the session in the pane that does not have the keys, or nil
// when there is one pane.
func (m *Model) other() *session.Session {
	if m.layout().other.h == 0 {
		return nil
	}

	return m.splitWith()
}

// pane returns the area of the screen the terminal of a session has.
func (m *Model) pane(s *session.Session) rect {
	l := m.layout()
	if l.other.h > 0 && s == m.splitWith() {
		return l.other
	}

	return l.agent
}

// watching reports whether the user is looking at session i.
func (m *Model) watching(i int) bool {
	return (i == m.active || m.sessions[i] == m.other()) && !m.blurred && m.mode == modeWorkspace
}

// Notice is a message to show in the status bar, sent from outside the
// program.
type Notice string

// say shows a message in the status bar for a while, or logs it when there is no
// screen.
func (m *Model) say(msg string) { m.sayAt(slog.LevelInfo, msg) }

func (m *Model) show(msg string) {
	m.message, m.messageAt = msg, time.Now()
}

// sayUnknown tells which saved sessions were not opened, if any.
func (m *Model) sayUnknown() {
	if len(m.unknown) == 0 {
		return
	}

	var names []string

	for _, saved := range m.unknown {
		if !slices.Contains(names, saved.Agent) {
			names = append(names, saved.Agent)
		}
	}

	m.sayAt(slog.LevelWarn, fmt.Sprintf("%d saved session(s) not opened, and kept: no agent %s in the settings",
		len(m.unknown), strings.Join(names, ", ")))
}

// Say shows msg in the status line, after what New has said there, if
// anything.
func (m *Model) Say(msg string) {
	if m.message != "" {
		msg = m.message + " · " + msg
	}

	m.say(msg)
}

// save remembers the sessions for the next run.
func (m *Model) save() {
	st := session.State{Version: session.StateVersion, Dir: m.dir, Cards: m.cards, Runs: m.runHistory}
	for i, s := range m.local() {
		// The setup of a worktree is not run again: it ended with cicoria.
		if s.Setup {
			continue
		}

		if i <= m.active {
			st.Active = len(st.Sessions)
		}

		st.Sessions = append(st.Sessions, session.Saved{
			ID: s.ID, Name: s.Name, Agent: s.Adapter.Name(), Dir: s.Dir, Conversation: s.Conversation, Base: s.Base,
			ForkFrom: s.ForkFrom, Description: s.Description, Group: s.Group, Worktree: s.Worktree, Port: s.Port,
			Notes: s.Notes, Queue: s.Queue,
			// A hold is not kept: killed during one, a queue comes back as it was.
			Paused: s.Paused && (m.hold == nil || !slices.Contains(m.hold.paused, s.ID)),
		})
	}

	st.Sessions = append(st.Sessions, m.unknown...)

	// A group with no session left is gone.
	for f := range m.closed {
		if server, _ := groupParts(f); server != "" {
			continue
		}

		if slices.ContainsFunc(m.sessions, func(s *session.Session) bool { return s.Group == f }) {
			st.Closed = append(st.Closed, f)
		} else {
			delete(m.closed, f)
		}
	}

	slices.Sort(st.Closed)

	if err := session.SaveState(session.StatePath(m.dir), st); err != nil {
		m.sayAt(slog.LevelError, "could not save sessions: "+err.Error())
	}
}

// Close stops every agent and saves the workspace.
func (m *Model) Close() error {
	// What was never opened here is the other cicoria's to save.
	if !m.declined {
		m.save()
	}
	// Nothing runs without cicoria.
	m.stopRuns()
	// Each agent is given a moment to end: all of them at once. One of a
	// session closed just before is waited for as well.
	var stopping sync.WaitGroup
	for _, s := range slices.Concat(m.sessions, m.stopping) {
		stopping.Go(s.Close)
	}

	for _, l := range m.links {
		stopping.Go(l.Close)
	}

	stopping.Wait()
	m.stopWeb()
	m.history.Record(session.Event{K: session.KindRunEnd})

	if err := m.history.Close(); err != nil && m.headless {
		slog.Error("could not write the history", "err", err)
	} else if err != nil && !m.declined {
		fmt.Fprintln(os.Stderr, "cicoria: could not write the history:", err)
	}

	m.unlock()

	return m.ipc.Close()
}

// closesOnExit reports whether a session whose agent just ended is closed
// rather than left to be restarted. It is left when closing it would lose
// something: an agent that ended as soon as it started has an error to
// read, a queue has messages, and what is open on top of the workspace may
// be about this session. With no screen it stays too: nobody saw it end, nor
// could say what becomes of its worktree, and an agent that a service manager
// stops together with cicoria must not take its session along.
func (m *Model) closesOnExit(s *session.Session) bool {
	// The setup of a worktree that fails stays as a shell: one that ends
	// has done its work.
	return (s.Setup || !m.headless && m.cfg.CloseOnExit && time.Since(s.Started) >= startupGrace) &&
		len(s.Queue) == 0 &&
		m.mode == modeWorkspace && m.prompt == nil && m.confirm == nil
}

// Next returns the directory of the workspace the user asked to open in
// place of this one, if any.
func (m *Model) Next() string { return m.next }

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(waitHook(m.ipc), tick(), m.refresh())
}

func tick() tea.Cmd {
	return tea.Tick(tickEvery, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// waitOutput blocks until an agent's screen changes or the agent exits.
func waitOutput(id string, t *term.Terminal) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-t.Done():
			return exitMsg{id, t}
		case <-t.Updates():
			time.Sleep(coalesce)
			return outputMsg{id, t}
		}
	}
}

// waitHook blocks until an agent reports an event.
func waitHook(srv *ipc.Server) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-srv.Events()
		if !ok {
			return nil
		}

		return hookMsg(ev)
	}
}

// reviewBase returns the commit the changes of the session on screen are
// counted from, or nothing when they are what is not committed.
func (m *Model) reviewBase() string {
	if s := m.current(); s != nil && !s.Uncommitted {
		return s.Base
	}

	return ""
}

// sessionBase returns the commit the session on screen started from, which
// its commits are listed since in either view.
func (m *Model) sessionBase() string {
	if s := m.current(); s != nil {
		return s.Base
	}

	return ""
}

// refreshNow looks at the project on screen again after a change to what is
// shown of it, even when a look is already under way.
func (m *Model) refreshNow() tea.Cmd {
	m.stale = m.refreshing
	return m.refresh()
}

// refresh looks at the project on screen, if there is one, in the background.
func (m *Model) refresh() tea.Cmd {
	if m.headless {
		return nil
	}

	s := m.current()
	f := m.far[s]
	// The project on screen does not wait for that of a slow server.
	if m.refreshing && m.dropLook != nil && m.looking != f {
		m.dropLook()
		m.refreshing, m.dropLook = false, nil
	}

	if m.refreshing || f != nil && f.offline {
		return nil
	}

	m.refreshing = true
	m.looks++

	msg := refreshMsg{
		n: m.looks, dir: m.project(), f: f, base: m.reviewBase(), since: m.sessionBase(), commit: m.commit,
	}
	// What an ignored directory, or one outside a repository, holds is only
	// read while it is open.
	q := remote.Query{
		Kind: remote.QueryLook, Base: msg.base, Since: msg.since, Commit: msg.commit,
		Ignored: m.showIgnored, Open: m.tree().Open(),
	}

	if f != nil {
		q.Session, q.HaveList, q.HaveWork = f.ID, f.had.ListSum, f.had.WorkSum

		wait, drop := f.link.Query(q)
		m.looking, m.dropLook = f, drop

		return func() tea.Msg {
			msg.found, msg.err = wait()
			return msg
		}
	}

	read := m.reader(s, msg.dir, q, false)

	return func() tea.Msg {
		msg.found = read(context.Background())
		return msg
	}
}

// startAll launches the agents of the sessions the workspace opens with.
func (m *Model) startAll() tea.Cmd {
	m.beginRun()
	m.play(ui.Bloom, appName, nil)
	m.openLinks()

	cmds := make([]tea.Cmd, 0, len(m.sessions))
	for _, s := range m.sessions {
		cmds = append(cmds, m.start(s))
	}

	if m.server != nil {
		m.server.Start()

		cmds = append(cmds, waitAsk(m.server))
		for range readers {
			cmds = append(cmds, waitLookup(m.server))
		}
	}

	for _, l := range m.links {
		cmds = append(cmds, waitLink(l))
	}

	return tea.Batch(cmds...)
}

// start launches the agent of a session in the agent pane.
func (m *Model) start(s *session.Session) tea.Cmd {
	pane := m.pane(s)
	m.track(s)

	err := s.Start(
		agent.LaunchOpts{
			Self: m.self, Socket: m.ipc.Path(), Messages: m.cfg.AgentMessages, Usage: m.cfg.Usage, Light: !m.dark,
		},
		pane.w,
		pane.h,
	)
	m.share(s.ID, s.Term)

	if err != nil {
		m.sayAt(slog.LevelError, s.Name+" could not start: "+err.Error())
		return nil
	}

	m.logAt(slog.LevelInfo, "agent started", s)

	return waitOutput(s.ID, s.Term)
}

// resize fits every agent's terminal to its pane. With no screen there are
// none, and the terminals have the size the PC connected last gave them.
func (m *Model) resize() {
	if m.headless {
		return
	}

	for _, s := range m.sessions {
		if s.Term != nil {
			pane := m.pane(s)
			s.Term.Resize(pane.w, pane.h)
		}
	}
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	// The queue panel goes away with its last message, and the commits
	// panel with the last commit.
	if s := m.current(); m.focus == focusQueue && (s == nil || len(s.Queue) == 0) {
		m.focus = focusAgent
	}

	if m.focus == focusCommits && !m.showsLog() {
		m.focus = focusAgent
	}

	if m.anim != nil && !m.animating {
		m.animating = true
		cmd = tea.Batch(cmd, frame())
	}

	return m, cmd
}

func (m *Model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		return m.sized(msg)

	case frameMsg:
		if m.anim != nil && time.Since(m.anim.start) < animFor {
			return frame()
		}

		m.animating = false

		return m.stopAnim()

	case tea.FocusMsg:
		m.blurred = false
		m.seen()
		// The work tree was not looked at while the terminal was away.
		return m.refresh()
	case tea.BlurMsg:
		m.blurred = true

	case hookMsg:
		cmd := m.handleHook(ipc.Event(msg))
		m.publish()
		m.inform()

		return tea.Batch(cmd, waitHook(m.ipc))

	case webMsg:
		// A server that was stopped since is not listened to again.
		if msg.srv != m.web {
			return nil
		}

		if msg.err != nil {
			m.say("web cockpit: " + msg.err.Error())
			return waitWeb(m.web)
		}

		return tea.Batch(m.handleWeb(msg.Action), waitWeb(m.web))

	case *remote.Ask:
		return tea.Batch(m.asked(msg), waitAsk(m.server))

	case *remote.Lookup:
		return m.lookup(msg)

	case tickMsg:
		return tea.Batch(m.handleTick(time.Time(msg)), tick())

	case Notice:
		m.pendingNotice = string(msg)

	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.PasteMsg:
		return m.pasted(msg)

	case tea.MouseMsg:
		return m.handleMouse(msg)
	}

	return m.done(msg)
}

// done takes what work done in the background, or by an agent's terminal,
// came to.
func (m *Model) done(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case worktreesMsg:
		m.showWorktrees(msg)

	case treeMsg:
		return m.created(msg)

	case worktreeMsg:
		m.offerRemoveWorktree(msg)

	case boardMsg:
		m.board.polling = false
		m.board.info = msg.info

	case timelineMsg:
		m.timeline.polling = false
		m.timeline.commits = msg.commits

	case touchedMsg:
		m.applyTouched(msg)

	case statsMsg:
		m.stats.loading = false

		m.stats.file = msg.events
		if m.mode == modeHealth {
			m.countHealth(time.Now())
		}

		if msg.err != nil {
			m.sayAt(slog.LevelWarn, "could not read the history: "+msg.err.Error())
		}

	case cardEditedMsg:
		m.cardEdited(msg)

	case describedMsg:
		return m.described(msg)

	case refreshMsg:
		return m.refreshed(msg)

	case viewMsg:
		m.viewCame(msg)

	case openedMsg:
		m.say(msg.err.Error())

	case notifyFailedMsg:
		// Said once: a command that keeps failing does not fill the status line.
		if !m.notifyFailed {
			m.notifyFailed = true
			m.sayAt(slog.LevelWarn, "notify_command failed: "+msg.err.Error())
		}

	case removedMsg:
		if msg.err != nil {
			m.say(msg.err.Error())
		} else {
			m.history.Record(session.Event{K: session.KindWorktreeGone, V: msg.path, Src: session.FromTUI})
			m.say("removed the worktree " + tilde(msg.path))
		}

	case settingsEditedMsg:
		m.settingsEdited(msg)

	case settingsFoundMsg:
		m.settings.found = msg

	case editorMsg:
		if msg.err != nil {
			m.say("editor: " + msg.err.Error())
		}

		if m.mode == modeView {
			return tea.Batch(m.reloadView(), m.refresh())
		}

		return m.refresh()

	}

	return m.terminalDone(msg)
}

// terminalDone takes what came of a server, of the terminal of an agent, or of
// a command cicoria runs.
func (m *Model) terminalDone(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case linkMsg:
		return tea.Batch(m.mirror(msg.l), waitLink(msg.l))

	case laterMsg:
		m.ended(msg)

	case actedMsg:
		return m.acted(msg)

	case outputMsg:
		s, i := m.byID(msg.id)
		if s == nil || s.Term != msg.term {
			return nil
		}

		s.NoteOutput(m.watching(i), time.Now())

		return waitOutput(msg.id, msg.term)

	case exitMsg:
		return m.exited(msg)

	case stoppedMsg:
		m.stopping = slices.DeleteFunc(
			m.stopping,
			func(s *session.Session) bool { return s == msg.s || slices.Contains(msg.setups, s) },
		)

		if a := m.closing[msg.s.ID]; a != nil {
			return m.treeLeft(a)
		}

		return m.askRemoveWorktree(msg.s.Worktree)

	case noticeMsg:
		return m.notice(msg)

	case readyMsg:
		if s, _ := m.byID(msg.id); s != nil && s.Term == msg.term {
			return m.trySend(s)
		}

	case submitMsg:
		if s, _ := m.byID(msg.id); s != nil && s.Term == msg.term && s.Status != agent.Exited {
			if isACP(s.Adapter) {
				s.Term.Type(agent.ACPSubmit)
			} else {
				s.Term.SendKey(uv.Key{Code: uv.KeyEnter})
			}
		}

	case runDoneMsg:
		return m.runDone(msg.r)

	case runTickMsg:
		if m.mode == modeView && m.view.output == msg.r && m.view.outputOpen == msg.open {
			m.showOutput(msg.r)
			return m.tickOutput(msg.r)
		}

		return nil

	}

	return nil
}

// sized takes the size of the terminal. The first one starts the agents.
func (m *Model) sized(msg tea.WindowSizeMsg) tea.Cmd {
	m.width, m.height = msg.Width, msg.Height
	if m.started {
		m.resize()
		return nil
	}

	m.started = true
	if m.twice {
		// Two of them would run the same agents on the same conversations.
		m.confirm = &confirm{
			question: twiceQuestion(m.dir),
			yes:      m.startAll,
			// What happens then is the other cicoria's to record.
			no:     func() tea.Cmd { m.declined, m.history = true, nil; return tea.Quit },
			always: true,
		}

		return nil
	}

	return m.startAll()
}

// exited handles the end of the agent of a session.
func (m *Model) exited(msg exitMsg) tea.Cmd {
	s, i := m.byID(msg.id)
	if s == nil || s.Term != msg.term {
		return nil
	}
	// The server says what becomes of a session of its own, and may have said
	// already that its agent was started again.
	if s.Remote != "" {
		return m.follow(i, "")
	}

	if m.headless {
		m.logExit(s)
	}

	if m.closesOnExit(s) {
		m.say(s.Name + " exited")
		return m.closeSession(i)
	}

	s.Exit(m.watching(i))
	// Over the full-screen view the status of the session is not on
	// screen; in the workspace it is, and a restart said there is over.
	if m.mode != modeWorkspace {
		m.say(s.Name + " exited")
	} else if m.message == "restarting "+s.Name {
		m.message = ""
	}
	// An agent that could not continue its conversation, as when the
	// agent deleted it, starts a new one the next time. The chat of an ACP
	// agent outlives the agent, and tells itself: see Update.Lost.
	if !isACP(s.Adapter) && (s.Conversation != "" || s.ForkFrom != "") && time.Since(s.Started) < startupGrace {
		if m.headless {
			// What failed at boot may fail for every session at once, with
			// nobody to see it: their conversations are kept.
			m.sayAt(slog.LevelWarn, s.Name+" ended as soon as it started: its conversation is kept")
			return nil
		}

		s.Conversation, s.ForkFrom = "", ""

		m.save()
		m.say(s.Name + " could not continue its conversation: restart it to start a new one")
	}

	return nil
}

// refreshed takes a look at the project, unless it is of no use.
func (m *Model) refreshed(msg refreshMsg) tea.Cmd {
	if msg.n != m.looks {
		return nil
	}

	m.refreshing, m.dropLook = false, nil

	s := m.current()
	// A look at a project that is no longer on screen is of no use, and
	// the one that is on screen has not been looked at yet.
	if msg.f != m.far[s] || msg.dir != m.project() || msg.base != m.reviewBase() || msg.since != m.sessionBase() ||
		msg.commit != m.commit || m.stale {
		m.stale = false
		return m.refresh()
	}

	if msg.err != nil {
		// What is on screen stays, and the next tick asks again.
		if m.loading && !msg.f.offline {
			m.say(s.Remote + ": " + msg.err.Error())
		}

		return nil
	}

	if msg.f != nil {
		msg.f.keep(&msg)
		s.Touched = msg.found.Work.Touched
	}

	if msg.found.Work.Lost && s != nil {
		// A history that was rewritten took the starting point with it.
		s.Base = ""

		m.save()
		m.say("the commit " + s.Name + " started from is gone: showing what is not committed")
	}

	m.applyRefresh(msg)

	return nil
}

// pasted passes a paste to the prompt, or to the agent on screen.
func (m *Model) pasted(msg tea.PasteMsg) tea.Cmd {
	// A prompt of cicoria's own takes the paste before the agent.
	if m.prompt != nil {
		m.prompt.input.Insert(msg.Content)
		m.prompt.matches = nil

		return nil
	}
	// Nothing reaches an agent during a hold, past a question, or behind
	// a screen frozen for a quote.
	if s := m.current(); s != nil && s.Term != nil && m.mode == modeWorkspace && m.focus == focusAgent &&
		m.typing() && m.hold == nil && m.quoting() == nil && !m.unheard(s) {
		if m.astray() {
			m.say(wentAway)
			return nil
		}

		s.NoteInput(time.Now())
		s.Term.Paste(msg.Content)
	}

	return nil
}

// seen clears the "something happened" flag of the sessions on screen.
func (m *Model) seen() {
	for i, s := range m.sessions {
		if m.watching(i) {
			s.Unseen = false

			if f := m.far[s]; f != nil {
				f.look()
			}
		}
	}
}

func (m *Model) handleHook(ev ipc.Event) tea.Cmd {
	// Only the process cicoria started for the session knows its key: an
	// event from any other is not the session's.
	// shortcut: the agent can still make a call for its own session through
	// the socket, skipping its MCP prompt; give the MCP server a second key
	// once each agent is known not to hand it to its shell.
	s, i := m.byID(ev.Session)
	if s == nil || s.Key == "" || subtle.ConstantTimeCompare([]byte(ev.Key), []byte(s.Key)) != 1 {
		ev.Answer(refuse("this call is not from the agent of a session in cicoria"))
		return nil
	}

	if ev.Call != nil {
		// The agent was told the call failed: doing it now would surprise it.
		if ev.Expired(time.Now()) {
			m.say("a call from an agent came too late and was dropped")
			return nil
		}

		r, cmd := m.handleCall(ev.Session, *ev.Call)
		ev.Answer(r)

		return cmd
	}

	u, ok := s.Adapter.MapEvent(ev)
	if !ok {
		return nil
	}

	if u.Usage != nil {
		m.limits = mergeLimits(m.limits, u.Usage.Limits)
	}

	before, conversation := s.Status, s.Conversation
	now := time.Now()
	turnStart, inTurn := m.turnFrom[s.ID]
	s.Apply(u, m.watching(i), now)
	m.recordTurn(s, u, now)
	// Taken before a queued message is sent below, which starts a new turn:
	// the notice is then dropped, as its status no longer holds.
	e, since := noticeEvent(s.Status, before, u), s.Since
	if m.server != nil && s.Status != before {
		m.news[s.ID] = noticeMsg{s.ID, e, since}
	}

	if s.Conversation != conversation {
		m.save()
	}

	if s.Status != before && s.Status == agent.NeedsInput {
		m.logAt(slog.LevelInfo, "agent needs input", s)
	}

	if u.TurnEnded && !u.Failed {
		m.logAt(slog.LevelInfo, "turn ended", s)
	}

	if u.Failed {
		m.sayAt(slog.LevelWarn, s.Name+": the turn ended on an error")
	}

	var cmds []tea.Cmd

	cmds = append(cmds, m.answer(s, u))
	if u.TurnEnded {
		cmds = append(cmds, m.trySend(s))
		if inTurn && !isShell(s.Adapter) {
			cmds = append(cmds, touchedSince(s, turnStart))
		}
	}

	cmds = append(cmds, whenReady(s, before))
	if u.File != "" && i == m.active {
		cmds = append(cmds, m.refresh())
	}

	if e != "" && slices.Contains(m.cfg.NotifyOn, e) && m.mayNotify(i) {
		n := noticeMsg{s.ID, e, since}

		cmds = append(cmds, tea.Tick(noticeAfter, func(time.Time) tea.Msg { return n }))
	}

	return tea.Batch(cmds...)
}

// noticeAfter is how long a status must hold before it is notified: one
// that changes sooner, such as a turn ended and the next message sent at
// once, is not news.
const noticeAfter = time.Second

// noticeMsg is an event of a session to notify, once its status, which
// began at since, has held for noticeAfter.
type noticeMsg struct {
	id, event string
	since     time.Time
}

// noticeEvent is the event, as notify_on names it, of a status that moved
// from before to now by u; "" when there is none.
func noticeEvent(now, before agent.Status, u agent.Update) string {
	switch {
	case now == before:
		return ""
	case now == agent.NeedsInput:
		return config.EventNeedsInput
	case u.Failed:
		return config.EventFailed
	case u.TurnEnded:
		return config.EventDone
	}

	return ""
}

// mayNotify reports whether the session at i may be notified now: it is
// not on screen, and the user did not silence notifications.
func (m *Model) mayNotify(i int) bool { return !m.watching(i) && m.hold == nil && !m.muted }

// notice delivers n if its status still holds.
func (m *Model) notice(n noticeMsg) tea.Cmd {
	s, i := m.byID(n.id)
	if s == nil || !s.Since.Equal(n.since) || !m.mayNotify(i) {
		return nil
	}

	name := s.Name
	if s.Remote != "" {
		name += " on " + s.Remote
	}

	text := name + " needs input"

	switch n.event {
	case config.EventFailed:
		text = name + ": the turn ended on an error"
	case config.EventDone:
		text = name + " is done"
	}

	var cmds []tea.Cmd

	if m.cfg.Notify {
		switch m.cfg.NotifyVia {
		case config.NotifyTerminal:
			cmds = append(cmds, tea.Raw(terminalNotice(os.Getenv("TMUX") != "", text)))
		case config.NotifyBell:
			cmds = append(cmds, tea.Raw("\a"))
		default:
			cmds = append(cmds, notify(text))
		}
	}

	if len(m.cfg.NotifyCommand) > 0 {
		cmds = append(cmds, runNotify(m.cfg.NotifyCommand, notifyEnv(os.Environ(), s, n.event, text)))
	}

	return tea.Batch(cmds...)
}

// terminalNotice is the escape sequence, OSC 9, that asks the terminal to
// show text as a notification, passed through tmux when inside it.
func terminalNotice(tmux bool, text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r):
			return -1
		case r == ';':
			// So that a name such as "4;1" is not read as another OSC 9 command.
			return ','
		}

		return r
	}, text)

	seq := "\x1b]9;" + text + "\x1b\\"
	// tmux passes on what is wrapped so, with each ESC doubled, when its
	// allow-passthrough option is on.
	if tmux {
		seq = "\x1bPtmux;" + strings.ReplaceAll(seq, "\x1b", "\x1b\x1b") + "\x1b\\"
	}

	return seq
}

// whenReady sends an agent that has just started, and is ready now, the
// first message of its queue, such as the prompt of the card it was started
// from. It is given a moment to show where that is typed.
func whenReady(s *session.Session, before agent.Status) tea.Cmd {
	if before != agent.Starting || s.Status != agent.Idle || len(s.Queue) == 0 || s.Paused {
		return nil
	}

	id, t := s.ID, s.Term

	return tea.Tick(readyAfter, func(time.Time) tea.Msg { return readyMsg{id, t} })
}

func (m *Model) handleTick(now time.Time) tea.Cmd {
	m.checkRead(now)

	var ready []tea.Cmd

	for i, s := range m.sessions {
		before := s.Status
		s.Tick(m.watching(i), now)
		ready = append(ready, whenReady(s, before))
	}

	// A question takes the whole status line: the notice waits for it to end.
	if _, asking := m.statusAsk(); m.pendingNotice != "" && !asking {
		m.Say(ui.Good.Reverse(true).Render(" " + m.pendingNotice + " "))
		m.pendingNotice = ""
	}

	m.tellLinks(now)

	if m.message != "" && now.Sub(m.messageAt) > messageFor {
		m.message = ""
	}

	m.ticks++
	if m.ticks%meterTicks == 0 {
		// The history the health view counts changes slowly: it is looked at
		// again every healthTicks, the rules at every look.
		if (m.mode == modeHealth || m.mode == modePalette && m.paletteFrom == modeHealth) && m.ticks%healthTicks == 0 {
			m.countHealth(now)
		} else if m.cfg.Health.Meter || m.mode == modeHealth {
			// The meter names the rule behind its level.
			m.health.rules = m.healthNow(now)
			m.meter = levelOf(m.health.rules)
		}
	}

	m.publish()
	m.inform()

	if err := m.history.Flush(now); err != nil && m.ticks%120 == 0 {
		m.sayAt(slog.LevelError, "could not write the history: "+err.Error())
	}
	// Nobody sees the panels of a terminal that is not in front: the work
	// tree is looked at again when it comes back. The board looks at the
	// work of every session while it is open, and so does the web cockpit,
	// whose page has the columns of the board, while it runs, and a PC
	// connected to a server.
	if m.ticks%refreshTicks == 0 {
		if !m.blurred {
			ready = append(ready, m.refresh())
		}

		if m.mode == modeBoard && !m.blurred || m.web != nil || m.server != nil && m.server.Connected() {
			ready = append(ready, m.pollBoard())
		}

		if m.mode == modeTimeline && !m.blurred && m.ticks%(refreshTicks*5) == 0 {
			ready = append(ready, m.pollTimeline())
		}
	}

	return tea.Batch(ready...)
}

func (m *Model) applyRefresh(msg refreshMsg) {
	m.loading = false
	list, work := msg.found.List, msg.found.Work
	m.files, m.filesMore, m.ignored = list.Files, list.More, list.Ignored
	m.tree().SetFiles(list.Files, list.Ignored)
	m.repo = work.Repo

	m.changesBase, m.commits, m.branch = msg.base, work.Commits, work.Branch
	if work.Lost {
		m.changesBase = ""
	}

	m.applyLog(work.Log)

	// Keep the cursor on the same file while the list changes around it,
	// unless this is another project altogether.
	var selected string

	if msg.dir != m.shown {
		m.shown, m.changeCursor, m.changeTop = msg.dir, 0, 0
	} else if m.changeCursor < len(m.changes) {
		selected = m.changes[m.changeCursor].Path
	}

	m.changes, m.changesMore = work.Changes, work.More
	for i, c := range m.changes {
		if c.Path == selected {
			m.changeCursor = i
		}
	}

	m.changeCursor = max(min(m.changeCursor, len(m.changes)-1), 0)

	// A file the agent changed that is no longer among the changes, as one
	// it committed, has no diff to open: it is not unread any more.
	// A look that failed lists nothing, and tells nothing of what left.
	if s := m.current(); s != nil && m.commit == "" && m.repo {
		changed := map[string]bool{}
		for _, c := range m.changes {
			changed[c.Path] = true
		}

		for path, at := range s.Touched {
			if !changed[path] && s.Unread(path) {
				s.MarkRead(path, at)
			}
		}
	}
}

// applyLog takes a fresh list of the commits, keeping the cursor on the same
// commit, and lets go of the one the changes were narrowed to when it is gone.
func (m *Model) applyLog(log []git.Commit) {
	var selected string
	if m.logCursor < len(m.log) {
		selected = m.log[m.logCursor].Hash
	}

	m.log = log
	found := false

	for i, c := range m.log {
		if c.Hash == selected {
			m.logCursor = i
		}

		found = found || c.Hash == m.commit
	}

	m.logCursor = max(min(m.logCursor, len(m.log)-1), 0)
	if m.commit != "" && !found {
		m.commit = ""
		m.say("the commit the changes were narrowed to is gone: showing them all")
	}
}

// narrow shows the changes of one commit only, or all of them again when it
// is empty. A commit is part of everything since the session started, so
// that is the view it is shown in.
func (m *Model) narrow(hash string) tea.Cmd {
	s := m.current()
	if s != nil && m.cutOff(s) {
		return nil
	}

	if hash != "" && s != nil {
		s.Uncommitted = false
	}

	m.commit = hash
	m.changeCursor, m.changeTop = 0, 0

	return m.refreshNow()
}

// change returns the change of a file, if it has one.
func (m *Model) change(path string) (git.Change, bool) {
	for _, c := range m.changes {
		if c.Path == path {
			return c, true
		}
	}

	return git.Change{}, false
}

// notify raises a desktop notification, where the system has a way to.
func notify(text string) tea.Cmd {
	return func() tea.Msg {
		if argv := notifier(runtime.GOOS, text); argv != nil {
			if path, err := exec.LookPath(argv[0]); err == nil {
				_ = exec.Command(path, argv[1:]...).Run()
			}
		}

		return nil
	}
}

// notifyTimeout is how long notify_command may run before it is stopped.
const notifyTimeout = 10 * time.Second

// runNotify runs the user's notify_command with env, its output thrown away.
func runNotify(argv, env []string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
		defer cancel()

		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Env = env
		// It runs in a process group of its own, stopped as a whole: with
		// sh -c, a hung program under the shell would outlive the timeout.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = time.Second

		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}

			return notifyFailedMsg{err}
		}

		return nil
	}
}

// notifyEnv is base without any CICORIA_ variable, which would belong to an
// outer cicoria, plus what notify_command is told about s.
func notifyEnv(base []string, s *session.Session, event, text string) []string {
	env := make([]string, 0, len(base)+6)
	for _, kv := range base {
		if !strings.HasPrefix(kv, "CICORIA_") {
			env = append(env, kv)
		}
	}

	return append(env,
		"CICORIA_EVENT="+event,
		"CICORIA_NAME="+s.Name,
		"CICORIA_AGENT="+s.Adapter.Name(),
		"CICORIA_DIR="+s.Dir,
		"CICORIA_TEXT="+text,
		"CICORIA_QUESTION="+s.Question,
	)
}

// notifier returns the command line that raises a desktop notification on
// the given system.
func notifier(goos, text string) []string {
	if goos == sysDarwin {
		// The text is handed over as an argument, not written into the
		// script, so that nothing in a session's name is run.
		return []string{
			"osascript",
			"-e", "on run argv",
			"-e", `display notification (item 1 of argv) with title "cicoria"`,
			"-e", "end run",
			"--", text,
		}
	}

	return []string{"notify-send", "--app-name=cicoria", appName, text}
}

// send passes a key to the agent on screen.
func (m *Model) send(k tea.KeyPressMsg) {
	s := m.current()
	if s == nil || s.Term == nil || s.Status == agent.Exited || m.unheard(s) {
		return
	}

	if m.scrollKey(s, k.String()) {
		return
	}

	now := time.Now()
	m.recordKey(s, k.String(), now)
	s.NoteInput(now)
	s.Term.SendKey(uv.Key(k))
}

// scrollKey scrolls the agent's screen through what has left it, a page at
// a time, unless the agent scrolls by itself. It reports whether the key
// was used for that; page down at the end is the agent's.
func (m *Model) scrollKey(s *session.Session, key string) bool {
	if s.Term.OwnsScrolling() {
		return false
	}

	page := max(m.layout().agent.h-1, 1)

	switch key {
	case keyPgUp, "shift+pgup":
		s.Term.Scroll(page)
		return true
	case keyPgDown, "shift+pgdown":
		if s.Term.Scrolled() == 0 {
			return false
		}

		s.Term.Scroll(-page)

		return true
	}

	return false
}

// errNoSession is shown when a command needs a session and there is none.
var errNoSession = errors.New("no session")
