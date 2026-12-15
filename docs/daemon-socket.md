# daemon inetd / Unix-socket 入口与跨平台方案

本文记录 gosync 对 upstream `cc4eed0`（命名 Unix socket 的模块访问规则）与
`adfb1e8f`（daemon socket activation）里"daemon 入口"部分的移植结果，以及
"把已连接的 socket 挂到 stdin 启动 daemon"这件事的跨平台实现方案。

这一项是 v0.18 的 `unix:` ACL 规则得以真正生效的前提：`unix:` 规则在 v0.18
已实现并有单测，但 `--daemon` 只监听 TCP，命名 Unix socket 到不了 daemon；
本项补上 inetd / socket-activation 入口后，`unix:` 规则才在真实连接上可用。

代码位置：

| 层 | 文件 | 职责 |
|---|---|---|
| 业务层 | `cmd/rsync/main.go:runDaemon` | 启动前探测 inetd stdin；命中则单会话，否则 TCP listen |
| 业务层 | `lib/rsync/daemon_server.go` | 单会话复用 `ServeConn`；peer 类型驱动 PROXY 与 ACL |
| 适配层 | `lib/syscompat/inetd.go` | `InetdConn()` 抽象：判定 fd0 是否为已连接流 socket 并包装 |
| 平台实现 | `lib/syscompat/inetd_unix.go` | Linux / macOS / *BSD：`SO_TYPE` + `getpeername` + `getsockname` |
| 平台实现 | `lib/syscompat/inetd_windows.go` | Windows：stub，恒不可用（走 TCP listen） |
| 平台实现 | `lib/syscompat/inetd_other.go` | plan9 / js / wasip1：stub，恒不可用 |

## 1. 为什么入口判定必须落在适配层

upstream `clientserver.c:daemon_main()` 在启动监听前先用
`daemon_socket_type(STDIN_FILENO)` 检查 stdin：

```c
enum daemon_socket { OTHER, INET, UNIX_PATH, UNIX_ABSTRACT };
```

- `OTHER`：stdin 是终端、管道、普通文件或未命名 socketpair → 走正常 TCP
  accept 循环；
- 非 `OTHER`：stdin 已是 accept 好的连接（inetd/xinetd、systemd socket
  activation、testsuite 里把 Unix socket 挂到 stdin 的启动方式）→ 直接用它
  做双向 I/O，跑一次 daemon 会话后退出，不监听端口、不 detach。

"stdin 是不是已连接的流 socket、本端有没有名字"是各平台差异最大的判定：
Unix 用 `getsockopt(SO_TYPE)` / `getpeername` / `getsockname`，Windows 与
WebAssembly 平台语义不同甚至没有 inetd 概念。按项目约定（`lib/syscompat/doc.go`），
平台 syscall 只能出现在适配层，因此这里新增：

```go
func InetdConn() (net.Conn, bool)
```

返回可双向读写的 `net.Conn`（`net.FileConn` 基于 fd0 复制，读写走同一个
全双工 socket）与是否命中。业务层不碰任何 syscall。

## 2. 与 PROXY / ACL 的衔接

inetd 会话与 TCP accept 会话**共用** `ServeConn`，peer 身份仍由
`syscompat.DescribePeer(conn)` 还原：

- 命名 Unix：`getsockname` 拿到路径 → `FileConn.LocalAddr()` 保留名字 →
  `DescribePeer` 判为 `PeerKindUnixPath` → 模块 `unix:` 规则命中、PROXY
  信任里 `unix:` 令牌可用；
- 抽象 Unix（Linux）：本端名字以 `@` 开头 → `PeerKindUnixAbstract` →
  PROXY 头直接被拒（任何进程都能绑定同名地址，无法证明来源）；
- TCP：`PeerKindInet` → 用数字 IP 参与 ACL 与 PROXY 信任。

因此入口层只负责"交付连接"，不重复实现任何信任判定——这正是 v0.17 分层
设计的延续：`syscompat` 提供平台事实，业务层做平台无关的语义。

## 3. 平台矩阵

| 平台 | inetd TCP | 命名 Unix | 抽象 Unix | 未命名流 / 管道 | 状态 |
|---|---|---|---|---|---|
| Linux | ✅ 单会话 | ✅ `unix:` ACL 生效 | ✅ 识别并拒 PROXY | ✅ 排除，走 TCP listen | 完整实现 |
| macOS / *BSD | ✅ 单会话 | ✅ `unix:` ACL 生效 | —（无此机制） | ✅ 排除 | 完整实现 |
| Windows | ⚠️ 恒走 TCP listen | ⚠️ 同左 | — | ⚠️ 同左 | stub |
| plan9 / js / wasip1 | ⚠️ 恒走 TCP listen | ⚠️ 同左 | — | ⚠️ 同左 | stub |

Windows 上 Go 虽支持 AF_UNIX（`unix` 网络），但"本端是否文件系统命名"在
Go 的 net 层没有与 Linux 对应的可靠信号，且 Windows 无 inetd 常规用法；
先以 stub 让 daemon 走正常 TCP listen（功能不回退），后续若要支持需评估
Winsock `getsockname` 行为。

## 4. 验证方式

- 单测（`lib/syscompat/inetd_test.go`）：把 listener accept 出的 socket fd
  注入 `stdinFile`，验证 TCP / 命名 Unix / 抽象 Unix 被识别为 inetd、管道
  被排除，且 `DescribePeer` 给出正确 `PeerKind`。
- 端到端（`/tmp/inetd_e2e.py`，开发期脚本）：把命名/抽象 Unix socket 或 TCP
  socket 挂到 daemon 的 stdin/stdout，做协议握手，验证：
  - 命名 Unix + `hosts allow = unix:` → `@RSYNCD: OK`（v0.18 无法触发的规则）
  - 命名 Unix + `hosts deny = unix:` → 拒绝
  - 命名 Unix 无 IP 身份 → 纯 IP allow 不命中
  - inetd TCP + `hosts allow = 127.0.0.1` → 放行
  - 抽象 Unix + PROXY → 拒绝（Linux）

## 5. 已知边界

- inetd 模式下 daemon 会话级错误只记 stderr、进程正常退出（对齐 upstream），
  不会像 TCP listen 模式那样继续 accept。
- 未命名 Unix socketpair 虽然能 `FileConn`，但 `getsockname` 本端名字为空，
  按 upstream 判定为 `OTHER`，不进入 inetd 模式。
- inetd 模式仍要求 `--config`（gosync 当前没有默认 rsyncd.conf 路径逻辑），
  与 upstream 的 `load_config()` 默认路径行为略有差异。
