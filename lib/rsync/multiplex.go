package rsync

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
)

// Multiplexed 协议常量。数值必须对齐 C 端 enum msgcode（rsync.h:286-302），
// tagType = (tag >> 24) - MPLEX_BASE，所以这里就是 msgcode 值。
const (
	MPLEX_BASE = 7
	MSG_DATA   = 0
	// 远端日志消息（经 mplex 传输，rwrite 到 stderr/stdout）。
	// 注意枚举值来自 C rsync.h:286-302，早期版本这里曾把 INFO/ERROR/LOG
	// 误写成 1/2/3（实际是 ERROR_XFER/INFO/ERROR），但这些常量此前未参与
	// 任何判断，故修正不影响既有行为。
	MSG_ERROR_XFER = 1 // FERROR_XFER：文件传输错误（权限、mkstemp 等）
	MSG_INFO       = 2 // FINFO：进度/信息输出
	MSG_ERROR      = 3 // FERROR：常规远程错误
	MSG_WARNING    = 4 // FWARNING：远程警告
	MSG_LOG        = 6 // FLOG：日志
	// MSG_ERROR_EXIT 是 protocol>=31 的会话终止信号（rsync.h 中值 86）。
	// 收到方需回一个空 MSG_ERROR_EXIT 后再退出（io.c:1666-1700），
	// 否则对端会一直阻塞等待确认。
	MSG_ERROR_EXIT = 86
)

// debugEnabled 由环境变量 GOSYNC_DEBUG 控制，调试输出默认关闭
var debugEnabled = os.Getenv("GOSYNC_DEBUG") != ""

// debugf 仅在 GOSYNC_DEBUG 非空时输出调试信息到 stderr
func debugf(format string, args ...interface{}) {
	if debugEnabled {
		fmt.Fprintf(os.Stderr, format, args...)
	}
}

// XMIT flags — file list entry 传输标志
// 参考 rsync.h:47-65
const (
	XMIT_TOP_DIR            = 0x0001
	XMIT_SAME_MODE          = 0x0002
	XMIT_EXTENDED_FLAGS     = 0x0004
	XMIT_SAME_UID           = 0x0008
	XMIT_SAME_GID           = 0x0010
	XMIT_SAME_NAME          = 0x0020
	XMIT_LONG_NAME          = 0x0040
	XMIT_SAME_TIME          = 0x0080
	XMIT_SAME_RDEV_MAJOR    = 0x0100
	XMIT_HLINKED            = 0x0200
	XMIT_USER_NAME_FOLLOWS  = 0x0400
	XMIT_GROUP_NAME_FOLLOWS = 0x0800
	XMIT_NO_CONTENT_DIR     = 0x1000
	XMIT_HLINK_FIRST        = 0x1000
	XMIT_IO_ERROR_ENDLIST   = 0x1000
	XMIT_MOD_NSEC           = 0x2000
	XMIT_SAME_ATIME         = 0x4000
)

// Item flags — generator.itemize() 输出的 iflags 字段位定义
// 参考 rsync.h:237-252
const (
	ITEM_REPORT_ATIME       = 1 << 0
	ITEM_REPORT_CHANGE      = 1 << 1
	ITEM_REPORT_SIZE        = 1 << 2
	ITEM_REPORT_TIMEFAIL    = 1 << 2 // symlinks only
	ITEM_REPORT_TIME        = 1 << 3
	ITEM_REPORT_PERMS       = 1 << 4
	ITEM_REPORT_OWNER       = 1 << 5
	ITEM_REPORT_GROUP       = 1 << 6
	ITEM_REPORT_ACL         = 1 << 7
	ITEM_REPORT_XATTR       = 1 << 8
	ITEM_REPORT_CRTIME      = 1 << 10
	ITEM_BASIS_TYPE_FOLLOWS = 1 << 11
	ITEM_XNAME_FOLLOWS      = 1 << 12
	ITEM_IS_NEW             = 1 << 13
	ITEM_LOCAL_CHANGE       = 1 << 14
	ITEM_TRANSFER           = 1 << 15
)

// Compat flags — 协议兼容性标志
const (
	CF_INC_RECURSE        = 0x01
	CF_SYMLINK_TIMES      = 0x02
	CF_SYMLINK_ICONV      = 0x04
	CF_XATTRS_NEED_SORT   = 0x08
	CF_ICONV              = 0x10
	CF_CHKSUM_SEED_FIX    = 0x20 // 1<<5：proper_seed_order，块 strong sum 的 seed 前置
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
	// serverErrors 累积对端经 mplex 发来的错误文本（MSG_ERROR、
	// MSG_ERROR_XFER）。C rsync 的 got_xfer_error（→ exit 23）只在
	// rwrite(FERROR_XFER) 时置位；FERROR/MSG_ERROR 由各失败路径自行
	// exit_cleanup，也代表真实远端错误，故一并计入失败。gosync 此前
	// 只 debugf 打印后丢弃，导致服务端拒写时误报成功（RC=0）。
	// 传输完成后由调用方通过 ServerErrors() 检查并转成非零退出码。
	//
	// 注意 MSG_WARNING（FWARNING）不计入失败：C 端只把它写到 stderr，
	// 不影响退出码（如 "--link-dest arg does not exist" 这类无害告警）。
	// 警告文本仍会即时回显，但不进入本切片。
	serverErrors []string
	// onErrorExit 在收到 MSG_ERROR_EXIT 时调用（daemon server 用于回空帧，
	// 完成 io.c 的双向退出确认）。调用后 Read 统一返回 io.EOF。
	onErrorExit func()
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

// SetErrorExitHandler 注册 MSG_ERROR_EXIT 回调。回调在收到该帧后、
// Read 返回 io.EOF 之前调用；daemon server 在这里回一个空 MSG_ERROR_EXIT，
// 完成 C 端 io.c:1666 要求的双向退出确认。
func (m *MultiplexedReader) SetErrorExitHandler(f func()) { m.onErrorExit = f }

// ServerErrors 返回对端报告的**错误**文本（已去除末尾换行）。
// 对应 C rsync 经 mplex 发来的 MSG_ERROR / MSG_ERROR_XFER。
// MSG_WARNING 不在此列（它只回显，不影响退出码）。
func (m *MultiplexedReader) ServerErrors() []string {
	return m.serverErrors
}

// HasServerError 报告对端是否报告过错误。调用方应在传输收尾时检查此值，
// 有错则以非零码退出，避免静默失败（原版 rsync 此时 exit code 23）。
func (m *MultiplexedReader) HasServerError() bool {
	return len(m.serverErrors) > 0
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
		debugf("[DBG_MPLEX] tagBuf=%x len=%d type=%d\n", tagBuf, msgBytes, tagType)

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
			head := rawMsg
			if len(head) > 16 {
				head = head[:16]
			}
			debugf("[DBG_MPLEX_DATA] len=%d payload_head=%x\n", msgBytes, head)
			if m.logging {
				m.rawLog = append(m.rawLog, rawMsg...)
			}

			// 将 rawMsg 存入缓冲区（追加到现有缓冲区后面）
			if m.buf != nil && m.bufPos < len(m.buf) {
				remaining := m.buf[m.bufPos:]
				m.buf = make([]byte, len(remaining)+msgBytes)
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
			// 非 MSG_DATA 消息（远端日志）。C rsync 把这些按 logcode
			// rwrite 到 stderr（错误）或 stdout（信息），见 io.c:1640-1665。
			if msgBytes > 0 {
				msgData := make([]byte, msgBytes)
				_, err = io.ReadFull(m.src, msgData)
				if err != nil {
					return totalRead, err
				}
				if m.logging {
					m.rawLog = append(m.rawLog, msgData...)
				}
				debugf("[DBG_MPLEX] non-DATA type=%d payload=%s\n", tagType, string(msgData))

				// 所有远端日志（ERROR / ERROR_XFER / WARNING / INFO / LOG）
				// 都即时回显到 stderr，对齐 C rsync rwrite() 的行为，让
				// 用户看到远端发生了什么。但只有错误计入失败判定：
				//   - MSG_ERROR / MSG_ERROR_XFER：计入 serverErrors（→ 非零退出码）
				//   - MSG_WARNING：仅回显，不影响退出码（C 端 FWARNING 语义，
				//     如 "--link-dest arg does not exist" 这类无害告警）
				// 不在此处直接返回错误——消息可能在数据流中途到达，需先让
				// 收尾握手（stats/goodbye）正常完成，再由调用方统一检查。
				if tagType == MSG_ERROR || tagType == MSG_ERROR_XFER || tagType == MSG_WARNING {
					text := strings.TrimRight(string(msgData), "\r\n")
					if tagType == MSG_ERROR || tagType == MSG_ERROR_XFER {
						m.serverErrors = append(m.serverErrors, text)
					}
					fmt.Fprintln(os.Stderr, text)
				}
			}
			if tagType == MSG_ERROR_EXIT {
				// 对端发起退出（正常完成或出错）。按 io.c:1666-1700 语义，
				// 收到方要回一个空 MSG_ERROR_EXIT，随后本端也结束会话。
				debugf("[MPLEX] got MSG_ERROR_EXIT, replying empty & ending session\n")
				if m.onErrorExit != nil {
					m.onErrorExit()
				}
				return totalRead, io.EOF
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

// =========================================================================
// Fixed-width wire primitives (no multiplexed framing, no varint encoding)
// 通用 raw wire primitives，与 rsync C 库 io.c 中的 write_int/read_int/
// write_shortint/read_shortint 一一对应。注意：write_int/read_int 与 varint
// 是两套完全不同的编码；混淆二者会导致 sum_head 等字段被误解析。
// =========================================================================

// WriteFixedInt32 向 w 写入一个固定 4 字节小端序 int32（对应 rsync write_int）。
// 参考 io.c:write_int — 永远是 4 字节 LE，与 protocol 版本无关。
// 注意：write_int 是固定 4 字节，不是 varint。sum_head 等结构用此函数。
func WriteFixedInt32(w io.Writer, val int32) (int, error) {
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], uint32(val))
	return w.Write(buf[:])
}

// ReadFixedInt32 从 r 读取一个固定 4 字节小端序 int32（对应 rsync read_int）。
// 参考 io.c:read_int — 永远是 4 字节 LE。
func ReadFixedInt32(r io.Reader) (int32, error) {
	var buf [4]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return 0, err
	}
	return int32(binary.LittleEndian.Uint32(buf[:])), nil
}

// WriteShortInt 向 w 写入一个固定 2 字节小端序 uint16（对应 rsync write_shortint）。
// 参考 io.c:write_shortint — 主要用于 iflags（itemize 输出）。
func WriteShortInt(w io.Writer, val uint16) (int, error) {
	var buf [2]byte
	binary.LittleEndian.PutUint16(buf[:], val)
	return w.Write(buf[:])
}

// ReadShortInt 从 r 读取一个固定 2 字节小端序 uint16（对应 rsync read_shortint）。
// 参考 io.c:read_shortint — 主要用于 iflags（itemize 输出）。
func ReadShortInt(r io.Reader) (uint16, error) {
	var buf [2]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint16(buf[:]), nil
}

// WriteSumHead 写入 generator 的 sum_head（4 个固定 4 字节 LE int32）。
// 完全对应 rsync C 库 io.c:write_sum_head (line 2084)。
// 即使 count==0 也要写全部 4 个字段；read_sum_head 无条件读取所有 4 个字段。
// 重要：使用 write_int (固定 4 字节 LE)，不是 varint。
func WriteSumHead(w io.Writer, count, blength, s2length, remainder int32) (int, error) {
	var buf [16]byte
	binary.LittleEndian.PutUint32(buf[0:4], uint32(count))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(blength))
	binary.LittleEndian.PutUint32(buf[8:12], uint32(s2length))
	binary.LittleEndian.PutUint32(buf[12:16], uint32(remainder))
	return w.Write(buf[:])
}

// ReadSumHead 读取 generator 的 sum_head（4 个固定 4 字节 LE int32）。
// 完全对应 rsync C 库 io.c:read_sum_head (line 2037)。
// 即使 count==0 也要读全部 4 个字段。
// 重要：使用 read_int (固定 4 字节 LE)，不是 varint。
func ReadSumHead(r io.Reader) (count, blength, s2length, remainder int32, err error) {
	var buf [16]byte
	if _, err = io.ReadFull(r, buf[:]); err != nil {
		return
	}
	count = int32(binary.LittleEndian.Uint32(buf[0:4]))
	blength = int32(binary.LittleEndian.Uint32(buf[4:8]))
	s2length = int32(binary.LittleEndian.Uint32(buf[8:12]))
	remainder = int32(binary.LittleEndian.Uint32(buf[12:16]))
	return
}

// WriteNdx 编码 NDX（与 rsync C 库 io.c:write_ndx 一一对应）。
// 协议 >= 30 时使用增量字节编码（diff），否则 4 字节 LE int32。
// prevPositive/prevNegative 是 *int32 指向调用方维护的状态变量。
func WriteNdx(w io.Writer, ndx int32, prevPositive, prevNegative *int32, useIncremental bool) (int, error) {
	if !useIncremental {
		return WriteFixedInt32(w, ndx)
	}

	if ndx == NDX_DONE {
		return w.Write([]byte{0})
	}

	diff := int32(0)
	if ndx >= 0 {
		diff = ndx - *prevPositive
		*prevPositive = ndx
	} else {
		// 负 NDX：发送 0xFF 前缀
		if _, err := w.Write([]byte{0xFF}); err != nil {
			return 0, err
		}
		pos := -ndx
		diff = pos - *prevNegative
		*prevNegative = pos
	}

	// 1 字节 (diff 1..0xFD)
	if diff > 0 && diff < 0xFE {
		return w.Write([]byte{byte(diff)})
	}

	// 2 字节 (diff 在 0xFE..0x7FFF 区间)
	if diff >= 0 && diff <= 0x7FFF {
		var buf [3]byte
		buf[0] = 0xFE
		buf[1] = byte(diff >> 8)
		buf[2] = byte(diff)
		return w.Write(buf[:])
	}

	// 4 字节编码（diff < 0 或 diff > 0x7FFF）
	pos := ndx
	if pos < 0 {
		pos = -pos
	}
	// C 编码：
	//   b[0] = 0xFE
	//   b[1] = (pos >> 24) | 0x80
	//   b[2] = pos
	//   b[3] = pos >> 8
	// write_buf(f, b, 4)
	var buf [4]byte
	buf[0] = 0xFE
	buf[1] = byte(pos>>24) | 0x80
	buf[2] = byte(pos)
	buf[3] = byte(pos >> 8)
	return w.Write(buf[:])
}

// ReadNdx 读取 NDX（与 rsync C 库 io.c:read_ndx 一一对应）。
// prevPositive/prevNegative 是 *int32 指向调用方维护的状态变量。
func ReadNdx(r io.Reader, prevPositive, prevNegative *int32, useIncremental bool) (int32, error) {
	if !useIncremental {
		return ReadFixedInt32(r)
	}

	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	debugf("[DBG_NDX] byte=0x%02X\n", b[0])

	if b[0] == 0 {
		return NDX_DONE, nil
	}

	var prevPtr *int32
	if b[0] == 0xFF {
		// 负 NDX 前缀：再读 1 字节作为首字节
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		prevPtr = prevNegative
	} else {
		prevPtr = prevPositive
	}

	var num int32
	if b[0] == 0xFE {
		var b2 [2]byte
		if _, err := io.ReadFull(r, b2[:]); err != nil {
			return 0, err
		}
		if b2[0]&0x80 != 0 {
			// 4 字节编码
			var b4 [4]byte
			b4[3] = b2[0] & 0x7F
			b4[0] = b2[1]
			if _, err := io.ReadFull(r, b4[1:3]); err != nil {
				return 0, err
			}
			num = int32(binary.LittleEndian.Uint32(b4[:]))
		} else {
			num = int32((uint32(b2[0])<<8)+uint32(b2[1])) + *prevPtr
		}
	} else {
		num = int32(b[0]) + *prevPtr
	}

	*prevPtr = num
	if prevPtr == prevNegative {
		num = -num
	}
	return num, nil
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
// WriteMultiplexed 写入一个 multiplexed MSG_DATA 帧：[4 字节 LE tag][data]
//
// 关键：tag 和 data 必须合并成单次 Write 调用，避免底层 io.Writer
// （如 cgo bridge 的 RsyncServer.Write）两次独立 write 导致：
//  1. 部分写入（write 返回 n < len）时丢失字节——WriteMultiplexed 不重试
//  2. pipe 两次 write 之间被其他 writer 插入，造成字节流交错
//
// 合并后单次 Write 让 cgo 的 write() 一次性把 tag+data 写入 pipe，
// 保证 mplex 帧字节连续，server 端 mplex parser 不会错位。
func WriteMultiplexed(w io.Writer, data []byte) (int, error) {
	tag := uint32(len(data)&0xFFFFFF) | uint32((MPLEX_BASE+MSG_DATA)<<24)

	// 合并 tag + data 到单个 buffer，一次性 Write
	buf := make([]byte, 4+len(data))
	binary.LittleEndian.PutUint32(buf[:4], tag)
	copy(buf[4:], data)

	// 调试：打印实际写入的字节（前 32 字节）
	debugf("[MPLEX_WRITE] len(data)=%d cap(data)=%d len(buf)=%d tag=0x%08X\n",
		len(data), cap(data), len(buf), tag)
	if len(buf) <= 32 {
		debugf("[MPLEX_WRITE] buf=%x\n", buf)
	} else {
		debugf("[MPLEX_WRITE] head=%x...\n", buf[:32])
	}

	n, err := w.Write(buf)
	if err != nil {
		return n, err
	}
	if n != len(buf) {
		debugf("[MPLEX_WRITE] PARTIAL WRITE: wrote %d/%d bytes\n", n, len(buf))
	}
	return n, nil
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
