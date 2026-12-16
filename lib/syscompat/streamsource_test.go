//go:build unix

package syscompat

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// mkfifoPath 在临时目录建一个具名管道，返回路径。
func mkfifoPath(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fifo")
	if err := unix.Mkfifo(p, 0600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	return p
}

// spawnWriter 在 goroutine 中打开 FIFO 写端，写入 data 后关闭；
// 若 delay>0 则在写完后保持打开 delay 时长（模拟 hold）。
func spawnWriter(t *testing.T, path string, data []byte, delay time.Duration) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fd, err := unix.Open(path, unix.O_WRONLY, 0)
		if err != nil {
			return
		}
		unix.Write(fd, data)
		unix.Close(fd)
		if delay > 0 {
			time.Sleep(delay)
		}
	}()
	return done
}

func TestStreamSourceSupportedOS(t *testing.T) {
	got := StreamSourceSupported()
	want := runtime.GOOS == "linux"
	if got != want {
		t.Fatalf("StreamSourceSupported() = %v, want %v (GOOS=%s)", got, want, runtime.GOOS)
	}
}

func TestIsFIFO(t *testing.T) {
	fifo := mkfifoPath(t)
	if !IsFIFO(fifo) {
		t.Fatal("mkfifo path not detected as FIFO")
	}
	regular := filepath.Join(t.TempDir(), "regular")
	os.WriteFile(regular, []byte("x"), 0644)
	if IsFIFO(regular) {
		t.Fatal("regular file wrongly detected as FIFO")
	}
	if IsFIFO(filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("missing path wrongly detected as FIFO")
	}
}

func TestReadStreamExactSuccess(t *testing.T) {
	for _, size := range []int{0, 1, 4, 32767, 32768, 32769, 262144} {
		t.Run(fmt.Sprintf("size-%d", size), func(t *testing.T) {
			fifo := mkfifoPath(t)
			data := bytes.Repeat([]byte("123456789\n"), size/10+1)[:size]
			spawnWriter(t, fifo, data, 0)

			res, err := ReadStreamExact(fifo, int64(size), 5*time.Second)
			if err != nil {
				t.Fatalf("size=%d: %v", size, err)
			}
			if res.Size != int64(size) || !bytes.Equal(res.Data, data) {
				t.Fatalf("size=%d: got %d bytes (%q...), want exact data", size, len(res.Data), res.Data[:min(len(res.Data), 8)])
			}
		})
	}
}

func TestReadStreamExactShort(t *testing.T) {
	fifo := mkfifoPath(t)
	spawnWriter(t, fifo, bytes.Repeat([]byte("x"), 270000), 0)
	_, err := ReadStreamExact(fifo, 300000, 5*time.Second)
	if !IsStreamFileIO(err) {
		t.Fatalf("expected stream file-IO error, got %v", err)
	}
	if !bytes.Contains([]byte(err.Error()), []byte("ended before")) {
		t.Fatalf("short error message missing 'ended before': %v", err)
	}
}

func TestReadStreamExactExceeds(t *testing.T) {
	fifo := mkfifoPath(t)
	spawnWriter(t, fifo, bytes.Repeat([]byte("x"), 300001), 0)
	_, err := ReadStreamExact(fifo, 300000, 5*time.Second)
	if !IsStreamFileIO(err) {
		t.Fatalf("expected stream file-IO error, got %v", err)
	}
	if !bytes.Contains([]byte(err.Error()), []byte("exceeds")) {
		t.Fatalf("exceeds error message missing 'exceeds': %v", err)
	}
}

func TestReadStreamExactExceedsAtZero(t *testing.T) {
	fifo := mkfifoPath(t)
	spawnWriter(t, fifo, []byte("x"), 0)
	_, err := ReadStreamExact(fifo, 0, 5*time.Second)
	if !IsStreamFileIO(err) {
		t.Fatalf("expected stream file-IO error at size 0, got %v", err)
	}
}

// TestReadStreamExactNoWriterTimeout：无人写 FIFO，应在超时内返回
// ErrStreamTimeout（而不是误判 EOF）。对齐 upstream "absent writer" 用例。
func TestReadStreamExactNoWriterTimeout(t *testing.T) {
	fifo := mkfifoPath(t)
	// 不启动 writer；打开读端（非阻塞）后 poll 应超时。
	start := time.Now()
	_, err := ReadStreamExact(fifo, 100, 300*time.Millisecond)
	if !IsStreamTimeout(err) {
		t.Fatalf("expected timeout with no writer, got %v", err)
	}
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Fatalf("timeout returned too early: %v", elapsed)
	}
}

// TestReadStreamExactIdleAfterData：writer 写了不足 size 的数据后仍持有写端，
// 应在期限内超时（对齐 upstream "idle after data"）。
func TestReadStreamExactIdleAfterData(t *testing.T) {
	fifo := mkfifoPath(t)
	var writeDone sync.WaitGroup
	writeDone.Add(1)
	release := make(chan struct{})
	go func() {
		defer writeDone.Done()
		fd, err := unix.Open(fifo, unix.O_WRONLY, 0)
		if err != nil {
			return
		}
		unix.Write(fd, bytes.Repeat([]byte("x"), 100))
		<-release // 保持写端打开
		unix.Close(fd)
	}()
	_, err := ReadStreamExact(fifo, 200, 400*time.Millisecond)
	close(release)
	writeDone.Wait()
	if !IsStreamTimeout(err) {
		t.Fatalf("expected timeout with idle stream, got %v", err)
	}
}
