//go:build darwin

package syscompat

import "strings"

// XattrNameForWire 把本地 xattr 名字转换为 wire 名字。
//
// darwin 的 xattr 名字没有命名空间前缀（如 com.apple.quarantine），而 Linux
// 端 setxattr 要求名字带命名空间（user./trusted./security.），否则 EOPNOTSUPP。
// 因此 darwin 侧统一补 "user." 前缀：本机 tag → wire user.tag → Linux user.tag →
// 回到 darwin 时再剥回 tag，跨平台往返一致。
//
// 与上游的差异：上游 rsync 直接原样发送 xattr 名，不做命名空间映射，所以
// macOS→Linux 方向上游会因缺少前缀而丢属性。此处是刻意的互操作性增强。
func XattrNameForWire(localName string) string {
	if strings.HasPrefix(localName, "user.") || strings.HasPrefix(localName, "rsync.") {
		return localName
	}
	return "user." + localName
}

// XattrNameFromWire 把 wire 名字转换回本机命名空间（darwin 去掉 "user."）。
func XattrNameFromWire(wireName string) string {
	const p = "user."
	if strings.HasPrefix(wireName, p) && len(wireName) > len(p) {
		return wireName[len(p):]
	}
	return wireName
}
