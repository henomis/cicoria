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

package config

import (
	"reflect"
	"slices"
	"testing"
)

// Every key of the file has a row on the settings page, and a value.
func TestSettingsCoverEveryKey(t *testing.T) {
	var keys []string

	var walk func(typ reflect.Type, prefix string)

	walk = func(typ reflect.Type, prefix string) {
		for i := range typ.NumField() {
			f := typ.Field(i)

			tag := f.Tag.Get("toml")
			// [agents], [[worktree]] and [[remote]] are shown apart.
			if tag == "-" || tag == "agents" || tag == "worktree" || tag == "remote" {
				continue
			}

			if f.Type.Kind() == reflect.Struct {
				walk(f.Type, prefix+tag+".")
				continue
			}

			keys = append(keys, prefix+tag)
		}
	}
	walk(reflect.TypeFor[Config](), "")

	for _, k := range keys {
		if !slices.ContainsFunc(Settings, func(s Setting) bool { return s.Key == k }) {
			t.Errorf("%s has no row in Settings", k)
		}
	}

	for _, s := range Settings {
		if !slices.Contains(keys, s.Key) {
			t.Errorf("Settings has %s, which is no key", s.Key)
		}

		if _, ok := Default().Value(s.Key); !ok {
			t.Errorf("%s has no value", s.Key)
		}

		if s.Type == "" {
			t.Errorf("%s has no type", s.Key)
		}
	}
}

func TestLoadSetAndValue(t *testing.T) {
	const command, text = "notify_command", "timeline.text"

	path := write(t, "notify_command = [\"sh\", \"-c\", \"x\"]\n[timeline]\ntext = \"full\"\n[agents.aider]\ncommand = [\"aider\"]\n")

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Path != path {
		t.Errorf("Path is %q", cfg.Path)
	}

	for _, k := range []string{command, text, "agents.aider"} {
		if !cfg.Set[k] {
			t.Errorf("%s is not marked set: %v", k, cfg.Set)
		}
	}

	if cfg.Set["prefix"] || cfg.Set["timeline.keep_days"] {
		t.Errorf("a key not in the file is marked set: %v", cfg.Set)
	}

	for key, want := range map[string]string{
		command: `["sh", "-c", "x"]`, text: `"full"`, "notify": "true", "timeline.keep_days": "30",
	} {
		if got, _ := cfg.Value(key); got != want {
			t.Errorf("Value(%s) = %s, want %s", key, got, want)
		}
	}
}
