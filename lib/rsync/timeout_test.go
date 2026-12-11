package rsync

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// TestIdleConnReadTimeout 验证空闲超时在读方向生效，且错误可被 IsIOTimeout 识别。
func TestIdleConnReadTimeout(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	ic := newIdleConn(a, 1)
	start := time.Now()
	_, err := ic.Read(make([]byte, 8))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if !IsIOTimeout(err) {
		t.Fatalf("expected io timeout error, got %v", err)
	}
	if errors.Is(err, io.EOF) {
		t.Fatalf("unexpected EOF: %v", err)
	}
	if elapsed < 900*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("timeout fired at %v, want ~1s", elapsed)
	}
}

// TestIdleConnActivityKeepsAlive 验证"有数据流动就不超时"：
// C 端 chk = MAX(last_io_out, last_io_in)，任一方向活跃即续命。
func TestIdleConnActivityKeepsAlive(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	ic := newIdleConn(a, 2)
	done := make(chan error, 1)
	go func() {
		// 每 200ms 写一个字节，持续 1.5s，然后静默。
		for i := 0; i < 7; i++ {
			if _, err := b.Write([]byte{'x'}); err != nil {
				done <- err
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		done <- nil
	}()

	buf := make([]byte, 1)
	start := time.Now()
	for i := 0; i < 7; i++ {
		if _, err := io.ReadFull(ic, buf); err != nil {
			t.Fatalf("read %d failed: %v", i, err)
		}
	}
	if err := <-done; err != nil {
		t.Fatalf("writer: %v", err)
	}
	if e := time.Since(start); e < time.Second {
		t.Fatalf("reads returned too early: %v", e)
	}
}

// TestIdleConnDisabled 验证 seconds<=0 时包装层完全透明。
func TestIdleConnDisabled(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	ic := newIdleConn(a, 0)
	go func() {
		time.Sleep(300 * time.Millisecond)
		b.Write([]byte("hi"))
	}()
	buf := make([]byte, 2)
	if _, err := io.ReadFull(ic, buf); err != nil {
		t.Fatalf("disabled idleConn should not time out: %v", err)
	}
	if string(buf) != "hi" {
		t.Fatalf("got %q", buf)
	}

	// 运行期启用后应立刻受超时约束。
	ic.setTimeout(1)
	start := time.Now()
	if _, err := ic.Read(buf); err == nil {
		t.Fatal("expected timeout after enabling")
	} else if !IsIOTimeout(err) {
		t.Fatalf("expected io timeout, got %v", err)
	}
	if e := time.Since(start); e > 3*time.Second {
		t.Fatalf("timeout too slow: %v", e)
	}
}

// TestIdleConnWriteTimeout 验证写方向的空闲超时（对端不读，管道阻塞）。
func TestIdleConnWriteTimeout(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	ic := newIdleConn(a, 1)
	// net.Pipe 是无缓冲同步管道：对端不读时每次 Write 都会阻塞。
	start := time.Now()
	_, err := ic.Write(make([]byte, 64))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected write timeout")
	}
	if !IsIOTimeout(err) {
		t.Fatalf("expected io timeout, got %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("write timeout too slow: %v", elapsed)
	}
}

// TestIsIOTimeoutStringFallback 验证错误链被切断时仍能靠文本兜底识别。
func TestIsIOTimeoutStringFallback(t *testing.T) {
	base := ioTimeoutError(7)
	if !IsIOTimeout(errors.New(base.Error())) {
		t.Fatal("string fallback should still detect the timeout")
	}
	if IsIOTimeout(io.EOF) {
		t.Fatal("EOF must not be reported as a timeout")
	}
	if IsIOTimeout(nil) {
		t.Fatal("nil must not be reported as a timeout")
	}
}

// TestSSHIdleGuardFires 用 net.Pipe 模拟不会设置 deadline 的传输：
// 看门狗超时后关闭连接，阻塞中的 Read 立即返回并翻译成 ErrIOTimeout。
func TestSSHIdleGuardFires(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()

	guard := newSSHIdleGuard(1, func() error { return a.Close() })
	defer guard.Stop()

	ar := &activityReader{r: a, g: guard}
	start := time.Now()
	_, err := ar.Read(make([]byte, 8))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected error after guard closed the connection")
	}
	if !IsIOTimeout(err) {
		t.Fatalf("expected io timeout, got %v", err)
	}
	if elapsed > 3500*time.Millisecond {
		t.Fatalf("guard fired too late: %v", elapsed)
	}
}

// TestSSHIdleGuardStops 验证 Stop 后不再触发关闭。
func TestSSHIdleGuardStops(t *testing.T) {
	closed := make(chan struct{}, 1)
	guard := newSSHIdleGuard(1, func() error {
		closed <- struct{}{}
		return nil
	})
	guard.Stop()
	select {
	case <-closed:
		t.Fatal("guard fired after Stop")
	case <-time.After(1800 * time.Millisecond):
	}
}

// TestDaemonServerArgsTimeout 验证 --timeout 作为 server option 转发
// （对齐 options.c:2792），且未设置时不产生多余参数。
func TestDaemonServerArgsTimeout(t *testing.T) {
	tgt := &DaemonTarget{Module: "m"}
	p := NewProtocol()
	p.SetTimeout(0)
	for _, a := range p.daemonServerArgs(tgt, false, 32) {
		if strings.HasPrefix(a, "--timeout") {
			t.Fatalf("no --timeout expected when unset, got %q", a)
		}
	}

	p.SetTimeout(7)
	args := p.daemonServerArgs(tgt, false, 32)
	found := false
	for _, a := range args {
		if a == "--timeout=7" {
			found = true
		}
	}
	if !found {
		t.Fatalf("--timeout=7 missing from daemon args: %q", args)
	}
	if got := p.timeoutArg(); got != " --timeout=7" {
		t.Fatalf("timeoutArg() = %q", got)
	}
}

// TestParseDaemonArgsTimeout 验证 daemon server 能从 client 参数流解析 --timeout。
func TestParseDaemonArgsTimeout(t *testing.T) {
	a, err := parseDaemonServerArgs([]string{"--server", "--sender", "--timeout=15", ".", "m/sub"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if a.timeout != 15 {
		t.Fatalf("timeout = %d, want 15", a.timeout)
	}
	if a.module != "m" || a.subPath != "sub" {
		t.Fatalf("module/sub = %q/%q", a.module, a.subPath)
	}
}
