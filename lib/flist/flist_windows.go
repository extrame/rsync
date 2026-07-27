//go:build windows

package flist

import (
	"os"
	"syscall"
)

func fillFileStat(entry *FileEntry, info os.FileInfo) {
	if sys, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		_ = sys
	}
}

func fillDeviceStat(entry *FileEntry, info os.FileInfo) {
	if sys, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		_ = sys
	}
}
