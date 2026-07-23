package rsync

import (
	"encoding/binary"
	"fmt"
	"io"
)

// Multiplexed 协议常量
const (
	MPLEX_BASE = 7
	MSG_DATA   = 0
	MSG_INFO   = 1
	MSG_ERROR  = 2
	MSG_LOG    = 3
)

// XMIT flags — file list entry 传输标志
// 参考 rsync.h:47-65
const (
	XMIT_TOP_DIR          = 0x0001
	XMIT_SAME_MODE        = 0x0002
	XMIT_EXTENDED_FLAGS   = 0x0004
	XMIT_SAME_UID         = 0x0008
	XMIT_SAME_GID         = 0x0010
	XMIT_SAME_NAME        = 0x0020
	XMIT_LONG_NAME        = 0x0040
	XMIT_SAME_TIME        = 0x0080
	XMIT_SAME_RDEV_MAJOR  = 0x0100
	XMIT_HLINKED          = 0x0200
	XMIT_USER_NAME_FOLLOWS = 0x0400
	XMIT_GROUP_NAME_FOLLOWS = 0x0800
	XMIT_NO_CONTENT_DIR   = 0x1000
	XMIT_HLINK_FIRST      = 0x2000
	XMIT_IO_ERROR_ENDLIST = 0x2000
	XMIT_MOD_NSEC         = 0x4000
	XMIT_SAME_ATIME       = 0x8000
)

// Compat flags — 协议兼容性标志
const (
	CF_INC_RECURSE        = 0x01
	CF_SYMLINK_TIMES      = 0x02
	CF_SYMLINK_ICONV      = 0x04
	CF_XATTRS_NEED_SORT   = 0x08
	CF_ICONV              = 0x10
	CF_COMPRESS_LEVEL     = 0x20
	CF_VARINT_FLIST_FLAGS = 0x80
)

// MultiplexedReader 实现了 rsync 的 multiplexed 输入流解析
// 它自动处理 multiplexed header，只返回 MSG_DATA 类型的数据
// 非 MSG_DATA 消息会被记录并跳过
type MultiplexedReader struct {
	src     io.Reader // 底层数据源
	buf     []byte    // 当前消息的剩余数据
	bufPos  int       // buf 中的读取位置
	rawLog  []byte    // 原始字节记录（如果启用）
	logging bool      // 是否记录原始字节
}

// NewMultiplexedReader 创建一个 multiplexed 输入流解析器
func NewMultiplexedReader(src io.Reader) *MultiplexedReader {
	return &MultiplexedReader{
		src:     src,
		buf:     nil,
		bufPos:  0,
		logging: false,
	}
}

// EnableRawLog 启用原始字节记录
func (m *MultiplexedReader) EnableRawLog() {
	m.logging = true
	m.rawLog = make([]byte, 0)
}

// GetRawLog 获取记录的原始字节
func (m *MultiplexedReader) GetRawLog() []byte {
	return m.rawLog
}

// BufRemaining 返回缓冲区中剩余未读字节数
func (m *MultiplexedReader) BufRemaining() int {
	if m.buf == nil || m.bufPos >= len(m.buf) {
		return 0
	}
	return len(m.buf) - m.bufPos
}

// Read 实现 io.Reader 接口
// 自动处理 multiplexed header，只返回 MSG_DATA 类型的数据
func (m *MultiplexedReader) Read(p []byte) (int, error) {
	totalRead := 0
	for totalRead < len(p) {
		// 如果缓冲区中还有数据，先从中读取
		if m.buf != nil && m.bufPos < len(m.buf) {
			n := copy(p[totalRead:], m.buf[m.bufPos:])
			m.bufPos += n
			totalRead += n
			if m.bufPos >= len(m.buf) {
				m.buf = nil
				m.bufPos = 0
			}
			continue
		}

		// 读取下一个 multiplexed tag (4 bytes)
		tagBuf := make([]byte, 4)
		_, err := io.ReadFull(m.src, tagBuf)
		if err != nil {
			return totalRead, err
		}

		tag := binary.LittleEndian.Uint32(tagBuf)
		msgBytes := int(tag & 0xFFFFFF)
		tagType := int(tag>>24) - MPLEX_BASE

		if m.logging {
			m.rawLog = append(m.rawLog, tagBuf...)
		}

		if tagType == MSG_DATA {
			// MSG_DATA — 这是我们需要的数据
			if msgBytes == 0 {
				continue
			}
			// 先将整个 MSG_DATA 读入缓冲区，再按需复制到 p
			rawMsg := make([]byte, msgBytes)
			_, err = io.ReadFull(m.src, rawMsg)
			if err != nil {
				return totalRead, err
			}
			if m.logging {
				m.rawLog = append(m.rawLog, rawMsg...)
			}

			// 将 rawMsg 存入缓冲区（追加到现有缓冲区后面）
			if m.buf != nil && m.bufPos < len(m.buf) {
				remaining := m.buf[m.bufPos:]
				m.buf = make([]byte, len(remaining)+msgBytes&0xFFFFFF)
				copy(m.buf, remaining)
				copy(m.buf[len(remaining):], rawMsg)
				m.bufPos = 0
			} else {
				m.buf = rawMsg
				m.bufPos = 0
			}

			// 从缓冲区复制到 p
			n := copy(p[totalRead:], m.buf[m.bufPos:])
			m.bufPos += n
			totalRead += n
			// 如果已经满足了读取请求，直接返回
			if totalRead >= len(p) {
				return totalRead, nil
			}
			// 如果缓冲区已空，清空缓冲区引用
			if m.bufPos >= len(m.buf) {
				m.buf = nil
				m.bufPos = 0
			}
			continue
		} else {
			// 非 MSG_DATA 消息（如 MSG_INFO, MSG_ERROR, MSG_LOG）
			if msgBytes > 0 {
				msgData := make([]byte, msgBytes)
				_, err = io.ReadFull(m.src, msgData)
				if err != nil {
					return totalRead, err
				}
				if m.logging {
					m.rawLog = append(m.rawLog, msgData...)
				}
			}
		}
	}

	return totalRead, nil
}

// ReadByte 读取一个字节
func (m *MultiplexedReader) ReadByte() (byte, error) {
	buf := make([]byte, 1)
	_, err := m.Read(buf)
	return buf[0], err
}

// ReadInt 读取 4 字节小端序整数
func (m *MultiplexedReader) ReadInt() (uint32, error) {
	buf := make([]byte, 4)
	_, err := io.ReadFull(m, buf)
	return binary.LittleEndian.Uint32(buf), err
}

// intByteExtra 查找表，与 io.c:int_byte_extra 完全一致
// 字节值 ch → extra = intByteExtra[ch/4]
// ch 0x00-0x7F → extra=0 (1字节)
// ch 0x80-0xBF → extra=1 (2字节)
// ch 0xC0-0xDF → extra=2 (3字节)
// ch 0xE0-0xEF → extra=3 (4字节)
// ch 0xF0-0xF7 → extra=4 (5字节)
// ch 0xF8-0xFB → extra=5 (6字节)
// ch 0xFC-0xFD → extra=6 (7字节)
var intByteExtra = [64]int8{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // (00 - 3F)/4
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // (40 - 7F)/4
	1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, // (80 - BF)/4
	2, 2, 2, 2, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 5, 6, // (C0 - FF)/4
}

// ReadVarint 读取 rsync varint 编码
// 参考 io.c:read_varint (line 1827)
// 编码方式基于 int_byte_extra 查找表，不是简单的7位varint
func (m *MultiplexedReader) ReadVarint() (int32, error) {
	ch, err := m.ReadByte()
	if err != nil {
		return 0, err
	}
	extra := int(intByteExtra[ch/4])
	if extra >= 5 {
		return 0, fmt.Errorf("read_varint: overflow, ch=0x%02X extra=%d", ch, extra)
	}
	// u.b 是 5 字节的小端序缓冲区
	var b [5]byte
	if extra > 0 {
		// 读取 extra 字节到 b[0..extra-1]
		for i := 0; i < extra; i++ {
			b[i], err = m.ReadByte()
			if err != nil {
				return 0, err
			}
		}
		bit := byte(1) << uint(8-extra)
		b[extra] = ch & (bit - 1)
	} else {
		b[0] = ch
	}
	// 小端序 int32
	val := int32(b[0]) | int32(b[1])<<8 | int32(b[2])<<16 | int32(b[3])<<24
	return val, nil
}

// ReadVarlong30 读取 rsync varlong30 编码
// 在 protocol_version >= 30 时，等价于 ReadVarlong(3)
// 参考 io.h:read_varlong30
func (m *MultiplexedReader) ReadVarlong30() (int64, error) {
	return m.ReadVarlong(3)
}

// ReadVarint30 读取 rsync varint30 编码
// 在 protocol_version >= 30 时，等价于 ReadVarint
// 参考 io.h:read_varint30
func (m *MultiplexedReader) ReadVarint30() (int32, error) {
	return m.ReadVarint()
}

// ReadVarlong 读取 rsync varlong 编码
// 参考 io.c:read_varlong (line 1859)
// 编码方式基于 int_byte_extra 查找表，minBytes 指定最少读取字节数
func (m *MultiplexedReader) ReadVarlong(minBytes int) (int64, error) {
	// 先读取 minBytes 字节到 b2
	b2 := make([]byte, minBytes)
	_, err := io.ReadFull(m, b2)
	if err != nil {
		return 0, err
	}

	// u.b 是 9 字节的小端序缓冲区
	var u [9]byte

	// memcpy(u.b, b2+1, min_bytes-1)
	copy(u[:], b2[1:minBytes])

	// extra = int_byte_extra[b2[0] / 4]
	extra := int(intByteExtra[b2[0]/4])

	if extra > 0 {
		bit := byte(1) << uint(8-extra)
		// read_buf(f, u.b + min_bytes - 1, extra)
		extraBuf := make([]byte, extra)
		_, err = io.ReadFull(m, extraBuf)
		if err != nil {
			return 0, err
		}
		copy(u[minBytes-1:], extraBuf)
		// u.b[min_bytes + extra - 1] = b2[0] & (bit-1)
		u[minBytes+extra-1] = b2[0] & (bit - 1)
	} else {
		// u.b[min_bytes + extra - 1] = b2[0]
		u[minBytes-1] = b2[0]
	}

	// 小端序 int64
	val := int64(u[0]) | int64(u[1])<<8 | int64(u[2])<<16 | int64(u[3])<<24 |
		int64(u[4])<<32 | int64(u[5])<<40 | int64(u[6])<<48 | int64(u[7])<<56
	return val, nil
}

// WriteMultiplexed 用 multiplexed 格式发送数据
// tag = (length & 0xFFFFFF) | ((MPLEX_BASE + MSG_DATA) << 24)
func WriteMultiplexed(w io.Writer, data []byte) (int, error) {
	tag := uint32(len(data)&0xFFFFFF) | uint32((MPLEX_BASE+MSG_DATA)<<24)
	tagBytes := make([]byte, 4)
	binary.LittleEndian.PutUint32(tagBytes, tag)

	n1, err := w.Write(tagBytes)
	if err != nil {
		return n1, err
	}

	if len(data) > 0 {
		n2, err := w.Write(data)
		return n1 + n2, err
	}

	return n1, nil
}

// WriteVarintRaw 直接向 io.Writer 写入 varint（不经过 MultiplexedWriter）
func WriteVarintRaw(w io.Writer, v int32) error {
	_, err := w.Write(EncodeVarint(v))
	return err
}

// ReadVarintRaw 直接从 io.Reader 读取 varint（不经过 MultiplexedReader）
// 使用与 read_varint 相同的 int_byte_extra 查找表编码
func ReadVarintRaw(r io.Reader) (int32, error) {
	b1 := make([]byte, 1)
	_, err := io.ReadFull(r, b1)
	if err != nil {
		return 0, err
	}
	ch := b1[0]
	extra := int(intByteExtra[ch/4])
	var b [5]byte
	if extra > 0 {
		for i := 0; i < extra; i++ {
			_, err = io.ReadFull(r, b[i:i+1])
			if err != nil {
				return 0, err
			}
		}
		bit := byte(1) << uint(8-extra)
		b[extra] = ch & (bit - 1)
	} else {
		b[0] = ch
	}
	val := int32(b[0]) | int32(b[1])<<8 | int32(b[2])<<16 | int32(b[3])<<24
	return val, nil
}
