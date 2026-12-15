//go:build plan9 || js || wasip1

package syscompat

import "net"

// inetdConnOS 在非 Unix/Windows 平台上恒不可用（无 inetd 概念），
// 让 daemon 走正常 TCP listen。跨平台方案见 docs/daemon-socket.md。
func inetdConnOS() (net.Conn, bool) { return nil, false }
