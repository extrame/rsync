package rsync

import (
	"bytes"
	"io"
	"testing"
)

func readAllCompressed(cr *CompressedTokenReader) ([]byte, error) {
	var result bytes.Buffer
	for {
		tokenLen, data, err := cr.NextToken()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		if tokenLen == 0 {
			break
		}
		result.Write(data)
	}
	return result.Bytes(), nil
}

func TestCompressedTokenRoundTrip(t *testing.T) {
	plaintext := bytes.Repeat([]byte("gosync compressed token stream test "), 200)

	var raw bytes.Buffer
	cw, err := NewCompressedTokenWriter(&raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := cw.WriteLiteral(plaintext); err != nil {
		t.Fatal(err)
	}
	if err := cw.WriteEnd(); err != nil {
		t.Fatal(err)
	}

	cr, err := NewCompressedTokenReader(&raw)
	if err != nil {
		t.Fatal(err)
	}

	got, err := readAllCompressed(cr)
	if err != nil {
		t.Fatalf("read all: %v", err)
	}

	if !bytes.Equal(got, plaintext) {
		t.Errorf("data mismatch: want %d got %d", len(plaintext), len(got))
	}

	_, _, err = cr.NextToken()
	if err != io.EOF {
		t.Errorf("expected EOF after end, got %v", err)
	}
}

func TestCompressedTokenEmpty(t *testing.T) {
	var raw bytes.Buffer
	cw, err := NewCompressedTokenWriter(&raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := cw.WriteEnd(); err != nil {
		t.Fatal(err)
	}

	cr, err := NewCompressedTokenReader(&raw)
	if err != nil {
		t.Fatal(err)
	}

	tokenLen, data, err := cr.NextToken()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tokenLen != 0 {
		t.Errorf("expected tokenLen=0 (end), got %d", tokenLen)
	}
	if len(data) != 0 {
		t.Errorf("expected empty data, got %d bytes", len(data))
	}

	_, _, err = cr.NextToken()
	if err != io.EOF {
		t.Errorf("expected EOF after end, got %v", err)
	}
}

func TestCompressedTokenBinary(t *testing.T) {
	plain := append(bytes.Repeat([]byte("X"), 100*1024), bytes.Repeat([]byte{0x55, 0xAA, 0xCC, 0x33}, 256)...)

	var raw bytes.Buffer
	cw, err := NewCompressedTokenWriter(&raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := cw.WriteLiteral(plain); err != nil {
		t.Fatal(err)
	}
	if err := cw.WriteEnd(); err != nil {
		t.Fatal(err)
	}

	t.Logf("plain=%d compressed=%d ratio=%.2f", len(plain), raw.Len(), float64(raw.Len())/float64(len(plain)))

	cr, err := NewCompressedTokenReader(&raw)
	if err != nil {
		t.Fatal(err)
	}

	got, err := readAllCompressed(cr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("data mismatch: want %d got %d", len(plain), len(got))
	}
}

func TestCompressedTokenMultipleFiles(t *testing.T) {
	file1 := []byte("first file content for compression test")
	file2 := []byte("second file content different data")

	var raw bytes.Buffer

	cw1, err := NewCompressedTokenWriter(&raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := cw1.WriteLiteral(file1); err != nil {
		t.Fatal(err)
	}
	if err := cw1.WriteEnd(); err != nil {
		t.Fatal(err)
	}

	cw2, err := NewCompressedTokenWriter(&raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := cw2.WriteLiteral(file2); err != nil {
		t.Fatal(err)
	}
	if err := cw2.WriteEnd(); err != nil {
		t.Fatal(err)
	}

	cr, err := NewCompressedTokenReader(&raw)
	if err != nil {
		t.Fatal(err)
	}

	got1, err := readAllCompressed(cr)
	if err != nil {
		t.Fatalf("read file1: %v", err)
	}
	if !bytes.Equal(got1, file1) {
		t.Errorf("file1 mismatch")
	}

	_, _, err = cr.NextToken()
	if err != io.EOF {
		t.Errorf("file1: expected EOF at end, got %v", err)
	}

	cr.ResetFile(&raw)

	got2, err := readAllCompressed(cr)
	if err != nil {
		t.Fatalf("read file2: %v", err)
	}
	if !bytes.Equal(got2, file2) {
		t.Errorf("file2 mismatch")
	}
}
