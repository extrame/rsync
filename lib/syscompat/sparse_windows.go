//go:build windows

package syscompat

// Windows 先提供 stub：NTFS 支持稀疏文件，但 Go 标准库没有跨版本的
// FSCTL_SET_SPARSE 封装，seek 越洞 + Truncate 在 Windows 上仍写出正确的
// 全零内容（只是未必省盘）。跨平台原生打洞方案见 docs/sparse.md。
func SparseSupported() bool { return false }
