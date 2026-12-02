//go:build windows

package rsync

import "os"

// chownPath 在 Windows 上没有 POSIX uid/gid 概念，是 no-op。
// 保留签名以预留跨平台接口：接收端逻辑无需平台分支。
func chownPath(path string, uid, gid int, isSymlink bool) error {
	return nil
}

// chmodPath 在 Windows 上只能设置只读位，Go 的 os.Chmod 已做映射。
func chmodPath(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}

// currentUID 在 Windows 上无 euid 概念，返回 -1 表示"非 root"。
func currentUID() int { return -1 }
