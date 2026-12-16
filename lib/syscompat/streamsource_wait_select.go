//go:build darwin || netbsd

package syscompat

// darwin (XNU) 与 netbsd 的 FIFO poll() 在管道缓冲空、writer 关闭后不报
// EOF 唤醒（upstream 提交 60b2ccf 的 __APPLE__/NetBSD 修复），改用
// select()：select 在 EOF 时把 fd 标记为可读，read 返回 0。
//
// FdSet 的位操作按平台类型（int32/uint32）拆到 fdset_<os>.go。

import (
	"fmt"
	"syscall"
	"time"
)

func waitFIFOReadable(fd int, remaining time.Duration) (bool, error) {
	deadline := time.Now().Add(remaining)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return false, nil
		}
		tv := syscall.NsecToTimeval(left.Nanoseconds())
		var rfd syscall.FdSet
		fdSetZero(&rfd)
		fdSetAdd(&rfd, fd)
		err := syscall.Select(fd+1, &rfd, nil, nil, &tv)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("cannot select FIFO input: %w", err)
		}
		if !fdSetHas(&rfd, fd) {
			return false, nil // 超时
		}
		return true, nil
	}
}
