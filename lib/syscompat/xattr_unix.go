//go:build unix

package syscompat

import (
	"bytes"
	"strings"

	"golang.org/x/sys/unix"
)

// XAttr 是一条 extended attribute（名字 + 二进制值）。
//
// Digest 非 nil 表示这是「缩写值」：Value 是 16 字节 MD5 摘要（不是真实值），
// 真实长度由 wire 的 datum_len 字段承载；完整值需要通过 send_xattr_request
// 二次请求取得（xattrs.c:XSTATE_ABBREV）。短值 Digest 为 nil，Value 即真实值。
type XAttr struct {
	Name   string
	Value  []byte
	Digest []byte // 非 nil = 缩写值，Value 存摘要；nil = 短值，Value 存真实值
}

// ListXattrs 返回 path 上的 xattr 名字列表。
// Linux 上过滤掉 system.*（非 root 不可写，rsync 默认也只传 user.*）；
// darwin 上名字本身无命名空间前缀，全部保留。
func ListXattrs(path string) ([]string, error) {
	n, err := unix.Listxattr(path, nil)
	if err != nil || n <= 0 {
		return nil, err
	}
	buf := make([]byte, n)
	n, err = unix.Listxattr(path, buf)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range strings.Split(string(buf[:n]), "\x00") {
		if name == "" {
			continue
		}
		if strings.HasPrefix(name, "system.") {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

// GetXattr 读取单条 xattr 的值。
func GetXattr(path, name string) ([]byte, error) {
	n, err := unix.Getxattr(path, name, nil)
	if err != nil {
		return nil, err
	}
	if n <= 0 {
		return []byte{}, nil
	}
	buf := make([]byte, n)
	n, err = unix.Getxattr(path, name, buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// SetXattr 写入一条 xattr（覆盖已有值）。
func SetXattr(path, name string, value []byte) error {
	return unix.Setxattr(path, name, value, 0)
}

// RemoveXattr 删除一条 xattr。
func RemoveXattr(path, name string) error {
	return unix.Removexattr(path, name)
}

// XattrsEqual 比较两条 xattr 的名字和值（用于去重/变更检测）。
func XattrsEqual(a, b []XAttr) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || !bytes.Equal(a[i].Value, b[i].Value) {
			return false
		}
	}
	return true
}
