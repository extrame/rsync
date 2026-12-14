//go:build unix

package syscompat

// Unix 平台（Linux / macOS / *BSD）的传输层对端识别。
//
// 判定依据对齐 upstream clientserver.c:daemon_socket_type：
//   - 先看 peer 的地址族（AF_INET/AF_INET6 → TCP；AF_UNIX → Unix）；
//   - Unix 再用 getsockname（本端地址）判断是否"文件系统命名"：
//     有名字 → UNIX_PATH，无名字（socketpair）→ OTHER；
//   - Linux 上 sun_path 首字节为 NUL 表示抽象命名空间 → UNIX_ABSTRACT；
//     其他平台没有抽象命名空间，首字节 NUL 不可能出现。
//
// Go 的 net 包已经把这一层做成了 LocalAddr/RemoteAddr：
//   - TCP 连接的对端地址是 *net.TCPAddr；
//   - Unix 连接的本端地址是 *net.UnixAddr，Linux 抽象地址以 '@' 开头呈现
//     （net/unixsock_posix.go 的 sockaddrToUnix 约定），未命名则为空串。
// 因此这里不需要再碰 syscall / unsafe，也不会因平台 Stat_t 之类结构差异出错。

import (
	"net"
	"runtime"
	"strings"
)

// DescribePeer 识别 conn 的对端传输层身份（见 socketpeer.go 的说明）。
// 对端 IP 取 RemoteAddr；Unix 传输没有 IP 身份，Addr 恒为空。
func DescribePeer(conn net.Conn) SocketPeer {
	if conn == nil {
		return SocketPeer{}
	}
	if addr, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		return SocketPeer{Kind: PeerKindInet, Addr: numericIP(addr.IP.String())}
	}
	if _, ok := conn.LocalAddr().(*net.UnixAddr); ok {
		return describeUnixPeer(conn.LocalAddr())
	}
	return SocketPeer{}
}

// describeUnixPeer 依据本端 Unix 地址名分类：抽象 / 命名 / 未命名。
func describeUnixPeer(addr net.Addr) SocketPeer {
	ua, ok := addr.(*net.UnixAddr)
	if !ok || ua.Name == "" {
		// 未命名（socketpair）或取不到名字：对端不可验证。
		return SocketPeer{}
	}
	if isAbstractUnixName(ua.Name) {
		return SocketPeer{Kind: PeerKindUnixAbstract}
	}
	return SocketPeer{Kind: PeerKindUnixPath}
}

// isAbstractUnixName 判断 Unix 地址名是否属于抽象命名空间。
// 只有 Linux 有抽象命名空间；其余平台 '@' 开头只是普通文件名。
func isAbstractUnixName(name string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	return strings.HasPrefix(name, "@") || strings.HasPrefix(name, "\x00")
}

// numericIP 把 IP 文本还原为点分 IPv4（双栈监听下对端常是 ::ffff:a.b.c.d，
// 对齐 upstream clientname.c:remember_client_addr 的映射还原），IPv6 原样返回。
func numericIP(s string) string {
	ip := net.ParseIP(s)
	if ip == nil {
		return s
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.String()
}
