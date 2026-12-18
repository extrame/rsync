//go:build unix

package syscompat

// SparseSupported 报告当前平台能否保证稀疏写真正省盘。Unix（Linux/BSD/
// macOS）的 seek 越洞 + ftruncate 定长语义由 POSIX 保证，支持稀疏文件；
// 具体文件系统是否真的省盘仍取决于 FS，但内容语义在所有 FS 上一致。
func SparseSupported() bool { return true }
