package rsync

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"

	"github.com/cespare/xxhash/v2"
	"github.com/zeebo/xxh3"
)

// ChecksumKind 协商后的校验和算法（对应官方 CSUM_* 编号，
// 线上协商传名字，这里只在本地使用）。
type ChecksumKind int

const (
	ChecksumMD5 ChecksumKind = iota
	ChecksumXXH64
	ChecksumXXH3   // 64 位
	ChecksumXXH128 // 128 位
)

// String 返回官方名字（用于调试与日志）。
func (k ChecksumKind) String() string {
	switch k {
	case ChecksumXXH64:
		return "xxh64"
	case ChecksumXXH3:
		return "xxh3"
	case ChecksumXXH128:
		return "xxh128"
	default:
		return "md5"
	}
}

// checksumKindForName 把协商出的名字映射为算法（官方 valid_checksums_items：
// "xxhash" 是 xxh64 的别名；md4/sha1 gosync 未实现，协商列表不会包含）。
func checksumKindForName(name string) (ChecksumKind, error) {
	switch name {
	case "md5":
		return ChecksumMD5, nil
	case "xxh64", "xxhash":
		return ChecksumXXH64, nil
	case "xxh3":
		return ChecksumXXH3, nil
	case "xxh128":
		return ChecksumXXH128, nil
	default:
		return ChecksumMD5, fmt.Errorf("unsupported checksum choice %q", name)
	}
}

// xferSumLenForType 校验和线上长度（checksum.c:csum_len_for_type）：
// md5/xxh128 = 16，xxh64/xxh3 = 8。文件级 file sum 与块级 s2length 上限一致。
func xferSumLenForType(k ChecksumKind) int32 {
	switch k {
	case ChecksumXXH64, ChecksumXXH3:
		return 8
	default:
		return 16
	}
}

// strongChecksumFor 计算块强校验和（对应 checksum.c:get_checksum2）。
//
// 各算法的 seed 语义（与 C 实现逐一对应）：
//   - md5：走 sum_init/sum_update 式两段拼接，seed 顺序由 proper_seed_order
//     （compat_flags & CF_CHKSUM_SEED_FIX，即握手时 client_info 是否请求 'C'）
//     决定，且 seed=0 时不写 seed；
//   - xxhash 系：seed 直接作为哈希参数（XXH64(buf,len,seed) /
//     XXH3_64bits_withSeed / XXH3_128bits_withSeed），seed=0 与无 seed 等价，
//     无顺序问题。
//
// 输出为完整摘要（16 或 8 字节），调用方按 sum_head 的 s2length 截断比较。
// 两端共用（sender 匹配 / receiver 生成），算法或参数与对端不一致会导致
// delta 全量退化（v0.4.1 的教训）。
func strongChecksumFor(kind ChecksumKind, seed uint32, block []byte, seedFirst bool) []byte {
	switch kind {
	case ChecksumXXH64:
		// SIVAL64(sum, 0, XXH64(buf, len, checksum_seed))
		var out [8]byte
		h := xxhash.NewWithSeed(uint64(seed))
		h.Write(block)
		binary.LittleEndian.PutUint64(out[:], h.Sum64())
		return out[:]
	case ChecksumXXH3:
		// SIVAL64(sum, 0, XXH3_64bits_withSeed(buf, len, checksum_seed))
		var out [8]byte
		binary.LittleEndian.PutUint64(out[:], xxh3.HashSeed(block, uint64(seed)))
		return out[:]
	case ChecksumXXH128:
		// SIVAL64(sum,0,digest.low64); SIVAL64(sum,8,digest.high64)
		u := xxh3.Hash128Seed(block, uint64(seed))
		var out [16]byte
		binary.LittleEndian.PutUint64(out[:8], u.Lo)
		binary.LittleEndian.PutUint64(out[8:], u.Hi)
		return out[:]
	default:
		return strongChecksumMD5(seed, block, seedFirst)
	}
}

// strongChecksumMD5 保留原实现（get_checksum2 的 CSUM_MD5 分支）。
func strongChecksumMD5(seed uint32, block []byte, seedFirst bool) []byte {
	h := md5.New()
	var seedBuf [4]byte
	binary.LittleEndian.PutUint32(seedBuf[:], seed)
	if seedFirst {
		if seed != 0 {
			h.Write(seedBuf[:])
		}
		h.Write(block)
	} else {
		h.Write(block)
		if seed != 0 {
			h.Write(seedBuf[:])
		}
	}
	return h.Sum(nil)
}

// fileChecksumFor 计算文件级校验和（对应 match.c:sum_end(sender_file_sum)）。
//
// 与块级不同，官方 sum_init 对所有算法都不写入 seed（xxhash 系列
// XXH64_reset(state, 0)；md5 直接 md5_begin），输出长度为 xfer_sum_len
// （match.c:write_buf(f, sender_file_sum, xfer_sum_len)）。
func fileChecksumFor(kind ChecksumKind, data []byte) []byte {
	switch kind {
	case ChecksumXXH64:
		var out [8]byte
		binary.LittleEndian.PutUint64(out[:], xxhash.Sum64(data))
		return out[:]
	case ChecksumXXH3:
		var out [8]byte
		binary.LittleEndian.PutUint64(out[:], xxh3.Hash(data))
		return out[:]
	case ChecksumXXH128:
		u := xxh3.Hash128(data)
		var out [16]byte
		binary.LittleEndian.PutUint64(out[:8], u.Lo)
		binary.LittleEndian.PutUint64(out[8:], u.Hi)
		return out[:]
	default:
		h := md5.New()
		h.Write(data)
		return h.Sum(nil)
	}
}

// strongChecksum 兼容保留（仅 md5 语义），旧调用点迁移后可删。
func strongChecksum(seed uint32, block []byte, seedFirst bool) []byte {
	return strongChecksumMD5(seed, block, seedFirst)
}
