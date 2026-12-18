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
	"bytes"
	"fmt"
	"net"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// peerPID asks the kernel for the pid of the process on the other end of c.
func peerPID(c net.Conn) (int, bool) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, false
	}

	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, false
	}

	var cred *unix.Ucred

	credErr := raw.Control(func(fd uintptr) {
		cred, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) //nolint:gosec // fds fit in int
	})
	if credErr != nil || err != nil {
		return 0, false
	}

	return int(cred.Pid), true
}

// insideChild says whether the session of pid is led by child or by a
// process under it. Each agent leads a session of its own, so a caller
// started by an agent is inside; one that called setsid itself is not.
func insideChild(pid, child int) bool {
	sid, err := unix.Getsid(pid)
	if err != nil {
		return true // gone, or not ours to ask about: refuse
	}

	for p := sid; p > 1; p = parentPID(p) {
		if p == child {
			return true
		}
	}

	return false
}

// parentPID reads the parent of pid from /proc, or 0.
func parentPID(pid int) int {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}

	// The command name, in parentheses, may hold spaces: the state and
	// the parent follow its last ")".
	fields := bytes.Fields(data[bytes.LastIndexByte(data, ')')+1:])

	const ppidField = 1 // after the state

	if len(fields) <= ppidField {
		return 0
	}

	ppid, _ := strconv.Atoi(string(fields[ppidField]))

	return ppid
}
