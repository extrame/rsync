//go:build unix

package rsync

import (
	"os"
	"syscall"
)

// statFileOwner 从 os.FileInfo 提取数字 uid/gid。
// 注意：Linux 与 macOS/BSD 的 syscall.Stat_t 都只有 Uid/Gid 字段
// （Linux 无 Uid() 方法），必须直接断言 *syscall.Stat_t 取字段，
// 而不是断言 interface{ Uid() uint32 }（macOS 上永远失败）。
func statFileOwner(info os.FileInfo) (uint32, uint32, bool) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Uid, st.Gid, true
	}
	return 0, 0, false
}
