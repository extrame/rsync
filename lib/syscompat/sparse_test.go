package syscompat

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func readAll(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// TestWriteSparseFileContent 验证稀疏写不改变内容：全零、全非零、
// 混合（含跨越 chunk 边界的长零块）、空文件。
func TestWriteSparseFileContent(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", []byte{}},
		{"all-zero", bytes.Repeat([]byte{0}, 3*sparseChunk+7)},
		{"all-nonzero", bytes.Repeat([]byte{'P'}, 2*sparseChunk+13)},
		{"mixed", append(append(bytes.Repeat([]byte{'A'}, 100),
			bytes.Repeat([]byte{0}, 2*sparseChunk+3)...),
			bytes.Repeat([]byte{'B'}, 50)...)},
		{"single-byte", []byte{0}},
		{"one-byte-nonzero", []byte{7}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "f")
			_, _, err := WriteSparseFile(path, tc.data, 0644, 0)
			if err != nil {
				t.Fatalf("WriteSparseFile: %v", err)
			}
			got := readAll(t, path)
			if !bytes.Equal(got, tc.data) {
				t.Fatalf("content mismatch: got %d bytes, want %d bytes", len(got), len(tc.data))
			}
		})
	}
}

// TestWriteSparseFileHole 验证长零区间被识别为洞（skipped 计数），且文件
// 定长正确、内容不变。
//
// 注意：不在此断言物理 st_blocks——macOS APFS（以及部分虚拟/网络 FS）对
// 稀疏文件与密集文件报告相同的块数（本机实测两者 st_blocks 相同），
// 物理省盘与否取决于 FS，与 C 端 "can't punch hole -> write zeros" 的语义
// 一致，不影响内容正确性。稀疏算法的确定性契约是 skipped 字节数与内容。
func TestWriteSparseFileHole(t *testing.T) {
	if !SparseSupported() {
		t.Skip("sparse holes not supported on this platform")
	}
	path := filepath.Join(t.TempDir(), "hole")
	size := int64(8 * 1024 * 1024)
	data := make([]byte, size)
	// 首尾各留一页非零，中间全零。
	copy(data[:4096], bytes.Repeat([]byte{'H'}, 4096))
	copy(data[size-4096:], bytes.Repeat([]byte{'T'}, 4096))
	_, skipped, err := WriteSparseFile(path, data, 0644, 0)
	if err != nil {
		t.Fatalf("WriteSparseFile: %v", err)
	}
	if skipped < size-8192 {
		t.Fatalf("expected most bytes skipped as hole, skipped=%d", skipped)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Size() != size {
		t.Fatalf("size=%d want %d", info.Size(), size)
	}
	// st_blocks 仅作信息记录：支持的 FS 上应远小于逻辑长度，但部分 FS
	// 恒等报告，故不断言。
	_ = blocksOf(info)
	if got := readAll(t, path); !bytes.Equal(got, data) {
		t.Fatal("content mismatch")
	}
}

// TestWriteSparseFilePrefix 复刻 aee8f3d 的语义：append 前缀必须原样保留，
// 且前缀之后的零才成为洞。这里用前缀中夹零 + 尾部零来验证洞不侵入前缀区。
func TestWriteSparseFilePrefix(t *testing.T) {
	prefix := append(bytes.Repeat([]byte{'P'}, 1024), // 非零
		bytes.Repeat([]byte{0}, 4096)...) // 前缀内部的零：必须原样写，不打洞
	tail := append(bytes.Repeat([]byte{0}, 3*sparseChunk), // 追加区的零：应打洞
		bytes.Repeat([]byte{'T'}, 512)...)
	data := append(append([]byte{}, prefix...), tail...)

	path := filepath.Join(t.TempDir(), "prefix")
	written, skipped, err := WriteSparseFile(path, data, 0644, int64(len(prefix)))
	if err != nil {
		t.Fatalf("WriteSparseFile: %v", err)
	}
	got := readAll(t, path)
	if !bytes.Equal(got, data) {
		t.Fatalf("content mismatch: got %d, want %d", len(got), len(data))
	}
	// 前缀区被逐字节写出（written >= 前缀长度）；追加区的长零块被跳过。
	if written < int64(len(prefix)) {
		t.Fatalf("prefix not preserved: written=%d < prefixLen=%d", written, len(prefix))
	}
	if skipped < int64(len(tail)-512-sparseChunk) {
		t.Fatalf("tail zeros not skipped as hole: skipped=%d", skipped)
	}
}

// TestWriteSparseFilePrefixClamp 前缀长度被 clamp 到 data 长度，不越界。
func TestWriteSparseFilePrefixClamp(t *testing.T) {
	data := bytes.Repeat([]byte{'X'}, 100)
	path := filepath.Join(t.TempDir(), "clamp")
	if _, _, err := WriteSparseFile(path, data, 0644, 9999); err != nil {
		t.Fatalf("WriteSparseFile: %v", err)
	}
	if got := readAll(t, path); !bytes.Equal(got, data) {
		t.Fatal("content mismatch with oversized prefix")
	}
}
