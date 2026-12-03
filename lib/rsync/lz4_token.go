package rsync

import (
	"bytes"
	"fmt"
	"io"

	lz4 "github.com/pierrec/lz4/v4"
)

// lz4 压缩 token 流（对应 token.c:send_compressed_token / recv_compressed_token，
// rsync 3.2+ 压缩协商选择 lz4 时使用）。
//
// 与 deflate/zstd 的本质差异：lz4 没有"会话级流"——C sender 对每个
// literal chunk（≤MAX_DATA_COUNT 明文）做一次独立 LZ4_compress_default，
// 每个 DEFLATED_DATA 块都是自包含的 raw lz4 block，可独立解压
// （recv 用 LZ4_decompress_safe 一次完成）。match token 同样不参与压缩。
//
// envelope 与 deflate/zstd 一致：DEFLATED_DATA(0x40) flag + 14 位长度 +
// 载荷；match token 头（TOKEN_LONG 等）直接写线上；END_FLAG 结束文件。
// （注意 DEFLATED_DATA 这个名字在 zstd/lz4 下沿用——它是 token.c 的
// 统一"压缩数据"标记，与具体算法无关。）

// lz4ChunkSize 单个 DEFLATED_DATA 块承载的明文上限（token.c 的
// MIN(nb, MAX_DATA_COUNT) 切分）。
const lz4ChunkSize = MAX_DATA_CNT

// lz4CompressBound 对应 LZ4_compressBound：压缩后最坏长度。
func lz4CompressBound(n int) int {
	return n + n/255 + 16
}

// Lz4TokenWriter 写 lz4 压缩 token 流（push 方向，gosync=sender）。
type Lz4TokenWriter struct {
	inner      io.Writer
	literalBuf bytes.Buffer
}

// NewLz4TokenWriter 创建 lz4 token 流 writer。
func NewLz4TokenWriter(w io.Writer) (*Lz4TokenWriter, error) {
	return &Lz4TokenWriter{inner: w}, nil
}

// emitBlock 把一段明文独立压缩为 DEFLATED_DATA 块。
// 对齐 C：明文 > MAX_DATA_COUNT 时压缩输出可能超长（不可压数据），
// C 以输入减半重试；这里直接以更小的块切分，行为等价（每块独立）。
func (w *Lz4TokenWriter) emitBlock(plain []byte) error {
	dst := make([]byte, lz4CompressBound(len(plain)))
	n, err := lz4.CompressBlock(plain, dst, nil)
	if err != nil {
		return fmt.Errorf("lz4 compress: %w", err)
	}
	// 极端不可压时输出可能 >= 明文长度；C 端在此场景减半重试，
	// 这里同样缩块重试，保证块长 ≤ MAX_DATA_CNT
	if n > MAX_DATA_CNT {
		half := len(plain) / 2
		if half == 0 {
			return fmt.Errorf("lz4 block too large: plain=%d comp=%d", len(plain), n)
		}
		if err := w.emitBlock(plain[:half]); err != nil {
			return err
		}
		return w.emitBlock(plain[half:])
	}
	buf := make([]byte, 2+n)
	buf[0] = DEFLATED_DATA + byte(n>>8)
	buf[1] = byte(n & 0xFF)
	copy(buf[2:], dst[:n])
	_, err = w.inner.Write(buf)
	return err
}

// WriteLiteral 暂存 literal 数据，按 ≤MAX_DATA_CNT 切块独立压缩。
func (w *Lz4TokenWriter) WriteLiteral(data []byte) error {
	w.literalBuf.Write(data)
	for w.literalBuf.Len() >= lz4ChunkSize {
		if err := w.emitBlock(w.literalBuf.Next(lz4ChunkSize)); err != nil {
			return err
		}
	}
	return nil
}

// flushLiterals 输出剩余 literal（独立块），保证 match/END 之前
// 的 literal 已按序落线上。
func (w *Lz4TokenWriter) flushLiterals() error {
	for w.literalBuf.Len() > 0 {
		n := w.literalBuf.Len()
		if n > lz4ChunkSize {
			n = lz4ChunkSize
		}
		if err := w.emitBlock(w.literalBuf.Next(n)); err != nil {
			return err
		}
	}
	return nil
}

// WriteMatchToken 写 match token（lz4 无字典同步需求，仅保证顺序）。
func (w *Lz4TokenWriter) WriteMatchToken(token int, matchedData []byte) error {
	if err := w.flushLiterals(); err != nil {
		return err
	}
	buf := make([]byte, 5)
	buf[0] = TOKEN_LONG
	putUint32le(buf[1:5], uint32(token))
	_, err := w.inner.Write(buf)
	return err
}

// WriteEnd 输出剩余 literal 并写 END_FLAG。
func (w *Lz4TokenWriter) WriteEnd() error {
	if err := w.flushLiterals(); err != nil {
		return err
	}
	_, err := w.inner.Write([]byte{END_FLAG})
	return err
}

// Close 会话结束（lz4 无状态，空实现以对齐接口）。
func (w *Lz4TokenWriter) Close() error { return nil }

// lz4ReadFile 解析一个文件的 lz4 压缩 token 流并重建内容。
// 与 zstd 不同：每个 DEFLATED_DATA 块独立解压，无会话状态。
func lz4ReadFile(raw io.Reader, basisData []byte, blength, remainder, fileSize int) ([]byte, error) {
	var out []byte

	rxToken := int32(0)
	one := make([]byte, 1)
	readByte := func() (byte, error) {
		if _, err := io.ReadFull(raw, one); err != nil {
			return 0, err
		}
		return one[0], nil
	}
	readInt32 := func() (int32, error) {
		var b [4]byte
		if _, err := io.ReadFull(raw, b[:]); err != nil {
			return 0, err
		}
		return int32(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24), nil
	}
	readByte2 := func() (byte, byte, error) {
		a, err := readByte()
		if err != nil {
			return 0, 0, err
		}
		b, err := readByte()
		return a, b, err
	}

	for {
		flag, err := readByte()
		if err != nil {
			return nil, fmt.Errorf("read lz4 flag: %w", err)
		}
		if (flag & 0xC0) == DEFLATED_DATA {
			lo, err := readByte()
			if err != nil {
				return nil, fmt.Errorf("read lz4 length: %w", err)
			}
			n := int(flag&0x3F)<<8 | int(lo)
			if n < 0 || n > MAX_DATA_CNT {
				return nil, fmt.Errorf("bad lz4 block size: %d", n)
			}
			blk := make([]byte, n)
			if _, err := io.ReadFull(raw, blk); err != nil {
				return nil, fmt.Errorf("read lz4 data: %w", err)
			}
			// 独立解压（C：LZ4_decompress_safe，输出 ≤ MAX_DATA_COUNT）
			plain := make([]byte, MAX_DATA_CNT)
			m, err := lz4.UncompressBlock(blk, plain)
			if err != nil {
				return nil, fmt.Errorf("lz4 decompress: %w", err)
			}
			out = append(out, plain[:m]...)
			continue
		}
		if flag == END_FLAG {
			break
		}

		nTokens, err := parseCompressedMatchToken(flag, &rxToken, readInt32, readByte2)
		if err != nil {
			return nil, fmt.Errorf("lz4: %w", err)
		}
		for i := int32(0); i < nTokens; i++ {
			if len(basisData) == 0 {
				return nil, fmt.Errorf("lz4 stream has match token but no basis data")
			}
			off := int(rxToken) * blength
			blockLen := blength
			if remainder > 0 && off+blength >= len(basisData) {
				blockLen = remainder
			}
			if off < 0 || off+blockLen > len(basisData) || off+blockLen < off {
				return nil, fmt.Errorf("lz4 match token %d out of basis range (basis=%d)", rxToken, len(basisData))
			}
			out = append(out, basisData[off:off+blockLen]...)
			rxToken++
		}
		rxToken--
	}

	if fileSize >= 0 && len(out) != fileSize {
		return nil, fmt.Errorf("lz4 rebuilt size %d != expected %d", len(out), fileSize)
	}
	return out, nil
}
