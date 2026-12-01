package rsync

import (
	"bytes"
	"compress/flate"
	"testing"
)

// 测试 Go flate.Writer 在不 Flush 时的 buffer 行为
// 这决定了我们的 flushLiteralBlock(drainOutputBlocks(false)) 能否取到压缩字节
func TestFlateBufferBehavior(t *testing.T) {
	var out bytes.Buffer
	fw, _ := flate.NewWriter(&out, 6)

	// 写 8KB 数据，不 Flush
	data8k := bytes.Repeat([]byte("ABCDEFGH"), 1024)
	n, err := fw.Write(data8k)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("after Write(8KB): outBuf len=%d (wrote %d)", out.Len(), n)

	// 再写 8KB
	fw.Write(data8k)
	t.Logf("after 2nd Write(8KB): outBuf len=%d", out.Len())

	// 再写 8KB
	fw.Write(data8k)
	t.Logf("after 3rd Write(8KB): outBuf len=%d", out.Len())

	// 再写 8KB
	fw.Write(data8k)
	t.Logf("after 4th Write(8KB): outBuf len=%d", out.Len())

	// 现在 Flush
	fw.Flush()
	t.Logf("after Flush: outBuf len=%d", out.Len())
	if out.Len() >= 4 {
		tail := out.Bytes()[out.Len()-4:]
		t.Logf("tail 4 bytes: %02x %02x %02x %02x", tail[0], tail[1], tail[2], tail[3])
	}

	// 测试：不 Flush 时，deflater 的输出是否在 outBuf 中？
	// 如果 outBuf 在 Write 后就有数据，说明 drainOutputBlocks(false) 能取到压缩字节
	// 如果 outBuf 在 Write 后为空，说明所有数据都在 flate 内部 buffer 中
}

// 测试 Write 后取走 outBuf 数据，再 Write + Flush 的行为
// 模拟我们的 flushLiteralBlock(drainOutputBlocks(false)) + flushAllLiterals(drainOutputBlocks(true))
func TestFlateDrainBehavior(t *testing.T) {
	var out bytes.Buffer
	fw, _ := flate.NewWriter(&out, 6)

	// 模拟 flushLiteralBlock: Write(8KB) + drainOutputBlocks(false)
	data8k := bytes.Repeat([]byte("ABCDEFGH"), 1024)
	fw.Write(data8k)
	t.Logf("after Write(8KB): outBuf len=%d", out.Len())

	// drainOutputBlocks(false): 取走 outBuf 所有字节，不剥尾
	drained := make([]byte, out.Len())
	copy(drained, out.Bytes())
	out.Reset()
	t.Logf("drained %d bytes (no strip)", len(drained))

	// 再写 8KB
	fw.Write(data8k)
	t.Logf("after 2nd Write(8KB): outBuf len=%d", out.Len())

	// drainOutputBlocks(false) again
	drained2 := make([]byte, out.Len())
	copy(drained2, out.Bytes())
	out.Reset()
	t.Logf("drained %d bytes (no strip)", len(drained2))

	// 最后 Flush + drainOutputBlocks(true): 剥尾 4 字节
	fw.Flush()
	t.Logf("after Flush: outBuf len=%d", out.Len())
	finalBytes := out.Bytes()
	if len(finalBytes) >= 4 {
		finalBytes = finalBytes[:len(finalBytes)-4]
	}
	t.Logf("final bytes after strip: %d", len(finalBytes))

	// 现在验证：drained + drained2 + finalBytes 拼接后能否正确解压
	var allCompressed bytes.Buffer
	allCompressed.Write(drained)
	allCompressed.Write(drained2)
	allCompressed.Write(finalBytes)
	// 补回 0000FFFF (C receiver 在 END_FLAG 时补)
	allCompressed.Write([]byte{0x00, 0x00, 0xff, 0xff})
	// 补 final block 让 Go inflater 正常结束
	allCompressed.Write([]byte{0x01, 0x00, 0x00, 0xff, 0xff})

	inflater := flate.NewReader(bytes.NewReader(allCompressed.Bytes()))
	defer inflater.Close()
	var result bytes.Buffer
	if _, err := result.ReadFrom(inflater); err != nil {
		t.Fatalf("inflate: %v (compressed size=%d)", err, allCompressed.Len())
	}

	// 注意：flate.Writer 内部缓冲，前两次 Write 后 outBuf 为空（drained/drained2=0），
	// 全部 16KB 数据在 Flush 时一次性产出。因此实际写入的是 2 次 8KB。
	expected := bytes.Repeat(data8k, 2) // 2 次 8KB = 16KB
	if result.Len() != len(expected) {
		t.Fatalf("length mismatch: got %d, want %d", result.Len(), len(expected))
	}
	if !bytes.Equal(result.Bytes(), expected) {
		t.Fatalf("content mismatch")
	}
	t.Logf("OK: %d bytes round-trip (drained=%d + %d, final=%d)",
		result.Len(), len(drained), len(drained2), len(finalBytes))
}

// 测试 Write(32KB) 后的行为（CHUNK_SIZE = 32KB）
func TestFlateWrite32KB(t *testing.T) {
	var out bytes.Buffer
	fw, _ := flate.NewWriter(&out, 6)

	data32k := bytes.Repeat([]byte("ABCDEFGH"), 4096) // 32KB
	fw.Write(data32k)
	t.Logf("after Write(32KB): outBuf len=%d", out.Len())

	fw.Flush()
	t.Logf("after Flush: outBuf len=%d", out.Len())
}
