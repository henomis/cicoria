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
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/remote"
	"github.com/henomis/cicoria/internal/term"
)

// askAfter is how long the user has pressed no key before a question nothing
// they did led to: what they are typing must not answer it.
const askAfter = 2 * time.Second

// Serve lets PCs connect to a headless workspace through srv, once its agents
// have started. The caller closes srv.
func (m *Model) Serve(srv *remote.Server) { m.server, m.news = srv, map[string]noticeMsg{} }

// Sessions returns how many sessions there are.
func (m *Model) Sessions() int { return len(m.sessions) }

// share gives the PC connected the terminal of a session, or none.
func (m *Model) share(id string, t *term.Terminal) {
	if m.server != nil {
		m.server.Share(id, t)
	}
}

// openLinks connects to the servers of the settings. A server connects to none.
func (m *Model) openLinks() {
	if m.headless {
		if len(m.cfg.Remotes) > 0 {
			m.say("a server connects to no other: the [[remote]] settings are not used")
		}

		return
	}

	for _, r := range m.cfg.Remotes {
		m.links = append(m.links, remote.Open(r.Name, r.Command))
	}

	m.told, m.linkedAt = make([]remote.Status, len(m.links)), time.Now()
}

// tellLinks says what changed of the links since it last did, once no question
// has the status line. It asks before it takes the place of another PC.
func (m *Model) tellLinks(now time.Time) {
	for i, l := range m.links {
		if l.TakeTooLarge() {
			m.Say(m.cfg.Remotes[i].Name + ": the paste is too large, and was not sent")
		}

		st := l.Status()
		if st == m.told[i] {
			continue
		}

		if _, asking := m.statusAsk(); asking {
			return
		}

		name := m.cfg.Remotes[i].Name

		switch st.State {
		case remote.Connecting:
			m.Say(name + ": connecting")
		case remote.Connected:
			// Until its sessions are here, they are shown and refuse as offline.
			if l.Snapshot().Offline {
				continue
			}

			m.Say(name + ": connected")
		case remote.Offline:
			m.Say(name + ": offline: " + st.Why)
		case remote.Taken:
			m.Say(name + ": taken over by " + st.Why + m.againHint())
		case remote.Refused:
			m.Say(name + ": refused: " + st.Why + m.againHint())
		case remote.Busy:
			if m.prefix || m.mode == modePalette || m.mode == modeHelp || m.anim != nil ||
				now.Sub(m.lastKey) < askAfter || now.Sub(m.linkedAt) < askAfter {
				continue
			}

			m.confirm = &confirm{
				question: "take over " + name + "? in use by " + st.Why,
				yes:      func() tea.Cmd { l.TakeOver(); return nil },
			}
		}

		m.told[i] = st
	}
}
