package syscompat

// inetd / socket-activation 入口判定。
//
// upstream clientserver.c:daemon_main() 在启动监听前先用
// daemon_socket_type(STDIN_FILENO) 检查 stdin 是否是"已连接的流 socket"：
// 是则直接进入 inetd 会话模式（用同一个 fd 做读写，不监听端口、不 detach），
// 否则才走正常的 TCP accept 循环。systemd socket activation、inetd/xinetd，
// 以及 testsuite 里把已 accept 的 Unix socket 挂到 stdin 的启动方式都走这条路。
//
// 本文件只负责"判定 + 把 fd0 包装成 net.Conn"这一层 OS 相关的动作；
// peer 类别（inet / 命名 Unix / 抽象 Unix）仍由 DescribePeer(conn) 给出，
// 这样 inetd 会话与 TCP accept 会话共用同一套 PROXY 信任与 ACL 逻辑。
// 平台差异集中在 inetd_<os>.go，业务层只看到本文件的抽象。

import (
	"net"
	"os"
)

// InetdConn 检查 stdin 是否是已连接的流 socket，若是则返回可双向读写的
// net.Conn（调用方负责 Close），ok=true；否则返回 nil, false。
//
// 判定方式与 upstream daemon_socket_type 一致：
//   - SO_TYPE 必须是 SOCK_STREAM；
//   - getpeername 必须成功（已连接）；
//   - 未命名 Unix（socketpair）与管道/普通文件不算 inetd。
//
// 具体的 syscall 探测在 inetdConnOS 中按平台实现。返回的 conn 用
// net.FileConn 基于 fd0 复制得到，因此读写走同一个 socket（全双工）。
func InetdConn() (net.Conn, bool) {
	conn, ok := inetdConnOS()
	if !ok || conn == nil {
		return nil, false
	}
	// 再确认对端存在且可地址化：管道/未连接 socket 在这里被排除。
	if conn.RemoteAddr() == nil {
		conn.Close()
		return nil, false
	}
	return conn, true
}

// stdinFile 返回进程标准输入；抽成变量便于测试注入自定义 fd。
var stdinFile = func() *os.File { return os.Stdin }
