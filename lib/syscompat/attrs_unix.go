//go:build !windows

package syscompat

import (
	"os"
	"syscall"
)

// ChownPath 设置 path 的 uid/gid（uid 或 gid 为 -1 表示该项不变，
// 对齐 chown(2) 语义）。symlink 为 true 时用 lchown 改链接自身，
// 避免跟随到目标文件。
// 失败由调用方决定如何处理：非 root 下失败是预期行为（降级继续）。
func ChownPath(path string, uid, gid int, symlink bool) error {
	if symlink {
		return os.Lchown(path, uid, gid)
	}
	return os.Chown(path, uid, gid)
}

// ChmodPath 设置 path 的完整权限位（含 setuid/setgid/sticky）。
// 符号链接由调用方跳过（chmod 会跟随链接），这里只处理普通文件/目录。
func ChmodPath(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}

// Euid 返回当前进程有效 uid，用于判断 chown 是否有 root 权限。
func Euid() int { return syscall.Geteuid() }
