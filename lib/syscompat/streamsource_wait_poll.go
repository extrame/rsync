//go:build unix && !darwin && !netbsd

package syscompat

// 多数 unix 平台用 poll() 等待 FIFO 可读。

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// waitFIFOReadable 等待 fd 可读，deadline 为绝对期限。
// 返回 ready=false 表示超时；err 表示 poll 错误或异常事件。
func waitFIFOReadable(fd int, remaining time.Duration) (bool, error) {
	deadline := time.Now().Add(remaining)
	for {
		ms := int(time.Until(deadline).Milliseconds())
		if ms <= 0 {
			return false, nil // 超时
		}
		pfds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(pfds, ms)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("cannot poll FIFO input: %w", err)
		}
		if n == 0 {
			return false, nil // 超时
		}
		revents := pfds[0].Revents
		if revents&(unix.POLLERR|unix.POLLNVAL) != 0 {
			return false, fmt.Errorf("unexpected FIFO poll events %#x", revents)
		}
		if revents&(unix.POLLIN|unix.POLLHUP) != 0 {
			return true, nil
		}
	}
}
