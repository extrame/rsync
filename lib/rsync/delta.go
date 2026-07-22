package rsync

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"github.com/gosync/gosync/lib/checksum"
	"github.com/gosync/gosync/lib/match"
)

type DeltaResult struct {
	OldSize       int64
	NewSize       int64
	BlocksRead    int
	BlocksMatched int
	DataCopied    int64
}

type DeltaTransfer struct {
	generator *match.DeltaGenerator
	stats     *DeltaResult
}

func NewDeltaTransfer() *DeltaTransfer {
	return &DeltaTransfer{
		generator: match.NewDeltaGenerator(BLOCK_SIZE),
		stats:     &DeltaResult{},
	}
}

func (dt *DeltaTransfer) GenerateDelta(oldData, newData []byte) ([]match.Match, error) {
	dt.stats.OldSize = int64(len(oldData))
	dt.stats.NewSize = int64(len(newData))

	matches := dt.generator.Generate(oldData, newData)

	dt.stats.BlocksRead = len(matches)
	dt.stats.BlocksMatched = 0

	for _, m := range matches {
		if m.Type == match.MatchBlock {
			dt.stats.BlocksMatched++
		}
	}

	return matches, nil
}

func (dt *DeltaTransfer) ApplyDelta(oldData []byte, matches []match.Match) ([]byte, error) {
	result := make([]byte, 0, len(oldData))
	offset := 0

	for _, m := range matches {
		switch m.Type {
		case match.MatchLiteral:
			result = append(result, m.Data...)
		case match.MatchBlock:
			if offset+BLOCK_SIZE <= len(oldData) {
				result = append(result, oldData[offset:offset+BLOCK_SIZE]...)
				offset += BLOCK_SIZE
			}
		case match.MatchEnd:
			break
		}
	}

	dt.stats.DataCopied = int64(len(result))
	return result, nil
}

func (dt *DeltaTransfer) GetStats() *DeltaResult {
	return dt.stats
}

func (dt *DeltaTransfer) PrintStats() {
	fmt.Println("\n[gosync] Delta Transfer Statistics:")
	fmt.Printf("  Old file size: %d bytes\n", dt.stats.OldSize)
	fmt.Printf("  New file size: %d bytes\n", dt.stats.NewSize)
	fmt.Printf("  Blocks read: %d\n", dt.stats.BlocksRead)
	fmt.Printf("  Blocks matched: %d\n", dt.stats.BlocksMatched)
	fmt.Printf("  Data copied: %d bytes\n", dt.stats.DataCopied)
}

type FileHasher struct {
	checksum *checksum.Checksum
}

func NewFileHasher() *FileHasher {
	return &FileHasher{
		checksum: checksum.New(),
	}
}

func (fh *FileHasher) HashFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}

	sum := fh.checksum.MD4Sum(data)
	return sum[:], nil
}

func CompareFilesByHash(file1, file2 string) (bool, error) {
	h1 := NewFileHasher()
	h2 := NewFileHasher()

	sum1, err := h1.HashFile(file1)
	if err != nil {
		return false, err
	}

	sum2, err := h2.HashFile(file2)
	if err != nil {
		return false, err
	}

	return bytes.Equal(sum1, sum2), nil
}
