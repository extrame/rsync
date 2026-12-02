# Changelog

本文件记录本项目的版本变更。版本命名遵循 [Semantic Versioning](https://semver.org/)。

## [0.3.0] - 2026-12-02

对齐官方 rsync 的备份能力：`--backup` / `--backup-dir` / `--suffix`，push/pull 双向可用。

### 新增

- `--backup` 备份选项：覆盖或删除前把旧条目移到备份位置，对齐原版 rsync 语义：
  - 默认后缀 `~`（`--backup`，同目录生成 `a.txt~`）；
  - `--backup-dir=DIR` 备份到指定目录、保留相对路径且文件名不加后缀；两者可叠加 `--suffix=S` 自定义后缀；
  - `--backup --delete` 组合下，被删除的文件/目录进备份目录而非彻底消失。
- 新增跨平台备份模块 `backup.go`（`BackupMode` 策略 + `backupPathFor` 路径构造 + `backupExisting` 原子迁移）与 5 个单测；`--delete` 扫描自动 exclude 位于传输目录内部的 backup-dir，避免 `backup/backup` 自我嵌套。
- e2e 新增 `PULL-8`（默认 `~` 后缀）、`PULL-9`（`--backup-dir` + `--delete`）、`PUSH-9`（远端 C receiver 执行备份）三个场景，全部通过（共 24 个断言）。

### 修复

- CLI 已暴露但从未生效的 `--backup` / `--backup-dir` 参数：此前 `main.go` 未传入 `RsyncOptions`、receiver 未实现，用户传参静默无效。现完整打通 CLI → `RsyncOptions` → receiver/push 远端命令链路。
- **修复 `-r` pull 含符号链接目录时死锁**（历史遗留，v0.2.0 即存在）：`FileListReader` 此前无条件读取符号链接目标字段，而 C 版 sender 只在 `-l/-a` 时才写该字段（flist.c:829 `preserve_links && S_ISLNK`）；未启用时 reader 把后续条目字节吞掉，file list 解析错位后流式等待下一帧而死锁。现按 `preserveLinks` 门控读取；`-r` 时符号链接跳过落盘（对齐原版 skipping non-regular file 语义，仍回 NDX echo 保持流一致）；pull 远端命令在单独 `-l`（非 `-a`）时显式追加 `-l`，保证 sender/receiver 两侧一致。e2e `PULL-10` 固化（`-r` 跳过 / `-a` 精确落盘链接目标）。

## [0.2.0] - 2026-12-02

对齐原生 rsync 常用特性：`--delete` 接收端、符号链接双向保留、`-p/-o/-g` 元数据落盘、原版风格传输报告。

### 新增

- `-p/-o/-g` 元数据落盘：新增跨平台 metadata 层（`metadata.go` + `metadata_unix.go`/`metadata_windows.go`，Windows 为 no-op，预留接口）。receiver 在 pull 时按 `rsync.c:set_file_attrs` 顺序先 chown 再 chmod（chown 会清 setuid/setgid），目录权限延后到最深层级应用以避免只读 mode 阻断子项写入，符号链接走 lchown。chown 非 root 失败为 best-effort 降级（debug 日志，不致命）。push 侧 sender 现按 `XMIT_SAME_UID/GID` 协议编码数字 uid/gid 并发送 id lists，远端命令自动带上 `-p/-o/-g` 选项。
- 传输报告对齐原版 rsync 样式：每个文件传输完成后打印文件名 + 大小/百分比/速率/耗时/进度（`big.bin` / `1.43M 100% 339.02kB/s 0:00:04 (xfr#1, to-chk=3/5)`），push 与 pull 两侧一致（`report.go`）；push 收尾统计补上 "total size is N"。
- 新增 metadata 单测（mode 转换含 setuid/setgid/sticky、落盘验证）、e2e `PUSH-8` / `PULL-7` 场景（远端 root chmod/chown 校验 mode/uid/gid；本地 chmod 751/700/750 校验）。

### 修复

- 修复 sender 侧 uid/gid 恒为 0：`CollectFilesToSend` 此前断言 `interface{ Uid() uint32 }` 方法接口，而 macOS/BSD 的 `syscall.Stat_t` 只有 `Uid/Gid` 字段、无方法，断言永远失败后回退到返回 0,0 的占位 stub。新增 `owner_unix.go`/`owner_windows.go` 按平台直接取 `*syscall.Stat_t` 字段。修复后 push 时远端 root 能正确 chown 到本地 uid/gid。
- 补齐符号链接发送路径：`sendOneFileEntry` 现按 `S_IFLNK` 协议写入链接目标（varint30 长度 + 原始字节），修复 `-a`/`-l` push 含符号链接目录时 file list 字节流错位导致的死锁（此前对端按 S_IFLNK 多读链接目标，后续条目全部错位）。`CollectFilesToSend` 改用 `os.Readlink` 读取目标；receiver 路径补齐 `IsSymlink` 分支与 `LinkTarget` 字段传递。
- 新增 `TestFileListReaderSymlinkTarget` 单测与 e2e `PUSH-7` 场景，回归验证链接目标一致性与后续条目不错位。
- 修复 SSH 端口"时有时无"：`--port` 参数此前在 CLI 解析后未传入 `RsyncOptions`，端口完全依赖 `~/.ssh/config`；而 config 读取失败（`operation not permitted`/沙箱/HOME 不同）被静默吞掉并回退默认 22，两者叠加造成连接时好时坏。现 `--port` 打通并优先级最高，两处 config 读取失败改为明确 debug 日志。

### 已知限制

- `-o/-g` 落盘需要接收端为 root（或具备 chown 权限）；非 root 时属主/属组保留为 best-effort，失败仅记 debug 日志，不影响传输结果。
- e2e 测试目录在 macOS `/tmp`（sticky）下时，新建文件继承 wheel(0) 属组属 BSD 目录语义，`PUSH-8` 断言已按源文件实际 uid/gid 对齐。

## [0.1.0] - 2026-12-01

首个可对接版本。核心协议栈完成，并与真实 rsync 3.2.7 服务端（SSH 模式）完成双向端到端验证。

### 新增

- rsync 协议 31/32 握手、multiplexed 数据帧编解码、文件列表生成与解析。
- 增量 delta transfer（弱校验 + MD5 强校验），支持 `-z` 压缩流下的 match token。
- `-z` DEFLATE 压缩传输，每个文件独立压缩状态重置。
- SSH 远程同步双向打通：push（本地→远程）与 pull（远程→本地）。
- 命令行选项：`-r`、`-a`、`-z`、`-v`、`-u`、`-n`、`--checksum`、`--delete`（客户端模式）。
- 与真实 rsync 3.2.7 对接的关键协议修正：
  - 文件列表按 `f_name_cmp` 排序以对齐 NDX 索引；
  - `read_ndx` 增量编码初始 `prev=-1`，支持负数 NDX（含 `NDX_DEL_STATS=-3`）；
  - generator 对目录等非传输条目也发 NDX，需回 echo；
  - push 收尾补齐 goodbye 双向握手（`ReadFinalGoodbye`），消除服务端 code 12；
  - sender 无条件读取 filter list 终止符；SSH exec payload 用 `ssh.Marshal` 封装。
- 本地 cgo 明文探测脚手架，便于绕过 SSH 加密层逐字节排查协议问题。
- `test/e2e_ssh.sh`：14 场景端到端回归，覆盖 push/pull、增量、压缩、`--delete`、mtime、dry-run，md5 校验一致性。

### 已知限制

- `--delete` 仅客户端连接真实 rsync server 时生效；本项目自身 receiver/server 端尚无删除逻辑。
- 未实现：rsyncd daemon 模式、硬链接保留、ACL/xattr、增量递归、zstd/lz4、xxhash 校验和、带宽限制、断点续传、统计/进度显示等。

[0.3.0]: https://gitee.com/extrame/rsync/releases/tag/v0.3.0
[0.2.0]: https://gitee.com/extrame/rsync/releases/tag/v0.2.0
[0.1.0]: https://gitee.com/extrame/rsync/releases/tag/v0.1.0
