//go:build unix && !darwin

package syscompat

// Linux/*BSD 的 xattr 名字本身已带命名空间前缀（user./trusted./security.），
// 与 wire 上传输的名字完全一致，不需要任何转换。
func XattrNameForWire(localName string) string { return localName }

func XattrNameFromWire(wireName string) string { return wireName }
