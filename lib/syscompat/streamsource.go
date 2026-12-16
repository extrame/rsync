package syscompat

// 本地 FIFO 流式传输支撑层（对齐 upstream 60b2ccf 的 --stream-source）。
//
// upstream 只在 Linux 且一组特性齐全（O_PATH/O_NOFOLLOW/clock_gettime/
// fstatfs/linux.magic.h 等，见 rsync.h:SUPPORT_STREAM_SOURCE）时才启用该
// 功能；其他平台在选项校验阶段就报 "not supported on this platform"。
// gosync 沿用同一平台门禁：StreamSourceSupported() 在非 Linux 返回 false。
//
// 分层：
//   - 本文件定义错误类型、门禁与读取器抽象；
//   - streamsource_unix.go：Linux 完整实现（非阻塞打开 + Poll 超时 +
//     精确读 + EOF 校验）；macOS/*BSD 虽能编过，但门禁返回 false，
//     行为与 upstream 的 "not supported" 一致。
//   - streamsource_windows.go / streamsource_other.go：stub（不支持）。
//
// 跨平台方案见 docs/stream-source.md。

import (
	"errors"
	"fmt"
	"time"
)

var (
	// ErrStreamTimeout：等待 FIFO 数据或 EOF 超过 --stream-timeout（RERR_TIMEOUT=30）。
	ErrStreamTimeout = errors.New("FIFO input timed out")
	// ErrStreamShort：FIFO 在读满 --stream-size 前就 EOF（RERR_FILEIO=11）。
	ErrStreamShort = errors.New("FIFO input ended before --stream-size")
	// ErrStreamExceeds：FIFO 超过 --stream-size 仍未 EOF（RERR_FILEIO=11）。
	ErrStreamExceeds = errors.New("FIFO input exceeds --stream-size")
	// ErrStreamNotFIFO：源不是具名管道（RERR_FILEIO=11，消息含 FIFO）。
	ErrStreamNotFIFO = errors.New("source is not a FIFO")
	// ErrStreamUnsupported：平台不支持 --stream-source。
	ErrStreamUnsupported = errors.New("--stream-source is not supported on this platform")
)

// StreamReadResult 是一次成功的 FIFO 精确读取的结果。
type StreamReadResult struct {
	Data      []byte        // 恰好 Size 字节
	Size      int64         // = --stream-size
	Duration  time.Duration // 从打开到 EOF 的耗时（用于统计）
	PeakBytes int           // 读取期间缓冲峰值（诊断用）
}

// StreamSourceSupported 报告当前平台/构建是否支持 --stream-source。
// 对齐 upstream SUPPORT_STREAM_SOURCE：仅 Linux 为 true。
func StreamSourceSupported() bool { return streamSourceSupportedOS() }

// IsFIFO 判断路径是否为具名管道（mkfifo）。upstream 用 S_ISFIFO；
// Go 的 os.FileMode 对应位为 os.ModeNamedPipe。
func IsFIFO(path string) bool { return isFifoOS(path) }

// ReadStreamExact 从具名管道 path 精确读 size 字节并验证 EOF：
//   - 非阻塞打开（无 writer 不卡在 open），用 Poll 等待数据/EOF 并施加
//     timeout 期限（对应 upstream read_stream 的 poll + deadline）；
//   - 恰好读满 size 字节后在期限内读到 EOF；
//   - 提前 EOF → ErrStreamShort；多出字节 → ErrStreamExceeds；
//     等待超时 → ErrStreamTimeout；打开/读错误 → 包装错误。
//
// 平台实现在 streamsource_<os>.go。平台门禁（StreamSourceSupported）由
// CLI 在选项校验阶段施加（对齐 upstream check_stream_options）；本入口
// 本身不做门禁，便于在所有 unix 平台上对读取语义做单元测试。不支持的
// 平台（windows/other）由 stub 的 readStreamExactOS 返回 ErrStreamUnsupported。
func ReadStreamExact(path string, size int64, timeout time.Duration) (*StreamReadResult, error) {
	return readStreamExactOS(path, size, timeout)
}

// IsStreamFileIO 报告错误是否属于 stream-source 的 "bad stream" 家族
// （对应 C 端 RERR_FILEIO=11：short / exceeds / not-FIFO）。
func IsStreamFileIO(err error) bool {
	return errors.Is(err, ErrStreamShort) || errors.Is(err, ErrStreamExceeds) ||
		errors.Is(err, ErrStreamNotFIFO)
}

// IsStreamTimeout 报告错误是否为 stream-source 超时（RERR_TIMEOUT=30）。
func IsStreamTimeout(err error) bool { return errors.Is(err, ErrStreamTimeout) }

// StreamErrMessage 把 stream-source 错误转成对齐 upstream 的诊断文案。
func StreamErrMessage(err error) string {
	switch {
	case errors.Is(err, ErrStreamTimeout):
		return fmt.Sprintf("FIFO input timed out after waiting for data or EOF")
	case errors.Is(err, ErrStreamShort):
		return err.Error()
	case errors.Is(err, ErrStreamExceeds):
		return err.Error()
	default:
		return err.Error()
	}
}
