package rsync

import (
	"bytes"
	"compress/flate"
	"io"
	"testing"
)

func TestCompressedWriterReader(t *testing.T) {
	// 准备底层 pipe
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	// 接收侧：multiplexed + zlib
	cr := NewCompressedReader(pr)

	// 发送侧：zlib + multiplexed
	cw, err := NewCompressedWriter(pw, 6)
	if err != nil {
		t.Fatalf("NewCompressedWriter: %v", err)
	}

	// 写入多段数据
	segments := [][]byte{
		[]byte("hello, "),
		[]byte("world! "),
		bytes.Repeat([]byte("a"), 1000),
		[]byte("end"),
	}

	go func() {
		for _, s := range segments {
			if _, err := cw.Write(s); err != nil {
				t.Errorf("write: %v", err)
				return
			}
		}
		if err := cw.Close(); err != nil {
			t.Errorf("close: %v", err)
			return
		}
	}()

	// 读取所有数据
	var got []byte
	buf := make([]byte, 4096)
	for {
		n, err := cr.Read(buf)
		if n > 0 {
			got = append(got, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read: %v", err)
		}
	}

	cr.Close()

	// 验证结果
	want := bytes.Join(segments, nil)
	if !bytes.Equal(got, want) {
		t.Errorf("data mismatch\nwant: %d bytes\ngot:  %d bytes", len(want), len(got))
	}
}

func TestCompressedWriterCompression(t *testing.T) {
	// 验证压缩确实生效
	var buf bytes.Buffer
	cw, err := NewCompressedWriter(&buf, 9)
	if err != nil {
		t.Fatalf("NewCompressedWriter: %v", err)
	}

	// 写入大量可压缩数据
	data := bytes.Repeat([]byte("gosync compression test data "), 100)
	if _, err := cw.Write(data); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := cw.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// 解析出 MSG_DATA 帧，验证实际压缩字节小于原始
	// 这里只简单检查：把 buffer 喂给 flate reader 看能否解压还原
	mr := NewMultiplexedReader(&buf)
	fr := flate.NewReader(mr)
	defer fr.Close()

	decoded, err := io.ReadAll(fr)
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if !bytes.Equal(decoded, data) {
		t.Errorf("decoded data mismatch")
	}
}
