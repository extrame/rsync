package checksum

import (
	"encoding/binary"
)

const (
	MD4_DIGEST_LEN = 16
	MD4_BLOCK_SIZE = 64
	BLOCK_LENGTH   = 700
)

type Checksum struct{}

func New() *Checksum {
	return &Checksum{}
}

// WeakChecksum 计算 rsync 风格的块弱校验和。
// 严格对应 checksum.c:get_checksum1（CHAR_OFFSET=0，rsync.h:43）：
//
//	uint32 get_checksum1(char *buf1, int32 len) {
//		schar *buf = (schar *)buf1;
//		s1 = s2 = 0;
//		for (i = 0; i < (len-4); i+=4) {
//			s2 += 4*(s1 + buf[i]) + 3*buf[i+1] + 2*buf[i+2] + buf[i+3] + 10*CHAR_OFFSET;
//			s1 += (buf[i+0] + buf[i+1] + buf[i+2] + buf[i+3] + 4*CHAR_OFFSET);
//		}
//		for (; i < len; i++) {
//			s1 += (buf[i]+CHAR_OFFSET); s2 += s1;
//		}
//		return (s1 & 0xffff) + (s2 << 16);
//	}
//
// 关键点（与 Adler-32 完全不同，混淆会导致 delta 匹配全部失败）：
//   - 无取模运算：uint32 自然溢出回绕；
//   - 结果是 (s1 & 0xffff) + (s2 << 16)，不是 (s2<<16)|s1；
//   - buf 是 schar（signed char）：字节值 >= 0x80 时按负数参与累加；
//   - 4 字节展开循环的边界是 i < len-4（不是 i+4 <= len）。
func (c *Checksum) WeakChecksum(data []byte) uint32 {
	if len(data) == 0 {
		return 0
	}

	var s1, s2 uint32 = 0, 0

	// schar 语义：字节按 signed char 取值（>=0x80 为负数）
	b := func(k int) uint32 { return uint32(int32(int8(data[k]))) }

	i := 0
	for ; i < len(data)-4; i += 4 {
		s2 += 4*(s1+b(i)) + 3*b(i+1) + 2*b(i+2) + b(i+3)
		s1 += b(i) + b(i+1) + b(i+2) + b(i+3)
	}
	for ; i < len(data); i++ {
		s1 += uint32(int32(int8(data[i])))
		s2 += s1
	}

	return (s1 & 0xffff) + (s2 << 16)
}

func (c *Checksum) RollingChecksum(data []byte) uint32 {
	return c.WeakChecksum(data)
}

func (c *Checksum) MD4Sum(data []byte) [MD4_DIGEST_LEN]byte {
	return MD4(data)
}

func (c *Checksum) BlockChecksum(data []byte, offset int) uint32 {
	blockSize := BLOCK_LENGTH
	if offset+blockSize > len(data) {
		blockSize = len(data) - offset
	}
	if blockSize <= 0 {
		return 0
	}
	return c.WeakChecksum(data[offset : offset+blockSize])
}

func MD4(data []byte) [MD4_DIGEST_LEN]byte {
	var h [MD4_DIGEST_LEN]byte

	if len(data) == 0 {
		h[0] = 0x31
		h[1] = 0xD2
		h[2] = 0x6A
		h[3] = 0x07
		h[4] = 0xA8
		h[5] = 0x9B
		h[6] = 0x98
		h[7] = 0x59
		h[8] = 0x73
		h[9] = 0x34
		h[10] = 0x0D
		h[11] = 0xE8
		h[12] = 0x8F
		h[13] = 0x95
		h[14] = 0x40
		h[15] = 0x1E
		return h
	}

	var s0, s1, s2, s3 uint32 = 0x67452301, 0xEFCDAB89, 0x98BADCFE, 0x10325476

	add32 := func(a, b uint32) uint32 {
		return (a + b) & 0xFFFFFFFF
	}
	rotl32 := func(x uint32, n int) uint32 {
		return ((x << n) | (x >> (32 - n))) & 0xFFFFFFFF
	}

	for len(data) >= 64 {
		X := [16]uint32{}
		for i := 0; i < 16; i++ {
			X[i] = binary.LittleEndian.Uint32(data[i*4:])
		}

		A, B, C, D := s0, s1, s2, s3

		for i := 0; i < 16; i++ {
			k := i
			var f uint32
			switch {
			case i < 4:
				f = (B & C) | (^B & D)
			case i < 8:
				f = (B & D) | (C & ^D)
				k = (i%4)*4 + (i / 4)
			case i < 12:
				f = B ^ C ^ D
				k = (i%2)*4 + (i/2)*4
			default:
				f = C ^ (B | ^D)
				k = (15-i/2)*4 + i%2*2 + i/2/2*4
			}
			k = k % 16
			X[k] = add32(X[k], 0x5A827999)
			A, B, C, D = D, add32(A, add32(f, X[k])), B, C
			A = rotl32(A, 11)
		}

		s0 = add32(s0, A)
		s1 = add32(s1, B)
		s2 = add32(s2, C)
		s3 = add32(s3, D)

		data = data[64:]
	}

	remaining := len(data)
	padding := append(data, 0x80)
	for len(padding)%64 != 56 {
		padding = append(padding, 0)
	}
	bitLen := uint64(remaining) * 8
	padding = append(padding,
		byte(bitLen), byte(bitLen>>8), byte(bitLen>>16), byte(bitLen>>24),
		byte(bitLen>>32), byte(bitLen>>40), byte(bitLen>>48), byte(bitLen>>56))

	for len(padding) >= 64 {
		X := [16]uint32{}
		for i := 0; i < 16; i++ {
			X[i] = binary.LittleEndian.Uint32(padding[i*4:])
		}

		A, B, C, D := s0, s1, s2, s3

		for i := 0; i < 16; i++ {
			k := i
			var f uint32
			switch {
			case i < 4:
				f = (B & C) | (^B & D)
			case i < 8:
				f = (B & D) | (C & ^D)
				k = (i%4)*4 + (i / 4)
			case i < 12:
				f = B ^ C ^ D
				k = (i%2)*4 + (i/2)*4
			default:
				f = C ^ (B | ^D)
				k = (15-i/2)*4 + i%2*2 + i/2/2*4
			}
			k = k % 16
			X[k] = add32(X[k], 0x5A827999)
			A, B, C, D = D, add32(A, add32(f, X[k])), B, C
			A = rotl32(A, 11)
		}

		s0 = add32(s0, A)
		s1 = add32(s1, B)
		s2 = add32(s2, C)
		s3 = add32(s3, D)

		padding = padding[64:]
	}

	binary.LittleEndian.PutUint32(h[0:4], s0)
	binary.LittleEndian.PutUint32(h[4:8], s1)
	binary.LittleEndian.PutUint32(h[8:12], s2)
	binary.LittleEndian.PutUint32(h[12:16], s3)

	return h
}

func WeakChecksum(data []byte) uint32 {
	if len(data) == 0 {
		return 0
	}

	var s1, s2 uint32 = 0, 0

	for i := 0; i < len(data); i++ {
		s1 = (s1 + uint32(data[i])) % 65521
		s2 = (s2 + s1) % 65521
	}

	return (s2 << 16) | s1
}

func WeakChecksumRolling(sum1 uint32, data []byte) uint32 {
	if len(data) == 0 {
		return sum1
	}

	var s1, s2 uint32 = sum1 & 0xFFFF, sum1 >> 16

	for i := 0; i < len(data); i++ {
		s1 = (s1 + uint32(data[i])) % 65521
		s2 = (s2 + s1) % 65521
	}

	return (s2 << 16) | s1
}

func BlockChecksum(data []byte, offset int) uint32 {
	blockSize := BLOCK_LENGTH
	if offset+blockSize > len(data) {
		blockSize = len(data) - offset
	}
	if blockSize <= 0 {
		return 0
	}
	return WeakChecksum(data[offset : offset+blockSize])
}

func ToUint32LE(b []byte) uint32 {
	return binary.LittleEndian.Uint32(b)
}

func PutUint32LE(b []byte, v uint32) {
	binary.LittleEndian.PutUint32(b, v)
}
