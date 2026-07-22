package checksum

import (
	"testing"
)

func TestWeakChecksum(t *testing.T) {
	c := New()

	result := c.WeakChecksum([]byte("hello"))
	t.Logf("WeakChecksum(hello) = %x", result)

	result2 := c.WeakChecksum([]byte("test"))
	t.Logf("WeakChecksum(test) = %x", result2)
}

func TestMD4Sum(t *testing.T) {
	c := New()

	result := c.MD4Sum([]byte("hello"))
	t.Logf("MD4Sum(hello) = %x", result)
}
