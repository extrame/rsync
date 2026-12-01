# Changelog

本文件记录本项目的版本变更。版本命名遵循 [Semantic Versioning](https://semver.org/)。

## [Unreleased]

### 新增

- `--delete` 接收端删除逻辑：pull 时 Go receiver 现比对本地目录与 sender file list，删除本地多余的文件/目录/符号链接（对应 C 版 generator 的 delete pass，采用 delete_before 语义）。按类型统计删除数，收尾阶段通过 `NDX_DEL_STATS(-3)` + 5 varint 上报；补全收尾握手对转发 del_stats 的消费。
- 新增 `TestDeleteExtraneous` 单测与 e2e `PULL-6` 场景（删除多余文件/目录/符号链接 + md5 + 无 code 12）。

### 修复

- 补齐符号链接发送路径：`sendOneFileEntry` 现按 `S_IFLNK` 协议写入链接目标（varint30 长度 + 原始字节），修复 `-a`/`-l` push 含符号链接目录时 file list 字节流错位导致的死锁（此前对端按 S_IFLNK 多读链接目标，后续条目全部错位）。`CollectFilesToSend` 改用 `os.Readlink` 读取目标；receiver 路径补齐 `IsSymlink` 分支与 `LinkTarget` 字段传递。
- 新增 `TestFileListReaderSymlinkTarget` 单测与 e2e `PUSH-7` 场景，回归验证链接目标一致性与后续条目不错位。
- 修复 SSH 端口"时有时无"：`--port` 参数此前在 CLI 解析后未传入 `RsyncOptions`，端口完全依赖 `~/.ssh/config`；而 config 读取失败（`operation not permitted`/沙箱/HOME 不同）被静默吞掉并回退默认 22，两者叠加造成连接时好时坏。现 `--port` 打通并优先级最高，两处 config 读取失败改为明确 debug 日志。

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

[0.1.0]: https://gitee.com/extrame/rsync/releases/tag/v0.1.0
