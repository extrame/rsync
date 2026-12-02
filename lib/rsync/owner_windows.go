//go:build windows

package rsync

import "os"

// statFileOwner Windows 没有 POSIX uid/gid 概念，返回 0,0。
// 与 chownPath（metadata_windows.go）一致：接口预留，逻辑 no-op。
func statFileOwner(info os.FileInfo) (uint32, uint32, bool) {
	return 0, 0, false
}
