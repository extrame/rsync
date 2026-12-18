//go:build unix

package syscompat

import (
	"os"
	"syscall"
)

// blocksOf 返回文件占用的 512 字节块数（unix stat.st_blocks）。
func blocksOf(info os.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(st.Blocks)
	}
	return -1
}
