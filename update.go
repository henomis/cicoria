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

package main

import (
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/henomis/cicoria/internal/app"
)

// latestURL redirects to the page of the latest release, named after its tag.
var latestURL = "https://github.com/henomis/cicoria/releases/latest"

// checkTimeout is how long cicoria waits for GitHub before it gives up.
const checkTimeout = 3 * time.Second

// announceRelease tells p, on the status line, when a release newer than
// this one is out.
func announceRelease(p *tea.Program) {
	if tag := newerRelease(released); tag != "" {
		p.Send(app.Notice("cicoria " + tag + " is out: run the install script again to update"))
	}
}

// newerRelease returns the tag of the latest release when it is newer than
// current, and "" when it is not or cannot be found.
// shortcut: it asks GitHub at every start, add a daily limit if that turns out too often.
func newerRelease(current string) string {
	client := &http.Client{
		Timeout: checkTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Head(latestURL)
	if err != nil {
		return ""
	}

	_ = resp.Body.Close()

	tag := path.Base(resp.Header.Get("Location"))
	latest, ok := semver(tag)
	have, ok2 := semver(current)

	if !ok || !ok2 || slices.Compare(latest[:], have[:]) <= 0 {
		return ""
	}

	return tag
}

// semver reads a tag such as v0.7.0.
func semver(tag string) ([3]int, bool) {
	var v [3]int

	rest, found := strings.CutPrefix(tag, "v")
	parts := strings.Split(rest, ".")

	if !found || len(parts) != len(v) {
		return v, false
	}

	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}

		v[i] = n
	}

	return v, true
}
