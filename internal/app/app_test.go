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
)

// TestNoticeWaitsForQuestion keeps a notice back while a question takes the
// status line, then shows it after what is said there.
func TestNoticeWaitsForQuestion(t *testing.T) {
	m := &Model{width: 80, confirm: &confirm{question: "open it here too?"}}
	m.say("2 saved session(s) not opened")
	m.update(Notice("cicoria v9.0.0 is out"))

	now := time.Now()
	m.handleTick(now)

	if m.pendingNotice == "" || strings.Contains(m.message, "v9.0.0") {
		t.Fatalf("shown during the question: notice %q, message %q", m.pendingNotice, m.message)
	}

	m.confirm = nil
	m.handleTick(now)

	if want := "2 saved session(s) not opened ·  cicoria v9.0.0 is out "; ansi.Strip(m.message) != want || m.pendingNotice != "" {
		t.Errorf("message %q, notice %q, want %q", m.message, m.pendingNotice, want)
	}
}
