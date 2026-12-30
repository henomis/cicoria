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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// tilde shortens a path under the user's home directory to start with "~".
func tilde(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}

	if path == home {
		return "~"
	}

	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}

	return path
}

// expand turns what the user typed into an absolute path: "~" is the home
// directory and a relative path starts from base.
func expand(base, text string) string {
	if text == "~" || strings.HasPrefix(text, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			text = home + text[1:]
		}
	}

	if !filepath.IsAbs(text) {
		text = filepath.Join(base, text)
	}

	return text
}

// resolveDir returns the existing directory the user named. Nothing typed
// means base itself. When nothing is there, the error is fs.ErrNotExist and
// the path is returned with it, for the caller to offer to create.
func resolveDir(base, text string) (string, error) {
	if text == "" {
		return base, nil
	}

	dir := filepath.Clean(expand(base, text))
	// Agents see the real path, so use the same one to match what they report.
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return dir, err
	}

	if err != nil {
		return "", fmt.Errorf("cannot open %s: %w", tilde(dir), err)
	}

	if st, statErr := os.Stat(resolved); statErr != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", tilde(dir))
	}

	return resolved, nil
}

// completeDir extends a partly typed directory as far as the directories
// that exist allow: to the only match, or to what all matches share. The
// text keeps the form it was typed in. When more than one directory
// matches, it also returns them all.
func completeDir(base, text string) (string, []string) { return completePath(base, text, false) }

// completePath extends a partly typed path as completeDir does, to files
// too when files is set.
func completePath(base, text string, files bool) (string, []string) {
	// Split what was typed into the directory to look in and the start of
	// the name looked for.
	cut := strings.LastIndex(text, "/") + 1

	typedDir, partial := text[:cut], text[cut:]
	if text == "~" {
		return "~/", nil
	}

	lookIn := base
	if typedDir != "" {
		lookIn = expand(base, typedDir)
	}

	entries, err := os.ReadDir(lookIn)
	if err != nil {
		return text, nil
	}

	var matches []string

	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, partial) || strings.HasPrefix(name, ".") && !strings.HasPrefix(partial, ".") {
			continue
		}
		// Follow symlinks: a link to a directory is as good as one.
		if st, statErr := os.Stat(filepath.Join(lookIn, name)); statErr == nil && st.IsDir() {
			matches = append(matches, name+"/")
		} else if statErr == nil && files {
			matches = append(matches, name)
		}
	}

	switch len(matches) {
	case 0:
		return text, nil
	case 1:
		return typedDir + matches[0], nil
	}

	common := matches[0]
	for _, name := range matches[1:] {
		for !strings.HasPrefix(name, common) {
			common = common[:len(common)-1]
		}
	}

	return typedDir + common, matches
}
