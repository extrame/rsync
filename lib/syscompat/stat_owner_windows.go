//go:build windows

package syscompat

import "os"

// StatOwner Windows 没有 POSIX uid/gid 概念，返回 0,0,false。
// 与 ChownPath（attrs_windows.go）一致：接口预留，逻辑 no-op。
func StatOwner(info os.FileInfo) (uint32, uint32, bool) {
	return 0, 0, false
}
