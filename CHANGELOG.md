# Changelog

本文件记录本项目的版本变更。版本命名遵循 [Semantic Versioning](https://semver.org/)。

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
