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
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/session"
)

func TestRenderAbout(t *testing.T) {
	long := &session.Session{Name: "PROJ-1", Description: strings.Repeat("some words ", 80) + "\n\tend"}
	for _, r := range []rect{{w: 32, h: 30}, {w: 26, h: 4}, {w: 26, h: 3}} {
		box := renderAbout(long, r)
		if len(box) != r.h {
			t.Fatalf("%+v: %d rows", r, len(box))
		}

		for _, row := range box {
			if w := ansi.StringWidth(row); w != r.w {
				t.Errorf("%+v: a row of %d cells: %q", r, w, ansi.Strip(row))
			}
		}
	}

	text := func(s *session.Session, r rect) string { return ansi.Strip(strings.Join(renderAbout(s, r), "\n")) }
	if got := text(long, rect{w: 32, h: 6}); strings.Count(got, "…") != 1 {
		t.Errorf("a text that is cut does not say so once:\n%s", got)
	}
	// It does so after text, not on the empty line under a title.
	titled := &session.Session{Name: "a", Description: "the title\n\nthe rest\nand more"}
	if got := text(titled, rect{w: 32, h: 4}); !strings.Contains(got, "the title…") {
		t.Errorf("got:\n%s", got)
	}
	// One that fits is whole, and does nothing to the terminal.
	got := text(&session.Session{Name: "a", Description: "\x1b[31mhi\x1b[m\a\tyou"}, rect{w: 32, h: 5})
	if !strings.Contains(got, "│ hi    you ") || strings.Contains(got, "…") || strings.Contains(got, "\a") {
		t.Errorf("got:\n%s", got)
	}

	if short := text(&session.Session{Name: "a"}, rect{w: 32, h: 5}); !strings.Contains(short, "no description · e adds one") {
		t.Errorf("got:\n%s", short)
	}
	// What it says fits the narrower panels.
	if shorter := text(&session.Session{Name: "a"}, rect{w: 26, h: 5}); !strings.Contains(shorter, "no description") || !strings.Contains(shorter, "adds one") {
		t.Errorf("got:\n%s", shorter)
	}
}

// TestDescribing shows descriptions in place of the files for as long as the
// sessions panel has the keys, and leaves everything else where it is.
func TestDescribing(t *testing.T) {
	for _, meter := range []bool{false, true} {
		m := &Model{width: 140, height: 40, cfg: config.Config{Prefix: "ctrl+a"}}

		m.cfg.Health.Meter = meter
		for _, name := range []string{"one", "two"} {
			m.sessions = append(m.sessions, session.New(name, name, "/w", agent.NewGeneric(name, []string{"true"})))
		}

		before := m.layout()
		same := func(when string) {
			t.Helper()

			if l := m.layout(); l != before {
				t.Errorf("%s: the layout is %+v, want %+v", when, l, before)
			}
		}

		m.focus = focusSessions

		same("with no description at all")

		m.sessions[1].Description = "the webhook retries"
		want := before
		want.about, want.files = before.files, rect{}
		// The first session has none: the files do not come back for it.
		for i := range m.sessions {
			m.sessionCursor = i
			if l := m.layout(); l != want {
				t.Errorf("on session %d: the layout is %+v, want %+v", i, l, want)
			}
		}

		m.sessions[1].Status = agent.NeedsInput
		if l := m.layout(); l != want {
			t.Error("a session that needs input is not described")
		}

		// A click there does nothing: no file is under it.
		m.handleMouse(tea.MouseClickMsg{X: want.about.x + 2, Y: want.about.y + 1, Button: tea.MouseLeft})

		if m.focus != focusSessions {
			t.Error("a click on the description left the panel")
		}

		m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})

		if m.focus != focusFiles {
			t.Errorf("tab went to %d, not to the files", m.focus)
		}

		same("in the files panel")

		m.focus = focusSessions
		m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
		same("out of the panel")
	}
}
