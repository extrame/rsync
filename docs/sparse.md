# `--sparse` / 稀疏文件写入（对齐 upstream `aee8f3d`）

## 背景

rsync 的 `--sparse`（`-S`）让 receiver 在写文件时把连续的零区间写成文件
系统的"洞"（hole），读取时仍为零字节，但磁盘上不实际分配空间。upstream
commit `aee8f3d`（`receiver: preserve destination prefixes during sparse
append`）修正了 `--sparse` 与 `--append` / `--append-verify` 组合时的两处
语义缺陷：

1. `receiver.c`：whole-file 稀疏替换原先无条件 `ftruncate(fd, 0)`，在 append
   模式下会把目标端已有的前缀截掉；修正为 `append_mode <= 0` 时才截断。
2. `fileio.c:write_sparse`：第一次稀疏写若从 append 前缀之后开始
   （`l1 && !sparse_seek`），把 `sparse_past_write = offset`，使打洞位置从
   append 偏移算起，而不会错误地打在前缀之前的 offset 0。

upstream 的回归测试 `testsuite/tests/transfer/append-sparse.py` 用
`prefix + gap(全零)` 形态的文件，在 local / delta 两种模式下验证
`--append` / `--append-verify`（含 verify-redo）之后文件内容完整。

## gosync 的实现

### 架构差异

C 端在流式收包时逐块 `write_sparse()` + `sparse_end()`；gosync 的 receiver
把整文件在内存里重建为 `data []byte`（append 时 `data = basis + tail`）后
一次性落盘。因此 gosync 用一个**完整的稀疏写原语**
`syscompat.WriteSparseFile(path, data, perm, prefixLen)` 承载同样的语义：

- 按 `SPARSE_WRITE_SIZE` 分块探测全零块，用 `Seek` 越过长零区间形成洞；
- 混合块逐字节处理：非零字节写出、零字节累计进洞；
- 末尾用 `Truncate(len(data))` 定长，尾部的洞由定长产生（`sparse_end`）；
- **前缀保护（aee8f3d 第 1/2 点）**：`prefixLen > 0` 时（append 场景，等于
  本地 basis 长度），前 `prefixLen` 字节逐字节写出、零也不打洞，洞只从
  `prefixLen` 之后开始（等价于 `sparse_past_write = offset`）；`data` 已含
  完整前缀、`Truncate` 定长到 `data` 全长，不会截断前缀（等价于 append 时
  不 `ftruncate(fd,0)`）。

receive 侧的统一定盘入口 `Receiver.writeRegularFile` 在 `--sparse` 开启时
走该原语，并把 append 的 `len(basisData)` 作为 `prefixLen` 传入；普通
（非 append）传输传 0。本地拷贝路径 `copyFile` 同样支持 `--sparse`。

### 选项传播

- CLI：`-S` / `--sparse` → `cli.Options.Sparse` → `RsyncOptions.Sparse`；
- pull：远端是 sender，稀疏写只在本地 receiver 生效；`proto.SetSparse` 仍
  把 `S` 加入 server 命令（对齐 `options.c:3318` 的无条件转发，对 sender
  无副作用）；本地 `recv.SetSparse` 启用稀疏落盘；
- push：远端是 receiver，必须让它启用稀疏写——SSH server 命令在选项簇加
  `S`，daemon 模式加 `--sparse`；gosync daemon 的参数解析同时识别长
  `--sparse` 与短簇 `S`，并 `recv.SetSparse`。

### 跨平台门禁

OS 相关能力放在 `lib/syscompat`，沿用 `--stream-source` 的分层模式：

| 平台 | `SparseSupported()` | 行为 |
|---|---|---|
| unix（Linux/BSD/macOS） | `true` | `Seek` + `Truncate` 形成洞（POSIX 语义） |
| Windows | `false` stub | 写出正确的全零内容，未必省盘；原生 `FSCTL_SET_SPARSE` 方案见下 |
| 其他（plan9/js/wasip1） | `false` stub | 同上 |

`WriteSparseFile` 本身只用 Go 标准库的 `os.File.Seek` / `Truncate`，在所有
平台都产出正确内容；`SparseSupported()` 仅表示"能否保证真正省盘"。这与
upstream 的 "can't punch hole → write zeros" 回退语义一致。

### 有意省略的部分

- **物理省盘断言的局限**：macOS APFS（及部分虚拟/网络 FS）对稀疏文件和
  密集文件报告相同的 `st_blocks`，无法从 `st_blocks` 判定是否真的省盘。
  稀疏算法的确定性契约用"跳过的字节数（skipped）+ 内容正确"验证，不依赖
  FS 的块统计。
- **push + `--append` 到 gosync daemon** 的 NDX 越界是 gosync sender 既有的
  daemon append 限制（不带 `--sparse` 同样复现），不在本次对齐范围内；
  `--sparse` 本身（整文件 push）的 daemon 路径已验证通过。

## 后续方案（Windows 原生打洞）

Windows 上可用 `DeviceIoControl(FSCTL_SET_SPARSE)` 先把文件标记为稀疏，
再对零区间用 `FSCTL_SET_ZERO_DATA` 打洞。Go 标准库无跨版本封装，需按
目标 Windows 版本引入 `golang.org/x/sys/windows` 或最小 syscall shim；在
该实现落地前 `SparseSupported()` 保持 `false`，内容语义不受影响。

## 验证

- 单元测试：`lib/syscompat/sparse_test.go`（内容 / 洞跳过计数 / 前缀保护 /
  前缀 clamp）、`lib/rsync/sparse_test.go`（receiver 落盘 + 平台门禁）、
  `lib/cli/parser_test.go`（`-S`/`--sparse` 解析）。
- 端到端（native rsync 3.4.3 daemon 对照）：从 daemon 拉 `-aS --append`、
  `-aS --append-verify`（含 mismatched-prefix redo）内容逐字节正确；
  gosync push `-aS` 到 native daemon（`S` 转发）；本地 `-aS` 拷贝；
  gosync push `-aS` 到 gosync daemon（`--sparse` 长参数解析路径）。
- 交叉编译：windows/linux amd64、plan9、js/wasm 均通过。
