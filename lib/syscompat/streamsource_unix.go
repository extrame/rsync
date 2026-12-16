//go:build unix

package syscompat

// Unix 平台的本地 FIFO 流式读取实现。
//
// 只有 Linux 打开门禁（对齐 upstream SUPPORT_STREAM_SOURCE）；其他 unix
// 平台虽能编译，但 StreamSourceSupported() 返回 false，CLI 在选项校验阶段
// 报 "not supported"——与 upstream 一致。底层读取语义仍可单测。
//
// 等待可读的 waitFIFOReadable 分平台：多数 unix 用 poll()（见
// streamsource_wait_poll.go），darwin/netbsd 的内核在 FIFO 空管道 EOF 时
// poll() 不唤醒，改用 select()（见 streamsource_wait_select.go，对齐
// upstream 提交 60b2ccf 的 __APPLE__ 修复）。方案见 docs/stream-source.md。

import (
	"fmt"
	"os"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

func streamSourceSupportedOS() bool {
	// upstream: #if defined __linux__ && !defined __ANDROID__ && ...
	return runtime.GOOS == "linux"
}

func isFifoOS(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeNamedPipe != 0
}

// readChunkSize 是单次 read 的上限；窗口按 stream-size 动态增长但不超此值。
const streamReadChunk = 256 * 1024

func readStreamExactOS(path string, size int64, timeout time.Duration) (*StreamReadResult, error) {
	start := time.Now()

	// O_NONBLOCK 打开：没有 writer 时不阻塞在 open（对齐 upstream pin_stream_source
	// 的非阻塞语义；upstream 靠 poll 施加上限，我们这里靠 Poll deadline）。
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot open FIFO input %q: %w", path, err)
	}
	defer unix.Close(fd)

	deadline := start.Add(timeout)
	data := make([]byte, 0, min64(size, streamReadChunk))
	buf := make([]byte, streamReadChunk)
	peak := 0

	for int64(len(data)) < size {
		want := int64(len(buf))
		if left := size - int64(len(data)); left < want {
			want = left
		}
		n, eof, err := streamReadSome(fd, buf[:want], deadline)
		if err != nil {
			return nil, err
		}
		if eof {
			return nil, fmt.Errorf("%w at %d of %d bytes", ErrStreamShort, len(data), size)
		}
		if n > 0 {
			data = append(data, buf[:n]...)
			if len(data) > peak {
				peak = len(data)
			}
		}
	}

	// 读满 size 后必须在期限内看到 EOF；再读到任何字节都算超限。
	// 对齐 upstream check_stream_eof / match_sums 的"定稿前验证 EOF"。
	extra, eof, err := streamReadSome(fd, buf[:1], deadline)
	if err != nil {
		return nil, err
	}
	if !eof && extra > 0 {
		return nil, fmt.Errorf("%w (%d bytes)", ErrStreamExceeds, size)
	}
	if !eof {
		// 理论上 Poll 报可读但既非 EOF 又无数据不会走到这里；防御性处理。
		return nil, fmt.Errorf("%w (%d bytes)", ErrStreamExceeds, size)
	}

	return &StreamReadResult{Data: data, Size: size, Duration: time.Since(start), PeakBytes: peak}, nil
}

// streamReadSome 等待 fd 可读并读一次（处理 EINTR/EAGAIN）。
// 返回 (n, eof, err)：
//   - eof=true 表示 read 返回 0（writer 已关闭）；
//   - 超时返回 ErrStreamTimeout；
//   - Poll 的 POLLERR/POLLNVAL 等返回包装错误。
func streamReadSome(fd int, buf []byte, deadline time.Time) (int, bool, error) {
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return 0, false, ErrStreamTimeout
		}
		ready, err := waitFIFOReadable(fd, remaining)
		if err != nil {
			return 0, false, err
		}
		if !ready {
			return 0, false, ErrStreamTimeout
		}
		m, rerr := unix.Read(fd, buf)
		if rerr == unix.EINTR || rerr == unix.EAGAIN || rerr == unix.EWOULDBLOCK {
			continue
		}
		if rerr != nil {
			return 0, false, fmt.Errorf("cannot read FIFO input: %w", rerr)
		}
		if m == 0 {
			return 0, true, nil
		}
		return m, false, nil
	}
}

func min64(a, b int64) int {
	if a < b {
		if a > int64(^uint(0)>>1) {
			return int(^uint(0) >> 1)
		}
		return int(a)
	}
	if b > int64(^uint(0)>>1) {
		return int(^uint(0) >> 1)
	}
	return int(b)
}
