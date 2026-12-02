package syscompat

import (
	"fmt"
	"os"
)

// debugLog 适配层内部调试输出：默认关闭，设 SYSDEBUG=1 时打到 stderr。
// 业务层的 debugf 体系在 lib/rsync 内，适配层保持自包含。
func debugLog(format string, args ...interface{}) {
	if os.Getenv("SYSDEBUG") == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "[syscompat] "+format, args...)
}
