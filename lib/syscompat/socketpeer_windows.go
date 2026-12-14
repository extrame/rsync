//go:build windows

package syscompat

// Windows 平台的传输层对端识别（stub）。
//
// 现状：只识别 TCP 对端；Unix 域套接字一律归为 PeerKindOther（不可验证），
// 因此在 Windows 上启用 "proxy protocol = true" 时，AF_UNIX 连接会被
// 按 "no verifiable socket peer" 拒绝——失败方向是安全的（fail-closed），
// 不影响 TCP 上的正常 PROXY protocol 用法。
//
// 为什么先留 stub：Go 在 Windows 10 1803+ 上支持 AF_UNIX（"unix" 网络），
// 但"本端是否文件系统命名"在 Go 的 net 层没有与 Linux 对应的可靠信号
// （Windows 的 UnixAddr 语义按路径处理，且没有抽象命名空间），
// 需要单独评估 getsockname 的 Winsock 行为。跨平台方案见
// docs/proxy-protocol.md 的"平台矩阵与后续方案"。

import "net"

// DescribePeer 在 Windows 上只区分 TCP 与"其他"。
func DescribePeer(conn net.Conn) SocketPeer {
	if conn == nil {
		return SocketPeer{}
	}
	if addr, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		return SocketPeer{Kind: PeerKindInet, Addr: numericIPWin(addr.IP.String())}
	}
	return SocketPeer{}
}

func numericIPWin(s string) string {
	ip := net.ParseIP(s)
	if ip == nil {
		return s
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.String()
}
