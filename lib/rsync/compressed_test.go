package rsync

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// TestEncodeDeflatedBlockHeader 验证 DEFLATED_DATA 头格式
func TestEncodeDeflatedBlockHeader(t *testing.T) {
	cases := []struct {
		n    int
		want []byte
	}{
		{0, []byte{cDEFLATED_DATA, 0}},
		{1, []byte{cDEFLATED_DATA, 1}},
		{255, []byte{cDEFLATED_DATA, 255}},
		{256, []byte{cDEFLATED_DATA + 1, 0}},
		{cMAX_DATA_CNT, []byte{cDEFLATED_DATA + byte(cMAX_DATA_CNT>>8), byte(cMAX_DATA_CNT & 0xFF)}},
	}
	for _, c := range cases {
		got := encodeDeflatedBlockHeader(c.n)
		if !bytes.Equal(got, c.want) {
			t.Errorf("n=%d: got %x want %x", c.n, got, c.want)
		}
	}
}

// TestDeflateBlockRoundTrip 验证 deflate block 协议能完整还原 raw 数据
func TestDeflateBlockRoundTrip(t *testing.T) {
	plaintext := bytes.Repeat([]byte("gosync compressed token stream test "), 200)

	var raw bytes.Buffer
	dw, err := NewDeflateBlockWriter(&raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dw.Write(plaintext); err != nil {
		t.Fatal(err)
	}
	if err := dw.WriteEndFlag(); err != nil {
		t.Fatal(err)
	}

	dr, err := NewDeflateBlockReader(&raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(dr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Errorf("data mismatch: want %d got %d", len(plaintext), len(got))
	}
}

// TestDeflateBlockEmpty
func TestDeflateBlockEmpty(t *testing.T) {
	var raw bytes.Buffer
	dw, err := NewDeflateBlockWriter(&raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := dw.WriteEndFlag(); err != nil {
		t.Fatal(err)
	}
	dr, err := NewDeflateBlockReader(&raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(dr)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty, got %d bytes", len(got))
	}
}

// TestDeflateBlockBinary 验证非文本二进制数据也能正确压缩
func TestDeflateBlockBinary(t *testing.T) {
	// 100KB 重复模式（高度可压缩）+ 1KB 随机数据（不可压缩）
	plain := append(bytes.Repeat([]byte("X"), 100*1024), bytes.Repeat([]byte{0x55, 0xAA, 0xCC, 0x33}, 256)...)

	var raw bytes.Buffer
	dw, err := NewDeflateBlockWriter(&raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := dw.WriteEndFlag(); err != nil {
		t.Fatal(err)
	}

	t.Logf("plain=%d compressed=%d ratio=%.2f", len(plain), raw.Len(), float64(raw.Len())/float64(len(plain)))

	dr, err := NewDeflateBlockReader(&raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(dr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("data mismatch: want %d got %d", len(plain), len(got))
	}
}