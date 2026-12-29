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

package acp

import (
	"cmp"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	sdk "github.com/coder/acp-go-sdk"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/ipc"
	"github.com/henomis/cicoria/internal/ui"
)

// chat is the conversation with the agent. What is finished is printed above
// the program, where the terminal scrolls it; the view holds what still
// changes: the end of the text that comes, the tools at work, and the
// question or the field to write in.
type chat struct {
	client *client
	report func(agent.ACPEvent)
	// width and height are the terminal's, 0 until it tells.
	width, height int
	input         ui.Input
	hint          string
	// typed is when the user last typed a message, or tried to.
	typed time.Time
	// usage says to report how full the context is.
	usage bool
	// light says the terminal has a light background.
	light bool

	// session is empty until the agent is ready.
	session sdk.SessionId
	// loading is the conversation being continued, until it is open.
	loading sdk.SessionId
	// loadFailed says it was not opened, until a new one is.
	loadFailed          bool
	working, cancelling bool
	gone                bool

	// block is the text that comes, not yet printed.
	block block
	// answer is the last message of the turn, and answerID its ID.
	answer, answerID string
	tools            []*tool
	asks             []*ask
	// choice is the choice under the cursor of the first of asks.
	choice int

	// out are the lines still to print, in order, and printing says some are
	// on their way.
	out      []string
	printing bool
	// afterTool says the last thing printed is a tool, and another one goes
	// right under it.
	afterTool bool
}

// blockKind is whose words a block holds.
type blockKind int

const (
	blockMessage blockKind = iota
	blockThought
	// blockUser is a message of the user, in a conversation that continues.
	blockUser
)

type block struct {
	kind blockKind
	id   string
	// raw is as the agent sent it: an escape sequence can come in two parts.
	raw strings.Builder
}

// keyInterrupt stops the agent, clears the message or, with no agent any
// more, closes the chat.
const keyInterrupt = "ctrl+c"

// keySubmit sends the message but never answers a question: agent.ACPSubmit.
const keySubmit = "ctrl+j"

// answerHint is for a message, written or pasted, while a question is open.
const answerHint = "answer first, then send your message"

// keyAnswer takes the choice under the cursor at once: agent.ACPAnswer.
const keyAnswer = "ctrl+y"

// typingPause is how long after the last key of a message a key can answer a
// question, which may have opened under the user's fingers.
// shortcut: a second is a guess, change it if answers feel slow or a pause in
// typing still picks a choice.
const typingPause = time.Second

// markWidth is the room of the mark at the start of a row, such as "✓ ".
const markWidth = 2

// firstView is time enough for the first view to be drawn: Bubble Tea draws
// 60 times a second.
const firstView = 100 * time.Millisecond

// printedMsg says the lines that were on their way are printed.
type printedMsg struct{}

func newChat(c *client, report func(agent.ACPEvent)) *chat {
	return &chat{client: c, report: report, input: ui.Input{Prompt: "› ", Multiline: true}}
}

// Init implements tea.Model.
func (m *chat) Init() tea.Cmd { return m.listen }

// listen waits for what the client tells.
func (m *chat) listen() tea.Msg { return m.client.events.take() }

// Update implements tea.Model.
func (m *chat) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if m.height == 0 {
			// Lines printed before the first view is drawn go straight to
			// what the terminal scrolls: Bubble Tea takes that view to fill it.
			m.printing = true
			cmd = tea.Tick(firstView, func(time.Time) tea.Msg { return printedMsg{} })
		}

		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		cmd = m.key(msg)
	case tea.PasteMsg:
		m.input.Insert(msg.Content)

		if len(m.asks) > 0 {
			m.hint = answerHint
		}
	case printedMsg:
		m.printing = false
	case []any:
		for _, e := range msg {
			m.event(e)
		}

		cmd = m.listen
	}

	// What a question has too much of for the view is printed above it.
	if len(m.asks) > 0 && m.height > 0 && !m.asks[0].printed {
		if _, cut := m.askRows(m.viewRows()); cut {
			m.asks[0].printed = true
			m.print(m.askBody(m.asks[0])...)
		}
	}

	return m, tea.Batch(cmd, m.flush())
}

func (m *chat) event(e any) {
	switch e := e.(type) {
	case loadingMsg:
		m.loading = e.session
	case notContinuedMsg:
		m.opened("")
		m.loadFailed = true
		m.printError("The conversation could not be continued: " + string(e) + ". A new one starts.")
	case readyMsg:
		m.opened(e.session)
		m.loadFailed = false
		m.report(agent.ACPEvent{Event: agent.ACPReady})
	case updateMsg:
		if e.SessionId == m.session || e.SessionId == m.loading {
			m.update(e.Update)
		}
	case *ask:
		m.asked(e)
	case withdrawnMsg:
		if i := slices.Index(m.asks, e.ask); i >= 0 {
			m.closeAsk(i, "")
		}
	case endMsg:
		m.ended(e)
	case goneMsg:
		m.lost(e)
	}
}

// opened takes the session, and puts away what a conversation that was
// loaded leaves open.
func (m *chat) opened(session sdk.SessionId) {
	m.closeTurn()
	m.tools, m.loading, m.session = nil, "", session
}

// key handles a key press.
func (m *chat) key(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()
	m.hint = ""

	switch {
	case m.gone:
		if key == keyInterrupt || key == "ctrl+d" {
			return tea.Quit
		}

		return nil
	case len(m.asks) > 0:
		m.askKey(k)
		return nil
	}

	switch key {
	case "esc":
		if m.loading != "" {
			m.client.giveUp()
		} else {
			m.cancel()
		}
	case keyInterrupt:
		switch {
		case m.working:
			m.cancel()
		case m.input.Value() != "":
			m.input.Set("")
		case m.loadFailed:
			// It opens no new conversation either: end it, and tell cicoria not
			// to continue the old one again. It can take a while.
			go m.client.stop()
		case m.session == "":
			return tea.Quit
		default:
			m.hint = "ctrl+d closes the chat"
		}
	case "ctrl+d":
		if m.input.Value() == "" {
			return tea.Quit
		}

		m.typed = time.Now()
		m.input.Key(k)
	case "enter", keySubmit:
		m.submit()
	default:
		m.typed = time.Now()
		m.input.Key(k)
	}

	return nil
}

// submit sends what the user wrote, when the agent can take it.
func (m *chat) submit() {
	text := m.input.Value()

	switch {
	case strings.TrimSpace(text) == "":
		// cicoria may have sent it, and takes the agent to work on it.
		if m.session != "" && !m.working {
			m.report(agent.ACPEvent{Event: agent.ACPReady})
		}

		return
	case m.session == "":
		m.hint = "the agent is not ready yet"
		return
	case m.working:
		m.hint = "the agent is working: esc stops it"
		return
	}

	m.endBlock()
	m.input.Set("")
	m.working, m.tools, m.answer, m.answerID = true, nil, "", ""

	m.print(m.userLines(clean(text))...)
	m.report(agent.ACPEvent{Event: agent.ACPTurn, Text: text, Conversation: string(m.session)})
	m.client.prompt(m.session, text)
}

// userLines are the rows of a message of the user.
func (m *chat) userLines(text string) []string {
	lines := m.wrap(text)
	for i, l := range lines {
		lead := "  "
		if i == 0 {
			lead = ui.Accent.Render("› ")
		}

		lines[i] = lead + ui.Bold.Render(l)
	}

	return lines
}

// cancel stops the turn. Asked again, it tells the agent again.
func (m *chat) cancel() {
	if !m.working {
		return
	}

	m.cancelling = true

	if len(m.asks) > 0 {
		m.refuse()
		m.report(agent.ACPEvent{Event: agent.ACPWork})
	}

	m.client.cancel(m.session)
}

// refuse answers every open question with "cancelled".
func (m *chat) refuse() {
	for _, a := range m.asks {
		a.reply <- sdk.NewRequestPermissionOutcomeCancelled()
	}

	m.asks, m.choice = nil, 0
}

// asked takes a question of the agent. Those that wait come after it.
func (m *chat) asked(a *ask) {
	a.tool = m.tool(a.req.ToolCall)
	a.title, a.args, a.changes = a.tool.title, a.tool.args(a.tool.diffs), a.tool.changes()

	if m.session == "" || m.cancelling || m.gone || len(a.req.Options) == 0 {
		a.reply <- sdk.NewRequestPermissionOutcomeCancelled()
		return
	}

	a.tool.shown = a.tool.diffs

	m.asks = append(m.asks, a)
	if len(m.asks) == 1 {
		m.reportAsk()
	}
}

// reportAsk tells cicoria of the question on screen.
func (m *chat) reportAsk() {
	a := m.asks[0]
	m.report(agent.ACPEvent{Event: agent.ACPAsk, Text: a.title, Tool: a.tool.use()})
}

// askKey handles a key while a question is open.
func (m *chat) askKey(k tea.KeyPressMsg) {
	last := len(m.asks[0].req.Options) // Cancel

	switch key := k.String(); key {
	case "up":
		m.choice = max(m.choice-1, 0)
	case "down":
		m.choice = min(m.choice+1, last)
	case "enter":
		if !m.typing() {
			m.choose(m.choice)
		}
	case keyAnswer:
		m.choose(m.choice)
	case keySubmit:
		m.hint = answerHint
	case "esc", keyInterrupt:
		if m.working {
			m.cancel()
			return
		}

		m.refuse()
		m.report(agent.ACPEvent{Event: agent.ACPReady})
	default:
		if len(key) != 1 || key[0] < '1' || key[0] > '9' || int(key[0]-'1') > last {
			// It is no answer, but part of a message.
			m.typed, m.hint = time.Now(), answerHint
		} else if !m.typing() {
			m.choose(int(key[0] - '1'))
		}
	}
}

// typing reports whether a key that would answer belongs to a message the
// user is writing. Such a key starts the wait again.
func (m *chat) typing() bool {
	if time.Since(m.typed) >= typingPause {
		return false
	}

	m.typed, m.hint = time.Now(), answerHint

	return true
}

// choose answers the question on screen with option i. The one after the
// last is Cancel.
func (m *chat) choose(i int) {
	a := m.asks[0]
	label := a.labels()[i]

	if i < len(a.req.Options) {
		a.reply <- sdk.NewRequestPermissionOutcomeSelected(a.req.Options[i].OptionId)
	} else {
		a.reply <- sdk.NewRequestPermissionOutcomeCancelled()
	}

	m.closeAsk(0, label)
}

// closeAsk takes question i away, and goes on with the next one. choice is
// what the user answered, "" when they did not.
func (m *chat) closeAsk(i int, choice string) {
	t := m.asks[i].tool
	m.asks = slices.Delete(m.asks, i, i+1)

	if i > 0 {
		return
	}

	m.choice = 0

	if m.working {
		m.report(agent.ACPEvent{Event: agent.ACPWork, Tool: t.use(), Choice: choice})
	} else {
		m.report(agent.ACPEvent{Event: agent.ACPReady, Choice: choice})
	}

	if len(m.asks) > 0 {
		m.reportAsk()
	}
}

// update takes what the agent did. What the chat does not know is ignored.
func (m *chat) update(u sdk.SessionUpdate) {
	switch {
	case u.AgentMessageChunk != nil:
		m.text(u.AgentMessageChunk.Content, u.AgentMessageChunk.MessageId, blockMessage)
	case u.AgentThoughtChunk != nil:
		m.text(u.AgentThoughtChunk.Content, u.AgentThoughtChunk.MessageId, blockThought)
	case u.UserMessageChunk != nil && m.loading != "":
		m.text(u.UserMessageChunk.Content, u.UserMessageChunk.MessageId, blockUser)
	case u.UsageUpdate != nil:
		if m.usage && m.loading == "" {
			m.report(agent.ACPEvent{Event: agent.ACPUsage, Used: u.UsageUpdate.Used, Size: u.UsageUpdate.Size})
		}
	case u.ToolCall != nil:
		t := u.ToolCall
		m.tool(sdk.ToolCallUpdate{
			ToolCallId: t.ToolCallId, Title: sdk.PatchSet(t.Title), Name: sdk.PatchFromPtr(t.Name),
			Kind: sdk.PatchSet(t.Kind), Status: sdk.PatchSet(t.Status),
			Content: sdk.PatchSet(t.Content), Locations: sdk.PatchSet(t.Locations), RawInput: sdk.PatchSet(t.RawInput),
		})
	case u.ToolCallUpdate != nil:
		t := u.ToolCallUpdate
		m.tool(sdk.ToolCallUpdate{
			ToolCallId: t.ToolCallId, Title: t.Title, Name: t.Name,
			Kind: t.Kind, Status: t.Status, Content: t.Content, Locations: t.Locations, RawInput: t.RawInput,
		})
	}
}

// text adds a piece of a block.
func (m *chat) text(content sdk.ContentBlock, messageID *sdk.MessageId, kind blockKind) {
	if content.Text == nil {
		return
	}

	id := ""
	if messageID != nil {
		id = string(*messageID)
	}

	if m.block.kind != kind || m.block.id != id {
		if kind == blockUser {
			// The next turn can use the IDs of its tools again.
			m.closeTurn()
			m.tools = nil
		}

		m.endBlock()
		m.block.kind, m.block.id = kind, id
	}

	m.block.raw.WriteString(content.Text.Text)
}

// endBlock prints the text that came.
func (m *chat) endBlock() {
	b := &m.block
	text := strings.TrimSpace(clean(b.raw.String()))
	b.raw.Reset()

	if text == "" {
		return
	}

	if b.kind == blockMessage {
		// A message can go on after a thought or a tool, with the same ID.
		if b.id != "" && b.id == m.answerID {
			m.answer += "\n" + text
		} else {
			m.answer = text
		}

		m.answerID = b.id
	}

	if b.kind == blockMessage {
		// A conversation that continues is told again: that is not news.
		if m.loading == "" {
			m.report(agent.ACPEvent{Event: agent.ACPSaid, Text: text})
		}

		m.print(ui.MarkdownRows(text, !m.light, max(m.columns()-markWidth, 1))...)
	} else {
		m.print(m.blockLines(text)...)
	}
}

// blockLines are the rows of the text of the block, as it comes.
func (m *chat) blockLines(text string) []string {
	if m.block.kind == blockUser {
		return m.userLines(text)
	}

	lines := m.wrap(text)
	if m.block.kind == blockThought {
		for i, l := range lines {
			lines[i] = ui.Dim.Render(l)
		}
	}

	return lines
}

// tool takes what an update says of a tool, which is only what changed.
func (m *chat) tool(u sdk.ToolCallUpdate) *tool {
	i := slices.IndexFunc(m.tools, func(t *tool) bool { return t.id == u.ToolCallId })
	started := i < 0

	if started {
		m.endBlock()

		i = len(m.tools)
		m.tools = append(m.tools, &tool{id: u.ToolCallId})
	}

	t := m.tools[i]
	if v, ok := u.Name.Value(); ok {
		t.name = clip(oneLine(v), maxTitle)
	}

	if v, ok := u.Title.Value(); ok {
		t.title = bounded(strings.TrimSpace(visible(v)), maxTitle)
	}

	if t.title == "" {
		t.title = t.name
	}

	if t.title == "" {
		t.title = "a tool"
	}

	if v, ok := u.Kind.Value(); ok {
		t.kind = v
	}

	if v, ok := u.RawInput.Value(); ok {
		t.input = v
	}

	if v, ok := u.Content.Value(); ok {
		t.diffs = nil

		for _, c := range v {
			if c.Diff != nil {
				t.diffs = append(t.diffs, *c.Diff)
			}
		}
	}

	if v, ok := u.Locations.Value(); ok {
		t.locations = nil
		for _, l := range v {
			t.locations = append(t.locations, l.Path)
		}
	}

	// A question that is open is what cicoria must go on showing.
	if started && m.working && len(m.asks) == 0 {
		m.report(agent.ACPEvent{Event: agent.ACPWork, Tool: t.use()})
	}

	if status, _ := u.Status.Value(); !t.done {
		switch status {
		case sdk.ToolCallStatusCompleted:
			m.finish(t, ui.Good.Render("✓"), "")

			if !reflect.DeepEqual(t.diffs, t.shown) {
				m.out = append(m.out, m.cutRows(t.changes())...)
			}

			m.reportFiles(t)
		case sdk.ToolCallStatusFailed:
			m.finish(t, ui.Bad.Render("✕"), " · failed")
		default:
		}
	}

	return t
}

// finish prints the line of a tool that is done.
func (m *chat) finish(t *tool, mark, status string) {
	t.done = true
	line := m.toolLine(t, mark, status)

	if m.afterTool {
		m.out = append(m.out, line)
		return
	}

	m.print(line)
	m.afterTool = true
}

// toolLine is a tool on one row, with its status, which is never cut.
func (m *chat) toolLine(t *tool, mark, status string) string {
	room := max(m.columns()-markWidth-ansi.StringWidth(status), 1)
	return mark + " " + ansi.Truncate(oneLine(t.title), room, "…") + ui.Dim.Render(status)
}

// reportFiles tells cicoria which files a tool changed in this turn, and not
// in a conversation from before, which an agent can go on replaying.
//
// shortcut: what it replays once a new turn has started cannot be told from
// the work of the turn; compare the tools with the replay if an agent does so.
func (m *chat) reportFiles(t *tool) {
	if !m.working {
		return
	}

	files := make([]string, 0, len(t.diffs))
	for _, d := range t.diffs {
		files = append(files, d.Path)
	}

	if len(files) == 0 && t.kind == sdk.ToolKindEdit {
		files = t.locations
	}

	for i, f := range files {
		if !slices.Contains(files[:i], f) {
			m.report(agent.ACPEvent{Event: agent.ACPFile, File: f})
		}
	}
}

// closeTurn puts away what a turn that is over leaves open.
func (m *chat) closeTurn() {
	m.endBlock()
	m.refuse()

	for _, t := range m.tools {
		if !t.done {
			m.finish(t, ui.Bad.Render("✕"), " · not finished")
		}
	}

	m.working, m.cancelling = false, false
}

// ended takes the end of a turn.
func (m *chat) ended(e endMsg) {
	// Whatever the agent says, a turn the user stopped is not one that ended:
	// that would send the next message of the queue.
	stopped := e.reason == sdk.StopReasonCancelled || m.cancelling
	m.closeTurn()

	reason := ""

	switch {
	case stopped:
		m.print(ui.Dim.Render("Stopped."))
		m.report(agent.ACPEvent{Event: agent.ACPCancelled})

		return
	case e.err != nil:
		reason = errorText(e.err)
	case e.reason == sdk.StopReasonEndTurn:
		m.report(agent.ACPEvent{Event: agent.ACPEnd, Text: m.answer})
		return
	case e.reason == sdk.StopReasonRefusal:
		reason = "The agent refused to go on."
	case e.reason == sdk.StopReasonMaxTokens:
		reason = "The answer is cut: it reached the model's limit of tokens."
	case e.reason == sdk.StopReasonMaxTurnRequests:
		reason = "The agent stopped: it reached its limit of requests to the model for one turn."
	default:
		reason = "The agent stopped: " + string(e.reason)
	}

	m.printError(reason)
	m.report(agent.ACPEvent{Event: agent.ACPFailed})
}

// lost takes the end of the agent. The chat stays open, for the user to read
// why: cicoria may close the session with it.
func (m *chat) lost(e goneMsg) {
	if m.gone {
		return
	}

	failed, lost := m.working, m.loading != "" || m.loadFailed && !e.refused
	m.closeTurn()

	m.gone = true
	m.printError(e.reason)

	if text := strings.TrimSpace(tellable(e.stderr)); text != "" {
		lines := m.wrap(text)
		for i, l := range lines {
			lines[i] = ui.Dim.Render(l)
		}

		m.print(lines...)
	}

	if lost {
		m.printError("The conversation could not be continued: restart the session to start a new one.")
	}

	m.report(agent.ACPEvent{Event: agent.ACPGone, Text: tellable(e.reason), Failed: failed, Lost: lost})
}

func (m *chat) printError(text string) {
	lines := m.wrap(tellable(text))
	for i, l := range lines {
		lines[i] = ui.Bad.Render(l)
	}

	m.print(lines...)
}

// print puts lines above the view, after a blank one.
func (m *chat) print(lines ...string) {
	m.out = append(append(m.out, ""), lines...)
	m.afterTool = false
}

// step is how many lines are printed at once. The view leaves them that
// room: more would push the view itself into what the terminal scrolls. In a
// small pane the view takes the rows agent.ReadMenu looks at: see someChoices.
func (m *chat) step() int { return max(min(m.height/3, m.height-agent.MenuRows), 1) } //nolint:mnd // a third

// flush prints the next lines. Commands run side by side, so the lines after
// them wait.
func (m *chat) flush() tea.Cmd {
	if m.printing || len(m.out) == 0 || m.height == 0 {
		return nil
	}

	n := min(m.step(), len(m.out))
	text := strings.Join(m.out[:n], "\n")
	m.out, m.printing = m.out[n:], true

	if text == "" {
		text = " " // Bubble Tea prints no empty text
	}

	return tea.Sequence(tea.Println(text), func() tea.Msg { return printedMsg{} })
}

// columns is the room of a row. The last column stays empty: erasing the
// rest of a full row erases its last character.
func (m *chat) columns() int {
	if m.width == 0 {
		return 80 //nolint:mnd // the size of a terminal that does not tell
	}

	return max(m.width-1, 1)
}

// wrap cuts text in rows, which leave room for a mark.
func (m *chat) wrap(text string) []string {
	w := max(m.columns()-markWidth, 1)
	// Wrap leaves some rows with a dash too wide.
	return strings.Split(ansi.Hardwrap(ansi.Wrap(text, w, ""), w, true), "\n")
}

// viewRows is the most rows the view takes.
func (m *chat) viewRows() int { return max(m.height-m.step(), 1) }

// View implements tea.Model.
func (m *chat) View() tea.View {
	if m.height == 0 {
		return tea.NewView("")
	}

	limit := m.viewRows()

	var bottom []string
	if len(m.asks) > 0 {
		bottom, _ = m.askRows(limit)
	} else {
		bottom = m.inputRows(limit)
	}

	var top []string
	if text := strings.TrimSpace(clean(m.block.raw.String())); text != "" {
		top = append(append(top, ""), m.blockLines(text)...)
	}

	for _, t := range m.tools {
		if !t.done {
			top = append(top, m.toolLine(t, ui.Warn.Render("●"), ""))
		}
	}

	top = append(top, "")
	top = top[max(len(top)-max(limit-len(bottom), 0), 0):]

	return tea.NewView(strings.Join(append(top, bottom...), "\n"))
}

// askPrompt starts the row of a question.
const askPrompt = "Allow? "

// labels are the choices of the question, as they are drawn.
func (a *ask) labels() []string {
	labels := make([]string, 0, len(a.req.Options)+1)
	for _, o := range a.req.Options {
		// ReadMenu does not read a choice with no label.
		labels = append(labels, cmp.Or(oneLine(o.Name), oneLine(string(o.Kind)), "?"))
	}

	// With one choice alone, ReadMenu would look for a menu in the text of
	// the agent above.
	return append(labels, "Cancel")
}

// askRows draws the first question as agent.ReadMenu reads it: one row for
// the question, then one for each choice. What it is about is above that, or
// as much of it as there is room for: cut says some is missing.
func (m *chat) askRows(limit int) (rows []string, cut bool) {
	a := m.asks[0]
	w := m.columns()
	labels := a.labels()
	choices := make([]string, 0, len(labels))

	for i, label := range labels {
		cursor := "  "
		if i == m.choice {
			cursor = "❯ "
		}

		row := ansi.Truncate(fmt.Sprintf("%s%d. %s", cursor, i+1, label), w, "…")
		if i == m.choice {
			row = ui.Accent.Render(row)
		}

		choices = append(choices, row)
	}

	note := ui.Dim.Render(ansi.Truncate(cmp.Or(m.hint, "↑↓ and enter, or a number · esc stops the agent"), w, "…"))
	cutNote := ui.Warn.Render(ansi.Truncate("… cut: scroll up to read it whole", w, "…"))
	question := ui.Bold.Render(ansi.Truncate(askPrompt+oneLine(a.title), w, "…"))
	body := m.askBody(a)

	if len(choices)+askExtra > limit {
		if len(body) > 0 {
			note = cutNote
		}

		return m.someChoices(choices, note, question), len(body) > 0
	}

	rows = append(append([]string{question}, choices...), note)
	room := limit - len(rows)

	switch {
	case len(body) <= room:
		return append(body, rows...), false
	case room > 0:
		return append(append(body[:room-1:room-1], cutNote), rows...), true
	}

	rows[len(rows)-1] = cutNote

	return rows, true
}

// askExtra are the rows of a question that are no choices: the question and
// the note.
const askExtra = 2

// someChoices draws the choices by the cursor, when there is no room for all.
//
// ReadMenu must not take the text of the agent above for the choices that do
// not show. It lets one row by between two choices, so two rows that are none
// go over them. It looks for the last choice in the last rows of the screen:
// the view has all of those, or all but one, which is no menu alone. With no
// room for the two rows, the choice is written so that it does not read it.
//
// shortcut: the web cockpit reads the first choices as if they were all, and
// none once the cursor is past them; scroll the pane if agents ask so much.
func (m *chat) someChoices(choices []string, note, question string) []string {
	limit := m.viewRows()
	n := min(max(limit-askExtra, 1), len(choices))
	top := ui.Window(m.choice, 0, n, len(choices))
	rows := append([]string{note, question}, choices[top:top+n]...)

	if limit <= askExtra {
		rows[askExtra] = strings.Replace(rows[askExtra], ". ", " ", 1)
	}

	return rows[max(len(rows)-limit, 0):]
}

// askBody is what the row of a question has no room for: its title when it is
// not whole there, what the tool is given, and what it changes.
func (m *chat) askBody(a *ask) []string {
	var rows []string
	if line := oneLine(a.title); line != a.title || ansi.StringWidth(askPrompt+line) > m.columns() {
		rows = m.exact(a.title)
	}

	if a.args != "" {
		rows = append(rows, m.exact(a.args)...)
	}

	for _, r := range a.changes {
		for _, l := range m.exact(r.text) {
			rows = append(rows, r.style.Render(l))
		}
	}

	return rows
}

// exact cuts text the user approves in rows, and drops nothing. A row that
// goes on with a line is set in, or it could pass for another line. When it
// goes on with a new word it starts with the spaces before it, so that a word
// cut in two does not read as two words, nor two words as one.
func (m *chat) exact(text string) []string {
	var rows []string

	w := max(m.columns()-markWidth, 1)
	hang := strings.Repeat(" ", min(m.columns()-w, markWidth))

	for line := range strings.SplitSeq(text, "\n") {
		indent, start, width := "", 0, 0

		for i := 0; i < len(line); {
			cluster, n := ansi.FirstGraphemeCluster(line[i:], ansi.GraphemeWidth)

			for width+n > w && start < i {
				end := i
				if space := strings.LastIndexByte(line[start:i], ' '); space > 0 {
					if head := strings.TrimRight(line[start:start+space], " "); head != "" {
						end = start + len(head)
					}
				}

				rows = append(rows, indent+line[start:end])
				indent, start, width = hang, end, ansi.StringWidth(line[end:i])
			}

			width += n
			i += len(cluster)
		}

		rows = append(rows, indent+line[start:])
	}

	return rows
}

// cutRows cuts each row to the width of the pane.
func (m *chat) cutRows(rows []row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.style.Render(ansi.Truncate(r.text, m.columns(), "…"))
	}

	return out
}

// inputRows draws the status and the message the user writes.
func (m *chat) inputRows(limit int) []string {
	status := ""

	switch {
	case m.gone:
		status = "there is no agent any more · ctrl+c closes the chat"
	case m.hint != "":
		status = m.hint
	case m.cancelling:
		status = "stopping…"
	case m.working:
		status = "working… · esc stops the agent"
	case m.loading != "":
		status = "opening the conversation… · esc starts a new one"
	case m.loadFailed:
		status = "starting a new conversation… · ctrl+c stops the agent"
	case m.session == "":
		status = "starting the agent… · ctrl+c closes the chat"
	default:
		status = "enter sends · ctrl+d closes the chat"
	}

	view := strings.ReplaceAll(m.input.View(), "\t", "    ")
	rows := strings.Split(ansi.Hardwrap(view, m.columns(), true), "\n")

	n := max(min(len(rows), limit-1), 1)
	cursor := slices.IndexFunc(rows, func(r string) bool { return strings.Contains(r, "\x1b[7m") })
	top := ui.Window(max(cursor, 0), 0, n, len(rows))
	rows = rows[top : top+n]

	if limit > n {
		rows = slices.Insert(rows, 0, ui.Dim.Render(ansi.Truncate(status, m.columns(), "…")))
	}

	return rows
}

// clean makes text of the agent safe to show: without escape sequences,
// control characters, and those that turn the direction of the text, which
// could make a command read as another.
func clean(s string) string { return visible(ansi.Strip(s)) }

// tellable is clean for an error, or what the agent wrote on its way out: the
// agent has the key of the session, and can repeat it there.
func tellable(s string) string {
	s = clean(s)
	if key := os.Getenv(ipc.EnvKey); key != "" {
		s = strings.ReplaceAll(s, key, "…")
	}

	return s
}

// visible is clean for what the user approves: the text in an escape sequence
// stays, as a part of a command must not hide in one.
func visible(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\t", "    ").Replace(s)

	return strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}

		return r
	}, s)
}

// oneLine is visible text on one line.
func oneLine(s string) string { return strings.Join(strings.Fields(visible(s)), " ") }
