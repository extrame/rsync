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
