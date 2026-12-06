//go:build windows

package syscompat

// XAttr 是一条 extended attribute（Windows 上不支持，占位类型）。
// Digest 非 nil 表示缩写值（Value 存摘要），语义见 xattr_unix.go。
type XAttr struct {
	Name   string
	Value  []byte
	Digest []byte
}

func ListXattrs(path string) ([]string, error)       { return nil, nil }
func GetXattr(path, name string) ([]byte, error)     { return nil, nil }
func SetXattr(path, name string, value []byte) error { return nil }
func RemoveXattr(path, name string) error            { return nil }
func XattrNameForWire(localName string) string       { return localName }
func XattrNameFromWire(wireName string) string       { return wireName }
func XattrsEqual(a, b []XAttr) bool                  { return len(a) == len(b) }
