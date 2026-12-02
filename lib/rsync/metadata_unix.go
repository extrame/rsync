//go:build !windows

package rsync

import (
	"os"
	"syscall"
)

// chownPath 设置 path 的 uid/gid（u 或 g 为 -1 表示该项不变）。
// isSymlink 为 true 时用 Lchown 改链接自身，避免跟随到目标文件。
// 返回值由调用方决定如何处理：非 root 下失败是预期行为（降级继续）。
func chownPath(path string, uid, gid int, isSymlink bool) error {
	if isSymlink {
		return os.Lchown(path, uid, gid)
	}
	return os.Chown(path, uid, gid)
}

// chmodPath 设置 path 的完整权限位（含 setuid/setgid/sticky）。
// 符号链接由调用方跳过（chmod 会跟随链接），这里只处理普通文件/目录。
func chmodPath(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}

// currentUID 返回当前进程 euid，用于判断 chown 是否有 root 权限。
func currentUID() int { return syscall.Geteuid() }
