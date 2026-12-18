//go:build !unix

package syscompat

import "os"

// 非 unix 平台不检查物理占用块（st_blocks 不存在），返回 -1 表示跳过该断言。
func blocksOf(info os.FileInfo) int64 { return -1 }
