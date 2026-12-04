//go:build windows

package syscompat

import "os"

// StatDevIno Windows 没有 POSIX dev/ino 语义，返回 0,0,false。
// -H 在 Windows 上退化为普通复制（与 StatOwner 的 no-op 约定一致）。
func StatDevIno(info os.FileInfo) (uint64, uint64, bool) {
	return 0, 0, false
}

// StatNlink Windows 上取不到硬链接计数，返回 1。
func StatNlink(info os.FileInfo) uint64 {
	return 1
}

// StatDevInoFromPath Windows 没有 POSIX dev/ino 语义，恒返回 false。
func StatDevInoFromPath(path string) (uint64, uint64, bool) {
	return 0, 0, false
}
