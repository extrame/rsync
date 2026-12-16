//go:build netbsd

package syscompat

import "syscall"

// netbsd 的 syscall.FdSet.Bits 是 [8]uint32。

func fdSetZero(fs *syscall.FdSet) { *fs = syscall.FdSet{} }

func fdSetAdd(fs *syscall.FdSet, fd int) {
	fs.Bits[fd/32] |= 1 << (uint(fd) % 32)
}

func fdSetHas(fs *syscall.FdSet, fd int) bool {
	return fs.Bits[fd/32]&(1<<(uint(fd)%32)) != 0
}
