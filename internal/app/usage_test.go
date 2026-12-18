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
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/session"
)

func TestTokens(t *testing.T) {
	for n, want := range map[int]string{950: "950", 124000: "124k", 1000000: "1M", 1500000: "1.5M"} {
		if got := tokens(n); got != want {
			t.Errorf("tokens(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestRenderUsage keeps every row inside the box, with the bars aligned,
// and drops the bars when there is no room.
func TestRenderUsage(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)

	u := &agent.Usage{Context: 62, Window: 200000, Limits: []agent.Limit{
		{Label: "5h", Percent: 31, Resets: now.Add(2 * time.Hour)},
		{Label: "week", Percent: 95, Resets: now.Add(72 * time.Hour)},
	}}
	for _, w := range []int{32, 16} {
		rows := renderUsage(u, rect{0, 0, w, usageH(u)}, now)
		if len(rows) != usageH(u) {
			t.Fatalf("width %d: %d rows", w, len(rows))
		}

		for _, r := range rows {
			if ansi.StringWidth(r) != w {
				t.Errorf("width %d: row %q is %d wide", w, ansi.Strip(r), ansi.StringWidth(r))
			}
		}
	}

	rows := renderUsage(u, rect{0, 0, 40, usageH(u)}, now)
	if got := ansi.Strip(rows[2]); got != "│5h    █████··········· 31% · 2h0m     │" {
		t.Errorf("5h row = %q", got)
	}

	if got := ansi.Strip(rows[3]); got != "│week  ███████████████· 95% · 3d0h     │" {
		t.Errorf("week row = %q", got)
	}

	// The longest label still leaves its text whole.
	u.Limits = append(u.Limits, agent.Limit{Label: "spend", Percent: 42, Resets: now.Add(72 * time.Hour)})

	rows = renderUsage(u, rect{0, 0, 40, usageH(u)}, now)
	if got := ansi.Strip(rows[4]); got != "│spend ███████········· 42% · 3d0h     │" {
		t.Errorf("spend row = %q", got)
	}

	// A limit that has reset has no countdown, and no dot before it.
	u.Limits = []agent.Limit{{Label: "5h"}}

	rows = renderUsage(u, rect{0, 0, 40, usageH(u)}, now)
	if got := ansi.Strip(rows[2]); !strings.HasSuffix(strings.TrimRight(got, " │"), "0%") {
		t.Errorf("reset row = %q", got)
	}
}

// TestUsageLimits shows the account's limits with any session's context,
// those that reset since at 0%, and drops nothing for the height.
func TestUsageLimits(t *testing.T) {
	s := session.New("1", "s", "/p", agent.NewClaude(nil))

	m := &Model{cfg: config.Config{Usage: true}, sessions: []*session.Session{s}}
	if m.usage() != nil {
		t.Error("a box before the agent reported")
	}

	s.Usage = &agent.Usage{Context: 5, Window: 1000}

	if u := m.usage(); u == nil || len(u.Limits) != 0 || usageH(u) != 5 {
		t.Errorf("before any limits: %+v", u)
	}

	m.limits = []agent.Limit{
		{Label: "5h", Percent: 40, Resets: time.Now().Add(-time.Minute)},
		{Label: "week", Percent: 20, Resets: time.Now().Add(time.Hour)},
	}
	// The 5h limit has reset: it shows 0% and no countdown.
	if u := m.usage(); u == nil || len(u.Limits) != 2 || u.Limits[0] != (agent.Limit{Label: "5h"}) ||
		u.Limits[1].Percent != 20 || u.Context != 5 || usageH(u) != 5 {
		t.Errorf("with limits: %+v", u)
	}

	m.cfg.Usage = false
	if m.usage() != nil {
		t.Error("a box with usage off")
	}
}

// TestUsageModel shows the model and the effort on the first row, each
// only when reported, and cuts the effort first when the box is narrow.
func TestUsageModel(t *testing.T) {
	for _, c := range []struct {
		model, effort, want string
		w                   int
	}{
		{"Opus 5.5", "medium", "│Opus 5.5 · medium", 40},
		{"Opus 5.5", "", "│Opus 5.5 ", 40},
		{"", "", "│ctx", 40},
		{"Opus 5.5", "medium", "│Opus 5.5 · med…│", 17},
	} {
		u := &agent.Usage{Window: 1000, Model: c.model, Effort: c.effort}

		box := renderUsage(u, rect{0, 0, c.w, usageH(u)}, time.Now())
		if got := ansi.Strip(box[1]); !strings.HasPrefix(got, c.want) {
			t.Errorf("first row %q, want %q", got, c.want)
		}
	}
}

// TestUsagePercentPadding pads a one-digit percent with a space, not a zero.
func TestUsagePercentPadding(t *testing.T) {
	u := &agent.Usage{Context: 5, Window: 1000}

	rows := renderUsage(u, rect{0, 0, 30, usageH(u)}, time.Now())
	if got := ansi.Strip(rows[1]); !strings.Contains(got, "  5% · 50/1k") {
		t.Errorf("ctx row = %q", got)
	}
}

// TestResets says how long until a limit resets, in minutes, hours or days.
func TestResets(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	for d, want := range map[time.Duration]string{
		42 * time.Minute:             "42m",
		2*time.Hour + 5*time.Minute:  "2h5m",
		4*24*time.Hour + 7*time.Hour: "4d7h",
		-time.Minute:                 "0m",
		// Rounding up to the minute moves to the next unit.
		59*time.Minute + 30*time.Second:                "1h0m",
		23*time.Hour + 59*time.Minute + 30*time.Second: "1d0h",
	} {
		if got := resets(now.Add(d), now); got != want {
			t.Errorf("resets(%v) = %q, want %q", d, got, want)
		}
	}

	if resets(time.Time{}, now) != "" {
		t.Error("a zero time has a countdown")
	}
}

// TestMergeLimits keeps a limit a report leaves out, and updates the others
// in place.
func TestMergeLimits(t *testing.T) {
	five := agent.Limit{Label: "5h", Percent: 4}
	week := agent.Limit{Label: "week", Percent: 20}

	known := mergeLimits(nil, []agent.Limit{five, week})
	known = mergeLimits(known, []agent.Limit{{Label: "week", Percent: 21}})

	if len(known) != 2 || known[0] != five || known[1].Percent != 21 {
		t.Errorf("limits %+v", known)
	}
}
