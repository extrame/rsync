package rsync

// EncodeVarint 将 int32 编码为 rsync varint 格式
// 完全对应 rsync C 库 io.c:write_varint (line 2176)
// 编码算法基于 int_byte_extra 查找表 — 通过首字节的高位段编码总字节数
//
// 算法步骤（与 C 代码 1:1 对应）：
//  1. SIVAL(b, 1, x): 将 x 小端序存入 b[1..4]，b[0]=0
//  2. 找到最高非零字节索引 cnt（从 4 向下，保证 cnt >= 1）
//  3. bit = 1 << (7 - cnt + 1) = 1 << (8 - cnt)
//  4. 若 b[cnt] >= bit: 溢出，cnt++，b[0] = ~(bit-1)
//     否则若 cnt > 1: b[0] = b[cnt] | ~(bit*2-1)
//     否则 (cnt == 1): b[0] = b[1]
//  5. 写入 b[0..cnt-1]
func EncodeVarint(x int32) []byte {
	var b [5]byte

	// SIVAL(b, 1, x) — 把 x 存为 little-endian int32
	b[0] = 0
	b[1] = byte(x & 0xFF)
	b[2] = byte((x >> 8) & 0xFF)
	b[3] = byte((x >> 16) & 0xFF)
	b[4] = byte((x >> 24) & 0xFF)

	// 找到最高的非零字节索引 (cnt >= 1)
	cnt := 4
	for cnt > 1 && b[cnt] == 0 {
		cnt--
	}

	// 用 int 而不是 byte 避免溢出 (e.g. byte(1) << 8 == 0)
	// C: bit = 1 << (7 - cnt + 1) = 1 << (8 - cnt)
	bit := 1 << uint(8-cnt)

	if uint(b[cnt]) >= uint(bit) {
		// 溢出：需要额外字节
		cnt++
		b[0] = byte(^(bit - 1))
	} else if cnt > 1 {
		b[0] = b[cnt] | byte(^(bit*2 - 1))
	} else {
		b[0] = b[1]
	}

	return b[:cnt]
}

// EncodeVarlong 将 int64 编码为 rsync varlong 格式
// 完全对应 rsync C 库 io.c:write_varlong (line 2198)
// minBytes 指定最小字节数（对应 C 中的 min_bytes 参数）
//
// 算法步骤（与 C 代码 1:1 对应）：
//  1. SIVAL64(b, 1, x): 将 x 小端序存入 b[1..8]，b[0]=0
//  2. 找到最高非零字节索引 cnt（保证 cnt >= min_bytes）
//  3. bit = 1 << (7 - cnt + min_bytes)
//  4. 若 b[cnt] >= bit: 溢出，cnt++，b[0] = ~(bit-1)
//     否则若 cnt > min_bytes: b[0] = b[cnt] | ~(bit*2-1)
//     否则 (cnt == min_bytes): b[0] = b[cnt]
//  5. 写入 b[0..cnt-1]
func EncodeVarlong(x int64, minBytes int) []byte {
	if minBytes < 1 || minBytes > 8 {
		panic("EncodeVarlong: minBytes must be in [1, 8]")
	}

	var b [9]byte

	// SIVAL64(b, 1, x) — 把 x 存为 little-endian int64
	b[0] = 0
	b[1] = byte(x & 0xFF)
	b[2] = byte((x >> 8) & 0xFF)
	b[3] = byte((x >> 16) & 0xFF)
	b[4] = byte((x >> 24) & 0xFF)
	b[5] = byte((x >> 32) & 0xFF)
	b[6] = byte((x >> 40) & 0xFF)
	b[7] = byte((x >> 48) & 0xFF)
	b[8] = byte((x >> 56) & 0xFF)

	// 找到最高的非零字节索引 (cnt >= min_bytes)
	cnt := 8
	for cnt > minBytes && b[cnt] == 0 {
		cnt--
	}

	// 用 int 计算 bit 避免 byte 溢出
	// C: bit = 1 << (7 - cnt + min_bytes)
	bit := 1 << uint(7-cnt+minBytes)

	if uint(b[cnt]) >= uint(bit) {
		// 溢出：需要额外字节
		cnt++
		b[0] = byte(^(bit - 1))
	} else if cnt > minBytes {
		b[0] = b[cnt] | byte(^(bit*2 - 1))
	} else {
		b[0] = b[cnt]
	}

	return b[:cnt]
}
