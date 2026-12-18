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

package keep

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"log"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer

	frames := []struct {
		t byte
		p []byte
	}{{frameInput, []byte("hi")}, {frameResize, resizePayload(180, 50)}, {frameExit, []byte{3}}, {frameOutput, nil}}

	for _, f := range frames {
		if err := writeFrame(&buf, f.t, f.p); err != nil {
			t.Fatal(err)
		}
	}

	for _, f := range frames {
		typ, p, err := readFrame(&buf)
		if err != nil || typ != f.t || !bytes.Equal(p, f.p) && len(f.p) > 0 {
			t.Fatalf("read %d %q %v, want %d %q", typ, p, err, f.t, f.p)
		}
	}

	if _, _, err := readFrame(&buf); !errors.Is(err, io.EOF) {
		t.Errorf("after the last frame: %v", err)
	}

	if writeFrame(&buf, frameOutput, make([]byte, maxFrame+1)) == nil {
		t.Error("a frame over 1 MiB was written")
	}

	if _, _, err := readFrame(bytes.NewReader([]byte{2, 0xff, 0xff, 0xff, 0xff})); err == nil {
		t.Error("a frame over 1 MiB was read")
	}
}

// A second client is told the first has the screen, takes it over when it
// asks, and gets the child's exit status.
func TestHolderBusyTakeover(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "k.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	h := &holder{argv: []string{"cat"}, logger: log.New(io.Discard, "", 0)}
	done := make(chan int, 1)

	go func() { done <- h.serve(ln) }()

	dial := func(takeover bool) (*peer, *bufio.Reader, error) {
		c, dialErr := net.Dial("unix", sock)
		if dialErr != nil {
			t.Fatal(dialErr)
		}

		return hand(c, hello{V: Version, Op: "attach", Cols: 80, Rows: 24, TTY: "pts/9", From: "test", Takeover: takeover})
	}

	first, firstR, err := dial(false)
	if err != nil {
		t.Fatal(err)
	}

	var b busy
	if _, _, err = dial(false); !errors.As(err, &b) || !strings.Contains(b.by, "pts/9 on test") {
		t.Fatalf("second attach: %v", err)
	}

	second, secondR, err := dial(true)
	if err != nil {
		t.Fatal(err)
	}

	if typ, p, readErr := readFrame(firstR); readErr != nil || typ != frameDetach || !bytes.Equal(p, []byte{detachTakeover}) {
		t.Fatalf("first client got %d %v %v, want a detach", typ, p, readErr)
	}

	_ = first.Close()

	if err = second.send(frameInput, []byte("ping\n")); err != nil {
		t.Fatal(err)
	}

	var out []byte

	for !bytes.Contains(out, []byte("ping")) {
		typ, p, readErr := readFrame(secondR)
		if readErr != nil || typ != frameOutput {
			t.Fatalf("second client got %d %v, want the echo", typ, readErr)
		}

		out = append(out, p...)
	}

	_ = second.send(frameInput, []byte{4}) // ctrl+d ends cat

	for {
		typ, p, readErr := readFrame(secondR)
		if readErr != nil {
			t.Fatal(readErr)
		}

		if typ == frameExit {
			if !bytes.Equal(p, []byte{0}) {
				t.Errorf("exit status %v", p)
			}

			break
		}
	}

	select {
	case status := <-done:
		if status != 0 {
			t.Errorf("serve returned %d", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the holder did not end with its child")
	}
}
