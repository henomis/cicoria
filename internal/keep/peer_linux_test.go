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
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// A process in a session led by one under the child, as an agent's is, is
// inside it; the test itself is not inside its own child.
func TestInsideChild(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	if !insideChild(cmd.Process.Pid, os.Getpid()) {
		t.Error("a session led by a process under the child is not seen as inside")
	}

	if insideChild(os.Getpid(), cmd.Process.Pid) {
		t.Error("the test is seen as inside its own child")
	}
}
