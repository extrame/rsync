# `--stream-source`：本地 FIFO 精确流式传输与跨平台方案

本文记录 gosync 对 upstream `60b2ccf`（sender: exact-size local FIFO transfers
on Linux）的移植结果，以及"带超时的具名管道精确读取"这件事的跨平台实现方案。
这是 §2c backlog 第 7 项，逆序收尾的最后一项。

功能契约（upstream NEWS.md 原话）：**要求精确字节数与 EOF 后才替换普通目标
文件**。从单个本地 FIFO 读恰好 `--stream-size` 字节，随后必须见到 EOF；任一
环节失败（提前 EOF / 超限 / 超时 / 源非 FIFO / 目标非普通文件）都**不得改动
目标文件**。

代码位置：

| 层 | 文件 | 职责 |
|---|---|---|
| 业务层 | `lib/rsync/streamsource.go` | 配置解析、精确读 + EOF 校验、同目录临时文件 + 原子 rename、目标保护 |
| 业务层 | `lib/rsync/rsync.go:Sync` | `StreamSource.Enabled` 时走专用路径（单源单目标纯本地） |
| CLI | `cmd/rsync/main.go:buildStreamSource` | `check_stream_options` 等价校验 + 平台门禁 + 退出码映射 |
| 适配层 | `lib/syscompat/streamsource.go` | `IsFIFO` / `ReadStreamExact` 抽象 + 类型化错误 + 门禁 |
| 平台实现 | `lib/syscompat/streamsource_unix.go` | 所有 unix：非阻塞 open + 精确读 + 门禁（仅 Linux=true） |
| 平台实现 | `lib/syscompat/streamsource_wait_poll.go` | Linux 及多数 *BSD：`poll()` 等待可读 |
| 平台实现 | `lib/syscompat/streamsource_wait_select.go` + `fdset_*.go` | darwin / netbsd：`select()` 等待可读（内核 poll EOF 不唤醒） |
| stub | `lib/syscompat/streamsource_windows.go` / `_other.go` | Windows / plan9 / js / wasip1：不支持 |

## 1. 平台门禁放在哪里

upstream `rsync.h` 用一组特性把 `SUPPORT_STREAM_SOURCE` 限定在 Linux：

```c
#if defined __linux__ && !defined __ANDROID__ && defined O_PATH \
 && defined O_DIRECTORY && defined O_NOFOLLOW && defined CLOCK_MONOTONIC \
 && defined HAVE_FSTATFS && defined HAVE_SYS_VFS_H && defined HAVE_LINUX_MAGIC_H
#define SUPPORT_STREAM_SOURCE
#endif
```

非 Linux 构建在**选项校验阶段**（`options.c:check_stream_options`）就报
`--stream-source is not supported on this platform`，根本到不了传输代码。
gosync 沿用同一口径：

- `syscompat.StreamSourceSupported()` 仅 Linux 返回 true；
- `buildStreamSource` 在解析 size/timeout 后立刻施加门禁，非 Linux 报同样的
  错误、退出码 1。

门禁**只在 CLI**，不在底层 `ReadStreamExact` —— 这样所有 unix 平台都能对
读取语义跑单元测试（darwin 上实测通过），而生产行为与 upstream 一致。

## 2. 精确读 + EOF 校验（对齐 upstream read_stream / check_stream_eof）

`ReadStreamExact(path, size, timeout)` 的语义：

1. `O_RDONLY|O_NONBLOCK|O_CLOEXEC` 打开 FIFO —— 无 writer 时不卡在 `open`；
2. 记录 deadline = now + timeout，每次等待可读都按剩余时间施加上限；
3. 循环读满 `size` 字节（处理 `EINTR`/`EAGAIN`）；窗口按需增长但不超 256 KiB；
4. 读满后再在期限内读 1 字节验证 EOF：
   - 提前 EOF（读到 0）→ `ErrStreamShort`（`ended before`），RERR_FILEIO=11；
   - 多出字节 → `ErrStreamExceeds`（`exceeds`），RERR_FILEIO=11；
   - 等待超时 → `ErrStreamTimeout`（`timed out`），RERR_TIMEOUT=30。

退出码映射（`main.go`）：short / exceeds / 非 FIFO → 11；超时 → 30；
选项校验错误 → 1。与 upstream errcode.h 的 `RERR_FILEIO` / `RERR_TIMEOUT`
一致。

### 2.1 为什么 darwin/netbsd 要用 select()

upstream 提交里专门有一条 **"Use select() on macOS in wait_stream_fd() to
avoid XNU FIFO poll() hang"**：XNU（以及 NetBSD）的具名 FIFO 在缓冲区空、
writer 关闭后，`poll()` 不报 `POLLHUP`，会一直阻塞到超时——即使对端已经
EOF。gosync 实测复现了这个差异（用 `poll()` 时，"writer 写完关闭"的用例
全部超时），因此把"等待可读"抽成平台函数：

- `waitFIFOReadable`（poll 版）：Linux 与除 darwin/netbsd 外的 *BSD；
- `waitFIFOReadable`（select 版）：darwin / netbsd，`select()` 在 EOF 时把
  fd 标记为可读，`read` 返回 0 —— 实测各边界用例全部通过。

`FdSet` 的位宽在两平台不同（darwin `[32]int32`、netbsd `[8]uint32`），用
`fdset_darwin.go` / `fdset_netbsd.go` 两个小文件隔离。

## 3. 目标保护：临时文件 + 原子 rename

`SyncStreamSource` 的流程对齐 upstream 的 "stage 到同目录临时文件、成功后
才发布"：

1. 源必须是具名 FIFO（`os.ModeNamedPipe`），否则拒绝且保留目标；
2. 目标父目录必须已存在（upstream `get_local_name` 要求 existing destination
   directory）；目标若存在必须是普通文件，否则拒绝并保留（upstream
   `recv_generator` 的 "will not replace a non-regular destination"）；
3. 从 FIFO 精确读（失败在此返回，目标尚未被触碰）；
4. 在目标**同目录**建临时文件 `.<base>.<rand>`，写入数据并按 FIFO 的
   ACCESSPERMS 设置权限；
5. `os.Rename` 原子覆盖目标；任一步失败都删除临时文件、目标完全不变。

单测 `streamsource_test.go` 对 short / exceeds / 非 FIFO / 非普通目标逐一
断言目标的内容、权限、大小、mtime 与目录残留都不变。

## 4. 与 upstream 架构的差异（有意）

| 维度 | upstream C | gosync |
|---|---|---|
| 传输管线 | FIFO 伪装成 `S_IFREG` + st_size，走 sender/generator/receiver 三进程 delta，用 rolling checksum 复用目标 basis 块 | 直接把字节读到同目录临时文件再 rename（本地路径本就是 `io.Copy`，无 delta） |
| 窗口读取 | `map_ptr` 顺序窗口 + matcher 前瞻，禁止回退 seek | 单次线性读，无窗口复用 |
| 平台 | Linux 专有（feature macro） | 门禁 Linux 专有；底层读取所有 unix 可编译/可测 |
| 语义保证 | 精确字节 + EOF 后才发布，失败不改目标 | 完全一致 |

delta 复用是**性能优化**而非语义：gosync 的普通本地文件传输也不做 delta
（`syncLocal` 直接 `io.Copy`），因此 FIFO 与本地普通文件行为一致，不影响
"精确字节 + EOF 后才替换"的契约。`--whole-file` / `--no-whole-file` 在
gosync 本地路径不对 FIFO 产生差异。

## 5. 选项与互斥（对齐 check_stream_options）

| 选项 | 默认值 | 说明 |
|---|---|---|
| `--stream-source` | false | 启用单 FIFO 精确流式传输 |
| `--stream-size=SIZE` | 必填 | 精确字节数，支持 K/M/G 与 KiB/MiB 后缀；上限留足余量 |
| `--stream-timeout=SECONDS` | 30 | 等待数据/EOF 的最长秒数，必须为正且 ≤ INT_MAX/1000 |

校验：恰好一个本地源 + 一个本地目标；不可与 `--file-transfer-budget`、
partial/backup/in-place/append、删除家族、`--checksum`/`--dry-run`/selection、
基准目录/扩展属性/其他 timeout 选项组合。孤儿 `--stream-size` 单独给出报错。

## 6. 验证

- **底层**（真实 FIFO，darwin select 版）：size = 0 / 1 / 4 / 32767 / 32768 /
  32769 / 262144 成功；short / exceeds / 0 字节超限 / 无 writer 超时 /
  idle-after-data 超时 —— 全部通过。
- **业务层**（真实 FIFO）：成功传输、short / exceeds / 非 FIFO / 非普通目标
  四类失败下目标内容+元数据+目录残留不变 —— 全部通过。
- **CLI**：门禁（非 Linux 报 not supported）、孤儿 size、单源单目标、14 条
  互斥分支、timeout 范围 —— 单测全绿；二进制端到端确认门禁、孤儿校验、
  `--help` 展示三个选项、版本号 0.20.0。
- **编译**：syscompat 包在 linux/darwin/windows/netbsd/plan9/js 全平台通过；
  全项目在 linux/windows 完整编译通过。

## 7. 已知边界

- Linux 是唯一生产启用平台，与 upstream 一致；成功路径的 CLI 端到端在
  Linux 上才可达（darwin 上按门禁报 not supported）。
- 不做 rolling-checksum delta（见 §4）；大文件按实际 size 线性读入内存，
  上限 `maxStreamSize`（约 17 GiB）防止分配失控。
- `stream-pipe-sz`（F_SETPIPE_SZ 调整管道缓冲）未在最终 upstream 选项中
  出现（60b2ccf 的 review 反馈移除了该选项），gosync 不实现。
