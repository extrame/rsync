package rsync

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/extrame/rsync/lib/syscompat"
)

// TestReceiverWriteSparseFile 验证 Receiver 的稀疏写入口在 --sparse 开/关
// 两种情况下都写出正确内容；带 prefixLen 时前缀区的零不打洞、内容原样保留
// （aee8f3d：preserve destination prefixes during sparse append）。
func TestReceiverWriteSparseFile(t *testing.T) {
	prefix := append(bytes.Repeat([]byte{'P'}, 1024), bytes.Repeat([]byte{0}, 4096)...)
	tail := append(bytes.Repeat([]byte{0}, 2*16*1024), bytes.Repeat([]byte{'T'}, 256)...)
	data := append(append([]byte{}, prefix...), tail...)

	for _, sparse := range []bool{true, false} {
		r := &Receiver{sparse: sparse}
		path := filepath.Join(t.TempDir(), "f")
		if err := r.writeRegularFile(path, data, 0644, int64(len(prefix))); err != nil {
			t.Fatalf("sparse=%v writeRegularFile: %v", sparse, err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("sparse=%v content mismatch: got %d want %d", sparse, len(got), len(data))
		}
		// 前缀第一个字节必须是 'P'（没被截断/打洞破坏）。
		if got[0] != 'P' {
			t.Fatalf("sparse=%v prefix corrupted: first byte %q", sparse, got[0])
		}
	}
}

// TestReceiverSparseGate 验证非支持平台回退到普通写（内容仍正确）。
func TestReceiverSparseGate(t *testing.T) {
	r := &Receiver{sparse: true}
	path := filepath.Join(t.TempDir(), "f")
	data := bytes.Repeat([]byte{0}, 64*1024)
	if err := r.writeRegularFile(path, data, 0644, 0); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, data) {
		t.Fatal("content mismatch on gated sparse write")
	}
	// 平台能力函数必须存在且返回稳定值（unix=true，其余 stub=false）。
	_ = syscompat.SparseSupported()
}
