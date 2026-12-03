# rsync — rsync 的 Go 实现

> **⚠️ 警告：本项目是 rsync 的 Go 语言重写版本，尚未实现完整功能。请勿在生产环境中使用，使用需谨慎！**

## 项目简介

本项目是一个用纯 Go 语言重新实现的 rsync 工具，旨在提供跨平台的文件同步能力。它兼容 rsync 协议，可以与原生 rsync 服务端进行通信。

**Go Module**: `gitee.com/extrame/rsync`

## 快速安装

### 使用 go install（推荐）

```bash
# 直接安装到 $GOPATH/bin 或 $HOME/go/bin
go install gitee.com/extrame/rsync/cmd/rsync@latest
```

安装完成后，即可在命令行使用 `rsync` 命令。

### 从源码编译

```bash
git clone https://gitee.com/extrame/rsync.git
cd rsync
make
```

## 当前状态

本项目处于**开发阶段**，核心协议栈已通过真实 rsync 3.2.7 服务端（SSH 模式）的端到端测试：push 与 pull 两个方向、增量 delta、压缩、`--delete`、符号链接、mtime、权限/属主落盘（`-p/-o/-g`）均可用；功能尚不完整，不建议用于生产环境。

已通过 `test/e2e_ssh.sh` 对一台运行 rsync 3.2.7 的真实服务端完成 25/25 场景回归（详见「测试」章节）。

## 已实现功能

### 核心协议
- ✅ rsync 协议版本 31/32 握手
- ✅ Multiplexed 数据帧编解码
- ✅ 文件列表（file list）生成与解析
- ✅ 增量校验和匹配（delta transfer）
- ✅ Token 流编解码（literal tokens 和 match tokens）
- ✅ MD5 文件校验和

### 压缩支持
- ✅ `-z` 压缩传输（DEFLATED_DATA 块格式）
- ✅ 压缩 token 流的发送与接收
- ✅ 每个文件独立压缩状态重置

### 传输模式
- ✅ 本地文件同步
- ✅ SSH 远程同步（push 本地→远程、pull 远程→本地双向打通）
- ✅ 符号链接保留（`-l` / `-a`，push 与 pull 双向；链接目标按协议精确传输）
- ✅ Go sender ↔ rsync 3.x server（SSH 模式，含 `--delete`、mtime 保留）
- ✅ rsync 3.x server → Go receiver（SSH pull，含增量 delta、`-z` 压缩）

> 与真实 rsync 3.2.7 对接的关键协议细节：文件列表按 wire 遍历序接收后必须按 `f_name_cmp` 排序才能与 NDX 索引对齐；`read_ndx` 增量编码初始 prev=-1；generator 对目录等非传输条目也发 NDX（需回 echo）；push 收尾需读完 generator 的 final goodbye DONE 并回写 echo DONE、再读回 echo 确认（`read_final_goodbye`），否则 generator 报 code 12；sender 无条件读取 filter list 终止符；SSH exec payload 必须用 `ssh.Marshal`。

### 命令行选项
- ✅ `-r` 递归同步
- ✅ `-a` archive 模式（-rlptgoD）
- ✅ `-z` 压缩传输
- ✅ `-v` 详细输出
- ✅ `-u` 更新模式（跳过较旧文件）
- ✅ `-n` 干运行模式
- ✅ `--delete` 删除多余文件（push 由远程 server 执行；pull 由本地 receiver 执行，双向均可用）
- ✅ `--checksum` 基于校验和跳过
- ✅ `-p` 权限保留（chmod 落盘，含 setuid/setgid/sticky 位）
- ✅ `-o` / `-g` 属主/属组保留（chown/lchown 落盘；非 root 下 best-effort 降级，不致命）
- ✅ `--port` 显式指定 SSH 端口（优先级最高，覆盖 `~/.ssh/config`）
- ✅ `--backup` / `--backup-dir` / `--suffix` 备份（覆盖前备份旧文件，默认 `~` 后缀；`--backup-dir` 保留相对路径；`--backup --delete` 时删除项进备份目录）
- ✅ `--progress` 单文件实时进度（传输中按 `\r` 刷新大小/百分比/速率/耗时，完成时打印原版风格统计行；非终端（管道/重定向）自动降级为只输出完成行）
- ✅ `--info=progress2` 全量进度（单行全局刷新：跨所有文件累计字节/百分比/速率/`(xfr#, to-chk)`；跳过的文件不计入总量，对齐官方 rsync 1915782；非终端下结束时输出一次最终行）
- ✅ `--stats` 传输统计（push/pull 双向；`Number of files` 按类型分桶，`Matched data` 真实反映 delta 命中字节）

## 未实现功能

### 协议层
- ✅ 标准 rsync delta transfer（弱校验 + MD5 强校验，含 `-z` 压缩流下的 match token）
- ❌ LZ4 增量传输
- ❌ 批处理模式（batch mode）
- ❌ 硬链接保留
- ❌ ACL 支持
- ❌ xattr 扩展属性支持
- ⚠️ 增量递归（inc_recurse）：协议字段已解析，未启用增量文件列表模式

### 压缩算法
- ❌ zstd 压缩支持
- ❌ lz4 压缩支持
- ❌ 压缩算法协商（compress list）

### 校验和算法
- ❌ xxh128/xxh3/xxh64 校验和
- ❌ SHA1 校验和
- ❌ 自定义校验和选择（--checksum-choice）

### 网络功能
- ❌ rsync daemon 模式（rsyncd）
- ❌ IPv6 支持
- ❌ 带宽限制（--bwlimit）
- ❌ 断点续传（--partial, --append）

### 高级选项
- ❌ 包含/排除规则的完整语法（filter rules）
- ❌ inplace 更新
- ✅ 符号链接保留（`-l` / `-a`）：push 与 pull 双向均按 `S_IFLNK` 协议写入/读取链接目标（varint30 + 目标字节）
- ❌ `--copy-links` / `--safe-links` 等链接策略选项
- ❌ 设备文件和特殊文件支持
- ✅ 传输报告（默认按原版 rsync 样式打印每个文件的大小/速度/耗时/进度：`1.43M 100% 339.02kB/s 0:00:04 (xfr#1, to-chk=3/5)`）
- ✅ `--progress`（单文件实时进度）与 `--info=progress2`（全局全量进度行）
- ✅ `--stats` 原版风格传输统计（Number of files/Literal/Matched/File list size/Total bytes sent/speedup 等，与原版 rsync 输出格式一致）

### `--delete` 功能说明

`--delete` 双向均可用：

- **push**（本地→远程）：删除操作由远程 `rsync --server` 进程完成。协议层负责发送 `--delete` 选项、filter list 终止标记、目录条目 `XMIT_TOP_DIR` 标记，并消费收尾的 `NDX_DEL_STATS`。
- **pull**（远程→本地）：由本地 receiver 执行删除。[receiver.go](lib/rsync/receiver.go) 在读取 file list 后比对本地目录树，删除本地存在但 file list 中没有的文件/目录/符号链接（对应 C 版 generator 的 delete pass，采用 delete_before 语义），按类型统计后通过 `NDX_DEL_STATS(-3)` + 5 varint 上报，收尾握手能正确消费 server 转发的 del_stats。

> 注：本项目原生 server 模式（[server.go](lib/rsync/server.go)，即真实 rsync 客户端 push 到 Go server）尚未接入接收端删除逻辑；日常 SSH pull/push 双向路径已完整支持。filter 规则（exclude/include）目前未实现，删除时不做规则过滤。

## 项目结构

```
rsync/
├── cmd/
│   └── rsync/             # 主 CLI 入口
├── lib/
│   ├── cli/               # 命令行解析
│   ├── checksum/          # 校验和实现（MD4/MD5）
│   ├── compress/          # 压缩工具
│   ├── flist/             # 文件列表处理
│   ├── match/             # 匹配算法
│   ├── remote/            # 远程连接
│   ├── rsync/             # 核心协议实现
│   │   ├── compressed.go    # 压缩 token 流
│   │   ├── flist_reader.go # 文件列表读取
│   │   ├── multiplex.go    # 多路复用
│   │   ├── progress.go     # 实时进度（--progress / --info=progress2）
│   │   ├── receiver.go     # 接收端
│   │   ├── sender.go       # 发送端
│   │   └── ...
│   ├── ssh/               # SSH 连接库
│   └── syscompat/         # 系统适配层（uid/gid、lchown、终端检测、ssh-agent 等平台差异集中于此，业务层只依赖抽象接口）
└── Makefile
```

## 基本用法

```bash
# 本地同步
rsync -avz /path/to/source/ /path/to/dest/

# SSH 远程同步
rsync -avz /path/to/source/ user@host:/path/to/dest/

# 干运行（不实际传输文件）
rsync -avzn /path/to/source/ /path/to/dest/

# 删除目标多余文件
rsync -avz --delete /path/to/source/ /path/to/dest/

# 查看版本
rsync --version
```

## 作为 Go 库使用

```go
import (
    "gitee.com/extrame/rsync/lib/rsync"
)

opts := &rsync.RsyncOptions{
    Archive:     true,
    Compress:    true,
    Source:      []string{"/path/to/source/"},
    Destination: "/path/to/dest/",
}

sync := rsync.NewRsync(opts)
if err := sync.Sync(); err != nil {
    panic(err)
}
```

## 测试

```bash
# 单元测试
go test ./lib/rsync/ ./lib/checksum/

# 运行压缩相关测试
go test ./lib/rsync/... -v -run TestCompressed
```

### 与真实 rsync 的端到端测试

`test/e2e_ssh.sh` 会连接一台运行 rsync 3.2.7 的 SSH 主机（连接目标通过脚本顶部 `HOST` / `PORT` / `USER` 环境变量或脚本内默认值指定，使用自有服务器时请自行替换），覆盖 push/pull 双向、增量 delta、压缩、`--delete`（push 与 pull 双向）、符号链接（push 保留 + pull 的 `-r` 跳过 / `-a` 落盘）、mtime、`-p/-o/-g` 元数据落盘、`--backup`（含 `--backup-dir` + `--delete`）、dry-run 等场景（共 25 个断言），并以 md5 校验文件一致性：

```bash
./test/e2e_ssh.sh
# 最近一次结果：PASS=25 FAIL=0
```

测试目标优先从 `test/.e2e_target.sh`（本地私有配置，不入库，内容如 `HOST=1.2.3.4 PORT=22 RUSER=root`）读取，也可用环境变量 `HOST` / `PORT` / `USER` 覆盖。

调试输出默认关闭；设置 `GOSYNC_DEBUG=1` 后会把协议交互细节打印到 stderr，便于排查对接问题。真实服务端返回的错误（如 `[rsync-stderr]`）始终会显示。

> push 收尾已实现完整的 goodbye 双向握手（`ReadFinalGoodbye`）：读完 generator 的 final DONE、回写 echo DONE、再读回 echo 确认。服务端 generator 不再打印 `connection unexpectedly closed`（code 12）；基础/增量/`--delete`/`-z`/`-a` 各场景服务端 stderr 均无错误、客户端退出码为 0。

## 技术栈

- **Go 1.26**
- **cobra** — 命令行框架
- **compress/flate** — 纯 Go 实现的 DEFLATE 压缩（无 cgo 依赖，可交叉编译）

## 与原生 rsync 的兼容性

| 场景 | 状态 | 说明 |
|------|------|------|
| Go sender → rsync 3.x server（push） | ✅ 可用 | SSH 模式，支持增量 delta、`-z`、`--delete`、mtime、`-p/-o/-g` 元数据落盘（远端 root 时 uid/gid 正确 chown）；收尾 goodbye 双向握手完整，无 code 12 警告 |
| rsync 3.x server → Go receiver（pull） | ✅ 可用 | SSH 模式，支持增量 delta、`-z`、`--delete`、mtime、`-p/-o/-g` 元数据落盘；file list 按 `f_name_cmp` 排序对齐 NDX |
| rsync daemon 模式（873 端口） | ❌ 不支持 | 仅 SSH exec 模式已验证 |

## 许可证

本项目基于与 rsync 相同的许可证发布。

## 贡献

欢迎贡献代码！请确保通过现有测试，并为新功能添加测试用例。

## 路线图

1. **v0.1** ✅ — 核心协议栈 + 真实 rsync 3.2.7 双向对接（delta transfer、压缩、SSH push/pull）
2. **v0.2** ✅ — 对齐原生 rsync 常用特性（`--delete` 接收端、符号链接、`-p/-o/-g` 元数据落盘、原版风格传输报告）
3. **v0.3** ✅ — 备份选项（`--backup` / `--backup-dir` / `--suffix`，push/pull 双向）
4. **v0.4** ✅ — 实时进度（`--progress` / `--info=progress2`）+ 系统适配层 `lib/syscompat`（平台差异集中收敛）
5. **v0.4.1** ✅ — `--stats` 传输统计 + **修复双向 delta 全量退化**（块 strong sum 的 seed 顺序与对端不一致，Matched data 恒为 0，增量传输一直在发全量）
5. **v0.5** — 压缩算法协商（zstd/lz4）、校验和选择（xxhash）与 filter 完整语法
6. **v0.6** — 性能优化与元数据完整性（硬链接、ACL、xattr）

变更历史详见 [CHANGELOG.md](CHANGELOG.md)。
