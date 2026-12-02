//go:build !windows && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package syscompat

import "os"

// IsTerminal 其他平台的保守实现：视为非终端（关闭实时刷新，不影响功能）。
func IsTerminal(f *os.File) bool {
	return false
}
