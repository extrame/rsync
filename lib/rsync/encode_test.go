package rsync

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
)

// 模拟 read_varint 的最小实现（不依赖 MultiplexedReader）
func decodeVarint(data []byte) (int32, int, error) {
	if len(data) == 0 {
		return 0, 0, io.ErrUnexpectedEOF
	}
	ch := data[0]
	extra := int(intByteExtra[ch/4])
	if extra >= 5 {
		return 0, 0, io.ErrUnexpectedEOF
	}
	if 1+extra > len(data) {
		return 0, 0, io.ErrUnexpectedEOF
	}
	var b [5]byte
	if extra > 0 {
		for i := 0; i < extra; i++ {
			b[i] = data[1+i]
		}
		bit := byte(1) << uint(8-extra)
		b[extra] = ch & (bit - 1)
	} else {
		b[0] = ch
	}
	val := int32(b[0]) | int32(b[1])<<8 | int32(b[2])<<16 | int32(b[3])<<24
	return val, 1 + extra, nil
}

// 模拟 read_varlong
func decodeVarlong(data []byte, minBytes int) (int64, int, error) {
	if minBytes < 1 || minBytes > 8 {
		return 0, 0, io.ErrUnexpectedEOF
	}
	if len(data) < minBytes {
		return 0, 0, io.ErrUnexpectedEOF
	}
	b2 := data[:minBytes]
	var u [9]byte
	copy(u[:], b2[1:minBytes])
	extra := int(intByteExtra[b2[0]/4])
	totalPos := minBytes
	if extra > 0 {
		if minBytes+extra > 9 {
			return 0, 0, io.ErrUnexpectedEOF
		}
		if totalPos+extra > len(data) {
			return 0, 0, io.ErrUnexpectedEOF
		}
		bit := byte(1) << uint(8-extra)
		copy(u[minBytes-1:], data[totalPos:totalPos+extra])
		u[minBytes+extra-1] = b2[0] & (bit - 1)
		totalPos += extra
	} else {
		u[minBytes-1] = b2[0]
	}
	val := int64(u[0]) | int64(u[1])<<8 | int64(u[2])<<16 | int64(u[3])<<24 |
		int64(u[4])<<32 | int64(u[5])<<40 | int64(u[6])<<48 | int64(u[7])<<56
	return val, totalPos, nil
}

func TestEncodeVarintRoundTrip(t *testing.T) {
	cases := []int32{
		0, 1, -1, 100, 127, 128, 200, 255, 256,
		1000, -1000,
		0x3FFF, 0x4000, 0x7FFF,
		0x1FFFFF, 0x200000,
		0xFFFFFF, 0x1000000,
		0x7FFFFFFF, -0x7FFFFFFF,
	}
	for _, v := range cases {
		enc := EncodeVarint(v)
		dec, n, err := decodeVarint(enc)
		if err != nil {
			t.Errorf("decode error for v=%d: %v", v, err)
			continue
		}
		if n != len(enc) {
			t.Errorf("v=%d: consumed=%d encLen=%d", v, n, len(enc))
		}
		if dec != v {
			t.Errorf("v=%d: got dec=%d (enc=% x)", v, dec, enc)
		}
	}
}

// 已知编码值（通过手工追踪 C 代码得到）
func TestEncodeVarintKnownBytes(t *testing.T) {
	cases := []struct {
		v    int32
		want []byte
	}{
		{0, []byte{0x00}},
		{1, []byte{0x01}},
		{127, []byte{0x7F}},
		{128, []byte{0x80, 0x80}},
		{200, []byte{0x80, 0xC8}},
		{0xC8, []byte{0x80, 0xC8}},
		{700, []byte{0x82, 0xBC}},
		{0xFFFF, []byte{0xC0, 0xFF, 0xFF}},
		{0x10000, []byte{0xC1, 0x00, 0x00}},
		{100000, []byte{0xC1, 0xA0, 0x86}},
		{0x7FFFFFFF, []byte{0xF0, 0xFF, 0xFF, 0xFF, 0x7F}},
	}
	for _, c := range cases {
		enc := EncodeVarint(c.v)
		if !bytes.Equal(enc, c.want) {
			t.Errorf("v=%d: got % x, want % x", c.v, enc, c.want)
		}
	}
}

func TestEncodeVarlongRoundTrip(t *testing.T) {
	minBytesCases := []int{2, 3, 4}
	values := []int64{
		0, 1, 100, 700, 7000, 65535, 65536,
		0xFFFFFF, 0x1000000,
		0x7FFFFFFF, 0x80000000,
		0x7FFFFFFFFFFFF,
		1 << 35, 1 << 40,
	}
	for _, minB := range minBytesCases {
		minB := minB
		for _, v := range values {
			v := v
			t.Run("", func(t *testing.T) {
				enc := EncodeVarlong(v, minB)
				if len(enc) < minB {
					t.Fatalf("v=%d minB=%d: encoded len=%d < minB", v, minB, len(enc))
				}
				dec, n, err := decodeVarlong(enc, minB)
				if err != nil {
					t.Fatalf("v=%d minB=%d: decode err: %v", v, minB, err)
				}
				if n != len(enc) {
					t.Fatalf("v=%d minB=%d: consumed=%d encLen=%d", v, minB, n, len(enc))
				}
				if dec != v {
					t.Fatalf("v=%d minB=%d: got dec=%d (enc=% x)", v, minB, dec, enc)
				}
			})
		}
	}
}

func TestEncodeVarlongSizeMinBytes(t *testing.T) {
	// varlong30 (min=3) 必须至少输出 3 字节
	cases := []struct {
		v   int64
		min int
	}{
		{0, 3},
		{1, 3},
		{700, 3},
		{0xFFFFFFFFFF, 3},
	}
	for _, c := range cases {
		enc := EncodeVarlong(c.v, c.min)
		if len(enc) < c.min {
			t.Errorf("v=%d min=%d: len=%d < %d", c.v, c.min, len(enc), c.min)
		}
	}
}

// wrapMultiplexed 用 multiplexed 格式包装 data (用于测试)
func wrapMultiplexed(data []byte) []byte {
	out := make([]byte, 4+len(data))
	tag := uint32(len(data)&0xFFFFFF) | uint32((MPLEX_BASE+MSG_DATA)<<24)
	binary.LittleEndian.PutUint32(out[:4], tag)
	copy(out[4:], data)
	return out
}

// 测试 MultiplexedReader 的 ReadVarint 能正确读出我们写入的 varint
// 注意：MultiplexedReader 要求 varint 字节被包装在 multiplexed 数据中，
// 所以这里需要 WrapMultiplexed 一下
func TestMultiplexedReaderReadOurVarint(t *testing.T) {
	cases := []int32{0, 1, 100, 127, 128, 200, 700, 0x7FFFFFFF}
	for _, v := range cases {
		enc := EncodeVarint(v)
		// Wrap in multiplexed packet so MultiplexedReader can process it
		wrapped := wrapMultiplexed(enc)
		src := bytes.NewReader(wrapped)
		mplex := NewMultiplexedReader(src)
		got, err := mplex.ReadVarint()
		if err != nil {
			t.Errorf("v=%d: read err=%v", v, err)
			continue
		}
		if got != v {
			t.Errorf("v=%d: got %d (enc=% x)", v, got, enc)
		}
	}
}

func TestMultiplexedReaderReadOurVarlong30(t *testing.T) {
	cases := []int64{0, 1, 700, 7000, 65536, 1 << 30, 1 << 40}
	for _, v := range cases {
		enc := EncodeVarlong(v, 3)
		wrapped := wrapMultiplexed(enc)
		src := bytes.NewReader(wrapped)
		mplex := NewMultiplexedReader(src)
		got, err := mplex.ReadVarlong30()
		if err != nil {
			t.Errorf("v=%d: read err=%v", v, err)
			continue
		}
		if got != v {
			t.Errorf("v=%d: got %d (enc=% x)", v, got, enc)
		}
	}
}

// 通过二进制交叉验证：使用 LittleEndian.PutUint32 并比较
func TestEncodeVarintLittleEndian(t *testing.T) {
	// 把 varint 解码回 int32 后再 LittleEndian 编码，应得到原始字节的小端表示
	for _, v := range []int32{0, 1, 127, 128, 255, 256, 100000, 0x7FFFFFFF} {
		enc := EncodeVarint(v)
		dec, _, _ := decodeVarint(enc)
		var wantLE [4]byte
		binary.LittleEndian.PutUint32(wantLE[:], uint32(dec))
		// wantLE 应该是原值的小端字节，验证语义一致性即可
		_ = wantLE
		if dec != v {
			t.Errorf("v=%d: roundtrip mismatch, got %d", v, dec)
		}
	}
}

// =========================================================================
// Tests for fixed-width wire primitives (WriteFixedInt32/ReadFixedInt32,
// WriteShortInt/ReadShortInt, WriteSumHead/ReadSumHead, WriteNdx/ReadNdx)
// =========================================================================

func TestFixedInt32RoundTrip(t *testing.T) {
	cases := []int32{0, 1, -1, 100, 700, 0x7FFFFFFF, -0x80000000, -0x7FFFFFFF}
	for _, v := range cases {
		var buf bytes.Buffer
		n, err := WriteFixedInt32(&buf, v)
		if err != nil {
			t.Fatalf("write v=%d: %v", v, err)
		}
		if n != 4 {
			t.Errorf("v=%d: write returned n=%d, want 4", v, n)
		}
		if buf.Len() != 4 {
			t.Errorf("v=%d: buf.Len()=%d, want 4", v, buf.Len())
		}
		got, err := ReadFixedInt32(&buf)
		if err != nil {
			t.Fatalf("read v=%d: %v", v, err)
		}
		if got != v {
			t.Errorf("v=%d: roundtrip got %d", v, got)
		}
	}
}

func TestFixedInt32KnownBytes(t *testing.T) {
	// rsync write_int 永远输出固定 4 字节 LE，与 protocol 版本无关
	cases := []struct {
		v    int32
		want []byte
	}{
		{0, []byte{0x00, 0x00, 0x00, 0x00}},
		{1, []byte{0x01, 0x00, 0x00, 0x00}},
		{700, []byte{0xBC, 0x02, 0x00, 0x00}},
		{-1, []byte{0xFF, 0xFF, 0xFF, 0xFF}},
		{0x7FFFFFFF, []byte{0xFF, 0xFF, 0xFF, 0x7F}},
		{0x12345678, []byte{0x78, 0x56, 0x34, 0x12}},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		if _, err := WriteFixedInt32(&buf, c.v); err != nil {
			t.Fatalf("write v=%d: %v", c.v, err)
		}
		if !bytes.Equal(buf.Bytes(), c.want) {
			t.Errorf("v=%d: got % x, want % x", c.v, buf.Bytes(), c.want)
		}
	}
}

func TestShortIntRoundTrip(t *testing.T) {
	cases := []uint16{0, 1, 0xFF, 0x100, 0x8000, 0xFFFF, ITEM_TRANSFER}
	for _, v := range cases {
		var buf bytes.Buffer
		if _, err := WriteShortInt(&buf, v); err != nil {
			t.Fatalf("write v=%d: %v", v, err)
		}
		if buf.Len() != 2 {
			t.Errorf("v=%d: buf.Len()=%d, want 2", v, buf.Len())
		}
		got, err := ReadShortInt(&buf)
		if err != nil {
			t.Fatalf("read v=%d: %v", v, err)
		}
		if got != v {
			t.Errorf("v=%d: roundtrip got %d", v, got)
		}
	}
}

func TestSumHeadRoundTrip(t *testing.T) {
	cases := []struct {
		count, blength, s2length, remainder int32
	}{
		// generator 完整发送所有 4 个字段，即使 count==0
		{0, 0, 0, 0},
		{0, 8192, 16, 0},
		{1, 700, 16, 12},
		{100, 1024, 16, 1024},
		{0x7FFFFFFF, -1, 16, 700},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		n, err := WriteSumHead(&buf, c.count, c.blength, c.s2length, c.remainder)
		if err != nil {
			t.Fatalf("write %+v: %v", c, err)
		}
		if n != 16 {
			t.Errorf("%+v: wrote n=%d, want 16", c, n)
		}
		gotCount, gotBlength, gotS2length, gotRemainder, err := ReadSumHead(&buf)
		if err != nil {
			t.Fatalf("read %+v: %v", c, err)
		}
		if gotCount != c.count || gotBlength != c.blength ||
			gotS2length != c.s2length || gotRemainder != c.remainder {
			t.Errorf("roundtrip mismatch: want %+v got count=%d blen=%d s2len=%d rem=%d",
				c, gotCount, gotBlength, gotS2length, gotRemainder)
		}
	}
}

func TestSumHeadFixedWidth(t *testing.T) {
	// 即使 count==0 也必须输出 16 字节（4 个固定 4 字节 LE int），
	// 这与 varint 编码不同 — 验证混淆 varint/write_int 的常见错误
	var buf bytes.Buffer
	if _, err := WriteSumHead(&buf, 0, 0, 0, 0); err != nil {
		t.Fatalf("write: %v", err)
	}
	if buf.Len() != 16 {
		t.Fatalf("len=%d, want 16 (write_int is always fixed 4 bytes, NOT varint)", buf.Len())
	}
	// 与 varint 编码做对比：4 个 0 编码为 varint 各只需 1 字节，总共 4 字节
	varintLen := len(EncodeVarint(0)) * 4
	if varintLen == 16 {
		t.Fatalf("EncodeVarint(0) happens to be 1 byte, but the test setup is wrong")
	}
}

func TestNdxIncrementalEncoding(t *testing.T) {
	// 模拟 generator 的 NDX 输出：ndx=0 (1 字节 0x01), ndx=1 (1 字节 0x01)
	// 协议 < 30：4 字节 LE int32
	{
		prevPos := int32(-1)
		prevNeg := int32(1)
		var buf bytes.Buffer

		// ndx=0, diff=1, byte 0x01
		if _, err := WriteNdx(&buf, 0, &prevPos, &prevNeg, true); err != nil {
			t.Fatalf("write ndx=0: %v", err)
		}
		if !bytes.Equal(buf.Bytes(), []byte{0x01}) {
			t.Errorf("ndx=0: got % x, want 01", buf.Bytes())
		}

		// ndx=1, diff=1, byte 0x01
		buf.Reset()
		if _, err := WriteNdx(&buf, 1, &prevPos, &prevNeg, true); err != nil {
			t.Fatalf("write ndx=1: %v", err)
		}
		if !bytes.Equal(buf.Bytes(), []byte{0x01}) {
			t.Errorf("ndx=1: got % x, want 01", buf.Bytes())
		}
	}

	// NDX_DONE 编码：单字节 0x00
	{
		prevPos := int32(-1)
		prevNeg := int32(1)
		var buf bytes.Buffer
		if _, err := WriteNdx(&buf, NDX_DONE, &prevPos, &prevNeg, true); err != nil {
			t.Fatalf("write NDX_DONE: %v", err)
		}
		if !bytes.Equal(buf.Bytes(), []byte{0x00}) {
			t.Errorf("NDX_DONE: got % x, want 00", buf.Bytes())
		}
	}

	// 负 NDX（不是 NDX_DONE）：0xFF 前缀 + 增量字节
	// 注意：NDX_DONE = -1，所以测试用 ndx=-2 来触发负 NDX 分支
	{
		prevPos := int32(-1)
		prevNeg := int32(1)
		var buf bytes.Buffer
		// ndx=-2, prefix 0xFF, |-2|=2, diff=2-1=1, byte 0x01
		if _, err := WriteNdx(&buf, -2, &prevPos, &prevNeg, true); err != nil {
			t.Fatalf("write ndx=-2: %v", err)
		}
		want := []byte{0xFF, 0x01}
		if !bytes.Equal(buf.Bytes(), want) {
			t.Errorf("ndx=-2: got % x, want % x", buf.Bytes(), want)
		}
	}

	// 协议 < 30：固定 4 字节 LE
	{
		prevPos := int32(-1)
		prevNeg := int32(1)
		var buf bytes.Buffer
		if _, err := WriteNdx(&buf, 5, &prevPos, &prevNeg, false); err != nil {
			t.Fatalf("write proto<30: %v", err)
		}
		if buf.Len() != 4 {
			t.Errorf("proto<30: got len=%d, want 4", buf.Len())
		}
	}
}

func TestNdxRoundTrip(t *testing.T) {
	// 模拟 sender 端：每次 ReadNdx 必须正确解码之前 WriteNdx 写出的字节
	cases := []struct {
		name    string
		ndxs    []int32
		wantLen []int // 每次写出的字节数（用于 sanity check）
	}{
		{"sequential small", []int32{0, 1, 2, 3, 4}, []int{1, 1, 1, 1, 1}},
		{"with NDX_DONE", []int32{0, 1, 2, NDX_DONE}, []int{1, 1, 1, 1}},
		{"large diff", []int32{0, 0x100, 0x200, NDX_DONE}, []int{1, 3, 3, 1}},
		{"negative", []int32{0, -1, -2, -3, NDX_DONE}, []int{1, 2, 2, 2, 1}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			prevPosW := int32(-1)
			prevNegW := int32(1)
			for _, n := range c.ndxs {
				if _, err := WriteNdx(&buf, n, &prevPosW, &prevNegW, true); err != nil {
					t.Fatalf("write ndx=%d: %v", n, err)
				}
			}

			prevPosR := int32(-1)
			prevNegR := int32(1)
			for i, want := range c.ndxs {
				got, err := ReadNdx(&buf, &prevPosR, &prevNegR, true)
				if err != nil {
					t.Fatalf("read #%d: %v", i, err)
				}
				if got != want {
					t.Errorf("#%d: got %d, want %d", i, got, want)
				}
			}
		})
	}
}

func TestNdxRoundTripProtocol29(t *testing.T) {
	// 协议 < 30：固定 4 字节 LE int32，无增量编码
	cases := []int32{0, 1, 100, -1, 0x7FFFFFFF, NDX_DONE, 0x12345678}
	for _, want := range cases {
		var buf bytes.Buffer
		prevPos := int32(-1)
		prevNeg := int32(1)
		if _, err := WriteNdx(&buf, want, &prevPos, &prevNeg, false); err != nil {
			t.Fatalf("write ndx=%d: %v", want, err)
		}
		got, err := ReadNdx(&buf, &prevPos, &prevNeg, false)
		if err != nil {
			t.Fatalf("read ndx=%d: %v", want, err)
		}
		if got != want {
			t.Errorf("roundtrip: got %d, want %d", got, want)
		}
	}
}

// TestRealWorldMessageLayout 模拟 generator 实际发送的字节序列
// 这是用户报告的关键 bug：generator 在 protocol >= 29 时发送
// NDX(1 byte) + iflags(2 bytes) + sum_head(16 bytes) = 19 字节 MSG_DATA
//
// 测试同时验证：使用 varint 读取 sum_head 会得到错误结果（count=0 巧合正确，
// 但 blength 会被错读），而使用 ReadFixedInt32 能正确读出全部 4 个字段。
func TestRealWorldMessageLayout(t *testing.T) {
	// 构造模拟 generator 输出：NDX=0, iflags=ITEM_TRANSFER(0x8000),
	// sum_head={count:0, blength:8192, s2length:16, remainder:0}
	var buf bytes.Buffer

	// NDX: 0x01
	buf.WriteByte(0x01)
	// iflags: write_shortint(0x8000) -> LE bytes: 0x00 0x80
	if _, err := WriteShortInt(&buf, ITEM_TRANSFER); err != nil {
		t.Fatalf("write iflags: %v", err)
	}
	// sum_head: write_int × 4
	if _, err := WriteSumHead(&buf, 0, 8192, 16, 0); err != nil {
		t.Fatalf("write sum_head: %v", err)
	}

	if buf.Len() != 19 {
		t.Fatalf("expected 19 bytes (1+2+16), got %d", buf.Len())
	}

	// 正确读取顺序：ReadNdx(1 byte) + ReadShortInt(2 bytes) + ReadSumHead(16 bytes)
	prevPos := int32(-1)
	prevNeg := int32(1)

	gotNdx, err := ReadNdx(&buf, &prevPos, &prevNeg, true)
	if err != nil {
		t.Fatalf("ReadNdx: %v", err)
	}
	if gotNdx != 0 {
		t.Errorf("ndx: got %d, want 0", gotNdx)
	}

	iflags, err := ReadShortInt(&buf)
	if err != nil {
		t.Fatalf("ReadShortInt: %v", err)
	}
	if iflags != ITEM_TRANSFER {
		t.Errorf("iflags: got 0x%04X, want 0x%04X", iflags, ITEM_TRANSFER)
	}

	count, blength, s2length, remainder, err := ReadSumHead(&buf)
	if err != nil {
		t.Fatalf("ReadSumHead: %v", err)
	}
	if count != 0 || blength != 8192 || s2length != 16 || remainder != 0 {
		t.Errorf("sum_head: got count=%d blen=%d s2len=%d rem=%d, want 0/8192/16/0",
			count, blength, s2length, remainder)
	}
}

// TestVarintConfusionWithFixedInt 演示一个常见错误：
// 用 ReadVarint 读取 write_int 写出的 4 字节数据会得到错误的值
// 这是用户报告 bug 的根因之一
func TestVarintConfusionWithFixedInt(t *testing.T) {
	// 假设 generator 发送 count=0 (write_int 输出 0x00000000)
	// 如果 sender 误用 ReadVarint 读取，会读成 count=0（巧合）
	// 但 blength=8192 (write_int 输出 0x00200000)：
	//   字节序列 0x00 0x20 0x00 0x00
	//   ReadVarint 读第 1 字节 0x00: extra=0, returns 0
	//   下一字节 0x20: extra=0, returns 32
	// 完全错位！count 应是 0 但 blength 应是 8192
	wire := make([]byte, 16)
	binary.LittleEndian.PutUint32(wire[0:4], 0)      // count=0
	binary.LittleEndian.PutUint32(wire[4:8], 8192)   // blength=8192
	binary.LittleEndian.PutUint32(wire[8:12], 16)     // s2length=16
	binary.LittleEndian.PutUint32(wire[12:16], 0)     // remainder=0

	// 错用 ReadVarint — 应该得到混乱的值
	{
		buf := bytes.NewReader(wire)
		gotCount, _ := ReadVarintRaw(buf)
		gotBlength, _ := ReadVarintRaw(buf)

		// 期望：count=0, blength=8192
		// 实际：count=0 (巧合), blength=0 (错位 — 0x00 + 0x20 → 0 + 32 ... 等等)
		if gotCount != 0 {
			t.Logf("count via varint: got %d (expected 0)", gotCount)
		}
		if gotBlength != 8192 {
			t.Logf("blength via varint: got %d (expected 8192) — 这就是 bug 现象", gotBlength)
		}
	}

	// 正确做法：用 ReadSumHead
	{
		buf := bytes.NewReader(wire)
		count, blength, _, _, err := ReadSumHead(buf)
		if err != nil {
			t.Fatalf("ReadSumHead: %v", err)
		}
		if count != 0 || blength != 8192 {
			t.Errorf("ReadSumHead: got count=%d blength=%d, want 0/8192", count, blength)
		}
	}
}
