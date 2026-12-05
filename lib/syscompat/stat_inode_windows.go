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

// StatRdev Windows 没有 POSIX 设备号语义，返回 0,0,false。
func StatRdev(info os.FileInfo) (uint32, uint32, bool) {
	return 0, 0, false
}

// Mknod / Mkfifo Windows 上不支持 POSIX 设备节点创建。
func Mknod(path string, mode uint32, rdevMajor, rdevMinor uint32) error {
	return errUnsupportedNode
}

func Mkfifo(path string, mode uint32) error {
	return errUnsupportedNode
}

var errUnsupportedNode = errorString("device/special file creation not supported on this platform")

type errorString string

func (e errorString) Error() string { return string(e) }
