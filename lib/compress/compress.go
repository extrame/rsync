package compress

import (
	"bytes"
	"compress/flate"
	"fmt"
	"io"
)

type Compressor struct {
	level int
}

type CompressionWriter struct {
	writer  io.WriteCloser
	counter *WriteCounter
}

type WriteCounter struct {
	n int
}

func (c *WriteCounter) Write(p []byte) (int, error) {
	c.n += len(p)
	return len(p), nil
}

func NewCompressor(level int) *Compressor {
	if level < 0 || level > 9 {
		level = 6
	}
	return &Compressor{level: level}
}

func (c *Compressor) NewWriter(w io.Writer) (*CompressionWriter, error) {
	flateWriter, err := flate.NewWriter(w, c.level)
	if err != nil {
		return nil, err
	}

	return &CompressionWriter{
		writer:  flateWriter,
		counter: &WriteCounter{},
	}, nil
}

func (cw *CompressionWriter) Write(p []byte) (int, error) {
	n, err := cw.writer.Write(p)
	cw.counter.n += n
	return n, err
}

func (cw *CompressionWriter) Close() error {
	return cw.writer.Close()
}

func (cw *CompressionWriter) BytesWritten() int {
	return cw.counter.n
}

type Decompressor struct{}

func NewDecompressor() *Decompressor {
	return &Decompressor{}
}

func (d *Decompressor) NewReader(r io.Reader) io.ReadCloser {
	return flate.NewReader(r)
}

type CompressedStream struct {
	Writer *CompressionWriter
	Reader io.ReadCloser
}

func NewCompressedStream(w io.Writer, level int) (*CompressedStream, error) {
	compressor := NewCompressor(level)
	writer, err := compressor.NewWriter(w)
	if err != nil {
		return nil, err
	}

	return &CompressedStream{
		Writer: writer,
	}, nil
}

func (cs *CompressedStream) Write(p []byte) (int, error) {
	return cs.Writer.Write(p)
}

func (cs *CompressedStream) Close() error {
	return cs.Writer.Close()
}

func (cs *CompressedStream) BytesWritten() int {
	return cs.Writer.BytesWritten()
}

func CompressData(data []byte, level int) ([]byte, error) {
	var buf bytes.Buffer
	cs, err := NewCompressedStream(&buf, level)
	if err != nil {
		return nil, err
	}

	if _, err := cs.Write(data); err != nil {
		return nil, err
	}

	if err := cs.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func DecompressData(data []byte) ([]byte, error) {
	decompressor := NewDecompressor()
	reader := decompressor.NewReader(&dataReader{data: data})
	defer reader.Close()

	buf := make([]byte, len(data)*10)
	n, err := reader.Read(buf)
	if err != nil && err != io.EOF {
		return nil, err
	}

	return buf[:n], nil
}

type dataReader struct {
	data []byte
	pos  int
}

func (r *dataReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

type CompressionStats struct {
	OriginalSize   int
	CompressedSize int
	Ratio          float64
	TimeMs         int64
}

func (cs *CompressionStats) String() string {
	return fmt.Sprintf("Original: %d bytes, Compressed: %d bytes, Ratio: %.1f%%",
		cs.OriginalSize, cs.CompressedSize, cs.Ratio)
}

func CalculateStats(original, compressed int) *CompressionStats {
	ratio := 0.0
	if original > 0 {
		ratio = float64(compressed) / float64(original) * 100
	}

	return &CompressionStats{
		OriginalSize:   original,
		CompressedSize: compressed,
		Ratio:          ratio,
	}
}

func EstimateCompressedSize(originalSize int) int {
	return originalSize + originalSize/10 + 12
}
