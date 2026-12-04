//go:build unix

package syscompat

import (
	"os"
	"syscall"
)

// StatDevIno 从 os.FileInfo 提取 (dev, ino)，用于 -H 硬链接分组
// （同一 dev:ino 的条目属于同一硬链接组，对应 C 端 idev_find）。
// Stat_t.Dev 在部分平台（如 darwin）是 32 位，统一扩展为 uint64。
func StatDevIno(info os.FileInfo) (uint64, uint64, bool) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev), uint64(st.Ino), true
	}
	return 0, 0, false
}

// StatDevInoFromPath 从路径提取 (dev, ino)；lstat 失败返回 ok=false。
func StatDevInoFromPath(path string) (uint64, uint64, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, 0, false
	}
	return StatDevIno(info)
}

// StatNlink 返回硬链接计数；取不到时返回 1（视为无硬链接）。
func StatNlink(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}
