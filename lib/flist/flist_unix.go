//go:build !windows

package flist

import (
	"os"
	"syscall"
)

func fillFileStat(entry *FileEntry, info os.FileInfo) {
	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		entry.Uid = sys.Uid
		entry.Gid = sys.Gid
	}
}

func fillDeviceStat(entry *FileEntry, info os.FileInfo) {
	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		entry.Uid = sys.Uid
		entry.Gid = sys.Gid
		entry.Rdev = uint64(sys.Rdev)
	}
}
