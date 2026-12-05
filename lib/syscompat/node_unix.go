//go:build unix

package syscompat

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// StatRdev 从 os.FileInfo 提取设备号 (major, minor)，用于 -D 设备文件
// 的 file entry rdev 字段（flist.c make_file: F_RDEV_P）。
// darwin 的 Stat_t.Rdev 是 32 位，Linux 是 uint64，统一拆解为 major/minor。
func StatRdev(info os.FileInfo) (uint32, uint32, bool) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev)), true
	}
	return 0, 0, false
}

// Mknod 创建设备文件（字符/块设备）或 FIFO/Unix socket 节点。
// mode 应包含完整的 S_IFxxx 类型位与权限位（如 0o020000|0o600），
// 与 rsync wire 上传输的 mode 字段一致（flist.c 的 do_mknod 语义）。
// 设备与 socket 通常需要 root 权限；FIFO 普通用户即可创建。
func Mknod(path string, mode uint32, rdevMajor, rdevMinor uint32) error {
	dev := unix.Mkdev(rdevMajor, rdevMinor)
	return unix.Mknod(path, mode, int(uint64(dev)))
}

// Mkfifo 创建命名管道（等价 mknod(path, S_IFIFO|perm, 0)）。
func Mkfifo(path string, mode uint32) error {
	return unix.Mkfifo(path, mode)
}
