//go:build !unix && !windows

package syscompat

// 其他平台（plan9、js/wasm、wasip1 等）的传输层对端识别（stub）。
//
// 这些平台既没有 rsync daemon 常用的 TCP/Unix 监听组合，也没有可移植的
// peer 身份查询方式，因此一律返回 PeerKindOther（不可验证）。启用
// "proxy protocol = true" 时所有连接都会被拒绝——fail-closed，不影响
// 其他功能。后续方案见 docs/proxy-protocol.md。

import "net"

// DescribePeer 在这些平台上恒返回不可验证。
func DescribePeer(conn net.Conn) SocketPeer { return SocketPeer{} }
