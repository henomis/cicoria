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

// Package web serves the web cockpit: a page, for a phone as much as a
// desktop, that shows the sessions the user shares and passes back what is
// asked of them. It holds no state of its own beyond the last snapshot it
// was given; what is asked comes out of Actions for the workspace to do.
package web

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/git"
	"github.com/henomis/cicoria/internal/session"
	"github.com/henomis/cicoria/internal/ui"
)

// Snapshot is what the page shows: the shared sessions of the workspace.
type Snapshot struct {
	Workspace string `json:"workspace"`
	// Light says the agents draw for a light background.
	Light    bool      `json:"light"`
	Sessions []Session `json:"sessions"`
}

// Session is one shared session.
type Session struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Agent   string `json:"agent"`
	Project string `json:"project"`
	// Path is the directory the agent works in, as the user would write
	// it, and Worktree the name of the git worktree made for the session,
	// when one was.
	Path     string `json:"path"`
	Worktree string `json:"worktree,omitempty"`
	// Branch is the branch it works on, or its commit when on none, once
	// it has been read.
	Branch string `json:"branch,omitempty"`
	// Lane is the column of the board the session is in: needs, working,
	// review or settled.
	Lane string `json:"lane"`
	// Unseen says its turn ended while the user was elsewhere; Changed counts
	// the files the page lists, Commits the commits made since it started, and
	// Notes the notes on its code not sent yet: what there is to review.
	Unseen  bool `json:"unseen"`
	Changed int  `json:"changed"`
	Commits int  `json:"commits"`
	Notes   int  `json:"notes"`
	// Status is the session's status as the workspace shows it, and Since
	// when it got into it.
	Status  string    `json:"status"`
	Since   time.Time `json:"since"`
	Stalled bool      `json:"stalled"`
	// Background is how many subagents and workflows an idle agent left
	// running: it is not done before they are.
	Background int      `json:"background"`
	Queue      []string `json:"queue"`
	Paused     bool     `json:"paused"`
	// Running says the agent is there to be sent messages and keys.
	Running bool `json:"running"`
	// Control says the page may answer the agent, send it messages at once
	// and interrupt it; without it, the page watches and queues.
	Control bool `json:"control"`
	// Now says a message can be given to the agent at once; without it, it
	// can only be queued.
	Now bool `json:"now"`
	// Question is what the agent asks while it needs input, in its words,
	// and Tool what it is about to do or doing: what a question for
	// permission is about.
	Question string      `json:"question,omitempty"`
	Tool     *agent.Tool `json:"tool,omitempty"`
	// Prompt and Choices are the menu the agent draws while it needs
	// input: the line above it and the labels of its choices.
	Prompt  string   `json:"prompt,omitempty"`
	Choices []string `json:"choices,omitempty"`
	// Touched is how many files the agent changed in the session.
	Touched int `json:"touched"`
	// FromStart says the changes are counted from where the session
	// started; without it, they are what is not committed.
	FromStart bool `json:"fromStart"`
	// Answer is what the agent said at the end of its last turn, for the
	// agents that tell.
	Answer string `json:"answer"`
	// Screen is the text of the agent's screen, with the ANSI codes of its
	// colours, given only while a page looks at it.
	Screen string `json:"screen,omitempty"`
	// Reports says the agent tells what it says, so that there is a
	// conversation to show; without it, its screen is all there is.
	Reports bool `json:"reports"`
	// Rev is the revision of Thread, the conversation, which goes to the
	// page that looks at the session, apart: only what changed is sent.
	Rev    int             `json:"rev"`
	Thread []session.Entry `json:"-"`
	// Dir and Base say where the changes are read and what they are counted
	// from: an empty Base is what is not committed.
	Dir  string `json:"-"`
	Base string `json:"-"`
}

// Action is something the page asks of a session.
type Action struct {
	Session string
	// Kind is ActSend, ActQueue, ActUnqueue, ActChoose or ActInterrupt.
	Kind string
	// Text is the message. For ActUnqueue it is the message to take off
	// the queue, and for ActChoose the label of the choice; Index is where
	// the page saw it.
	Text  string
	Index int
	// Words is what to write in the choice, for one that is a field.
	Words string
	// Done takes what came of the action: nil when it was done, or why it
	// was not. It has room for one, so that answering never blocks.
	Done chan error
}

// Reply tells the page what came of the action.
func (a Action) Reply(err error) {
	if a.Done != nil {
		select {
		case a.Done <- err:
		default:
		}
	}
}

// replyWithin bounds the wait for the workspace to say what came of an
// action.
const replyWithin = 5 * time.Second

// What the page can ask.
const (
	ActSend      = "send"
	ActQueue     = "queue"
	ActUnqueue   = "unqueue"
	ActChoose    = "choose"
	ActInterrupt = "interrupt"
)

// heartbeat is how often an idle event stream is written to, so that a
// connection that is gone is noticed.
const heartbeat = 15 * time.Second

// writeTimeout is how long a stream write may take before the page is
// taken for gone.
const writeTimeout = 2 * heartbeat

//go:embed page
var page embed.FS

// Server is the running web cockpit.
type Server struct {
	srv     *http.Server
	url     string
	token   string
	local   bool
	actions chan Action
	errs    chan error
	done    chan struct{}

	mu sync.Mutex
	// snap is the last snapshot, data its JSON, and changed is closed when
	// they are replaced.
	snap    Snapshot
	data    []byte
	changed chan struct{}
	// watching counts the pages looking at the screen of each session, and
	// streams the event streams open.
	watching map[string]int
	streams  int
}

const (
	// tokenBytes is how much randomness the token of the link has.
	tokenBytes = 16
	// actionBuffer is how many actions of pages wait for the app.
	actionBuffer = 16
	// headerTimeout is how long a page has to send the headers of a request.
	headerTimeout = 10 * time.Second
	// idleTimeout is how long a connection is kept open between requests.
	idleTimeout = 2 * time.Minute
	// maxBody is the largest request a page may send.
	maxBody = 1 << 20
	// maxStreams is how many event streams may be open at once.
	maxStreams = 8
	// csp lets the page load only its own files, and no other page frame it.
	csp = "default-src 'self'; base-uri 'none'; frame-ancestors 'none'"
)

// Start listens on addr and serves the cockpit until Close, behind a
// token of its own. With a certificate and its key, it serves HTTPS.
func Start(addr, certFile, keyFile string) (*Server, error) {
	var tlsCfg *tls.Config

	if certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, err
		}

		tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}

	b := make([]byte, tokenBytes)
	_, _ = rand.Read(b)
	s := &Server{
		token:    hex.EncodeToString(b),
		actions:  make(chan Action, actionBuffer),
		errs:     make(chan error, 1),
		done:     make(chan struct{}),
		changed:  make(chan struct{}),
		data:     []byte(`{"workspace":"","sessions":[]}`),
		watching: map[string]int{},
	}

	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()

		return nil, fmt.Errorf("listener address %v is not TCP", ln.Addr())
	}

	scheme, host := "http", reachable(tcp)
	if tlsCfg != nil {
		scheme = "https"
		// A certificate made for a name and no address is reached by that name.
		if leaf := tlsCfg.Certificates[0].Leaf; leaf != nil && len(leaf.IPAddresses) == 0 &&
			len(leaf.DNSNames) > 0 && !strings.HasPrefix(leaf.DNSNames[0], "*") {
			host = net.JoinHostPort(leaf.DNSNames[0], strconv.Itoa(tcp.Port))
		}
	}

	// The token sits after #, so the browser never sends it to the server.
	s.url = fmt.Sprintf("%s://%s/#t=%s", scheme, host, s.token)
	s.local = tcp.IP.IsLoopback()

	mux := http.NewServeMux()
	// The page itself holds nothing: what it shows needs the token.
	static, _ := fs.Sub(page, "page")
	mux.Handle("GET /", noStore(http.FileServerFS(static)))
	mux.Handle("GET /events", s.guard(s.events))
	mux.Handle("GET /api/sessions/{id}/changes", s.guard(s.changes))
	mux.Handle("GET /api/sessions/{id}/diff", s.guard(s.diff))
	mux.Handle("POST /api/sessions/{id}/{kind}", s.guard(s.act))

	s.srv = &http.Server{
		Handler: secure(mux), TLSConfig: tlsCfg,
		ReadHeaderTimeout: headerTimeout, IdleTimeout: idleTimeout,
	}

	go func() {
		if tlsCfg != nil {
			_ = s.srv.ServeTLS(ln, "", "")
		} else {
			_ = s.srv.Serve(ln)
		}
	}()

	return s, nil
}

// reachable returns the address to give in the link: the one listened on,
// or, when that is every address of the machine, one another device can
// reach.
func reachable(addr *net.TCPAddr) string {
	ip := addr.IP
	if ip.IsUnspecified() {
		ip = outbound()
	}

	return net.JoinHostPort(ip.String(), strconv.Itoa(addr.Port))
}

// outbound returns the address of the machine on the network its traffic
// goes out to, which is where a phone is; a bridge of containers is not. A
// socket that is never written to says which one it is: nothing is sent.
// Without a route out, there is only this machine.
func outbound() net.IP {
	if conn, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		defer func() { _ = conn.Close() }()

		if a, ok := conn.LocalAddr().(*net.UDPAddr); ok && !a.IP.IsLoopback() {
			return a.IP
		}
	}

	return net.IPv4(127, 0, 0, 1) //nolint:mnd // the loopback address
}

// URL returns the link that opens the cockpit, token included.
func (s *Server) URL() string { return s.url }

// Local reports whether the cockpit listens only on this machine.
func (s *Server) Local() bool { return s.local }

// Actions returns what the page asks, in order.
func (s *Server) Actions() <-chan Action { return s.actions }

// Errors returns what went wrong serving a page, for the user to be told.
// One waits at most: others that come meanwhile are dropped.
func (s *Server) Errors() <-chan error { return s.errs }

func (s *Server) report(err error) {
	select {
	case s.errs <- err:
	default:
	}
}

// Done is closed when the server is closed.
func (s *Server) Done() <-chan struct{} { return s.done }

// Close stops serving; the token goes with it.
func (s *Server) Close() error {
	select {
	case <-s.done:
		return nil
	default:
	}

	close(s.done)

	return s.srv.Close()
}

// Publish replaces what the page shows. The pages are only told when it
// changed.
func (s *Server) Publish(snap Snapshot) {
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.snap = snap
	if bytes.Equal(data, s.data) {
		return
	}

	s.data = data
	close(s.changed)
	s.changed = make(chan struct{})
}

// Watching returns the sessions whose screen a page is looking at.
func (s *Server) Watching() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	var ids []string

	for id, n := range s.watching {
		if n > 0 {
			ids = append(ids, id)
		}
	}

	return ids
}

// guard lets through the requests that carry the token in a header. A
// token in the address is never taken: the page reads it from the link and
// clears it. A cookie would be sent to every port of the host, and another
// site cannot read the token to send it.
func (s *Server) guard(next http.HandlerFunc) http.Handler {
	return noStore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
			http.Error(w, "this link is not valid any more: open the one cicoria shows", http.StatusUnauthorized)
			return
		}

		next(w, r)
	}))
}

// secure keeps what is served from being framed, sniffed or sent on as a
// referrer. Any host name is served: a site whose name was turned to this
// machine's address cannot read the token, and every data route needs it.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// events streams the snapshots to a page, the current one first. A page
// that names a session in watch is also given the text of its screen.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}

	s.mu.Lock()
	if s.streams >= maxStreams {
		s.mu.Unlock()
		http.Error(w, "too many pages are open: close one", http.StatusServiceUnavailable)

		return
	}

	s.streams++

	id := r.URL.Query().Get("watch")
	if id != "" {
		s.watching[id]++
	}

	s.mu.Unlock()
	defer func() {
		s.mu.Lock()

		s.streams--
		if id != "" {
			if s.watching[id]--; s.watching[id] <= 0 {
				delete(s.watching, id)
			}
		}
		s.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")

	beat := time.NewTicker(heartbeat)
	defer beat.Stop()

	// sent is the revision of the conversation the page has.
	sent := 0

	// A page that is gone stops taking writes: the deadline frees its slot.
	rc := http.NewResponseController(w)
	deadline := func() { _ = rc.SetWriteDeadline(time.Now().Add(writeTimeout)) }

	for {
		s.mu.Lock()
		data, changed := s.data, s.changed
		thread := s.thread(id)
		s.mu.Unlock()

		deadline()

		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return
		}

		if news := threadNews(id, thread, &sent); news != nil {
			//nolint:gosec // JSON in an event stream, which no browser draws
			if _, err := fmt.Fprintf(w, "event: thread\ndata: %s\n\n", news); err != nil {
				return
			}
		}

		flusher.Flush()

		for waiting := true; waiting; {
			select {
			case <-changed:
				waiting = false
			case <-beat.C:
				deadline()

				if _, err := fmt.Fprint(w, ": beat\n\n"); err != nil {
					return
				}

				flusher.Flush()
			case <-r.Context().Done():
				return
			case <-s.done:
				return
			}
		}
	}
}

// thread returns the conversation of a session, if it is shared. It is
// called with mu held.
func (s *Server) thread(id string) []session.Entry {
	i := slices.IndexFunc(s.snap.Sessions, func(ss Session) bool { return ss.ID == id })
	if i < 0 {
		return nil
	}

	return s.snap.Sessions[i].Thread
}

// entry is one entry of a conversation as the page gets it.
type entry struct {
	session.Entry

	// HTML is what the agent said, drawn from its Markdown.
	HTML string `json:"html,omitempty"`
}

// threadNews is the event that tells the page what is new in a conversation
// since the revision sent, which it moves on, and nil when nothing is.
// First is the oldest entry still kept.
func threadNews(id string, thread []session.Entry, sent *int) []byte {
	news := struct {
		ID      string  `json:"id"`
		First   int     `json:"first"`
		Entries []entry `json:"entries"`
	}{ID: id}

	since := *sent

	for _, e := range thread {
		if e.Rev <= since {
			continue
		}

		*sent = max(*sent, e.Rev)

		out := entry{Entry: e}
		if e.Kind == session.EntryAgent {
			out.HTML, out.Text = markdown(e.Text), ""
		}

		news.Entries = append(news.Entries, out)
	}

	if len(news.Entries) == 0 {
		return nil
	}

	news.First = thread[0].N
	data, _ := json.Marshal(news) //nolint:errchkjson // plain values only

	return data
}

// md draws Markdown. It leaves out raw HTML and links that run a script, so
// that what an agent writes cannot act on the page. It is GFM, but its tables
// align with an attribute: the page's policy blocks styles.
var md = goldmark.New(goldmark.WithExtensions(extension.Linkify, extension.Strikethrough, extension.TaskList,
	extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute))))

func markdown(text string) string {
	var b bytes.Buffer
	if md.Convert([]byte(text), &b) != nil {
		return "<pre>" + html.EscapeString(text) + "</pre>"
	}

	return b.String()
}

// shared returns the session of the request, if it is shared.
func (s *Server) shared(r *http.Request) (Session, bool) {
	id := r.PathValue("id")

	s.mu.Lock()
	defer s.mu.Unlock()

	i := slices.IndexFunc(s.snap.Sessions, func(ss Session) bool { return ss.ID == id })
	if i < 0 {
		return Session{}, false
	}

	return s.snap.Sessions[i], true
}

// Status returns the changes of a shared session that a page may see. A
// session shared to watch shows no untracked file: one git does not ignore
// may hold a secret, such as a new .env.
func Status(ss Session) ([]git.Change, error) {
	list, err := git.Status(ss.Dir, ss.Base)
	if !ss.Control {
		list = slices.DeleteFunc(list, git.Change.Untracked)
	}

	return list, err
}

// change is one changed file as the page gets it.
type change struct {
	Path    string `json:"path"`
	Mark    string `json:"mark"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
}

func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	ss, ok := s.shared(r)
	if !ok {
		http.NotFound(w, r)
		return
	}

	list, err := Status(ss)
	if err != nil {
		http.Error(w, "not a git repository", http.StatusNotFound)
		return
	}

	out := []change{}
	for _, c := range list {
		out = append(out, change{c.Path, c.Mark(), c.Added, c.Deleted})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out) //nolint:errchkjson // the page may be gone
}

// diff gives the diff of one changed file. Only a file git lists as
// changed is shown, so that nothing else can be read through it.
func (s *Server) diff(w http.ResponseWriter, r *http.Request) {
	ss, ok := s.shared(r)
	if !ok {
		http.NotFound(w, r)
		return
	}

	list, err := Status(ss)
	path := r.URL.Query().Get("path")

	i := slices.IndexFunc(list, func(c git.Change) bool { return c.Path == path })
	if err != nil || i < 0 {
		http.NotFound(w, r)
		return
	}

	text, err := git.Diff(ss.Dir, list[i], ss.Base)
	if err != nil {
		s.report(fmt.Errorf("diff of %s: %w", path, err))
		http.Error(w, "git could not show this diff", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

// act passes what the page asks of a shared session to the workspace.
func (s *Server) act(w http.ResponseWriter, r *http.Request) {
	ss, ok := s.shared(r)
	if !ok {
		http.NotFound(w, r)
		return
	}

	var body struct {
		Text  string `json:"text"`
		Index int    `json:"index"`
		Words string `json:"words"`
	}

	decodeErr := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body)
	if decodeErr != nil && !errors.Is(decodeErr, io.EOF) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	a := Action{
		Session: r.PathValue("id"), Kind: r.PathValue("kind"),
		Text: body.Text, Index: body.Index, Words: ui.Clean(body.Words), Done: make(chan error, 1),
	}
	// What is typed to the agent presses no keys. The text of the others is
	// matched as it is.
	if a.Kind == ActSend || a.Kind == ActQueue {
		a.Text = ui.Clean(a.Text)
	}

	switch a.Kind {
	case ActSend, ActQueue, ActUnqueue, ActChoose, ActInterrupt:
	default:
		http.NotFound(w, r)
		return
	}

	if a.Text == "" && a.Kind != ActInterrupt {
		http.Error(w, "nothing to send", http.StatusBadRequest)
		return
	}
	// What reaches the agent at once needs control of the session, and the
	// agent there to take it.
	direct := a.Kind == ActSend || a.Kind == ActChoose || a.Kind == ActInterrupt
	if direct && !ss.Control {
		http.Error(w, "this session is shared to watch: queue the message instead", http.StatusForbidden)
		return
	}

	if direct && !ss.Running {
		http.Error(w, "the agent is not running: queue the message instead", http.StatusConflict)
		return
	}

	select {
	case s.actions <- a:
	case <-r.Context().Done():
		return
	case <-s.done:
		http.Error(w, "cicoria stopped the cockpit", http.StatusServiceUnavailable)
		return
	}

	select {
	case err := <-a.Done:
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	case <-time.After(replyWithin):
		http.Error(w, "cicoria did not answer in time: look at the session before trying again", http.StatusGatewayTimeout)
	case <-r.Context().Done():
	case <-s.done:
		http.Error(w, "cicoria stopped the cockpit", http.StatusServiceUnavailable)
	}
}
