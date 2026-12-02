//go:build linux

package syscompat

import (
	"os"

	"golang.org/x/sys/unix"
)

// IsTerminal 判断 f 是否为终端：实时进度行依赖 \r 覆盖刷新，
// 非 TTY（管道/重定向）时调用方应降级为只输出最终统计行，
// 与原版 rsync 在非终端下关闭 progress 的行为一致。
func IsTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}
