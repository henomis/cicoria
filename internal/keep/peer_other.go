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

//go:build !linux

package keep

import "net"

// shortcut: outside Linux the caller is not checked (macOS has LOCAL_PEERPID
// and no /proc), so an agent may attach; add it when macOS users ask.
func peerPID(net.Conn) (int, bool) { return 0, false }

func insideChild(int, int) bool { return false }
