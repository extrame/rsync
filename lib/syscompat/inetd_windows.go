//go:build windows

package syscompat

import "net"

// inetdConnOS 在 Windows 上恒不可用：Windows 没有 inetd/socket-activation
// 把已连接 socket 挂到 stdin 的常规用法，且 Go 在 Windows 上对 stdin
// 的 SO_TYPE/getpeername 判定与 Unix 语义不同。返回 false 让 daemon 走
// 正常的 TCP listen 路径。跨平台方案见 docs/daemon-socket.md。
func inetdConnOS() (net.Conn, bool) { return nil, false }
