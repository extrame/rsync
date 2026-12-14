# PROXY protocol 与跨平台对端识别方案

本文记录 gosync 对 upstream `adfb1e8f`（daemon: support PROXY protocol on
filesystem Unix sockets）的移植结果，以及"对端身份识别"这件事的跨平台实现方案。

代码位置：

| 层 | 文件 | 职责 |
|---|---|---|
| 业务层 | `lib/rsync/proxyproto.go` | PROXY v1/v2 头解析、`proxy protocol hosts` 令牌匹配 |
| 业务层 | `lib/rsync/daemon_server.go` | 配置解析、握手前对端校验、限时读头 |
| 适配层 | `lib/syscompat/socketpeer.go` | `SocketPeer` / `PeerKind` 抽象与文档 |
| 平台实现 | `lib/syscompat/socketpeer_unix.go` | Linux / macOS / *BSD：INET / 命名 Unix / 抽象 Unix |
| 平台实现 | `lib/syscompat/socketpeer_windows.go` | Windows：仅 INET（stub） |
| 平台实现 | `lib/syscompat/socketpeer_other.go` | plan9 / js-wasm / wasip1：一律不可验证（stub） |

## 1. 为什么对端识别必须落在适配层

PROXY 头是**未经认证的对端输入**：代理在连接开头写一段头，声称"真正的客户端是
X"。daemon 只有先证明"这条连接确实来自受信任的代理"，才有资格相信这段头。
而"这条连接是什么传输、对端是谁"恰恰是各平台差异最大的部分：

- TCP：对端是一个 IP，可以按地址/CIDR/掩码匹配（`getpeername`）。
- 文件系统命名的 Unix 流：没有 IP 身份，只能靠"能连上这个 socket 路径"这件事
  本身作为信任来源（目录权限约束），匹配上只能写 `unix:` 或 `*`。
- 抽象命名空间的 Unix 流（Linux）：任何进程都能绑定同名地址，无法证明来源，
  即使配了 `*` 也必须拒绝。
- 未命名 Unix（socketpair）：同理拒绝。

按项目约定（`lib/syscompat/doc.go`），所有依赖平台 syscall / OS 特性的实现只能
出现在适配层，业务层只看平台无关抽象。因此这里新增：

```go
type PeerKind int           // Other / Inet / UnixPath / UnixAbstract
type SocketPeer struct{ Kind PeerKind; Addr string }
func DescribePeer(conn net.Conn) SocketPeer
```

`Addr` 只在 INET 下有意义（IPv4 映射地址已还原为点分形式，对齐
`clientname.c:remember_client_addr`）。Unix 传输恒为空——这正是"没有 IP 身份"
这一事实在类型上的体现，业务层不需要自己判断平台。

## 2. 平台矩阵

| 平台 | TCP 对端 | 命名 Unix 流 | 抽象 Unix 流 | 未命名流 | 状态 |
|---|---|---|---|---|---|
| Linux | ✅ INET | ✅ UNIX_PATH | ✅ UNIX_ABSTRACT（拒绝） | ✅ 拒绝 | 完整实现 |
| macOS / *BSD | ✅ INET | ✅ UNIX_PATH | —（无此机制） | ✅ 拒绝 | 完整实现 |
| Windows | ✅ INET | ⚠️ 归为 OTHER（拒绝） | —（无此机制） | ⚠️ 拒绝 | stub |
| plan9 / js / wasip1 | ⚠️ 归为 OTHER（拒绝） | ⚠️ 拒绝 | — | ⚠️ 拒绝 | stub |

stub 平台的方向是 **fail-closed**：启用 `proxy protocol = true` 时无法验证的对端
一律断开，而不是"验不了就放行"。非 PROXY 场景（默认）完全不受影响。

## 3. 实现方式（已落地部分）

`describeUnixPeer` 用 Go `net` 层已有的信息判定，不碰 `unsafe` / 裸 syscall：

- 对端地址是 `*net.TCPAddr` → INET，IP 经 `To4()/Unmap` 归一。
- 本端地址是 `*net.UnixAddr` 且名字为空 → OTHER（socketpair 未命名）。
- 名字以 `@` 或 NUL 开头且 `GOOS == linux` → UNIX_ABSTRACT。
- 其余有名字 → UNIX_PATH。

这等价于 upstream 用 `getsockname` 的 `sun_path[0]` 与返回长度做判定：C 端
"`local_len <= offsetof(sun_path)` → OTHER，`sun_path[0] == '\0'` 且 Linux →
ABSTRACT" 的两条分支，在 Go 里分别对应"名字为空"和"名字以 `@`/NUL 开头"。

## 4. Windows 跨平台方案（待实施）

Windows 10 1803+ 支持 AF_UNIX，Go 的 `net` 也支持 `"unix"` 网络，所以原理上可以
补齐为与 Unix 一致。需要单独评估两点：

1. **命名判定**：Winsock 的 `getsockname`（`syscall.Getsockname`）对 AF_UNIX 返回
   `*syscall.SockaddrUnix`，其 `Name` 对已绑定路径是文件路径。需要确认"未命名"
   在 Windows 上的表现形式（空串 vs 仅 family 长度），再决定映射到 UNIX_PATH
   还是 OTHER。抽象命名空间在 Windows 不存在，`PeerKindUnixAbstract` 永不会出现。
2. **非 AF_UNIX 的对端**：Windows 上 rsync daemon 也可能跑在命名管道（named pipe）
   之上。命名管道没有 IP 身份、也没有"文件系统路径 + 目录权限"这层信任语义，
   即便能取到管道名也不该参与 PROXY 信任判定。方案是给 `PeerKind` 增加
   `PeerKindPipe` 并在 `proxyPeerAllowed` 中直接拒绝（等价于 OTHER，但日志更明确），
   这一步与 AF_UNIX 支持相互独立。

验收方式：`GOOS=windows go build ./...` + Windows 上跑
`lib/syscompat` 的 `TestDescribePeer*`（抽象 socket 用例按 `GOOS` 跳过）。

## 5. 已知边界

- `gosync --daemon` 目前只 `net.Listen("tcp", ...)`，没有 inetd 式"stdin 就是一个
  已连接 socket"的入口，因此**文件系统命名 Unix socket 的对端识别虽已实现且被
  单测覆盖，但 `--daemon` 还监听不到它**。这一条（inetd/unix socket 监听）是在
  本次移植中确认的独立缺口，已记入 `UPSTREAM_ALIGNMENT.md` §2c。
- `proxy protocol hosts` 的令牌匹配只做地址族匹配 + 地址/CIDR/掩码；主机名令牌
  在 proxy 信任场景下按 upstream 语义（`allow_forward_dns = 0`）只会匹配到
  `UNDETERMINED` 这个占位名，不做反向 DNS。这是 C 端的既有行为，不是移植缺失。
- `hosts allow/deny`（module 访问控制）gosync 尚未实现，是另一个独立缺口。
