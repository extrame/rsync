package rsync

import (
	"crypto/md5"
	"encoding/binary"
)

// strongChecksum 计算 rsync 块强校验和（protocol >= 30 默认 CSUM_MD5，16 字节）。
//
// 严格对应官方 checksum.c:get_checksum2 的 CSUM_MD5 分支——注意它没有走
// sum_init/sum_update 的状态机，而是独立的增量实现：
//
//	md5_begin(&m5);
//	if (proper_seed_order) {
//	    if (checksum_seed) { md5_update(seedbuf(4字节小端), 4); }
//	    md5_update(buf, len);
//	} else {
//	    md5_update(buf, len);
//	    if (checksum_seed) { md5_update(seedbuf, 4); }
//	}
//
// proper_seed_order = server 下发的 compat_flags & CF_CHKSUM_SEED_FIX(0x20)，
// 由 client 握手时是否在 client_info 中请求 'C' 决定。gosync 当前未请求，
// 因此对端固定走 seed 后置分支。
//
// 该函数被两端共用：
//   - sender（push）：匹配远端 C receiver 生成的块 sum；
//   - receiver（pull）：生成块 sum 供远端 C sender 匹配。
//
// 两端算法一旦与对端不一致，delta 全部落空、退化为全量 literal 传输
// （文件内容仍正确，内容级断言发现不了——v0.4.0 及之前双向 Matched data
// 恒为 0 就是这个原因：seed 被无条件前置，而对端是 seed 后置）。
func strongChecksum(seed uint32, block []byte, seedFirst bool) []byte {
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
