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
	"time"

	"github.com/henomis/cicoria/internal/config"
)

// The takeover question waits for other questions and for the user to stop
// typing, is asked once, and no leaves the link alone. A server opens no link.
func TestTakeoverQuestion(t *testing.T) {
	m := &Model{cfg: config.Default(), headless: true}
	m.cfg.Remotes = []config.RemoteConfig{{
		Name: "box", Command: []string{"sh", "-c", `echo '{"v":1,"why":"busy","by":"laptop"}'`},
	}}

	m.openLinks()

	if len(m.links) != 0 {
		t.Fatal("a server opened a link")
	}

	m.headless = false
	m.openLinks()
	t.Cleanup(m.links[0].Close)

	for deadline := time.Now().Add(5 * time.Second); m.links[0].Status() == m.told[0]; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the link never heard back")
		}
	}

	now := time.Now()
	other := &confirm{question: "other?"}
	m.confirm, m.lastKey = other, now.Add(-time.Minute)
	m.tellLinks(now)

	if m.confirm != other {
		t.Fatal("it pushed another question away")
	}

	m.confirm, m.lastKey = nil, time.Time{}
	m.tellLinks(now)

	if m.confirm != nil {
		t.Fatal("it asked as soon as cicoria opened")
	}

	now = now.Add(askAfter)
	m.lastKey = now
	m.tellLinks(now)

	if m.confirm != nil {
		t.Fatal("it asked while the user was typing")
	}

	now = now.Add(askAfter)
	m.tellLinks(now)

	if m.confirm == nil {
		t.Fatal("it never asked")
	}

	if cmd := m.confirm.answer(keyEsc); cmd != nil {
		t.Error("esc led to something")
	}

	m.confirm = nil
	before := m.links[0].Status()
	m.tellLinks(now)

	if m.confirm != nil || m.links[0].Status() != before {
		t.Errorf("after esc: question %v, link %+v", m.confirm, m.links[0].Status())
	}
}
