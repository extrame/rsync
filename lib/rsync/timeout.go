package rsync

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrIOTimeout 表示 I/O 空闲超时（--timeout 触发）。
// 对齐 C 端 exit_cleanup(RERR_TIMEOUT)：CLI 据此以 30 退出。
var ErrIOTimeout = errors.New("io timeout")

// ioTimeoutError 构造带秒数的超时错误。文本对齐 C 端 io.c:200
// "[%s] io timeout after %d seconds -- exiting"。
func ioTimeoutError(secs int) error {
	return fmt.Errorf("%w after %d seconds -- exiting", ErrIOTimeout, secs)
}

// IsIOTimeout 判断 err 链上是否出现了 --timeout 触发的空闲超时。
// 除 errors.Is 外还做一次文本兜底：传输路径上若干层用自定义错误重新包装
// 底层 I/O 错误，会切断 Unwrap 链，而退出码必须稳定为 30。
func IsIOTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrIOTimeout) {
		return true
	}
	return strings.Contains(err.Error(), "io timeout after ")
}

// isTimeoutErr 判断底层错误是否为 deadline 到期（含 os.ErrDeadlineExceeded）。
func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// idleClock 记录最近一次成功 I/O 的单调时刻，供 idleConn / sshIdleGuard 共用。
type idleClock struct{ nanos atomic.Int64 }

func (c *idleClock) touch()          { c.nanos.Store(time.Now().UnixNano()) }
func (c *idleClock) last() time.Time { return time.Unix(0, c.nanos.Load()) }

// idleConn 给 net.Conn 加上 rsync --timeout 语义的空闲超时。
//
// C 端语义（io.c:165 check_timeout）：chk = MAX(last_io_out, last_io_in)，
// 当 now - chk >= io_timeout 时报错退出。两个方向共用一个"最近活动"时钟，
// 因此只要任一方向有数据流动就不会超时。
//
// 实现方式：每次 Read/Write 之前把 deadline 锚定到 last + timeout
// （而不是 now + timeout），于是超时点恰好落在"最后一次活动 + timeout"，
// 与 C 的 MAX() 判定等价。
//
// timeout <= 0 时完全禁用（不触碰 deadline），可作为透明包装层使用，
// 便于 daemon server 在解析出 client 的 --timeout 之前就包好连接。
type idleConn struct {
	net.Conn
	secs    int
	timeout time.Duration
	clock   idleClock
}

// newIdleConn 包装 c；seconds <= 0 表示暂不启用（可用 setTimeout 后续启用）。
func newIdleConn(c net.Conn, seconds int) *idleConn {
	ic := &idleConn{Conn: c}
	ic.setTimeout(seconds)
	return ic
}

// setTimeout 启用/关闭空闲超时。关闭时清除已有的 deadline，
// 避免残留的期限影响后续（例如 daemon server 收尾的固定 drain 期限）。
func (c *idleConn) setTimeout(seconds int) {
	c.secs = seconds
	c.timeout = time.Duration(seconds) * time.Second
	if c.secs > 0 {
		c.clock.touch()
		return
	}
	_ = c.Conn.SetReadDeadline(time.Time{})
	_ = c.Conn.SetWriteDeadline(time.Time{})
}

// deadline 返回"最后活动 + timeout"，即 C 端的 MAX(last_io_in, last_io_out)+io_timeout。
func (c *idleConn) deadline() time.Time { return c.clock.last().Add(c.timeout) }

func (c *idleConn) Read(p []byte) (int, error) {
	if c.secs <= 0 {
		return c.Conn.Read(p)
	}
	if err := c.Conn.SetReadDeadline(c.deadline()); err != nil {
		return 0, err
	}
	n, err := c.Conn.Read(p)
	if err == nil || n > 0 {
		c.clock.touch()
	}
	if isTimeoutErr(err) {
		return n, ioTimeoutError(c.secs)
	}
	return n, err
}

func (c *idleConn) Write(p []byte) (int, error) {
	if c.secs <= 0 {
		return c.Conn.Write(p)
	}
	if err := c.Conn.SetWriteDeadline(c.deadline()); err != nil {
		return 0, err
	}
	n, err := c.Conn.Write(p)
	if err == nil || n > 0 {
		c.clock.touch()
	}
	if isTimeoutErr(err) {
		return n, ioTimeoutError(c.secs)
	}
	return n, err
}

// sshIdleGuard 在无法设置 deadline 的传输（ssh.Channel）上模拟 --timeout：
// 后台按 1 秒粒度检查最近 I/O 活动，超过 timeout 就关闭底层连接，
// 让阻塞中的 Read/Write 立即返回错误，再把它翻译成 ErrIOTimeout。
//
// C 端在 ssh 传输时同样把 io_timeout 套在管道上（check_timeout），
// 只是它靠 select 轮询，这里靠看门狗 + 关连接达到同样的效果。
type sshIdleGuard struct {
	secs   int
	clock  idleClock
	stop   chan struct{}
	once   sync.Once
	fired  atomic.Bool
	closer func() error
}

func newSSHIdleGuard(seconds int, closer func() error) *sshIdleGuard {
	g := &sshIdleGuard{secs: seconds, stop: make(chan struct{}), closer: closer}
	g.clock.touch()
	go g.loop()
	return g
}

func (g *sshIdleGuard) loop() {
	timeout := time.Duration(g.secs) * time.Second
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-g.stop:
			return
		case <-t.C:
			if time.Since(g.clock.last()) >= timeout {
				g.fired.Store(true)
				if g.closer != nil {
					_ = g.closer()
				}
				return
			}
		}
	}
}

// Stop 结束看门狗（幂等）。
func (g *sshIdleGuard) Stop() { g.once.Do(func() { close(g.stop) }) }

// wrap 在超时已触发时把底层连接错误翻译成 ErrIOTimeout，便于上层统一判定。
func (g *sshIdleGuard) wrap(err error) error {
	if err != nil && g.fired.Load() {
		return ioTimeoutError(g.secs)
	}
	return err
}

// activityReader 在每次成功读后刷新活动时钟（ssh 通道版）。
type activityReader struct {
	r io.Reader
	g *sshIdleGuard
}

func (a *activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if err == nil || n > 0 {
		a.g.clock.touch()
	}
	return n, a.g.wrap(err)
}

// activityWriter 在每次成功写后刷新活动时钟（ssh 通道版）。
type activityWriter struct {
	w io.Writer
	g *sshIdleGuard
}

func (a *activityWriter) Write(p []byte) (int, error) {
	n, err := a.w.Write(p)
	if err == nil || n > 0 {
		a.g.clock.touch()
	}
	return n, a.g.wrap(err)
}
