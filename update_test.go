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
	"net/http/httptest"
	"testing"
)

// TestNewerRelease reads the latest tag from the redirect and tells it only
// when it is newer.
func TestNewerRelease(t *testing.T) {
	tag := "v0.10.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/henomis/cicoria/releases/tag/"+tag, http.StatusFound)
	}))

	defer srv.Close()

	old := latestURL
	latestURL = srv.URL

	defer func() { latestURL = old }()

	for _, c := range []struct{ latest, current, want string }{
		{"v0.10.0", "v0.9.3", "v0.10.0"},
		{"v1.0.0", "v0.10.0", "v1.0.0"},
		{"v0.7.0", "v0.7.0", ""},
		{"v0.6.0", "v0.7.0", ""},
		{"v0.8.0", "v0.7.0-rc1", ""},
		{"garbage", "v0.7.0", ""},
		{"v0.8.0", "", ""},
	} {
		tag = c.latest
		if got := newerRelease(c.current); got != c.want {
			t.Errorf("newerRelease(%q) with %q latest = %q, want %q", c.current, c.latest, got, c.want)
		}
	}

	latestURL = "http://127.0.0.1:1"

	if got := newerRelease("v0.1.0"); got != "" {
		t.Errorf("newerRelease without a server = %q", got)
	}
}
