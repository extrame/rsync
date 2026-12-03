package rsync

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// encodeMplexDataMsg 构造一条 MSG_DATA 多路复用消息（tag + payload）。
func encodeMplexDataMsg(payload []byte) []byte {
	tag := uint32(MPLEX_BASE+MSG_DATA)<<24 | uint32(len(payload))
	out := make([]byte, 4+len(payload))
	binary.LittleEndian.PutUint32(out, tag)
	copy(out[4:], payload)
	return out
}

// TestReceiveTokensForPullErrorReturnsPartialData 验证 token 流中途出错时
// 返回已收到的部分数据（--partial 的数据来源）。
func TestReceiveTokensForPullErrorReturnsPartialData(t *testing.T) {
	// 流内容：literal token 1000 字节，随后流被截断（EOF）
	var stream []byte
	lit := make([]byte, 1000)
	for i := range lit {
		lit[i] = byte(i)
	}
	tok := make([]byte, 4)
	binary.LittleEndian.PutUint32(tok, 1000)
	stream = append(stream, encodeMplexDataMsg(tok)...)
	stream = append(stream, encodeMplexDataMsg(lit)...)
	// 截断消息：tag 声称载荷 500 字节，实际只给 100 字节，
	// mplex 读 payload 时触发 io.ErrUnexpectedEOF
	truncated := make([]byte, 4+100)
	binary.LittleEndian.PutUint32(truncated, uint32(MPLEX_BASE+MSG_DATA)<<24|500)
	stream = append(stream, truncated...)
	r := NewReceiver(strings.NewReader(string(stream)), nil, t.TempDir())
	data, err := r.receiveTokensForPull(nil, 700, 0, 5000)
	if err == nil {
		t.Fatal("expect error on truncated stream")
	}
	if len(data) != 1000 {
		t.Fatalf("partial data = %d bytes, want 1000", len(data))
	}
}

// TestSavePartialFile 验证 --partial 保留语义：
//   - 无 --partial-dir：以真实文件名保留，下次可作 delta basis
//   - 有 --partial-dir：保留到 <partial-dir>/<相对路径>
func TestSavePartialFile(t *testing.T) {
	entry := &FileEntry{Name: "sub/big.bin", Mode: 0100644, Size: 5000}
	root := t.TempDir()

	// 场景 1：纯 --partial → 真实文件名
	r := NewReceiver(nil, nil, root)
	r.SetPartial(true, "")
	dest := filepath.Join(root, "sub", "big.bin")
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		t.Fatal(err)
	}
	r.savePartialFile(entry, dest, []byte("partial-data"))
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "partial-data" {
		t.Fatalf("partial at final name: %v, got %q", err, got)
	}

	// 场景 2：--partial-dir → 目录内保留
	r2 := NewReceiver(nil, nil, t.TempDir())
	r2.SetPartial(true, "partials")
	r2.savePartialFile(entry, filepath.Join(r2.outputDir, "sub", "big.bin"), []byte("pd-data"))
	got, err = os.ReadFile(filepath.Join(r2.outputDir, "partials", "sub", "big.bin"))
	if err != nil || string(got) != "pd-data" {
		t.Fatalf("partial in partial-dir: %v, got %q", err, got)
	}

	// 场景 3：未启用 --partial → 不保留
	r3 := NewReceiver(nil, nil, t.TempDir())
	r3.savePartialFile(entry, filepath.Join(r3.outputDir, "big.bin"), []byte("should-not-exist"))
	if _, err := os.Stat(filepath.Join(r3.outputDir, "big.bin")); !os.IsNotExist(err) {
		t.Fatal("partial file must not be saved without --partial")
	}

	// 场景 4：空数据不保留
	r4 := NewReceiver(nil, nil, t.TempDir())
	r4.SetPartial(true, "")
	r4.savePartialFile(entry, filepath.Join(r4.outputDir, "big.bin"), nil)
	if _, err := os.Stat(filepath.Join(r4.outputDir, "big.bin")); !os.IsNotExist(err) {
		t.Fatal("empty partial must not be saved")
	}
}
