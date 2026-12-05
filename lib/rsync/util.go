package rsync

import (
	"os"
)

// FileModeToUnixMode 将 Go 的 os.FileMode 转换为 Unix 标准的 mode_t 比特布局
// rsync 在 wire 上使用的 mode 字段遵循 Unix 标准 (S_IFMT 等)
// Go 的 os.FileMode 使用不同的位布局，所以必须显式转换
//
// 参考 rsync 内部的 to_wire_mode 行为（Linux/macOS 上是 identity）
// 与 coordinator.go 中原本内联的转换逻辑等价
func FileModeToUnixMode(m os.FileMode) uint32 {
	mode := uint32(m.Perm())
	switch {
	case m&os.ModeSymlink != 0:
		mode |= 0o120000 // S_IFLNK
	case m.IsDir():
		mode |= 0o040000 // S_IFDIR
	case m&os.ModeNamedPipe != 0:
		mode |= 0o010000 // S_IFIFO
	case m&os.ModeSocket != 0:
		mode |= 0o140000 // S_IFSOCK
	case m&os.ModeDevice != 0 && m&os.ModeCharDevice != 0:
		mode |= 0o020000 // S_IFCHR
	case m&os.ModeDevice != 0:
		mode |= 0o060000 // S_IFBLK
	default:
		mode |= 0o100000 // S_IFREG
	}
	return mode
}
