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

package web

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/henomis/cicoria/internal/session"
)

// bearer is a client that sends the token of the link.
type bearer struct {
	http.Client

	token string
}

func (b *bearer) Do(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+b.token)
	return b.Client.Do(req)
}

func (b *bearer) Get(url string) (*http.Response, error) {
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	return b.Do(req)
}

func (b *bearer) Post(url, contentType string, body io.Reader) (*http.Response, error) {
	req, _ := http.NewRequest(http.MethodPost, url, body)
	req.Header.Set("Content-Type", contentType)

	return b.Do(req)
}

// start runs a server and returns it with a client that has its token.
func start(t *testing.T) (*Server, *bearer, string) {
	t.Helper()

	s, err := Start("127.0.0.1:0", "", "")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = s.Close() })

	u, _ := url.Parse(s.URL())
	if u.RawQuery != "" || !strings.HasPrefix(u.Fragment, "t=") {
		t.Fatalf("link = %s: the token belongs after #", s.URL())
	}

	return s, &bearer{token: strings.TrimPrefix(u.Fragment, "t="), Client: http.Client{Timeout: 5 * time.Second}}, "http://" + u.Host
}

func TestTokenIsNeeded(t *testing.T) {
	s, c, base := start(t)
	if !s.Local() {
		t.Error("127.0.0.1 is not local")
	}
	// The page and its files hold nothing; a token in the address is never
	// taken.
	for path, want := range map[string]int{
		"/":                                    http.StatusOK,
		"/app.js":                              http.StatusOK,
		"/events":                              http.StatusUnauthorized,
		"/events?t=" + c.token:                 http.StatusUnauthorized,
		"/api/sessions/a/changes?t=" + c.token: http.StatusUnauthorized,
	} {
		r, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}

		_ = r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: %s, want %d", path, r.Status, want)
		}
	}
	// The stream takes the token in a header.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events", nil)

	r, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Errorf("/events with the token: %s", r.Status)
	}
}

// TestHeaders sends the security headers with every answer.
func TestHeaders(t *testing.T) {
	_, _, base := start(t)

	r, err := http.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}

	_ = r.Body.Close()
	for k, v := range map[string]string{
		"Content-Security-Policy": csp,
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
	} {
		if got := r.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

// TestStreamCap refuses an event stream past the most that may be open.
func TestStreamCap(t *testing.T) {
	_, c, base := start(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	open := func() *http.Response {
		t.Helper()

		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events", nil)

		r, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		return r
	}

	var first *http.Response

	for i := range maxStreams {
		r := open()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("stream %d: %s", i+1, r.Status)
		}
		// The first event says the stream is counted.
		_, _ = bufio.NewReader(r.Body).ReadString('\n')

		if first == nil {
			first = r
		} else {
			defer func() { _ = r.Body.Close() }()
		}
	}

	r := open()
	_ = r.Body.Close()

	if r.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("one stream too many: %s", r.Status)
	}
	// A stream that is closed makes room for another.
	_ = first.Body.Close()

	for range 50 {
		if r = open(); r.StatusCode == http.StatusOK {
			break
		}

		_ = r.Body.Close()

		time.Sleep(20 * time.Millisecond)
	}

	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Errorf("after one closed: %s", r.Status)
	}
}

// TestTLS serves HTTPS with a certificate, and gives a link by its name.
func TestTLS(t *testing.T) {
	cert, key := selfSigned(t, "box.example")

	s, err := Start("127.0.0.1:0", cert, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	u, _ := url.Parse(s.URL())
	if u.Scheme != "https" || u.Hostname() != "box.example" {
		t.Fatalf("link = %s", s.URL())
	}

	pool := x509.NewCertPool()
	data, _ := os.ReadFile(cert)
	pool.AppendCertsFromPEM(data)

	// The name is turned to the address listened on, as DNS would.
	c := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:"+u.Port())
		},
	}}

	r, err := c.Get(s.URL())
	if err != nil {
		t.Fatal(err)
	}

	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Errorf("page over https: %s", r.Status)
	}
}

// selfSigned writes a certificate for name and its key, and returns their paths.
func selfSigned(t *testing.T, name string) (string, string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{name}, NotAfter: time.Now().Add(time.Hour)}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	_ = os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	_ = os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600)

	return certPath, keyPath
}

// TestEvents streams a snapshot, then the next one.
func TestEvents(t *testing.T) {
	s, c, base := start(t)
	s.Publish(Snapshot{Workspace: "~/p", Sessions: []Session{{ID: "a", Name: "claude-1", Status: "idle"}}})

	r, err := c.Get(base + "/events?watch=a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()

	lines := bufio.NewScanner(r.Body)

	next := func() string {
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				return data
			}
		}

		t.Fatal("the stream ended")

		return ""
	}
	if got := next(); !strings.Contains(got, `"name":"claude-1"`) || !strings.Contains(got, `"status":"idle"`) {
		t.Errorf("first event = %s", got)
	}

	if got := s.Watching(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("watching = %v", got)
	}

	s.Publish(Snapshot{Workspace: "~/p", Sessions: []Session{{ID: "a", Name: "claude-1", Status: "working"}}})

	if got := next(); !strings.Contains(got, `"status":"working"`) {
		t.Errorf("second event = %s", got)
	}
}

func TestActions(t *testing.T) {
	s, c, base := start(t)
	s.Publish(Snapshot{Sessions: []Session{
		{ID: "a", Running: true, Control: true},
		{ID: "b", Control: true},
		{ID: "w", Running: true},
	}})

	post := func(path, body string) (int, string) {
		t.Helper()

		r, err := c.Post(base+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}

		defer func() { _ = r.Body.Close() }()

		text, _ := io.ReadAll(r.Body)

		return r.StatusCode, strings.TrimSpace(string(text))
	}
	// answer plays the workspace: it takes the next action and says what
	// came of it.
	answer := func(want Action, err error) {
		t.Helper()

		select {
		case a := <-s.Actions():
			a.Reply(err)

			a.Done = nil
			if a != want {
				t.Errorf("action = %+v, want %+v", a, want)
			}
		case <-time.After(time.Second):
			t.Error("no action came")
		}
	}

	// What the workspace answers is what the page is told.
	go answer(Action{Session: "a", Kind: ActQueue, Text: "run the tests"}, nil)

	if code, _ := post("/api/sessions/a/queue", `{"text":"run the tests"}`); code != http.StatusNoContent {
		t.Errorf("queue: %d", code)
	}

	go answer(Action{Session: "a", Kind: ActChoose, Text: "Yes", Index: 0}, errors.New("the question changed"))

	if code, why := post("/api/sessions/a/choose", `{"text":"Yes","index":0}`); code != http.StatusConflict || why != "the question changed" {
		t.Errorf("choose: %d %q", code, why)
	}

	go answer(Action{Session: "a", Kind: ActInterrupt}, nil)

	if code, _ := post("/api/sessions/a/interrupt", ``); code != http.StatusNoContent {
		t.Errorf("interrupt: %d", code)
	}

	for path, want := range map[string]int{
		"/api/sessions/c/send":  http.StatusNotFound,
		"/api/sessions/a/close": http.StatusNotFound,
		"/api/sessions/a/key":   http.StatusNotFound,
		// An agent that is not running is only queued for.
		"/api/sessions/b/send":      http.StatusConflict,
		"/api/sessions/b/choose":    http.StatusConflict,
		"/api/sessions/b/interrupt": http.StatusConflict,
		// A session shared to watch is only queued for.
		"/api/sessions/w/send":      http.StatusForbidden,
		"/api/sessions/w/choose":    http.StatusForbidden,
		"/api/sessions/w/interrupt": http.StatusForbidden,
	} {
		if code, _ := post(path, `{"text":"y"}`); code != want {
			t.Errorf("%s: %d, want %d", path, code, want)
		}
	}

	if code, _ := post("/api/sessions/a/send", `{}`); code != http.StatusBadRequest {
		t.Errorf("nothing to send: %d", code)
	}

	// What is typed to the agent carries no keys, however it gets there.
	const keys = `\u001b[201~\u001b[Z\u0003`

	go answer(Action{Session: "w", Kind: ActQueue, Text: "a\n\tb"}, nil)

	if code, _ := post("/api/sessions/w/queue", `{"text":"a\n\t`+keys+`b"}`); code != http.StatusNoContent {
		t.Errorf("queue with keys: %d", code)
	}

	go answer(Action{Session: "a", Kind: ActSend, Text: "hi"}, nil)

	if code, _ := post("/api/sessions/a/send", `{"text":"`+keys+`hi"}`); code != http.StatusNoContent {
		t.Errorf("send with keys: %d", code)
	}

	go answer(Action{Session: "a", Kind: ActChoose, Text: "Type here", Words: "blue"}, nil)

	if code, _ := post("/api/sessions/a/choose", `{"text":"Type here","words":"`+keys+`blue"}`); code != http.StatusNoContent {
		t.Errorf("words with keys: %d", code)
	}

	if code, _ := post("/api/sessions/w/queue", `{"text":"`+keys+`"}`); code != http.StatusBadRequest {
		t.Errorf("only keys: %d", code)
	}

	// Watching still lets a queued message be taken back.
	go answer(Action{Session: "w", Kind: ActUnqueue, Text: "old", Index: 1}, nil)

	if code, _ := post("/api/sessions/w/unqueue", `{"text":"old","index":1}`); code != http.StatusNoContent {
		t.Errorf("unqueue: %d", code)
	}
}

// The page's policy blocks styles, so a table aligns with an attribute.
func TestMarkdownTable(t *testing.T) {
	got := markdown("| a | b |\n|--:|:-:|\n| 1 | ~~2~~ |\n")
	if strings.Contains(got, "style=") || !strings.Contains(got, `<td align="right">1`) || !strings.Contains(got, `<td align="center"><del>2`) {
		t.Errorf("table = %s", got)
	}
}

// TestDiff shows the changes of a shared session, and nothing outside them.
func TestDiff(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "new.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, c, base := start(t)
	s.Publish(Snapshot{Sessions: []Session{{ID: "a", Dir: dir, Control: true}}})

	get := func(path string) (int, string) {
		t.Helper()

		r, err := c.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}

		defer func() { _ = r.Body.Close() }()

		body, _ := io.ReadAll(r.Body)

		return r.StatusCode, string(body)
	}
	if code, body := get("/api/sessions/a/changes"); code != http.StatusOK || !strings.Contains(body, `"path":"new.go"`) {
		t.Errorf("changes: %d %s", code, body)
	}

	if code, body := get("/api/sessions/a/diff?path=new.go"); code != http.StatusOK || !strings.Contains(body, "+package main") {
		t.Errorf("diff: %d %s", code, body)
	}

	if code, _ := get("/api/sessions/a/diff?path=" + url.QueryEscape("/etc/passwd")); code != http.StatusNotFound {
		t.Errorf("a file that is not a change: %d", code)
	}

	if code, _ := get("/api/sessions/b/changes"); code != http.StatusNotFound {
		t.Errorf("a session that is not shared: %d", code)
	}
	// A session shared to watch shows no untracked file.
	s.Publish(Snapshot{Sessions: []Session{{ID: "a", Dir: dir, Control: true}, {ID: "w", Dir: dir}}})

	if code, body := get("/api/sessions/w/changes"); code != http.StatusOK || strings.Contains(body, "new.go") {
		t.Errorf("changes shared to watch: %d %s", code, body)
	}

	if code, _ := get("/api/sessions/w/diff?path=new.go"); code != http.StatusNotFound {
		t.Errorf("diff of an untracked file shared to watch: %d", code)
	}
}

// TestEveryAddress gives a link a phone can follow, not the address listened on.
func TestEveryAddress(t *testing.T) {
	s, err := Start("0.0.0.0:0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	u, err := url.Parse(s.URL())
	if err != nil {
		t.Fatal(err)
	}

	if u.Hostname() == "0.0.0.0" || u.Port() == "0" {
		t.Errorf("link = %s", s.URL())
	}

	t.Log(s.URL())
}

// TestThread gives a page the conversation of the session it looks at, then
// only what changed in it, and nothing in it that could act on the page.
func TestThread(t *testing.T) {
	s, c, base := start(t)
	publish := func(rev int, thread ...session.Entry) {
		s.Publish(Snapshot{Sessions: []Session{{ID: "a", Rev: rev, Thread: thread}, {ID: "b", Rev: 1, Thread: []session.Entry{
			{N: 1, Rev: 1, Kind: session.EntryUser, Text: "not for this page"},
		}}}})
	}
	user := session.Entry{N: 3, Rev: 3, Kind: session.EntryUser, Text: "<b>hi</b>"}
	said := session.Entry{N: 4, Rev: 4, Kind: session.EntryAgent, Text: "**bold** <script>x</script> [l](javascript:x)"}
	publish(4, user, said)

	r, err := c.Get(base + "/events?watch=a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()

	lines := bufio.NewScanner(r.Body)
	next := func() string {
		for lines.Scan() {
			if lines.Text() == "event: thread" && lines.Scan() {
				return lines.Text()
			}
		}

		t.Fatal("the stream ended")

		return ""
	}

	got := next()
	for _, want := range []string{`"id":"a"`, `"first":3`, `"n":3`, `"n":4`, `\u003cstrong\u003ebold`} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not in %s", want, got)
		}
	}

	if strings.Contains(got, "script") || strings.Contains(got, "not for this page") {
		t.Errorf("the page got what it should not: %s", got)
	}

	said.Rev, said.Text = 5, "more"
	publish(5, user, said)

	if got = next(); strings.Contains(got, `"n":3`) || !strings.Contains(got, "more") {
		t.Errorf("second event = %s", got)
	}
}
