//go:build windows

package syscompat

// Windows 平台的 --stream-source stub。
//
// upstream 该功能仅在 Linux 启用（SUPPORT_STREAM_SOURCE），Windows 在选项
// 校验阶段即报 "not supported on this platform"。Go 在 Windows 上没有
// 可移植的具名管道（mkfifo）语义，因此门禁返回 false、读取返回
// ErrStreamUnsupported。后续若支持命名管道，见 docs/stream-source.md。

import "time"

func streamSourceSupportedOS() bool { return false }

func isFifoOS(string) bool { return false }

func readStreamExactOS(string, int64, time.Duration) (*StreamReadResult, error) {
	return nil, ErrStreamUnsupported
}
