package match

import (
	"testing"
)

func TestBlock(t *testing.T) {
	block := Block{
		Offset:   0,
		Checksum: 12345,
		Sum:      []byte{1, 2, 3, 4},
		Data:     []byte("test data"),
	}

	t.Logf("Block created: offset=%d, checksum=%d", block.Offset, block.Checksum)
}

func TestMatcher(t *testing.T) {
	matcher := NewMatcher()
	if matcher == nil {
		t.Error("NewMatcher() returned nil")
	}
	if len(matcher.blocks) != 0 {
		t.Errorf("Expected 0 blocks, got %d", len(matcher.blocks))
	}
}

func TestGenerator(t *testing.T) {
	gen := NewGenerator(700)
	if gen == nil {
		t.Error("NewGenerator() returned nil")
	}
	if gen.protocol != 31 {
		t.Errorf("Expected protocol 31, got %d", gen.protocol)
	}
}

func TestReceiver(t *testing.T) {
	recv := NewReceiver("/tmp/test")
	if recv == nil {
		t.Error("NewReceiver() returned nil")
	}
	if recv.protocol != 31 {
		t.Errorf("Expected protocol 31, got %d", recv.protocol)
	}
}

func TestSender(t *testing.T) {
	sender := NewSender(700)
	if sender == nil {
		t.Error("NewSender() returned nil")
	}
	if sender.blkSize != 700 {
		t.Errorf("Expected blkSize 700, got %d", sender.blkSize)
	}
}

func TestDeltaGenerator(t *testing.T) {
	gen := NewDeltaGenerator(700)
	if gen == nil {
		t.Error("NewDeltaGenerator() returned nil")
	}
	if gen.protocol != 31 {
		t.Errorf("Expected protocol 31, got %d", gen.protocol)
	}
}

func TestMatchTypes(t *testing.T) {
	t.Logf("MatchLiteral: %d", MatchLiteral)
	t.Logf("MatchBlock: %d", MatchBlock)
	t.Logf("MatchEnd: %d", MatchEnd)
}
