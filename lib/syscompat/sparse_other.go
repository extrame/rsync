//go:build !unix && !windows

package syscompat

// 其他平台（plan9、js/wasm、wasip1 等）的稀疏写 stub：内容正确，
// 但不声明支持省盘语义。
func SparseSupported() bool { return false }
