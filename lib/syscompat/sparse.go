package syscompat

// 稀疏文件写入的公共 API（对齐 upstream fileio.c:write_sparse / sparse_end，
// 以及 aee8f3d "preserve destination prefixes during sparse append"）。
//
// 设计要点（gosync 与 C 的架构差异）：
//   - C 端在流式收包时逐 write_sparse() 块判断零字节、前导/尾部零用 lseek
//     跳过（形成洞），末尾 sparse_end() 用 ftruncate 定长（尾部洞）。
//   - gosync receiver 把整文件在内存里重建好（含 --append 前缀 + 尾部字面
//     数据）后一次性落盘，因此这里提供 "把一段完整字节流稀疏写入文件" 的
//     原语：连续零区间用 Seek 跳过（形成洞），非零字节写出，最后 Truncate
//     到目标长度让尾部零成为洞。
//   - aee8f3d 的两处修正映射到本原语：
//     1) append 时 whole-file 替换不再 ftruncate(fd,0) 丢前缀 —— 由
//        data 已含完整前缀（basisData+tail）、Truncate 定长到 data 全长保证；
//     2) sparse_past_write=offset 让首个前导零块的洞从 append 位置算起 ——
//        由 PrefixLen 指定"已有前缀长度"，前缀区域的零按真实字节写入、
//        不做稀疏化，洞只从该偏移之后才开始。
//
// 平台差异：真正把"跳过的零区间"变成稀疏洞依赖 seek 后写入 + ftruncate，
// 在所有支持稀疏文件的文件系统上都成立；不支持的文件系统退化为全零写入，
// 内容仍正确（与 upstream "can't punch hole -> write zeros" 一致）。
// SparseSupported() 报告当前平台是否能保证洞真正省盘（unix 为 true，其余
// 平台先 stub 为 false，跨平台实现方案见 docs/sparse.md）。

import (
	"io"
	"os"
)

// SparseWriteOptions 控制一次稀疏写。
type SparseWriteOptions struct {
	// PrefixLen 是目标文件已经存在的、必须原样保留的前缀长度（append 场景
	// 等于已有 basis 文件长度）。这段字节原样写入，其中的零不做稀疏化，
	// 洞只从该偏移之后开始计算——对应 aee8f3d 的 sparse_past_write=offset。
	PrefixLen int64
}

// sparseChunk 是零块探测的缓冲单位（对齐 upstream SPARSE_WRITE_SIZE）。
const sparseChunk = 16 * 1024

// WriteSparseFile 把 data 稀疏写入 path：
//  1. 前缀 [0, PrefixLen) 原样写入，不做洞检测（保留 append 前缀）；
//  2. 之后按 sparseChunk 分块探测，全零块 Seek 跳过（形成洞），混合块逐
//     字节写出非零部分、零部分累计成洞；
//  3. 末尾用 Truncate 定长，使尾部零区间成为洞且文件长度等于 len(data)。
//
// 返回实际写入/跳过的字节数，便于 --stats 与测试核对。
func WriteSparseFile(path string, data []byte, perm os.FileMode, prefixLen int64) (written, skipped int64, err error) {
	if prefixLen < 0 {
		prefixLen = 0
	}
	if prefixLen > int64(len(data)) {
		prefixLen = int64(len(data))
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return 0, 0, err
	}
	ok := false
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if !ok {
			os.Remove(path)
		}
	}()

	// 前缀区原样写入：即便含零也照写，绝不打洞（对齐 aee8f3d 的
	// "sparse_past_write = offset"——洞只能从前缀之后开始）。
	if prefixLen > 0 {
		n, werr := f.Write(data[:prefixLen])
		written += int64(n)
		if werr != nil {
			return written, skipped, werr
		}
		if n != int(prefixLen) {
			return written, skipped, io.ErrShortWrite
		}
	}

	// 稀疏区：flushHole 把累计的零字节用 Seek 跳过。
	var pendingZeros int64
	flushHole := func() error {
		if pendingZeros > 0 {
			if _, e := f.Seek(pendingZeros, io.SeekCurrent); e != nil {
				return e
			}
			skipped += pendingZeros
			pendingZeros = 0
		}
		return nil
	}

	for i := int(prefixLen); i < len(data); {
		end := i + sparseChunk
		if end > len(data) {
			end = len(data)
		}
		allZero := true
		for j := i; j < end; j++ {
			if data[j] != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			// 整块零：全部累计成洞，一次 Seek 跳过。
			pendingZeros += int64(end - i)
			i = end
			continue
		}
		// 混合块：逐字节处理，非零字节前先把累计的洞 seek 过去。
		for j := i; j < end; j++ {
			if data[j] == 0 {
				pendingZeros++
				continue
			}
			if err := flushHole(); err != nil {
				return written, skipped, err
			}
			if _, err := f.Write(data[j : j+1]); err != nil {
				return written, skipped, err
			}
			written++
		}
		i = end
	}
	if err := flushHole(); err != nil {
		return written, skipped, err
	}
	// sparse_end：定长到 data 全长，尾部未写的部分成为洞。append 时 data
	// 已含完整前缀，定长不会截断前缀——正是 aee8f3d 修正的 "whole-file
	// sparse replace 在 append 时不得 ftruncate(fd,0)" 语义。
	if err := f.Truncate(int64(len(data))); err != nil {
		return written, skipped, err
	}
	ok = true
	return written, skipped, nil
}
