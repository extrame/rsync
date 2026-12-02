//go:build windows

package syscompat

import "os"

// ChownPath 在 Windows 上没有 POSIX uid/gid 概念，是 no-op。
// 保持签名与 Unix 一致：调用方逻辑无需平台分支。
func ChownPath(path string, uid, gid int, symlink bool) error {
	return nil
}

// ChmodPath 在 Windows 上只能设置只读位，Go 的 os.Chmod 已做映射。
func ChmodPath(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}

// Euid 在 Windows 上无 euid 概念，返回 -1 表示"非 root"。
func Euid() int { return -1 }
