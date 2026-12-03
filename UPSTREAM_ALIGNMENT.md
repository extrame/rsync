# 与官方 rsync 的对齐基线

本文档记录 gosync 相对官方 rsync 的**对齐进度与基线 commit**，用于下一次增量对齐：只需从基线 commit 往后看新提交，不必重复评估历史提交。

## 一、基线信息（截至 2026-12-02）

| 项 | 值 |
|---|---|
| 官方仓库 | `https://github.com/WayneD/rsync`（GitHub 直连不可用时使用镜像 `https://gitee.com/mirrors/rsync.git`） |
| 对齐基线 commit | `df0bb4e03a25fdd4fa2dddbbbb06fadd6f7d523d`（`df0bb4e`，2026-11-27） |
| 评估范围 | 基线往前最近 10 条提交（见下表） |
| 本地 C 源码树 | `../c-rsync/`，`RSYNC_VERSION = 3.5.0dev`（早期源码包落地，非 git clone；本次评估使用临时 clone 的官方镜像） |
| gosync 版本 | `v0.4.0` |

> 下次增量对齐起点：`git log --date=short --pretty=format:"%h %ad %s" df0bb4e..HEAD`

## 二、最近 10 条提交评估结论

| commit | 日期 | 主题 | 结论 | 理由 |
|---|---|---|---|---|
| `df0bb4e` | 11-27 | ci: isolate Ubuntu package sources | 跳过 | 纯 CI 配置，与协议/功能无关 |
| `ca3f068` | 11-27 | alt-dest: per-directory compare/copy bases | 跳过 | gosync 无 alt-dest 基础能力 |
| `30f649d` | 11-26 | receiver: log successful file placement | **已复刻（WIP）** | 对应 `--placement-log`，receiver 记录落盘文件 |
| `4f993ff` | 11-26 | flist: skip marked source dirs in local copies | 跳过 | 仅本地拷贝路径，gosync 走 SSH 远端模式 |
| `1915782` | 11-26 | progress: exclude skipped files from progress2 totals | **能力已落地（v0.4.0）** | gosync 已实现 `--info=progress2` 全量进度（v0.4.0），并按该提交语义实现：只有 generator 确认传输（ITEM_TRANSFER）的文件才计入 progress2 总量 |
| `02cfb76` | 11-25 | fake-super: `--chmod-dest` for backup perms | 跳过 | gosync 无 fake-super / backup 体系 |
| `cc4eed0` | 11-25 | daemon: named Unix sockets in module access rules | 跳过 | gosync 无 rsyncd daemon 模式 |
| `ebe5e2d` | 11-24 | backup: preserve deleted dirs, fail on copy errors | **能力已落地（v0.3.0）** | 该提交是对 C 版 backup 的增量修补；gosync 据此补齐了基础 `--backup` 体系（backup-dir 优先、默认 `~` 后缀、`--backup --delete` 删除项进备份、内部 backup-dir 自动 exclude） |
| `0efa098` | 11-23 | sockopts: more socket options incl. strings | 跳过 | 传输层优化，非功能语义 |
| `88610d3` | 11-23 | generator: preserve newer dest symlinks with `--update-links` | **已复刻（已验证）** | 对应 `--update-links`，符号链接独立于 `-u` 的跳过语义 |

**结论**：10 条中 8 条因 gosync 缺少对应基础能力跳过，其中 backup 能力已作为 v0.3.0 落地、progress2 能力已作为 v0.4.0 落地；2 条已复刻并通过验证（见下）。

### 对齐过程中发现的重要 bug（v0.4.1 修复）

在验证 `--stats` 时发现 **双向 delta 传输自 v0.1.0 起一直退化为全量 literal**：
gosync 生成/匹配块强校验和时把 4 字节 `checksum_seed` 无条件前置（`md5(seed||block)`），
而官方 `checksum.c:get_checksum2` 在 `proper_seed_order`（compat flag `CF_CHKSUM_SEED_FIX`，
本端 client_info 未请求 'C'，server 下发的 compat_flags 不含 0x20）下是 seed 后置
（`md5(block||seed)`）。weak checksum 正常命中、strong 全部落空 → `Matched data` 恒为 0，
每次增量传输实际发送全量字节；文件内容仍正确，因此内容级 e2e 断言一直未暴露。

修复：`lib/rsync/blocksum.go` 的包级 `strongChecksum(seed, block, seedFirst)`，
两端共用、按 `compatFlags & CF_CHKSUM_SEED_FIX` 自适应，seed=0 对齐官方不写 seed；
单测覆盖四种语义。实测 push `Matched data: 524,160` / pull `Matched data: 524,300`，
仅传差量字节。另修正常量冲突：`0x20` 官方是 `CF_CHKSUM_SEED_FIX`，gosync 曾误定义为
`CF_COMPRESS_LEVEL`（官方协议无此 flag，压缩级别协商走 negotiated strings）。

## 三、已复刻特性状态

| 官方 commit | 特性 | gosync 侧改动 | 状态 |
|---|---|---|---|
| `88610d3` | `--update-links` | CLI `UpdateLinks` → `RsyncOptions` → `Receiver.updateLinks`；receiver symlink 分支比较 mtime，更新则打印 `is newer` 并跳过 | ✅ 已验证（e2e 回归通过） |
| `30f649d` | `--placement-log` | CLI `PlacementLog` → `Receiver.SetPlacementLog/recordPlacement`；`pullOneFile` rename 成功后追加一行相对路径 | ✅ 已验证（e2e 回归通过） |
| `1915782` | `--info=progress2` 全量进度（含跳过文件排除语义） | `progress.go` `ProgressReporter`：push 挂 `SendToken`/`writeSumTokensAllLiteral`、pull 挂 `receiveTokensForPull`；ITEM_TRANSFER 才 `ExpectFile` 计入总量 | ✅ 已验证（真实服务器 push/pull 双向 + 7 个单测） |

> 排查"pull 卡住"时发现的真正根因（比上述两个特性更基础）：`FileListReader` 无条件读取符号链接目标字段，而 C 版 sender 只在 `-l/-a` 时才写该字段（flist.c:829）。`-r` pull 含符号链接目录时 reader 把后续字节吞掉、file list 解析错位死锁。已按 `preserve_links && S_ISLNK` 门控修复，并让 `-r` 时跳过符号链接落盘（对齐原版 skipping non-regular file 语义）、pull 远端命令在单独 `-l` 时显式加 `-l`。e2e `PULL-10` 固化（`-r` 跳过 / `-a` 精确落盘）。

## 四、下一次增量对齐操作步骤

1. **刷新官方仓库**：`git -C /tmp/rsync-official fetch`，若临时目录已不在则重新 clone 镜像。
2. **列出新增提交**：`git log --date=short --pretty=format:"%h %ad %s" df0bb4e..HEAD`。
3. **逐条评估**：按"gosync 是否具备基础能力 + 是否属协议/功能语义"两条判据决定是否复刻；CI / daemon / backup 类一般跳过。
4. **复刻落地**：CLI 选项 → `RsyncOptions` → 发送/接收端传递 → `Receiver`/`Sender` 实现 → 单测 + e2e（`test/e2e_ssh.sh`，目标配置在 `test/.e2e_target.sh`）。
5. **更新基线**：复刻完成并验证后，把本文件第一节的基线 commit 更新到新的官方 HEAD，并补充第二节评估表、清空第三节 WIP 状态。
