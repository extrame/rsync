package rsync

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/zeebo/xxh3"
)

// TestChecksumKindForName 验证协商名字到算法枚举的映射，含 xxhash 别名。
func TestChecksumKindForName(t *testing.T) {
	cases := []struct {
		name string
		want ChecksumKind
	}{
		{"md5", ChecksumMD5},
		{"xxh64", ChecksumXXH64},
		{"xxhash", ChecksumXXH64}, // 官方别名
		{"xxh3", ChecksumXXH3},
		{"xxh128", ChecksumXXH128},
	}
	for _, c := range cases {
		got, err := checksumKindForName(c.name)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
	}
	if _, err := checksumKindForName("md4"); err == nil {
		t.Error("md4 should be unsupported (not implemented in gosync)")
	}
}

// TestXferSumLenForType 验证线上校验和长度（csum_len_for_type）。
func TestXferSumLenForType(t *testing.T) {
	if got := xferSumLenForType(ChecksumMD5); got != 16 {
		t.Errorf("md5 len=%d want 16", got)
	}
	if got := xferSumLenForType(ChecksumXXH128); got != 16 {
		t.Errorf("xxh128 len=%d want 16", got)
	}
	if got := xferSumLenForType(ChecksumXXH64); got != 8 {
		t.Errorf("xxh64 len=%d want 8", got)
	}
	if got := xferSumLenForType(ChecksumXXH3); got != 8 {
		t.Errorf("xxh3 len=%d want 8", got)
	}
}

// TestStrongChecksumXXHashes 用第三方库直接计算对比，验证块级 xxhash
// 摘要的字节序（低 64 位在前，官方 SIVAL64 语义）。
func TestStrongChecksumXXHashes(t *testing.T) {
	block := []byte("block payload for xxhash verification")
	seed := uint32(0x01020304)

	t.Run("xxh64", func(t *testing.T) {
		got := strongChecksumFor(ChecksumXXH64, seed, block, false)
		var want [8]byte
		h := xxhash.NewWithSeed(uint64(seed))
		h.Write(block)
		binary.LittleEndian.PutUint64(want[:], h.Sum64())
		if !bytes.Equal(got, want[:]) {
			t.Fatalf("got %x want %x", got, want[:])
		}
	})
	t.Run("xxh3", func(t *testing.T) {
		got := strongChecksumFor(ChecksumXXH3, seed, block, false)
		var want [8]byte
		binary.LittleEndian.PutUint64(want[:], xxh3.HashSeed(block, uint64(seed)))
		if !bytes.Equal(got, want[:]) {
			t.Fatalf("got %x want %x", got, want[:])
		}
	})
	t.Run("xxh128", func(t *testing.T) {
		got := strongChecksumFor(ChecksumXXH128, seed, block, false)
		u := xxh3.Hash128Seed(block, uint64(seed))
		var want [16]byte
		binary.LittleEndian.PutUint64(want[:8], u.Lo)
		binary.LittleEndian.PutUint64(want[8:], u.Hi)
		if !bytes.Equal(got, want[:]) {
			t.Fatalf("got %x want %x", got, want[:])
		}
	})
}

// TestFileChecksumXXHashes 验证文件级摘要不写 seed（官方 sum_init reset 0）。
func TestFileChecksumXXHashes(t *testing.T) {
	data := []byte("whole file contents for file-sum verification")
	t.Run("xxh64", func(t *testing.T) {
		got := fileChecksumFor(ChecksumXXH64, data)
		var want [8]byte
		binary.LittleEndian.PutUint64(want[:], xxhash.Sum64(data))
		if !bytes.Equal(got, want[:]) {
			t.Fatalf("got %x want %x", got, want[:])
		}
	})
	t.Run("xxh128", func(t *testing.T) {
		got := fileChecksumFor(ChecksumXXH128, data)
		u := xxh3.Hash128(data)
		var want [16]byte
		binary.LittleEndian.PutUint64(want[:8], u.Lo)
		binary.LittleEndian.PutUint64(want[8:], u.Hi)
		if !bytes.Equal(got, want[:]) {
			t.Fatalf("got %x want %x", got, want[:])
		}
	})
}

// TestVStringRoundTrip 验证 vstring 编解码（含 >0x7F 的两字节长度）。
func TestVStringRoundTrip(t *testing.T) {
	for _, s := range []string{"", "md5", strings.Repeat("x", 200)} {
		var buf bytes.Buffer
		if err := writeVString(&buf, s); err != nil {
			t.Fatal(err)
		}
		got, err := readVString(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if got != s {
			t.Errorf("round trip = %q, want %q", got, s)
		}
	}
}

// TestPickChoice 验证协商规则：取客户端列表中第一个服务端也支持的名字。
func TestPickChoice(t *testing.T) {
	got, err := pickChoice([]string{"xxh128", "xxh3", "md5"}, []string{"md5", "xxh128"})
	if err != nil || got != "xxh128" {
		t.Fatalf("pickChoice = %q, %v; want xxh128", got, err)
	}
	if _, err := pickChoice([]string{"xxh128"}, []string{"md5"}); err == nil {
		t.Error("expected negotiation failure")
	}
}

// TestParseCompressedMatchTokenRun 验证 run 编码返回 n+1（含第一个 match），
// 这是增量传输不漏块的关键（曾导致 pull 文件变短）。
func TestParseCompressedMatchTokenRun(t *testing.T) {
	// TOKENRUN_REL + r=0，run 长度 n=4（两字节 04 00）
	flag := byte(TOKENRUN_REL)
	rx := int32(0)
	readInt32 := func() (int32, error) { return 0, nil }
	readByte2 := func() (byte, byte, error) { return 4, 0, nil }
	n, err := parseCompressedMatchToken(flag, &rx, readInt32, readByte2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 { // n+1 = 5 个 match 块
		t.Errorf("run tokens = %d, want 5", n)
	}
	// 无 run 的 TOKEN_REL + r=2：恰好 1 个 match
	rx = 0
	n, err = parseCompressedMatchToken(byte(TOKEN_REL|2), &rx, readInt32, readByte2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("single token = %d, want 1", n)
	}
}

// TestZstdLz4TokenRoundTrip 验证 zstd/lz4 token writer 的输出能被对应
// reader 正确重建（多文件会话级场景在 e2e 覆盖，这里测单文件纯 literal）。
func TestZstdLz4TokenRoundTrip(t *testing.T) {
	payload := bytes.Repeat([]byte("hello zstd/lz4 world\n"), 200)
	for _, codec := range []string{"zstd", "lz4"} {
		t.Run(codec, func(t *testing.T) {
			var wire bytes.Buffer
			mplexWrite := func(b []byte) { wire.Write(b) }
			_ = mplexWrite
			// 用 envelopeWriter/token writer 产出字节流（不经 mplex tag，
			// reader 直接读裸流）
			var tw tokenWriter
			if codec == "zstd" {
				w, err := NewZstdTokenWriter(&wire)
				if err != nil {
					t.Fatal(err)
				}
				tw = w
			} else {
				w, err := NewLz4TokenWriter(&wire)
				if err != nil {
					t.Fatal(err)
				}
				tw = w
			}
			if err := tw.WriteLiteral(payload); err != nil {
				t.Fatal(err)
			}
			if err := tw.WriteEnd(); err != nil {
				t.Fatal(err)
			}
			tw.Close()

			raw := bytes.NewReader(wire.Bytes())
			var got []byte
			if codec == "zstd" {
				z := newZstdSessionReader()
				lit, err := z.feedLiteral(drainAllCompressed(t, wire.Bytes()))
				if err != nil {
					t.Fatal(err)
				}
				got = lit
				z.Close()
			} else {
				b, err := lz4ReadFile(raw, nil, 700, 0, len(payload))
				if err != nil {
					t.Fatal(err)
				}
				got = b
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("%s round trip mismatch: got %d bytes want %d", codec, len(got), len(payload))
			}
		})
	}
}

// drainAllCompressed 从裸 token 流中提取所有 DEFLATED_DATA 载荷拼接（测试辅助）。
func drainAllCompressed(t *testing.T, b []byte) []byte {
	t.Helper()
	pos := 0
	var comp []byte
	for pos < len(b) {
		flag := b[pos]
		if flag == END_FLAG {
			break
		}
		if flag&0xC0 == DEFLATED_DATA {
			n := int(flag&0x3F)<<8 | int(b[pos+1])
			comp = append(comp, b[pos+2:pos+2+n]...)
			pos += 2 + n
		} else {
			break
		}
	}
	return comp
}
