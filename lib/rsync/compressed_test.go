package rsync

import (
	"bytes"
	"compress/flate"
	"fmt"
	"testing"
)

// 测试 flate Flush 输出的尾字节，验证是否为 00 00 FF FF
func TestFlateFlushTailBytes(t *testing.T) {
	var out bytes.Buffer
	fw, _ := flate.NewWriter(&out, flate.DefaultCompression)

	// 写一些数据
	data := bytes.Repeat([]byte("ABCDEFGH"), 1024) // 8KB
	fw.Write(data)
	fw.Flush()

	b := out.Bytes()
	t.Logf("total compressed bytes: %d", len(b))
	if len(b) >= 4 {
		tail := b[len(b)-4:]
		t.Logf("tail 4 bytes: %02x %02x %02x %02x", tail[0], tail[1], tail[2], tail[3])
		if tail[0] != 0x00 || tail[1] != 0x00 || tail[2] != 0xFF || tail[3] != 0xFF {
			t.Errorf("expected Z_SYNC_FLUSH tail 00 00 FF FF, got %02x %02x %02x %02x",
				tail[0], tail[1], tail[2], tail[3])
		}
	}
}

// 测试压缩 token 流的 round-trip：Go 压缩 -> Go 解压是否完整
func TestCompressedLiteralRoundTrip(t *testing.T) {
	// 生成一段 ~1MB 的伪随机数据（有重复内容，可压缩）
	var src bytes.Buffer
	for i := 0; i < 128*1024; i++ {
		src.WriteByte(byte(i%26 + 'a'))
		if i%100 == 0 {
			src.WriteString("helloworld")
		}
	}
	original := src.Bytes()
	t.Logf("original size: %d bytes", len(original))

	// 压缩 side：走 CompressedTokenWriter（同 rsync sender）
	var wire bytes.Buffer
	ctw, err := NewCompressedTokenWriter(&wire, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	// 分段写入，模拟 writeSumTokensAllLiteral 的分块 Write
	chunkSize := 32768
	for i := 0; i < len(original); i += chunkSize {
		end := i + chunkSize
		if end > len(original) {
			end = len(original)
		}
		if _, err := ctw.Write(original[i:end]); err != nil {
			t.Fatalf("ctw.Write: %v", err)
		}
	}
	if err := ctw.WriteEnd(); err != nil {
		t.Fatalf("WriteEnd: %v", err)
	}
	compressed := wire.Bytes()
	t.Logf("wire size (with headers): %d bytes", len(compressed))

	// 解压 side：走 CompressedTokenReader（同 C recv_deflated_token 语义）
	ctr, err := NewCompressedTokenReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	for {
		n, data, err := ctr.NextToken()
		if err != nil {
			t.Fatalf("NextToken: %v", err)
		}
		if n == 0 {
			break
		}
		got.Write(data)
	}

	if got.Len() != len(original) {
		t.Fatalf("length mismatch: got %d, want %d", got.Len(), len(original))
	}
	if !bytes.Equal(got.Bytes(), original) {
		t.Fatalf("content mismatch")
	}
	t.Logf("round-trip OK: %d bytes", got.Len())
}

// CompressedTokenWriter 实现 io.Writer 接口（方便测试直接 Write）
func (cw *CompressedTokenWriter) Write(p []byte) (int, error) {
	err := cw.WriteLiteral(p)
	return len(p), err
}

// 调试用：打印压缩 token 流中每个 DEFLATED_DATA 块的大小
func TestDumpBlockSizes(t *testing.T) {
	var src bytes.Buffer
	for i := 0; i < 128*1024; i++ {
		src.WriteByte(byte(i%26 + 'a'))
	}
	original := src.Bytes()

	var wire bytes.Buffer
	ctw, _ := NewCompressedTokenWriter(&wire, flate.DefaultCompression)
	ctw.Write(original)
	ctw.WriteEnd()

	b := wire.Bytes()
	t.Logf("total wire bytes: %d", len(b))

	// 手动解析
	pos := 0
	blockNum := 0
	for pos < len(b) {
		flag := b[pos]
		if flag == END_FLAG {
			t.Logf("pos=%d: END_FLAG", pos)
			break
		}
		if (flag & 0xC0) == DEFLATED_DATA {
			n := int(flag&0x3F)<<8 | int(b[pos+1])
			t.Logf("pos=%d: DEFLATED_DATA block=%d size=%d", pos, blockNum, n)
			pos += 2 + n
			blockNum++
			continue
		}
		t.Fatalf("unknown flag 0x%02x at pos=%d", flag, pos)
	}
	fmt.Printf("total blocks: %d\n", blockNum)
}
