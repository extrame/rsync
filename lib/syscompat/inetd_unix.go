//go:build unix

package syscompat

// Unix 平台上判断 stdin 是否为 upstream 意义上的 inetd socket。
//
// 对齐 clientserver.c:daemon_socket_type()：
//   - SO_TYPE == SOCK_STREAM 且 getpeername 成功；
//   - AF_INET / AF_INET6 → 可（inetd 传入的 TCP 连接）；
//   - AF_UNIX 且本端有名字（命名路径，或 Linux 抽象命名）→ 可；
//   - AF_UNIX 未命名（socketpair）→ 不可；
//   - 其它 → 不可。
//
// 拿到的是 daemon 端已 accept 的连接：getsockname 是服务端本地端点，
// 因此命名 Unix socket 的 LocalAddr 保留路径名，DescribePeer 能据此
// 判定 PeerKindUnixPath，进而让模块 ACL 的 "unix:" 规则真正生效。

import (
	"net"
	"syscall"
)

func inetdConnOS() (net.Conn, bool) {
	f := stdinFile()
	if f == nil {
		return nil, false
	}
	fd := int(f.Fd())

	typ, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil || typ != syscall.SOCK_STREAM {
		return nil, false
	}
	if _, err := syscall.Getpeername(fd); err != nil {
		return nil, false // 未连接
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		return nil, false
	}
	switch s := sa.(type) {
	case *syscall.SockaddrInet4, *syscall.SockaddrInet6:
		// TCP：inetd 传入的已连接流。
	case *syscall.SockaddrUnix:
		// 未命名 Unix（socketpair）本端名字为空，不算 inetd；
		// 命名路径与抽象命名（Linux 下以 '@'/'NUL' 呈现）都算。
		if s.Name == "" {
			return nil, false
		}
	default:
		return nil, false
	}

	// 基于 fd0 复制出一个可双向读写的 conn（读写走同一个全双工 socket）。
	conn, err := net.FileConn(f)
	if err != nil {
		return nil, false
	}
	return conn, true
}
