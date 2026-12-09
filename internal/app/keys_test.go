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
	"testing"

	"github.com/henomis/cicoria/internal/agent"
	"github.com/henomis/cicoria/internal/session"
)

// J and K move the session under the cursor; the active session, the cursor
// and the saved order follow it.
func TestMoveSession(t *testing.T) {
	m, a := historyModel(t)
	b := session.New("s2", "web", m.dir, agent.NewClaude(nil))
	c := session.New("s3", "db", m.dir, agent.NewClaude(nil))
	m.sessions = append(m.sessions, b, c)
	m.active = 1

	order := func(want ...*session.Session) {
		t.Helper()

		for i, s := range want {
			if m.sessions[i] != s {
				t.Fatalf("session %d is %s, want %s", i, m.sessions[i].Name, s.Name)
			}
		}
	}

	m.sessionsKey("K") // at the top: nothing moves
	order(a, b, c)

	m.sessionsKey("J")
	order(b, a, c)

	if m.sessionCursor != 1 || m.sessions[m.active] != b {
		t.Errorf("cursor %d, active %s", m.sessionCursor, m.sessions[m.active].Name)
	}

	m.sessionsKey("J")
	m.sessionsKey("J") // at the bottom: nothing moves
	order(b, c, a)

	m.sessionCursor = 0
	m.sessionsKey("J") // the active session itself moves down
	order(c, b, a)

	if m.sessionCursor != 1 || m.active != 1 {
		t.Errorf("cursor %d, active %d", m.sessionCursor, m.active)
	}

	st, err := session.LoadState(session.StatePath(m.dir))
	if err != nil {
		t.Fatal(err)
	}

	if len(st.Sessions) != 3 || st.Sessions[0].ID != "s3" || st.Sessions[1].ID != "s2" || st.Sessions[2].ID != "s1" || st.Active != 1 {
		t.Errorf("saved %+v, active %d", st.Sessions, st.Active)
	}
}
