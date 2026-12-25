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

package ui

import "testing"

func TestPaletteSetItemsKeepsTheQuery(t *testing.T) {
	// Opened before the files were read, it lists nothing.
	p := NewPalette("file › ", nil)
	p.Input.Set("main")
	p.filter()

	if len(p.matches) != 0 {
		t.Fatalf("matches = %v, want none", p.matches)
	}

	p.SetItems([]Item{{Label: "api/handler.go"}, {Label: "main.go"}})

	if p.Input.Value() != "main" || len(p.matches) != 1 || p.matches[0].Label != "main.go" {
		t.Fatalf("query %q, matches %v: want main.go for main", p.Input.Value(), p.matches)
	}

	// The cursor stays where it was, within what is listed.
	p.Input.Set("")
	p.SetItems([]Item{{Label: "a"}, {Label: "b"}, {Label: "c"}})
	p.Cursor = 2
	p.SetItems([]Item{{Label: "a"}, {Label: "b"}})

	if p.Cursor != 1 {
		t.Errorf("cursor = %d, want 1, the last item", p.Cursor)
	}

	// It follows its item when another one comes before it.
	p.SetItems([]Item{{Label: "0"}, {Label: "a"}, {Label: "b"}})

	if p.Cursor != 2 {
		t.Errorf("cursor = %d, want 2, where b is now", p.Cursor)
	}
}
