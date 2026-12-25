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
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/ui"
)

// Where a usage bar turns yellow and red, in percent.
const (
	usageRaised = 70
	usageHigh   = 90
)

// usage is what the usage box shows for the session on screen, or nil when
// it has nothing to show: its context, and the account's limits. A limit
// whose time to reset has come shows 0% until an agent reports it again.
func (m *Model) usage() *agent.Usage {
	s := m.current()
	if s == nil || s.Usage == nil || !m.cfg.Usage {
		return nil
	}

	// The account of a server may be another one: its limits are as it says.
	if s.Remote != "" {
		return s.Usage
	}

	u := *s.Usage
	u.Limits = nil

	// The limits are those of the Claude account, not of an ACP agent's.
	if isACP(s.Adapter) {
		return &u
	}

	now := time.Now()
	for _, l := range m.limits {
		if !l.Resets.IsZero() && !l.Resets.After(now) {
			l = agent.Limit{Label: l.Label}
		}

		u.Limits = append(u.Limits, l)
	}

	return &u
}

// mergeLimits updates the limits known with those reported: a report may
// leave one out, and that does not mean it is gone.
func mergeLimits(known, reported []agent.Limit) []agent.Limit {
	for _, l := range reported {
		if i := slices.IndexFunc(known, func(k agent.Limit) bool { return k.Label == l.Label }); i >= 0 {
			known[i] = l
		} else {
			known = append(known, l)
		}
	}

	return known
}

// usageH is the height of the usage box: the model when reported, the
// context, the limits, room for the two there usually are, so that the box
// keeps its height when they come, and the border.
func usageH(u *agent.Usage) int {
	h := max(len(u.Limits), 2) + 3
	if usageModel(u) != "" {
		h++
	}

	return h
}

// usageModel is the model and its effort, each when reported.
func usageModel(u *agent.Usage) string {
	return strings.Join(slices.DeleteFunc([]string{u.Model, u.Effort}, func(s string) bool { return s == "" }), " · ")
}

// renderUsage draws how full the context is and how much of each usage
// limit is used, the bars all as wide as there is room for, under the
// model and effort.
func renderUsage(u *agent.Usage, r rect, now time.Time) []string {
	n := 1 + len(u.Limits)
	labels := append(make([]string, 0, n), "ctx")
	percents := append(make([]float64, 0, n), u.Context)

	used := tokens(int(u.Context * float64(u.Window) / 100))

	texts := append(make([]string, 0, n), fmt.Sprintf("%2.0f%% · %s/%s", u.Context, used, tokens(u.Window)))
	for _, l := range u.Limits {
		labels = append(labels, l.Label)
		percents = append(percents, l.Percent)

		text := fmt.Sprintf("%2.0f%%", l.Percent)
		if !l.Resets.IsZero() {
			text += " · " + resets(l.Resets, now)
		}

		texts = append(texts, text)
	}

	textW := 0
	for _, t := range texts {
		textW = max(textW, ansi.StringWidth(t))
	}

	barW := r.w - 2 - 6 - 1 - textW

	rows := make([]string, len(texts))
	for i := range texts {
		rows[i] = usageRow(labels[i], percents[i], texts[i], barW)
	}

	// A name too wide is cut at the end, so the effort, last, is cut first.
	if m := usageModel(u); m != "" {
		rows = append([]string{ui.Fit(m, r.w-2)}, rows...)
	}

	return ui.Box("Usage", rows, r.w, r.h, false)
}

// usageRow is one line of the box: a label, a bar of barW cells, and the
// text, coloured by how much is used. A bar too narrow to read is left
// out.
func usageRow(label string, percent float64, text string, barW int) string {
	lvl := levelLow

	switch {
	case percent >= usageHigh:
		lvl = levelHigh
	case percent >= usageRaised:
		lvl = levelRaised
	}

	if barW < 3 {
		return fmt.Sprintf("%-5s %s", label, lvl.render(text))
	}

	n := min(max(int(percent*float64(barW)/100+0.5), 0), barW)
	bar := lvl.render(strings.Repeat("█", n)) + ui.Dim.Render(strings.Repeat("·", barW-n))

	return fmt.Sprintf("%-5s %s %s", label, bar, lvl.render(text))
}

// tokens writes a count of tokens short: 950, 124k, 1M.
func tokens(n int) string {
	switch {
	case n >= 1_000_000 && n%1_000_000 == 0:
		return fmt.Sprintf("%dM", n/1_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%dk", n/1000)
	}

	return fmt.Sprint(n)
}

// resets says how long until a limit resets: 42m, 2h5m, 4d7h.
func resets(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}

	d := max(t.Sub(now), 0).Round(time.Minute)
	h, mins := int(d.Hours()), int(d.Minutes())%60

	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", mins)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", h, mins)
	}

	return fmt.Sprintf("%dd%dh", h/24, h%24)
}
