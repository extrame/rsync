package rsync

import (
	"compress/flate"
	"errors"
	"io"
)

// CompressedWriter 维护一个跨多次调用的持续 zlib 流
// 每次 Write 把明文送入 flate，flate 产生的压缩数据块通过
// multiplexed 帧（MSG_DATA）逐帧发送。每帧载荷通常较小。
//
// 协议对应：
//   io.c:write_file_sum -> zlib_stream 的 deflate 流
//   关闭时由 zlib stream 的 close 产生一个 end-of-stream 标记
type CompressedWriter struct {
	inner io.Writer
	zw    *flate.Writer
	out   *byteBuffer
	level int
}

// NewCompressedWriter 创建一个跨多次写入的持续压缩流
func NewCompressedWriter(w io.Writer, level int) (*CompressedWriter, error) {
	if level <= 0 || level > 9 {
		level = flate.DefaultCompression
	}
	out := &byteBuffer{}
	zw, err := flate.NewWriter(out, level)
	if err != nil {
		return nil, err
	}
	return &CompressedWriter{
		inner: w,
		zw:    zw,
		out:   out,
		level: level,
	}, nil
}

// Write 把明文送入 zlib 流，并把产生的压缩数据按需切分为多个 MSG_DATA 帧
func (c *CompressedWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	// 通知 flate 后续还有更多数据
	if _, err := c.zw.Write(p); err != nil {
		return 0, err
	}
	// 周期性 flush 一下，让 flate 输出未压缩到一些字节，方便立即发送
	if err := c.zw.Flush(); err != nil {
		return 0, err
	}
	return c.drain()
}

func (c *CompressedWriter) drain() (int, error) {
	if c.out.empty() {
		return 0, nil
	}
	data := c.out.take()
	_, err := WriteMultiplexed(c.inner, data)
	return len(data), err
}

// Close 结束 zlib 流
func (c *CompressedWriter) Close() error {
	if err := c.zw.Close(); err != nil {
		return err
	}
	_, err := c.drain()
	return err
}

// byteBuffer 简单的字节缓冲
type byteBuffer struct {
	buf []byte
}

func (b *byteBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	return len(p), nil
}
func (b *byteBuffer) empty() bool  { return len(b.buf) == 0 }
func (b *byteBuffer) take() []byte { d := b.buf; b.buf = nil; return d }

// CompressedReader 是接收方对应的持续解压流
// 期望从底层读到的数据是 multiplexed 帧的 MSG_DATA 载荷
// 取出 MSG_DATA 载荷后送入持续 zlib reader
type CompressedReader struct {
	mr  *MultiplexedReader
	zr  io.ReadCloser
	buf []byte
}

// NewCompressedReader 创建一个跨多次 Read 的持续解压缩流
// r 应当是 raw 流（含 multiplexed 帧头）
func NewCompressedReader(r io.Reader) *CompressedReader {
	mr := NewMultiplexedReader(r)
	return &CompressedReader{
		mr: mr,
		zr: flate.NewReader(mr),
	}
}

// Read 从持续 zlib 流中读出明文
func (c *CompressedReader) Read(p []byte) (int, error) {
	return c.zr.Read(p)
}

func (c *CompressedReader) Close() error {
	return c.zr.Close()
}

// ensure io.EOF
var _ = errors.Is
