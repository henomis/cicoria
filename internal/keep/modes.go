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
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// DEC private modes the holder knows by name.
const (
	focusMode = 1004 // focus reports
	syncMode  = 2026 // synchronized output
)

const esc = 0x1b

// maxPending is the longest unfinished escape sequence kept between reads.
const maxPending = 64

// modes are the terminal modes the child has set, so that a terminal that
// attaches later can be told them: DEC private modes, the keyboard
// protocol's stack and xterm's modifyOtherKeys.
type modes struct {
	on        map[int]bool // DEC private modes set (true) or reset (false)
	kitty     []string     // flags pushed with CSI > flags u, the last on top
	otherKeys string       // the parameters of the last CSI > 4 ; n m
	pending   []byte       // an escape sequence cut by the end of a read
}

// scan follows the modes set and reset in b, part of the child's output.
func (m *modes) scan(b []byte) {
	if len(m.pending) > 0 {
		b = append(m.pending, b...)
		m.pending = nil
	}

	for i := 0; i < len(b); i++ {
		if b[i] != esc {
			continue
		}

		if i+1 == len(b) {
			m.keep(b[i:])
			return
		}

		if b[i+1] != '[' {
			continue
		}

		k := i + len("\x1b[")
		for k < len(b) && b[k] >= 0x20 && b[k] <= 0x3f {
			k++
		}

		if k == len(b) {
			m.keep(b[i:])
			return
		}

		m.csi(string(b[i+len("\x1b["):k]), b[k])
		i = k
	}
}

func (m *modes) keep(b []byte) {
	if len(b) <= maxPending {
		m.pending = slices.Clone(b)
	}
}

// csi follows one control sequence: its parameters and final byte.
func (m *modes) csi(params string, final byte) {
	switch {
	case (final == 'h' || final == 'l') && strings.HasPrefix(params, "?"):
		if m.on == nil {
			m.on = map[int]bool{}
		}

		for _, p := range strings.Split(params[1:], ";") {
			if n, err := strconv.Atoi(p); err == nil {
				m.on[n] = final == 'h'
			}
		}
	case final == 'm' && (params == ">4" || strings.HasPrefix(params, ">4;")):
		m.otherKeys = params
	case final == 'u' && strings.HasPrefix(params, ">"):
		m.kitty = append(m.kitty, params[1:])
	case final == 'u' && strings.HasPrefix(params, "="):
		m.setKitty(params[1:])
	case final == 'u' && strings.HasPrefix(params, "<"):
		n, err := strconv.Atoi(params[1:])
		if err != nil || n < 1 {
			n = 1
		}

		m.kitty = m.kitty[:max(0, len(m.kitty)-n)]
	}
}

// setKitty follows CSI = flags ; mode u, which changes the flags on top of
// the stack: mode 1 (the default) sets them, 2 adds them, 3 takes them away.
func (m *modes) setKitty(params string) {
	f, mode, _ := strings.Cut(params, ";")

	flags, err := strconv.Atoi(f)
	if err != nil {
		return
	}

	if len(m.kitty) == 0 {
		m.kitty = []string{"0"}
	}

	top, _ := strconv.Atoi(m.kitty[len(m.kitty)-1])

	switch mode {
	case "2":
		flags |= top
	case "3":
		flags = top &^ flags
	}

	m.kitty[len(m.kitty)-1] = strconv.Itoa(flags)
}

// replay is what sets the modes in a new terminal: the synchronized
// output mode aside, which the redraw sets itself.
func (m *modes) replay() []byte {
	var b strings.Builder

	for _, n := range slices.Sorted(maps.Keys(m.on)) {
		if n == syncMode {
			continue
		}

		final := 'l'
		if m.on[n] {
			final = 'h'
		}

		fmt.Fprintf(&b, "\x1b[?%d%c", n, final)
	}

	if m.otherKeys != "" {
		fmt.Fprintf(&b, "\x1b[%sm", m.otherKeys)
	}

	for _, flags := range m.kitty {
		fmt.Fprintf(&b, "\x1b[>%su", flags)
	}

	return []byte(b.String())
}
