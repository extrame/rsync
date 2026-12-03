package rsync

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"testing"
)

// TestStrongChecksumSeedOrder 验证 strongChecksum 与官方
// checksum.c:get_checksum2 的 CSUM_MD5 分支语义一致。
// 历史背景：seed 顺序与对端不一致曾导致双向 delta 全部落空
// （Matched data 恒为 0，退化为全量 literal），且不会被内容
// 断言发现——此测试是对该 bug 的回归防线。
func TestStrongChecksumSeedOrder(t *testing.T) {
	block := []byte("hello block data for checksum testing")
	seed := uint32(0x61E1C470)

	var seedLE [4]byte
	binary.LittleEndian.PutUint32(seedLE[:], seed)

	t.Run("seedFirst", func(t *testing.T) {
		h := md5.New()
		h.Write(seedLE[:])
		h.Write(block)
		want := h.Sum(nil)
		got := strongChecksum(seed, block, true)
		if !bytes.Equal(got, want) {
			t.Fatalf("seedFirst = %x, want %x", got, want)
		}
	})

	t.Run("seedLast", func(t *testing.T) {
		h := md5.New()
		h.Write(block)
		h.Write(seedLE[:])
		want := h.Sum(nil)
		got := strongChecksum(seed, block, false)
		if !bytes.Equal(got, want) {
			t.Fatalf("seedLast = %x, want %x", got, want)
		}
	})

	t.Run("zeroSeedOmitsSeed", func(t *testing.T) {
		// checksum_seed=0 时官方不写 seed，两种顺序都退化为 md5(block)
		h := md5.New()
		h.Write(block)
		want := h.Sum(nil)
		gotFirst := strongChecksum(0, block, true)
		gotLast := strongChecksum(0, block, false)
		if !bytes.Equal(gotFirst, want) || !bytes.Equal(gotLast, want) {
			t.Fatalf("zero seed = %x/%x, want %x", gotFirst, gotLast, want)
		}
	})

	t.Run("ordersDifferForNonZeroSeed", func(t *testing.T) {
		// 顺序差异是这个 bug 的根源，必须确保两种顺序产生不同结果
		a := strongChecksum(seed, block, true)
		b := strongChecksum(seed, block, false)
		if bytes.Equal(a, b) {
			t.Fatal("seed-first and seed-last must differ for non-zero seed")
		}
	})
}
