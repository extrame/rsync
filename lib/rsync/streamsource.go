package rsync

// --stream-source 业务层（对齐 upstream 60b2ccf）。
//
// 语义契约（NEWS.md 原话）："Require an exact byte count and EOF before
// replacing a regular destination." 即：从单个本地 FIFO 读恰好 --stream-size
// 字节、随后必须见到 EOF；任一步失败（提前 EOF / 超限 / 超时 / 源非 FIFO /
// 目标非普通文件）都不得改动目标文件。
//
// 与 upstream 架构的差异（有意，见 docs/stream-source.md）：
//   - upstream 把 FIFO 伪装成 S_IFREG 后走 sender/generator/receiver 三进程
//     delta 管线，用 rolling checksum 复用目标 basis 块；
//   - gosync 本地路径是 io.Copy（无 delta），因此这里直接把字节读到同目录
//     临时文件再原子 rename。delta 复用是优化而非语义，"精确字节 + EOF 后
//     才发布"的语义完全一致。进度/统计按实际读到的 size 记账。

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/extrame/rsync/lib/syscompat"
)

// maxStreamSize 对齐 upstream options.c 的 SIZE_ARG_MAX - MAX_MAP_SIZE 余量：
// 上限内留足 matcher 前瞻窗口。gosync 不做窗口匹配，取一个保守上限避免
// 超大 size 触发内存分配失控。
const maxStreamSize = int64(math.MaxInt32) * 8 // ~17GiB，留足 HEADROOM

// StreamSource 是解析后的 --stream-source 配置。
type StreamSource struct {
	Enabled bool
	Size    int64
	Timeout time.Duration
}

// NoStreamSource 返回"未启用"的值。
func NoStreamSource() StreamSource { return StreamSource{} }

// ParseStreamSource 解析 --stream-source / --stream-size / --stream-timeout。
// sizeArg 必填（对齐 "requires --stream-size"）；timeoutSec 必须为正且在
// INT_MAX/1000 内（对齐 options.c:1582）。
func ParseStreamSource(enabled bool, sizeArg string, timeoutSec int) (StreamSource, error) {
	if !enabled {
		return NoStreamSource(), nil
	}
	if sizeArg == "" {
		return NoStreamSource(), errors.New("--stream-source requires --stream-size")
	}
	n, err := parseSizeArg(sizeArg, 'b')
	if err != nil {
		return NoStreamSource(), fmt.Errorf("invalid --stream-size %q: %w", sizeArg, err)
	}
	if n < 0 || n > maxStreamSize {
		return NoStreamSource(), fmt.Errorf("--stream-size %q out of range", sizeArg)
	}
	if timeoutSec <= 0 || int64(timeoutSec) > int64(math.MaxInt32)/1000 {
		return NoStreamSource(), errors.New("--stream-source requires a positive --stream-timeout within the supported range")
	}
	return StreamSource{Enabled: true, Size: n, Timeout: time.Duration(timeoutSec) * time.Second}, nil
}

// SyncStreamSource 执行一次 FIFO→普通文件的精确流式传输。
//
// 步骤（对齐 upstream check_stream_options + sender/map/match/receiver 的语义）：
//  1. 平台门禁（非 Linux 直接 ErrStreamUnsupported）；
//  2. 源必须是具名 FIFO（S_ISFIFO），否则 ErrStreamNotFIFO；
//  3. 目标父目录必须已存在；目标若存在必须是普通文件，否则拒绝并保留；
//  4. 从 FIFO 精确读 size 字节并验证 EOF（失败不改目标）；
//  5. 写到同目录临时文件 .<base>.<rand>，成功 rename 覆盖目标；失败删除临时文件。
func SyncStreamSource(source, dest string, cfg StreamSource) error {
	if !cfg.Enabled {
		return errors.New("stream source is not enabled")
	}
	// 平台门禁在 CLI 选项校验阶段施加（对齐 upstream check_stream_options
	// 在 --stream-source 解析时就报 "not supported"，到不了传输阶段）；
	// 这里不重复门禁，便于所有 unix 平台对流式语义做单元测试。

	// 2. 源必须是 FIFO（upstream make_file/send_file_list 的 "one readable
	// FIFO source"，测试里普通文件/symlink 都以 exit 11 "FIFO" 拒绝）。
	if !syscompat.IsFIFO(source) {
		return fmt.Errorf("%w: %s", syscompat.ErrStreamNotFIFO, source)
	}

	// 3. 目标：父目录必须已存在（upstream get_local_name 要求 existing
	// destination directory）；目标若存在必须是普通文件。
	dstDir := filepath.Dir(dest)
	dirInfo, err := os.Stat(dstDir)
	if err != nil || !dirInfo.IsDir() {
		return fmt.Errorf("--stream-source requires an existing destination directory: %s", dstDir)
	}
	if dstInfo, err := os.Lstat(dest); err == nil {
		if !dstInfo.Mode().IsRegular() {
			return fmt.Errorf("--stream-source will not replace a non-regular destination: %s", dest)
		}
	}

	// 4. 精确读 + EOF 校验。失败在此返回，目标尚未被触碰。
	res, err := syscompat.ReadStreamExact(source, cfg.Size, cfg.Timeout)
	if err != nil {
		return err
	}

	// 5. 同目录临时文件 + 原子 rename。伪装成普通文件：mode 取 FIFO 的
	// ACCESSPERMS（upstream make_file: S_IFREG | (st_mode & ACCESSPERMS)）。
	srcInfo, err := os.Lstat(source)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dstDir, "."+filepath.Base(dest)+".*")
	if err != nil {
		return fmt.Errorf("cannot create temporary file for stream destination: %w", err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		tmp.Close()
		if !ok {
			os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(res.Data); err != nil {
		return fmt.Errorf("cannot write stream destination: %w", err)
	}
	if err := tmp.Chmod(srcInfo.Mode().Perm()); err != nil {
		return fmt.Errorf("cannot set stream destination mode: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cannot close stream destination: %w", err)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return fmt.Errorf("cannot publish stream destination: %w", err)
	}
	ok = true
	return nil
}

// StreamResultSummary 生成对齐 upstream 的传输统计行（供进度/--stats 使用）。
func StreamResultSummary(res *syscompat.StreamReadResult) string {
	return fmt.Sprintf("Total file size: %d bytes", res.Size)
}

// 透传 syscompat 的错误判定，供 main.go 映射退出码，避免 main 直接依赖
// syscompat 的错误类型细节。
func IsStreamFileIO(err error) bool  { return syscompat.IsStreamFileIO(err) }
func IsStreamTimeout(err error) bool { return syscompat.IsStreamTimeout(err) }
