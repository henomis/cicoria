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
	"os"
	"path/filepath"
	"testing"

	"github.com/henomis/cicoria/internal/config"
	"github.com/henomis/cicoria/internal/session"
)

// damaged makes a directory whose saved sessions cannot be read, and
// returns it with the path of their file.
func damaged(t *testing.T) (dir, path string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	dir = t.TempDir()
	path = session.StatePath(dir)

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	return dir, path
}

// Saved sessions that cannot be read are still there after the next save.
func TestDamagedStateKept(t *testing.T) {
	dir, path := damaged(t)

	m, err := New(config.Default(), dir, true, false)
	if err != nil {
		t.Fatal(err)
	}

	m.save()

	if err = m.Close(); err != nil {
		t.Fatal(err)
	}

	kept, _ := filepath.Glob(path + ".bad-*")
	if len(kept) != 1 {
		t.Fatalf("kept %v", kept)
	}

	if data, _ := os.ReadFile(kept[0]); string(data) != "{broken" {
		t.Errorf("the damaged file now holds %q", data)
	}

	if _, err = session.LoadState(path); err != nil {
		t.Errorf("the new file: %v", err)
	}
}

// When the damaged file cannot be set aside, cicoria does not start over it.
func TestDamagedStateNotSetAside(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root renames files in any folder")
	}

	dir, path := damaged(t)
	// The lock is there already: only the rename is refused.
	session.Lock(dir)()

	if err := os.Chmod(filepath.Dir(path), 0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })

	if _, err := New(config.Default(), dir, true, false); err == nil {
		t.Fatal("started over a file it could not set aside")
	}

	if data, _ := os.ReadFile(path); string(data) != "{broken" {
		t.Errorf("the damaged file now holds %q", data)
	}

	if session.InUse(dir) {
		t.Error("the workspace is still marked as in use")
	}
}
