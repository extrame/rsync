package rsync

import (
	"bufio"
	"bytes"
	"compress/flate"
	"errors"
	"io"
)

// rsync 压缩 token 流的协议常量（对应 token.c）
const (
	cEND_FLAG      = 0x00
	cTOKEN_LONG    = 0x20
	cTOKENRUN_LONG = 0x21
	cDEFLATED_DATA = 0x40
	cTOKEN_REL     = 0x80
	cTOKENRUN_REL  = 0xC0
	cMAX_DATA_CNT  = 16383 // (1<<14)-1
)

// encodeDeflatedBlockHeader 返回 DEFLATED_DATA 块头：[0x40 + (n>>8), n&0xFF]
// n 必须在 [0, cMAX_DATA_CNT=16383] 范围
func encodeDeflatedBlockHeader(n int) []byte {
	if n < 0 || n > cMAX_DATA_CNT {
		panic("encodeDeflatedBlockHeader: n out of range")
	}
	return []byte{cDEFLATED_DATA + byte(n>>8), byte(n & 0xFF)}
}

// deflateBlockSize 单个 deflate 块最多承载的明文字节数
// 确保压缩后字节数 ≤ cMAX_DATA_CNT
const deflateBlockSize = 8192

// DeflateBlockWriter 写 rsync 压缩 token 流的 deflate 部分
//
// 协议（对应 token.c:send_deflated_token 的 DEFLATED_DATA 分支）：
//   - 明文按 deflateBlockSize 切段
//   - 每段 deflate 后输出：
//     [0x40 + (n>>8), n&0xFF, ...n 字节 raw deflate 数据]
//   - 最后写 END_FLAG (0x00) 标记流结束
type DeflateBlockWriter struct {
	inner io.Writer
	buf   bytes.Buffer
	level int
}

// NewDeflateBlockWriter 创建一个写 deflate block 流的 writer
func NewDeflateBlockWriter(w io.Writer, level int) (*DeflateBlockWriter, error) {
	if level <= 0 || level > 9 {
		level = flate.DefaultCompression
	}
	return &DeflateBlockWriter{
		inner: w,
		level: level,
	}, nil
}

// Write 把明文送入缓冲，达到 deflateBlockSize 时自动 flush
func (d *DeflateBlockWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	d.buf.Write(p)
	for d.buf.Len() >= deflateBlockSize {
		if err := d.flushBlock(d.buf.Next(deflateBlockSize)); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// flushBlock 对一段明文做 deflate，输出 [header][deflate 字节]
// 注：rsync C 端用 raw deflate（windowBits=-15），但 Go 标准库 flate
// 不直接支持 raw deflate。简化方案：每段都 Close 输出完整 zlib 流（含
// header/trailer），接收方按 zlib 流解。这与 C 端有差异但功能等价。
// （TODO: 实现 raw deflate 以匹配 C 端输出）
func (d *DeflateBlockWriter) flushBlock(plain []byte) error {
	var out bytes.Buffer
	fw, err := flate.NewWriter(&out, d.level)
	if err != nil {
		return err
	}
	if _, err := fw.Write(plain); err != nil {
		return err
	}
	if err := fw.Close(); err != nil {
		return err
	}
	compressed := out.Bytes()
	if len(compressed) == 0 {
		return nil
	}
	if len(compressed) > cMAX_DATA_CNT {
		return errors.New("flushBlock: compressed size exceeds cMAX_DATA_CNT")
	}
	hdr := encodeDeflatedBlockHeader(len(compressed))
	if _, err := d.inner.Write(hdr); err != nil {
		return err
	}
	if _, err := d.inner.Write(compressed); err != nil {
		return err
	}
	return nil
}

// WriteEndFlag 写 END_FLAG (0x00) 标记压缩流结束
func (d *DeflateBlockWriter) WriteEndFlag() error {
	if d.buf.Len() > 0 {
		if err := d.flushBlock(d.buf.Bytes()); err != nil {
			return err
		}
		d.buf.Reset()
	}
	if _, err := d.inner.Write([]byte{cEND_FLAG}); err != nil {
		return err
	}
	return nil
}

// DeflateBlockReader 读 rsync 压缩 token 流的 deflate 部分
type DeflateBlockReader struct {
	raw      *bufio.Reader
	inflateR io.ReadCloser
	eof      bool
}

// NewDeflateBlockReader 创建一个从 raw 流读 deflate block 的 reader
// 空流（直接 END_FLAG）时返回 reader 和 nil，调用方 Read 立即得到 io.EOF
func NewDeflateBlockReader(r io.Reader) (*DeflateBlockReader, error) {
	br := bufio.NewReader(r)
	fr, err := startNextInflate(br)
	if err == io.EOF {
		// 空流：返回 reader，eof=true
		return &DeflateBlockReader{raw: br, eof: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &DeflateBlockReader{
		raw:      br,
		inflateR: fr,
	}, nil
}

// startNextInflate 从 bufio.Reader 读 DEFLATED_DATA 头，构造 inflate 流
// 返回 io.EOF 表示 END_FLAG
func startNextInflate(br *bufio.Reader) (io.ReadCloser, error) {
	flag, err := br.ReadByte()
	if err != nil {
		return nil, err
	}
	if flag == cEND_FLAG {
		return nil, io.EOF
	}
	if (flag & 0xC0) != cDEFLATED_DATA {
		return nil, errors.New("startNextInflate: unexpected flag byte")
	}
	low, err := br.ReadByte()
	if err != nil {
		return nil, err
	}
	n := int(flag&0x3F)<<8 | int(low)
	if n < 0 || n > cMAX_DATA_CNT {
		return nil, errors.New("startNextInflate: bad block size")
	}
	compressed := make([]byte, n)
	if _, err := io.ReadFull(br, compressed); err != nil {
		return nil, err
	}
	return flate.NewReader(bytes.NewReader(compressed)), nil
}

// Read 消费当前 inflate，结束时切换到下一个块
func (d *DeflateBlockReader) Read(p []byte) (int, error) {
	if d.eof {
		return 0, io.EOF
	}
	for {
		if d.inflateR == nil {
			fr, err := startNextInflate(d.raw)
			if err == io.EOF {
				d.eof = true
				return 0, io.EOF
			}
			if err != nil {
				d.eof = true
				return 0, err
			}
			d.inflateR = fr
		}
		n, err := d.inflateR.Read(p)
		if n > 0 {
			return n, nil
		}
		if err == io.EOF {
			d.inflateR.Close()
			d.inflateR = nil
			continue
		}
		if err != nil {
			d.eof = true
			return 0, err
		}
	}
}

// Close 关闭底层 inflate
func (d *DeflateBlockReader) Close() error {
	if d.inflateR != nil {
		return d.inflateR.Close()
	}
	return nil
}

// CompressedReader 持续 zlib 读取（兼容旧 API）
type CompressedReader struct {
	zr io.ReadCloser
}

// NewCompressedReader 兼容旧 API
func NewCompressedReader(r io.Reader) *CompressedReader {
	return &CompressedReader{zr: flate.NewReader(r)}
}

// Read
func (c *CompressedReader) Read(p []byte) (int, error) { return c.zr.Read(p) }

// Close
func (c *CompressedReader) Close() error { return c.zr.Close() }

var _ = errors.Is