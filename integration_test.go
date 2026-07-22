package main

import (
	"os"
	"testing"

	"github.com/gosync/gosync/lib/checksum"
	"github.com/gosync/gosync/lib/flist"
	"github.com/gosync/gosync/lib/match"
)

func TestChecksumWeak(t *testing.T) {
	c := checksum.New()

	result := c.WeakChecksum([]byte("hello"))
	t.Logf("WeakChecksum(hello) = %x", result)

	if result == 0 {
		t.Error("WeakChecksum should not return 0 for non-empty input")
	}
}

func TestChecksumMD4(t *testing.T) {
	c := checksum.New()

	result := c.MD4Sum([]byte("hello"))
	t.Logf("MD4Sum(hello) = %x", result)

	if len(result) != checksum.MD4_DIGEST_LEN {
		t.Errorf("MD4Sum should return %d bytes, got %d", checksum.MD4_DIGEST_LEN, len(result))
	}
}

func TestFileList(t *testing.T) {
	fl := flist.New()

	if fl == nil {
		t.Error("New() returned nil")
	}

	if fl.CountFiles() != 0 {
		t.Errorf("Expected 0 files, got %d", fl.CountFiles())
	}
}

func TestMatcher(t *testing.T) {
	m := match.NewMatcher()

	if m == nil {
		t.Error("NewMatcher() returned nil")
	}
}

func TestDeltaGeneration(t *testing.T) {
	oldData := []byte("hello world")
	newData := []byte("hello world - updated")

	gen := match.NewDeltaGenerator(checksum.BLOCK_LENGTH)
	matches := gen.Generate(oldData, newData)

	t.Logf("Generated %d matches", len(matches))

	if len(matches) == 0 {
		t.Error("Delta generation should produce at least one match")
	}
}

func TestIntegration(t *testing.T) {
	tmpDir := "/tmp/gosync_test_integration"
	os.RemoveAll(tmpDir)
	os.MkdirAll(tmpDir+"/src", 0755)
	os.MkdirAll(tmpDir+"/dst", 0755)

	srcFile := tmpDir + "/src/test.txt"

	content := []byte("test content for integration")
	os.WriteFile(srcFile, content, 0644)

	fl := flist.New()
	info, err := os.Stat(srcFile)
	if err != nil {
		t.Fatalf("Failed to stat source: %v", err)
	}

	fl.AddEntry(srcFile, info, "")

	if fl.CountFiles() != 1 {
		t.Errorf("Expected 1 file, got %d", fl.CountFiles())
	}

	t.Logf("Integration test passed: found %d files", fl.CountFiles())
}
