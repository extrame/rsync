//go:build !unix && !windows

package syscompat

// 其他平台（plan9、js/wasm、wasip1 等）的 --stream-source stub。
//
// 与 Windows 同理：门禁 false、读取返回 ErrStreamUnsupported，
// fail-closed。方案见 docs/stream-source.md。

import "time"

func streamSourceSupportedOS() bool { return false }

func isFifoOS(string) bool { return false }

func readStreamExactOS(string, int64, time.Duration) (*StreamReadResult, error) {
	return nil, ErrStreamUnsupported
}
