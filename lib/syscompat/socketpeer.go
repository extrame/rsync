package syscompat

// 连接对端的传输层身份识别（对齐 upstream clientserver.c:daemon_socket_type）。
//
// rsync daemon 的 PROXY protocol 只在"能验证对端"的传输上启用：
//
//	INET          TCP 流（AF_INET/AF_INET6）——有 IP 身份，可按地址/掩码匹配；
//	UNIX_PATH     文件系统命名的 Unix 流——没有 IP 身份，只能按 "unix:" 放行；
//	UNIX_ABSTRACT 抽象 Unix 流（Linux）——对端不可验证，一律拒绝；
//	OTHER         未命名 Unix（socketpair 之类）或无法取到 peer——一律拒绝。
//
// 为什么抽象 Unix 一律拒绝：抽象命名空间里任何进程都能绑定同名地址，
// 无法证明连接来自受信任的代理进程；文件系统命名至少可以靠目录权限约束。
//
// 平台差异集中在各平台的 socketpeer_<os>.go 里，业务层只看到本文件的抽象。

// PeerKind 是连接对端的传输层类别。
type PeerKind int

const (
	// PeerKindOther 表示传输层不可验证（未命名 Unix、非流套接字、取不到 peer）。
	PeerKindOther PeerKind = iota
	// PeerKindInet 表示 TCP（IPv4/IPv6）流，Addr 为数字 IP。
	PeerKindInet
	// PeerKindUnixPath 表示文件系统命名的 Unix 流，无 IP 身份。
	PeerKindUnixPath
	// PeerKindUnixAbstract 表示抽象命名空间的 Unix 流（仅 Linux），无 IP 身份且不可信。
	PeerKindUnixAbstract
)

// String 用于日志与测试断言。
func (k PeerKind) String() string {
	switch k {
	case PeerKindInet:
		return "inet"
	case PeerKindUnixPath:
		return "unix-path"
	case PeerKindUnixAbstract:
		return "unix-abstract"
	default:
		return "other"
	}
}

// SocketPeer 是一条连接的对端描述。
type SocketPeer struct {
	Kind PeerKind
	// Addr 是 PeerKindInet 下的数字 IP（IPv4 映射地址已还原为点分形式）；
	// PeerKindUnixPath/PeerKindUnixAbstract/PeerKindOther 恒为空——Unix 传输没有 IP 身份。
	Addr string
}

// IsUnix 表示对端是否走了 Unix 域套接字（命名或抽象）。
func (p SocketPeer) IsUnix() bool {
	return p.Kind == PeerKindUnixPath || p.Kind == PeerKindUnixAbstract
}
