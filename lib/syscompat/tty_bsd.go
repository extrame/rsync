//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package syscompat

import (
	"os"

	"golang.org/x/sys/unix"
)

// IsTerminal 判断 f 是否为终端（见 tty_linux.go 的说明）。
func IsTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TIOCGETA)
	return err == nil
}
