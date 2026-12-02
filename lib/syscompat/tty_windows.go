//go:build windows

package syscompat

import (
	"os"

	"golang.org/x/sys/windows"
)

// IsTerminal 判断 f 是否为控制台（见 tty_linux.go 的说明）。
func IsTerminal(f *os.File) bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}
