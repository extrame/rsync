//go:build unix

package rsync

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/extrame/rsync/lib/syscompat"
	"golang.org/x/sys/unix"
)

// mkfifo 测试辅助。
func mkfifo(t *testing.T, path string) error {
	t.Helper()
	return unix.Mkfifo(path, 0600)
}

func TestParseStreamSource(t *testing.T) {
	// 未启用
	cfg, err := ParseStreamSource(false, "", 30)
	if err != nil || cfg.Enabled {
		t.Fatalf("disabled: cfg=%+v err=%v", cfg, err)
	}

	// 正常：size 后缀语法 + timeout
	cfg, err = ParseStreamSource(true, "1MiB", 30)
	if err != nil || !cfg.Enabled || cfg.Size != 1024*1024 || cfg.Timeout != 30*time.Second {
		t.Fatalf("1MiB: cfg=%+v err=%v", cfg, err)
	}
	cfg, err = ParseStreamSource(true, "300000", 5)
	if err != nil || cfg.Size != 300000 || cfg.Timeout != 5*time.Second {
		t.Fatalf("300000: cfg=%+v err=%v", cfg, err)
	}

	// --stream-size 必填
	if _, err = ParseStreamSource(true, "", 30); err == nil {
		t.Fatal("missing size must fail")
	}
	// timeout 必须为正且在范围内
	if _, err = ParseStreamSource(true, "1KiB", 0); err == nil {
		t.Fatal("zero timeout must fail")
	}
	if _, err = ParseStreamSource(true, "1KiB", -1); err == nil {
		t.Fatal("negative timeout must fail")
	}
	if _, err = ParseStreamSource(true, "1KiB", 2147484); err == nil {
		t.Fatal("overflow timeout must fail")
	}
	// 非法 size
	if _, err = ParseStreamSource(true, "bogus", 30); err == nil {
		t.Fatal("bogus size must fail")
	}
	if _, err = ParseStreamSource(true, "-1", 30); err == nil {
		t.Fatal("negative size must fail")
	}
}

// writeFIFOWriter 起一个 goroutine 写 FIFO（测试辅助）。
func writeFIFOWriter(t *testing.T, path string, data []byte) {
	t.Helper()
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		f.Write(data)
		f.Close()
	}()
}

func TestSyncStreamSourceSuccess(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := mkfifo(t, fifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	dst := filepath.Join(dir, "out")
	data := []byte("stream payload\n")
	writeFIFOWriter(t, fifo, data)

	cfg := StreamSource{Enabled: true, Size: int64(len(data)), Timeout: 5 * time.Second}
	if err := SyncStreamSource(fifo, dst, cfg); err != nil {
		t.Fatalf("SyncStreamSource: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(data) {
		t.Fatalf("dst = %q, err = %v", got, err)
	}
	// 成功不应留下临时文件
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if len(e.Name()) > 5 && e.Name()[0] == '.' {
			t.Fatalf("leftover temp file: %s", e.Name())
		}
	}
}

func TestSyncStreamSourcePreservesDestOnShort(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := mkfifo(t, fifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	dst := filepath.Join(dir, "out")
	original := []byte("previous destination\n")
	os.WriteFile(dst, original, 0640)
	before, _ := os.Stat(dst)

	writeFIFOWriter(t, fifo, []byte("short")) // 只写 5 字节，声明 300
	cfg := StreamSource{Enabled: true, Size: 300, Timeout: 5 * time.Second}
	err := SyncStreamSource(fifo, dst, cfg)
	if !syscompat.IsStreamFileIO(err) {
		t.Fatalf("expected stream file-IO error, got %v", err)
	}
	assertDestUnchanged(t, dst, before, original, dir)
}

func TestSyncStreamSourcePreservesDestOnExceeds(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := mkfifo(t, fifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	dst := filepath.Join(dir, "out")
	original := []byte("previous destination\n")
	os.WriteFile(dst, original, 0640)
	before, _ := os.Stat(dst)

	writeFIFOWriter(t, fifo, []byte("this is way too long for the declared size"))
	cfg := StreamSource{Enabled: true, Size: 3, Timeout: 5 * time.Second}
	err := SyncStreamSource(fifo, dst, cfg)
	if !syscompat.IsStreamFileIO(err) {
		t.Fatalf("expected stream file-IO error, got %v", err)
	}
	assertDestUnchanged(t, dst, before, original, dir)
}

func TestSyncStreamSourceRejectsNonFIFO(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "regular")
	os.WriteFile(regular, []byte("not a fifo"), 0644)
	dst := filepath.Join(dir, "out")
	original := []byte("previous destination\n")
	os.WriteFile(dst, original, 0640)
	before, _ := os.Stat(dst)

	cfg := StreamSource{Enabled: true, Size: 10, Timeout: 5 * time.Second}
	err := SyncStreamSource(regular, dst, cfg)
	if !syscompat.IsStreamFileIO(err) {
		t.Fatalf("expected stream file-IO error for non-FIFO, got %v", err)
	}
	assertDestUnchanged(t, dst, before, original, dir)
}

func TestSyncStreamSourceRejectsNonRegularDest(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := mkfifo(t, fifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	dstFifo := filepath.Join(dir, "out")
	if err := mkfifo(t, dstFifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	before, _ := os.Lstat(dstFifo)

	cfg := StreamSource{Enabled: true, Size: 0, Timeout: 5 * time.Second}
	err := SyncStreamSource(fifo, dstFifo, cfg)
	if err == nil {
		t.Fatal("expected rejection of non-regular destination")
	}
	after, _ := os.Lstat(dstFifo)
	if after.Mode()&os.ModeNamedPipe == 0 || before.Size() != after.Size() {
		t.Fatalf("non-regular destination was altered")
	}
}

func assertDestUnchanged(t *testing.T, dst string, before os.FileInfo, original []byte, dir string) {
	t.Helper()
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(original) {
		t.Fatalf("dest content changed: %q err=%v", got, err)
	}
	after, _ := os.Stat(dst)
	if after.Mode() != before.Mode() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("dest metadata changed: before=%v after=%v", before.ModTime(), after.ModTime())
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if len(e.Name()) > 5 && e.Name()[0] == '.' && e.Name() != filepath.Base(dst) {
			t.Fatalf("leftover temp file after failure: %s", e.Name())
		}
	}
}
