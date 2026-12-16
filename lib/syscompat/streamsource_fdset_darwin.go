//go:build darwin

package syscompat

import "syscall"

// darwin 的 syscall.FdSet.Bits 是 [32]int32。

func fdSetZero(fs *syscall.FdSet) { *fs = syscall.FdSet{} }

func fdSetAdd(fs *syscall.FdSet, fd int) {
	fs.Bits[fd/32] |= 1 << (uint(fd) % 32)
}

func fdSetHas(fs *syscall.FdSet, fd int) bool {
	return fs.Bits[fd/32]&(1<<(uint(fd)%32)) != 0
}
