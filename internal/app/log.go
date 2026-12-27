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
	"log/slog"
	"slices"

	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/session"
)

// The log of a server is for whoever runs it, and often goes to a system that
// others read: nothing here may hold what the user or an agent wrote, such as a
// message, a prompt, a question, an answer, a note or a key.

// sayAt is say for what a server logs at a level of its own.
func (m *Model) sayAt(level slog.Level, msg string) {
	m.logAt(level, msg, nil)
	m.show(msg)
}

// logExit logs that the agent of s ended, and how when it failed.
func (m *Model) logExit(s *session.Session) {
	if s.Term != nil && s.Term.Err() != nil {
		m.logAt(slog.LevelWarn, "agent exited", s, "err", s.Term.Err())
		return
	}

	m.logAt(slog.LevelInfo, "agent exited", s)
}

// doneFor has what is logged name the PC that asked for it, until the function
// it returns is called.
func (m *Model) doneFor(a *remote.Ask) (end func()) {
	before := m.asker
	m.asker = a.Who

	return func() { m.asker = before }
}

// logAt writes to the log of a server what happened, to session s if it is not
// nil. With a screen there is no log.
func (m *Model) logAt(level slog.Level, msg string, s *session.Session, args ...any) {
	if !m.headless {
		return
	}

	if s != nil {
		args = append([]any{"session", s.Name, "agent", s.Adapter.Name()}, args...)
	}

	slog.Log(context.Background(), level, msg, slices.Concat(args, m.asker)...)
}
