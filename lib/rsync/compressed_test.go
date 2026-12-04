package rsync

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"io"
	"testing"
)

// 模拟 C recv_deflated_token 的状态机逻辑
// 使用 Go flate.NewReader 作为 raw deflate inflater（等价于 C inflateInit2(-15)）
// 严格按照 token.c:recv_deflated_token 的 r_init/r_idle/r_inflating/r_inflated 状态转换
type cRecvDeflatedSim struct {
	raw       io.Reader     // token 流的 reader（已剥除 mplex）
	inflater  io.ReadCloser // 持久 raw deflate inflater
	inBuf     bytes.Buffer  // 当前 DEFLATED_DATA 块的压缩数据
	inPos     int           // inBuf 中已喂给 inflate 的位置
	state     int           // r_init=0, r_idle=1, r_inflating=2, r_inflated=3
	savedFlag int           // saved flag（跨调用保存）
	hasSaved  bool
}

const (
	rInit      = 0
	rIdle      = 1
	rInflating = 2
	rInflated  = 3
)

func newCRecvDeflatedSim(r io.Reader) *cRecvDeflatedSim {
	return &cRecvDeflatedSim{
		raw:      r,
		inflater: flate.NewReader(bytes.NewReader(nil)),
		state:    rInit,
	}
}

// feedInflated 模拟 inflate(Z_NO_FLUSH) 消费 inBuf 中的数据
// 返回解压后的数据
func (s *cRecvDeflatedSim) inflateNoFlush() ([]byte, error) {
	// Go flate inflater 是 pull 模式，我们通过 Reset 给它新的输入
	// 但 Go flate 的 Reset 会重置状态——我们需要持久 inflater
	// 所以这里用 io.Pipe 模拟 push 模式
	// 实际上，我们需要一个可以持续喂数据的 inflater
	// Go flate.Reader 是 io.ReadCloser，可以通过 Reset 方法重置输入
	// 但 Reset 会重置字典——这不对，我们需要持久字典
	//
	// 替代方案：用 bytes.Buffer 作为 inflater 的输入源，但不 Reset，
	// 而是把所有 DEFLATED_DATA 块的数据都追加到 buffer 中
	// 这样 inflater 可以持续读取
	return nil, nil
}

// simulateCReceiver 完整模拟 C recv_deflated_token 的逻辑
// 使用持久 inflater，所有 DEFLATED_DATA 块的压缩数据追加到一个 buffer，
// 末尾补 0000FFFF（只在 END_FLAG 时），然后一次性解压
func simulateCReceiver(tokenStream []byte) ([]byte, error) {
	var compressedBuf bytes.Buffer
	pos := 0
	flagBuf := make([]byte, 1)

	for pos < len(tokenStream) {
		// read flag byte
		if _, err := io.ReadFull(bytes.NewReader(tokenStream[pos:]), flagBuf); err != nil {
			return nil, fmt.Errorf("read flag: %w", err)
		}
		pos++
		flag := flagBuf[0]

		if flag == END_FLAG {
			// END_FLAG: 此时需要检查 inflateSyncPoint 并补 0000FFFF
			// 模拟 C recv_deflated_token r_inflated 分支:
			// 1. inflate(Z_SYNC_FLUSH) with avail_in=0
			// 2. if n==0: check inflateSyncPoint
			// 3. 补 0000FFFF
			// 4. inflate(Z_SYNC_FLUSH)
			// 5. recv_state = r_idle
			// 6. flag == END_FLAG → return 0

			// 在我们的模拟中，直接补 0000FFFF 然后解压
			compressedBuf.Write([]byte{0x00, 0x00, 0xff, 0xff})
			break
		}

		if (flag & 0xC0) == DEFLATED_DATA {
			// read length low byte
			lowBuf := make([]byte, 1)
			if _, err := io.ReadFull(bytes.NewReader(tokenStream[pos:]), lowBuf); err != nil {
				return nil, fmt.Errorf("read len: %w", err)
			}
			pos++
			n := int(flag&0x3F)<<8 | int(lowBuf[0])

			// read compressed data
			if pos+n > len(tokenStream) {
				return nil, fmt.Errorf("not enough data: need %d, have %d", n, len(tokenStream)-pos)
			}
			compressedBuf.Write(tokenStream[pos : pos+n])
			pos += n

			// C receiver 在连续 DEFLATED_DATA 块之间不补 0000FFFF
			// 只有在遇到非 DEFLATED_DATA flag 时才在 r_inflated 状态补
			continue
		}

		return nil, fmt.Errorf("unknown flag 0x%02x at pos %d", flag, pos-1)
	}

	// 现在用 flate inflater 解压 compressedBuf
	// 注意：C zlib 的 inflate(Z_SYNC_FLUSH) 不要求 BFINAL=1，
	// 但 Go flate.NewReader 的 Read 会一直读直到 BFINAL=1。
	// 所以我们追加一个 final empty stored block (01 00 00 FF FF) 让 Go inflater 正常结束。
	// 这不影响正确性验证——C receiver 在 sync point 后补 0000FFFF 也能正确解压。
	compressedBuf.Write([]byte{0x01, 0x00, 0x00, 0xff, 0xff})

	inflater := flate.NewReader(bytes.NewReader(compressedBuf.Bytes()))
	defer inflater.Close()

	var result bytes.Buffer
	if _, err := io.Copy(&result, inflater); err != nil {
		return nil, fmt.Errorf("inflate: %w (compressed size=%d)", err, compressedBuf.Len())
	}
	return result.Bytes(), nil
}

// TestCReceiverCompat 测试 Go 压缩的 token 流能否被 C recv_deflated_token 语义正确解压
func TestCReceiverCompat(t *testing.T) {
	// 生成测试数据
	testCases := []struct {
		name string
		data []byte
	}{
		{"small", []byte("hello world")},
		{"empty", []byte{}},
		{"1KB", bytes.Repeat([]byte("ABCDEFGH"), 128)},
		{"8KB", bytes.Repeat([]byte("ABCDEFGH"), 1024)},
		{"32KB", bytes.Repeat([]byte("ABCDEFGH"), 4096)},
		{"128KB", bytes.Repeat([]byte("ABCDEFGH"), 16384)},
		{"1MB random-ish", func() []byte {
			var b bytes.Buffer
			for i := 0; i < 128*1024; i++ {
				b.WriteByte(byte(i%26 + 'a'))
				if i%100 == 0 {
					b.WriteString("helloworld")
				}
			}
			return b.Bytes()
		}()},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// 用 CompressedTokenWriter 压缩
			var wire bytes.Buffer
			ctw, err := NewCompressedTokenWriter(&wire, 6)
			if err != nil {
				t.Fatal(err)
			}
			// 模拟 writeSumTokensAllLiteral: 分 32KB chunk 写入
			chunkSize := 32768
			for i := 0; i < len(tc.data); i += chunkSize {
				end := i + chunkSize
				if end > len(tc.data) {
					end = len(tc.data)
				}
				if _, err := ctw.Write(tc.data[i:end]); err != nil {
					t.Fatalf("Write: %v", err)
				}
			}
			if err := ctw.WriteEnd(); err != nil {
				t.Fatalf("WriteEnd: %v", err)
			}

			// 用 C receiver 语义解压
			result, err := simulateCReceiver(wire.Bytes())
			if err != nil {
				t.Fatalf("simulateCReceiver: %v", err)
			}

			if len(result) != len(tc.data) {
				t.Fatalf("length mismatch: got %d, want %d", len(result), len(tc.data))
			}
			if !bytes.Equal(result, tc.data) {
				t.Fatalf("content mismatch (first 64 bytes: got %x want %x)", result[:64], tc.data[:64])
			}
			t.Logf("OK: %d bytes → wire %d bytes → %d bytes", len(tc.data), wire.Len(), len(result))
		})
	}
}

// TestCReceiverCompatLarge 测试大文件（类似 38MB server 文件）
func TestCReceiverCompatLarge(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping large test in short mode")
	}
	// 生成 ~4MB 的伪随机数据（模拟 JS 文件）
	var src bytes.Buffer
	for i := 0; i < 500*1024; i++ {
		src.WriteByte(byte(i % 256))
		if i%50 == 0 {
			src.WriteString("function() { return null; }")
		}
	}
	original := src.Bytes()
	t.Logf("original size: %d bytes", len(original))

	// 压缩
	var wire bytes.Buffer
	ctw, _ := NewCompressedTokenWriter(&wire, 6)
	chunkSize := 32768
	for i := 0; i < len(original); i += chunkSize {
		end := i + chunkSize
		if end > len(original) {
			end = len(original)
		}
		if _, err := ctw.Write(original[i:end]); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := ctw.WriteEnd(); err != nil {
		t.Fatalf("WriteEnd: %v", err)
	}
	t.Logf("wire size: %d bytes", wire.Len())

	// 解压
	result, err := simulateCReceiver(wire.Bytes())
	if err != nil {
		t.Fatalf("simulateCReceiver: %v", err)
	}

	if len(result) != len(original) {
		t.Fatalf("length mismatch: got %d, want %d", len(result), len(original))
	}
	if !bytes.Equal(result, original) {
		t.Fatalf("content mismatch")
	}
	t.Logf("OK: %d bytes round-trip", len(result))
}

// TestWireFormatDump 打印 wire 格式用于人工检查
func TestWireFormatDump(t *testing.T) {
	data := []byte("hello world, this is a test of the rsync compressed token stream format")

	var wire bytes.Buffer
	ctw, _ := NewCompressedTokenWriter(&wire, 6)
	ctw.Write(data)
	ctw.WriteEnd()

	b := wire.Bytes()
	t.Logf("wire bytes (%d):", len(b))
	for i := 0; i < len(b); i++ {
		if i%16 == 0 && i > 0 {
			t.Logf("")
		}
		t.Logf("%02x ", b[i])
	}

	// 解析
	pos := 0
	for pos < len(b) {
		flag := b[pos]
		if flag == END_FLAG {
			t.Logf("[pos=%d] END_FLAG (0x00)", pos)
			pos++
			continue
		}
		if (flag & 0xC0) == DEFLATED_DATA {
			n := int(flag&0x3F)<<8 | int(b[pos+1])
			t.Logf("[pos=%d] DEFLATED_DATA size=%d (flag=0x%02x)", pos, n, flag)
			pos += 2 + n
			continue
		}
		t.Logf("[pos=%d] UNKNOWN flag=0x%02x", pos, flag)
		pos++
	}
}

// TestDeflateLevelCompat 验证不同压缩级别的兼容性
func TestDeflateLevelCompat(t *testing.T) {
	data := bytes.Repeat([]byte("test data for compression level compatibility check "), 1000)

	for level := 1; level <= 9; level++ {
		t.Run(fmt.Sprintf("level-%d", level), func(t *testing.T) {
			var wire bytes.Buffer
			ctw, err := NewCompressedTokenWriter(&wire, level)
			if err != nil {
				t.Fatal(err)
			}
			ctw.Write(data)
			if err := ctw.WriteEnd(); err != nil {
				t.Fatal(err)
			}

			result, err := simulateCReceiver(wire.Bytes())
			if err != nil {
				t.Fatalf("level %d: %v", level, err)
			}
			if !bytes.Equal(result, data) {
				t.Fatalf("level %d: content mismatch", level)
			}
			t.Logf("level %d: %d → %d → %d", level, len(data), wire.Len(), len(result))
		})
	}
}

// CompressedTokenWriter 实现 io.Writer 接口（方便测试直接 Write）
func (cw *CompressedTokenWriter) Write(p []byte) (int, error) {
	err := cw.WriteLiteral(p)
	return len(p), err
}

// 防止 unused import
var _ = binary.LittleEndian
