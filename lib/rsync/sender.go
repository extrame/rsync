package rsync

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/gosync/gosync/lib/checksum"
	"golang.org/x/crypto/md4"
)

type Sender struct {
	reader       io.Reader
	writer       io.Writer
	mplex        *MultiplexedReader
	proto        int
	compatFlags  int32
	checksumSeed uint32
	blockSize    int
	checksummer  *checksum.Checksum
	lastFname    string // 上一个文件名，用于 SAME_NAME 优化

	// NDX 增量编码状态（对应 C 代码 read_ndx 中的静态变量）
	prevNdxPositive int32
	prevNdxNegative int32

	// 压缩相关
	compressLevel    int       // 0 表示不压缩；>0 表示 flate 压缩级别
	compressedWriter io.Writer // 压缩后的写入器，懒加载
}

func NewSender(r io.Reader, w io.Writer) *Sender {
	return &Sender{
		reader:          r,
		writer:          w,
		mplex:           NewMultiplexedReader(r),
		proto:           30,
		blockSize:       700,
		checksummer:     checksum.New(),
		prevNdxPositive: -1,
		prevNdxNegative: 1,
	}
}

func (s *Sender) Protocol() int { return s.proto }
func (s *Sender) CompatFlags() int32 { return s.compatFlags }
func (s *Sender) ChecksumSeed() uint32 { return s.checksumSeed }

// SetCompressLevel 设置压缩级别
// level=0 表示不压缩（默认）
// level=1..9 表示 flate 压缩级别
func (s *Sender) SetCompressLevel(level int) {
	s.compressLevel = level
}

const NDX_DONE = int32(-1)

// ReadNdx 从 server 读取一个 file-list 索引 (NDX)
// 完全对应 rsync 3.2.7 io.c:read_ndx (protocol >= 30)
// 使用增量编码：
//   0x00        → NDX_DONE
//   0x01-0xFD   → diff = b[0], num = diff + prev_positive (或 prev_negative)
//   0xFE        → 大 diff 编码（2 字节或 4 字节）
//   0xFF        → 负数前缀，后面跟 1 字节 diff
//
// 注意：协议 >= 30 时所有 server 输出都通过 multiplexed，需要从 mplex 读取
func (s *Sender) ReadNdx() (int32, error) {
	if s.proto < 30 {
		var b [4]byte
		if _, err := io.ReadFull(s.mplex, b[:]); err != nil {
			return 0, err
		}
		return int32(binary.LittleEndian.Uint32(b[:])), nil
	}

	var b [1]byte
	// 重要：generator 的输出虽然使用 buffered 模式，但由于 OUT_MULTIPLEXED 已设置，
	// 数据会自动添加 multiplexed header，需要从 mplex 读取
	if _, err := io.ReadFull(s.mplex, b[:]); err != nil {
		return 0, err
	}
	if b[0] == 0 {
		return NDX_DONE, nil
	}

	var prevPtr *int32
	if b[0] == 0xFF {
		if _, err := io.ReadFull(s.mplex, b[:]); err != nil {
			return 0, err
		}
		prevPtr = &s.prevNdxNegative
	} else {
		prevPtr = &s.prevNdxPositive
	}

	var num int32
	if b[0] == 0xFE {
		var b2 [2]byte
		if _, err := io.ReadFull(s.mplex, b2[:]); err != nil {
			return 0, err
		}
		if b2[0]&0x80 != 0 {
			// 4 字节编码
			var b4 [4]byte
			b4[3] = b2[0] & 0x7F
			b4[0] = b2[1]
			if _, err := io.ReadFull(s.mplex, b4[1:3]); err != nil {
				return 0, err
			}
			num = int32(binary.LittleEndian.Uint32(b4[:]))
		} else {
			// 2 字节编码
			num = int32((uint32(b2[0])<<8)+uint32(b2[1])) + *prevPtr
		}
	} else {
		num = int32(b[0]) + *prevPtr
	}

	*prevPtr = num
	if prevPtr == &s.prevNdxNegative {
		num = -num
	}
	return num, nil
}

func (s *Sender) Handshake() error {
	proto := make([]byte, 4)
	binary.LittleEndian.PutUint32(proto, uint32(s.proto))
	_, err := s.writer.Write(proto)
	if err != nil {
		return fmt.Errorf("send protocol: %w", err)
	}
	// bufio.Writer 必须 flush，否则数据卡在缓冲区，server 永远读不到
	if bw, ok := s.writer.(*bufio.Writer); ok {
		if err := bw.Flush(); err != nil {
			return fmt.Errorf("flush protocol: %w", err)
		}
	}

	protoResp := make([]byte, 4)
	_, err = io.ReadFull(s.reader, protoResp)
	if err != nil {
		return fmt.Errorf("read protocol: %w", err)
	}
	remoteProto := binary.LittleEndian.Uint32(protoResp)
	s.proto = int(remoteProto)

	s.compatFlags, err = ReadVarintRaw(s.reader)
	if err != nil {
		return fmt.Errorf("read compat_flags: %w", err)
	}

	seedBuf := make([]byte, 4)
	_, err = io.ReadFull(s.reader, seedBuf)
	if err != nil {
		return fmt.Errorf("read checksum_seed: %w", err)
	}
	s.checksumSeed = binary.LittleEndian.Uint32(seedBuf)

	return nil
}

func (s *Sender) SendFilterRules() error {
	// 重要：server receiver 只有在特定条件下才会读取 filter list：
	//   receiver_wants_list = prune_empty_dirs || (delete_mode && ...)
	// 当没有 --delete 或 --prune-empty-dirs 时，server receiver 不会读取 filter list。
	// 因此我们不应该发送任何数据（连 4 字节的 0 都不发送）。
	// 参考 exclude.c:1676-1687 和 main.c:1210
	// 
	// 当前实现不支持 --delete 和 --prune-empty-dirs，所以跳过 filter list 发送。
	return nil
}

func (s *Sender) ReadFilterRules() error {
	// 读取 receiver 发送的 filter list，当前忽略内容
	// receiver 发送的 filter list 以 0 字节结束
	for {
		b, err := s.mplex.ReadByte()
		if err != nil {
			return err
		}
		if b == 0 {
			break
		}
	}
	return nil
}

type BlockMetadata struct {
	Count       int32
	BlockLength int32
	S2Length    int32
	Remainder   int32
	WeakSums    []uint32
	StrongSums  [][]byte
}

func (s *Sender) ReadBlockMetadata() (*BlockMetadata, error) {
	// write_sum_head 在 io.c:2084 中使用 write_int 写每个字段，
	// protocol >= 30 时 write_int 使用 varint 编码。
	// read_sum_head (io.c:2037) 无条件读取所有 4 个字段，即使 count=0。
	count, err := s.readBlockHeaderField()
	if err != nil {
		return nil, fmt.Errorf("read count: %w", err)
	}

	blength, err := s.readBlockHeaderField()
	if err != nil {
		return nil, fmt.Errorf("read blength: %w", err)
	}

	s2length, err := s.readBlockHeaderField()
	if err != nil {
		return nil, fmt.Errorf("read s2length: %w", err)
	}

	remainder, err := s.readBlockHeaderField()
	if err != nil {
		return nil, fmt.Errorf("read remainder: %w", err)
	}

	if count <= 0 {
		// count <= 0 意味着 server 没有发送 block checksum
		// (例如文件不存在或 whole_file 模式)。
		return &BlockMetadata{
			Count:       count,
			BlockLength: blength,
			S2Length:    s2length,
			Remainder:   remainder,
		}, nil
	}

	s2len := int(s2length)
	meta := &BlockMetadata{
		Count:       count,
		BlockLength: blength,
		S2Length:    s2length,
		Remainder:   remainder,
		WeakSums:    make([]uint32, count),
		StrongSums:  make([][]byte, count),
	}

	for i := 0; i < int(count); i++ {
		weak, err := s.readBlockHeaderField()
		if err != nil {
			return nil, fmt.Errorf("read weak checksum %d: %w", i, err)
		}
		meta.WeakSums[i] = uint32(weak)

		strong := make([]byte, s2len)
		_, err = io.ReadFull(s.mplex, strong)
		if err != nil {
			return nil, fmt.Errorf("read strong checksum %d: %w", i, err)
		}
		meta.StrongSums[i] = strong
	}

	return meta, nil
}

// readBlockHeaderField 读取 server 在 write_sum_head 中写入的 int
// 参考 io.c:2084 write_sum_head
// 注意：在 protocol >= 30 时，write_int 使用 write_varint 编码
// 所以需要用 ReadVarint 而不是固定 4 字节读取
func (s *Sender) readBlockHeaderField() (int32, error) {
	val, err := s.mplex.ReadVarint()
	if err != nil {
		return 0, err
	}
	return val, nil
}

type Token struct {
	Type     int
	Data     []byte
	BlockIdx int
}

func (s *Sender) SendTokens(meta *BlockMetadata, localData []byte) error {
	if meta.Count <= 0 {
		// server 没有发送 block checksum，整个文件作为 literal 发送
		// 参考 token.c:simple_send_token 与 match.c:match_sums (count=0 分支)
		// 格式：每块 write_int(size) + data，最后 write_int(0)
		// 注意：token 不是 multiplexed，是 raw 数据
		if err := s.writeSumTokensAllLiteral(localData); err != nil {
			return err
		}
		return nil
	}

	blockSize := int(meta.BlockLength)
	var literalBuffer []byte

	weakSumMap := make(map[uint32][]int)
	for i, weak := range meta.WeakSums {
		weakSumMap[weak] = append(weakSumMap[weak], i)
	}

	offset := 0
	dataLen := len(localData)

	for offset < dataLen {
		blockData := localData[offset:]
		if len(blockData) > blockSize {
			blockData = blockData[:blockSize]
		}

		weak := s.checksummer.WeakChecksum(blockData)
		strong := s.checksummer.MD4Sum(blockData)

		found := false
		if indices, ok := weakSumMap[weak]; ok {
			for _, idx := range indices {
				if bytes.Equal(strong[:], meta.StrongSums[idx]) {
					if len(literalBuffer) > 0 {
						if err := s.SendToken(len(literalBuffer), literalBuffer, 0); err != nil {
							return err
						}
						literalBuffer = nil
					}
					if err := s.SendToken(-(idx + 1), nil, idx); err != nil {
						return err
					}
					found = true
					break
				}
			}
		}

		if !found {
			literalBuffer = append(literalBuffer, blockData...)
		}

		offset += blockSize
	}

	if len(literalBuffer) > 0 {
		if err := s.SendToken(len(literalBuffer), literalBuffer, 0); err != nil {
			return err
		}
	}

	return s.SendToken(0, nil, 0)
}

// writeSumTokensAllLiteral 将整个文件作为 literal 块写入
// 对应 token.c:simple_send_token 的 whole-file 分支
//
// 重要：simple_send_token 使用 write_int（固定 4 字节 LE int），
// 不是 write_varint！这是 token 流和 file list 流的关键区别。
// write_int 在所有 protocol 版本中都是固定 4 字节 SIVAL 格式。
func (s *Sender) writeSumTokensAllLiteral(data []byte) error {
	// 初始化校验和计算（sum_init for CSUM_MD4_BUSTED）
	// rsync 用 seed 初始化 MD4，然后更新文件数据
	seedBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(seedBuf, s.checksumSeed)
	md4Hash := md4.New()
	md4Hash.Write(seedBuf) // sum_init: 用 seed 初始化

	const CHUNK_SIZE = 65536
	pos := 0
	for pos < len(data) {
		n := CHUNK_SIZE
		if pos+n > len(data) {
			n = len(data) - pos
		}
		// write_int(f, n1) — 固定 4 字节 LE int
		hdr := make([]byte, 4)
		binary.LittleEndian.PutUint32(hdr, uint32(n))
		hdrAndData := make([]byte, 4+n)
		copy(hdrAndData, hdr)
		copy(hdrAndData[4:], data[pos:pos+n])
		if _, err := s.writeRaw(hdrAndData); err != nil {
			return err
		}
		// sum_update: 更新校验和
		md4Hash.Write(data[pos : pos+n])
		pos += n
	}
	// end marker: write_int(f, 0) — 固定 4 字节 LE 0x00000000
	// 对应 simple_send_token 中 token=-1 时 -(token+1)=0
	endMarker := make([]byte, 4)
	if _, err := s.writeRaw(endMarker); err != nil {
		return err
	}
	// match_sums 最后还会写 sender_file_sum (xfer_sum_len bytes = 16 for MD4)
	// sum_end: 完成校验和计算
	fileSum := md4Hash.Sum(nil)
	if _, err := s.writeRaw(fileSum); err != nil {
		return err
	}
	return nil
}

// SendToken 发送单个 token（literal 数据或块匹配）
// 对应 token.c:simple_send_token
// 重要：token 流使用 write_int（固定 4 字节 LE int），不是 varint
func (s *Sender) SendToken(token int, data []byte, blockIdx int) error {
	// token=0 是结束标记：write_int(f, 0) = 4 字节 LE 0x00000000
	if token == 0 {
		endMarker := make([]byte, 4)
		_, err := s.writeRaw(endMarker)
		return err
	}

	var buf []byte

	if token > 0 {
		// literal token: write_int(f, n) + data
		encodedToken := make([]byte, 4)
		binary.LittleEndian.PutUint32(encodedToken, uint32(token))
		buf = append(buf, encodedToken...)
		if data != nil {
			buf = append(buf, data...)
		}
	} else {
		// match token: write_int(f, -(token+1))
		// 对应 simple_send_token: write_int(f, -(token+1))
		encodedVal := int32(-(token + 1))
		encodedToken := make([]byte, 4)
		binary.LittleEndian.PutUint32(encodedToken, uint32(encodedVal))
		buf = append(buf, encodedToken...)
	}

	_, err := s.writeRaw(buf)
	return err
}

// Flush 将缓冲区中的数据发送到底层 writer
func (s *Sender) Flush() error {
	if bw, ok := s.writer.(*bufio.Writer); ok {
		return bw.Flush()
	}
	return nil
}

// writeRaw 把一段字节通过压缩流（若启用）或 multiplexed 发出
// 压缩流一旦建立，所有写操作都进入压缩路径
func (s *Sender) writeRaw(data []byte) (int, error) {
	if s.compressLevel > 0 {
		if s.compressedWriter == nil {
			cw, err := NewCompressedWriter(s.writer, s.compressLevel)
			if err != nil {
				return 0, err
			}
			s.compressedWriter = cw
		}
		return s.compressedWriter.Write(data)
	}
	return WriteMultiplexed(s.writer, data)
}

// FinishCompression 关闭压缩流，把最后的同步标记发送给 receiver
// 在所有文件 token 发送完后调用
func (s *Sender) FinishCompression() error {
	if s.compressedWriter == nil {
		return nil
	}
	cw, ok := s.compressedWriter.(*CompressedWriter)
	if !ok {
		return nil
	}
	return cw.Close()
}

// WaitCompression 等待 receiver 发送的压缩启用通知
// 协议：receiver 发送一帧 multiplexed MSG_DATA，载荷为 4 字节压缩级别
// sender 在 file list 写完后、token 阶段开始前调用
func (s *Sender) WaitCompression() error {
	if s.compatFlags&CF_COMPRESS_LEVEL == 0 {
		return nil
	}

	// 读 4 字节 tag
	tagBuf := make([]byte, 4)
	if _, err := io.ReadFull(s.mplex, tagBuf); err != nil {
		return fmt.Errorf("read compression tag: %w", err)
	}
	tag := binary.LittleEndian.Uint32(tagBuf)
	msgType := int(tag>>24) - MPLEX_BASE
	length := int(tag & 0xFFFFFF)

	if msgType != MSG_DATA || length != 4 {
		// 不是压缩通知消息，可能是其他数据 - 当前未压缩继续
		return nil
	}
	levelBuf := make([]byte, 4)
	if _, err := io.ReadFull(s.mplex, levelBuf); err != nil {
		return fmt.Errorf("read compression level: %w", err)
	}
	level := int(levelBuf[0])
	if level > 0 {
		s.compressLevel = level
	}
	return nil
}

// encodeInt32 使用 rsync varint 编码（protocol >= 30 的 write_int 格式）
func (s *Sender) encodeInt32(v int32) []byte {
	return EncodeVarint(v)
}

type FileToSend struct {
	Name     string
	Size     int64
	Mode     uint32
	ModTime  int64
	Data     []byte
}

func (s *Sender) SendFileList(files []FileToSend) error {
	for _, file := range files {
		if err := s.sendOneFileEntry(file); err != nil {
			return err
		}
	}

	// 终止 file list — 参考 flist.c:write_end_of_flist (line 2112)
	// 协议 >= 30 且 compatFlags 含 CF_VARINT_FLIST_FLAGS: varint 0 + varint io_error
	// 否则（byte flag 模式）：单字节 0（io_error=0 时）
	// 老协议 (< 30) 的 raw 4-byte io_error 已被废弃，不再支持
	xferFlagsAsVarint := s.compatFlags&CF_VARINT_FLIST_FLAGS != 0

	if xferFlagsAsVarint {
		// varint 模式：flags=0 + io_error=0
		flagsEnd := EncodeVarint(0)
		ioError := EncodeVarint(0)
		end := append(flagsEnd, ioError...)
		if _, err := WriteMultiplexed(s.writer, end); err != nil {
			return err
		}
	} else {
		// byte 模式：只发一个 0 字节即可
		if _, err := WriteMultiplexed(s.writer, []byte{0}); err != nil {
			return err
		}
	}

	// 确保所有 file list 数据都发送到 server，否则 server 会阻塞在 recv_file_list
	if bw, ok := s.writer.(*bufio.Writer); ok {
		if err := bw.Flush(); err != nil {
			return fmt.Errorf("flush file list: %w", err)
		}
	}

	return nil
}

// sendOneFileEntry 发送单个文件条目
// 完全对应 flist.c:send_file_entry (line 392)
//
// 重要：C 代码约定 xflags 不能为 0，否则会被误认为文件列表结束。
// 因此如果原本计算出的 xflags == 0，会通过 XMIT_TOP_DIR 或 XMIT_EXTENDED_FLAGS
// 添加一个无害的 bit 来避免歧义。
func (s *Sender) sendOneFileEntry(file FileToSend) error {
	var buf bytes.Buffer

	xflags := uint16(0)
	lastName := s.lastFname
	nameLen := len(file.Name)

	// 计算 l1: 与上一个文件名共享的前缀长度 (上限 255)
	l1 := 0
	for l1 < len(lastName) && l1 < nameLen && l1 < 255 && lastName[l1] == file.Name[l1] {
		l1++
	}
	l2 := nameLen - l1

	if l1 > 0 {
		xflags |= XMIT_SAME_NAME
	}
	if l2 > 255 {
		xflags |= XMIT_LONG_NAME
	}

	// 保证 xflags != 0（避免被识别为列表结束标记）
	// 参考 C 代码 flist.c:561-575：
	//   if (!xflags && !S_ISDIR(mode))
	//       xflags |= XMIT_TOP_DIR;
	//   if ((xflags & 0xFF00) || !xflags) {
	//       xflags |= XMIT_EXTENDED_FLAGS;
	//       write_shortint(f, xflags);
	//   } else
	//       write_byte(f, xflags);
	// 对于 protocol >= 30 的普通文件，xflags==0 时添加 XMIT_TOP_DIR(=0x01)
	// 而非 XMIT_EXTENDED_FLAGS，因为后者会触发 reader 读第二个字节

	// 重要：XMIT_SAME_* 标志表示当前文件与前一个文件属性相同
	// 对于第一个文件，不应该设置这些标志
	// 当前实现会发送所有属性（mtime, mode 等），所以不设置 SAME_* 标志

	// 如果没有 SAME_NAME 标志且 xflags 低字节为 0，添加 XMIT_TOP_DIR
	if (xflags & 0xFF) == 0 {
		xflags |= XMIT_TOP_DIR
	}

	// 写入 xflags
	// 重要：只有当 flags & 0xFF00 != 0 时才需要发送 2 字节
	// 否则只发送 1 字节，并且如果 flags 低字节为 0，需要设置 XMIT_EXTENDED_FLAGS
	if (xflags & 0xFF00) != 0 {
		// 需要 2 字节写入 extended flags
		binary.Write(&buf, binary.LittleEndian, uint16(xflags))
	} else if (xflags & 0xFF) == 0 {
		// flags 低字节为 0，需要设置 XMIT_EXTENDED_FLAGS 并写入 2 字节
		xflags |= XMIT_EXTENDED_FLAGS
		binary.Write(&buf, binary.LittleEndian, uint16(xflags))
	} else {
		// 只写入 1 字节
		buf.WriteByte(byte(xflags))
	}

	// 写入 l1 (如果 XMIT_SAME_NAME)
	if xflags&XMIT_SAME_NAME != 0 {
		buf.WriteByte(byte(l1))
	}

	// 写入 l2 (varint30 如果 XMIT_LONG_NAME，否则单字节)
	if xflags&XMIT_LONG_NAME != 0 {
		l2enc := EncodeVarint(int32(l2))
		buf.Write(l2enc)
	} else {
		buf.WriteByte(byte(l2))
	}

	// 写入文件名（l2 字节）
	buf.WriteString(file.Name[l1:])

	// 写入 size (varlong30, min_bytes=3) - 总是发送
	sizeBuf := EncodeVarlong(file.Size, 3)
	buf.Write(sizeBuf)

	// 写入 mtime (varlong, min_bytes=4) - protocol >= 30
	// 参考 flist.c:592-597
	mtimeBuf := EncodeVarlong(file.ModTime, 4)
	buf.Write(mtimeBuf)

	// 写入 mode (4 字节小端序 uint32)
	// 参考 flist.c:605-606
	modeBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(modeBuf, file.Mode)
	buf.Write(modeBuf)

	// 更新 lastname 供下一个条目使用（与 C 一致）
	s.lastFname = file.Name

	data := buf.Bytes()
	_, err := WriteMultiplexed(s.writer, data)
	return err
}

func CollectFilesToSend(srcDir string) ([]FileToSend, error) {
	var files []FileToSend

	err := filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		relPath, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}

		if relPath == "." {
			return nil
		}

		mode := FileModeToUnixMode(info.Mode())

		var data []byte
		if info.Mode().IsRegular() {
			data, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		}

		files = append(files, FileToSend{
			Name:    relPath,
			Size:    info.Size(),
			Mode:    mode,
			ModTime: info.ModTime().Unix(),
			Data:    data,
		})

		return nil
	})

	return files, err
}

func (s *Sender) SendFiles(srcDir string) error {
	files, err := CollectFilesToSend(srcDir)
	if err != nil {
		return fmt.Errorf("collect files: %w", err)
	}

	if err := s.SendFileList(files); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}

	for _, file := range files {
		if len(file.Data) == 0 {
			continue
		}

		meta, err := s.ReadBlockMetadata()
		if err != nil {
			return fmt.Errorf("read block metadata for %s: %w", file.Name, err)
		}

		if err := s.SendTokens(meta, file.Data); err != nil {
			return fmt.Errorf("send tokens for %s: %w", file.Name, err)
		}
	}

	return nil
}

func (s *Sender) SendFile(filePath string) error {
	info, err := os.Stat(filePath)
	if err != nil {
		return fmt.Errorf("stat file: %w", err)
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("read file: %w", err)
	}

	file := FileToSend{
		Name:    filepath.Base(filePath),
		Size:    info.Size(),
		Mode:    FileModeToUnixMode(info.Mode()),
		ModTime: info.ModTime().Unix(),
		Data:    data,
	}

	if err := s.SendFileList([]FileToSend{file}); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}

	meta, err := s.ReadBlockMetadata()
	if err != nil {
		return fmt.Errorf("read block metadata: %w", err)
	}

	return s.SendTokens(meta, data)
}
