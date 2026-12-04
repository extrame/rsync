package rsync

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

// TestBuildGeneratorRequestLocal 验证 BuildGeneratorRequest 生成正确的 NDX+iflags+sum_head
//
// 当 Go 端自己当 generator 时（SSH 模式），它必须为每个文件构造：
//
//	NDX(1 byte) + iflags(2 bytes) + sum_head(16 bytes) = 19 字节
//
// 然后通过 multiplexed MSG_DATA 帧发给 receiver
func TestBuildGeneratorRequestLocal(t *testing.T) {
	// 第一个文件：ndx=0
	{
		meta := &BlockMetadata{
			Count: 0, BlockLength: 0, S2Length: 0, Remainder: 0,
		}
		prevPos, prevNeg := int32(-1), int32(1)
		out, err := BuildGeneratorRequest(0, ITEM_TRANSFER, meta, &prevPos, &prevNeg, true)
		if err != nil {
			t.Fatal(err)
		}
		// 期望：NDX=0x01 (relative diff 1 from -1) + iflags + sum_head
		if len(out) != 1+2+16 {
			t.Fatalf("got %d bytes, want 19", len(out))
		}
		// NDX byte = 1 (relative diff from prev=-1 to ndx=0)
		if out[0] != 0x01 {
			t.Errorf("NDX byte: got 0x%02x want 0x01", out[0])
		}
		// iflags LE
		flags := binary.LittleEndian.Uint16(out[1:3])
		if flags != ITEM_TRANSFER {
			t.Errorf("iflags: got 0x%04x want 0x%04x", flags, ITEM_TRANSFER)
		}
		// sum_head
		count := binary.LittleEndian.Uint32(out[3:7])
		if count != 0 {
			t.Errorf("count: got %d want 0", count)
		}
	}

	// 第二个文件：ndx=1 (相对前一个 +1)
	{
		meta := &BlockMetadata{Count: 0}
		prevPos, prevNeg := int32(0), int32(1)
		out, err := BuildGeneratorRequest(1, ITEM_TRANSFER, meta, &prevPos, &prevNeg, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 19 {
			t.Fatalf("got %d bytes", len(out))
		}
		// NDX byte 1 (relative +1)
		if out[0] != 0x01 {
			t.Errorf("NDX byte: got 0x%02x want 0x01", out[0])
		}
	}
}

// TestBuildGeneratorRequestNDXDone 验证 NDX_DONE 编码
func TestBuildGeneratorRequestNDXDone(t *testing.T) {
	prevPos, prevNeg := int32(2), int32(1)
	out, err := BuildGeneratorRequest(NDX_DONE, 0, &BlockMetadata{}, &prevPos, &prevNeg, true)
	if err != nil {
		t.Fatal(err)
	}
	// NDX_DONE 应该是单字节 0x00
	if len(out) != 1 {
		t.Fatalf("got %d bytes, want 1", len(out))
	}
	if out[0] != 0x00 {
		t.Errorf("NDX_DONE: got 0x%02x want 0x00", out[0])
	}
}

// TestBuildGeneratorRequestSumHeadWithChecksums 验证 sum_head 包含正确的 checksums
func TestBuildGeneratorRequestSumHeadWithChecksums(t *testing.T) {
	meta := &BlockMetadata{
		Count:       3,
		BlockLength: 700,
		S2Length:    16,
		Remainder:   42,
		WeakSums:    []uint32{0x11111111, 0x22222222, 0x33333333},
		StrongSums:  [][]byte{{0xAA, 0xBB}, {0xCC, 0xDD}, {0xEE, 0xFF}},
	}
	prevPos, prevNeg := int32(-1), int32(1)
	out, err := BuildGeneratorRequest(0, ITEM_TRANSFER, meta, &prevPos, &prevNeg, true)
	if err != nil {
		t.Fatal(err)
	}
	// 期望：1 + 2 + 16 + 3*4(weak) + 3*2(strong) = 33 字节
	wantLen := 1 + 2 + 16 + 3*4 + 3*2
	if len(out) != wantLen {
		t.Fatalf("got %d bytes, want %d", len(out), wantLen)
	}
	count := binary.LittleEndian.Uint32(out[3:7])
	blength := binary.LittleEndian.Uint32(out[7:11])
	s2len := binary.LittleEndian.Uint32(out[11:15])
	rem := binary.LittleEndian.Uint32(out[15:19])
	if count != 3 || blength != 700 || s2len != 16 || rem != 42 {
		t.Errorf("sum_head: got %d/%d/%d/%d want 3/700/16/42", count, blength, s2len, rem)
	}
}

// TestBuildGeneratorRequestProtocol29 验证 protocol < 30 时用 4 字节 fixed int
func TestBuildGeneratorRequestProtocol29(t *testing.T) {
	prevPos, prevNeg := int32(-1), int32(1)
	out, err := BuildGeneratorRequest(5, ITEM_TRANSFER, &BlockMetadata{}, &prevPos, &prevNeg, false)
	if err != nil {
		t.Fatal(err)
	}
	// 期望：4(NDX) + 16(sum_head) = 20 字节（useIncremental=false 时不写 iflags）
	if len(out) != 20 {
		t.Fatalf("got %d bytes, want 20", len(out))
	}
	ndx := binary.LittleEndian.Uint32(out[0:4])
	if int32(ndx) != 5 {
		t.Errorf("NDX: got %d want 5", ndx)
	}
}

// TestBuildGeneratorRequestNoIflagsPre29 验证 protocol < 29 时不写 iflags
func TestBuildGeneratorRequestNoIflagsPre29(t *testing.T) {
	// proto 28: useIncremental=false (因为 proto<30), no iflags
	// 当前 API 没考虑 proto<29 没 iflags 情况
	// 暂用单独测试
	t.Skip("proto < 29 iflags skip not yet implemented in BuildGeneratorRequest")
	_ = int32(0)
}

// TestReadGeneratorRequest 验证读端能解析 BuildGeneratorRequest 的输出
func TestReadGeneratorRequest(t *testing.T) {
	meta := &BlockMetadata{Count: 0, BlockLength: 700, S2Length: 16, Remainder: 0}
	prevPos, prevNeg := int32(-1), int32(1)
	raw, err := BuildGeneratorRequest(0, ITEM_TRANSFER, meta, &prevPos, &prevNeg, true)
	if err != nil {
		t.Fatal(err)
	}
	// 包装成 multiplexed MSG_DATA 帧
	var framed bytes.Buffer
	if _, err := WriteMultiplexed(&framed, raw); err != nil {
		t.Fatal(err)
	}
	// 接收方读
	mr := NewMultiplexedReader(&framed)
	// NDX（用 -1/1 初始状态匹配 sender 端）
	prevP, prevN := int32(-1), int32(1)
	ndx, err := ReadNdx(mr, &prevP, &prevN, true)
	if err != nil {
		t.Fatal(err)
	}
	if ndx != 0 {
		t.Errorf("ndx: got %d want 0", ndx)
	}
	// iflags
	iflags, err := ReadShortInt(mr)
	if err != nil {
		t.Fatal(err)
	}
	if iflags != ITEM_TRANSFER {
		t.Errorf("iflags: got 0x%04x", iflags)
	}
	// sum_head
	count, blength, s2length, remainder, err := ReadSumHead(mr)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 || blength != 700 || s2length != 16 || remainder != 0 {
		t.Errorf("sum_head: got %d/%d/%d/%d", count, blength, s2length, remainder)
	}
}

// suppress unused errors
var _ = errors.New
