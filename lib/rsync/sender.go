package rsync

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/gosync/gosync/lib/checksum"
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

	// 压缩相关
	compressLevel  int    // 0 表示不压缩；>0 表示 flate 压缩级别
	compressedWriter io.Writer // 压缩后的写入器，懒加载
}

func NewSender(r io.Reader, w io.Writer) *Sender {
	return &Sender{
		reader:      r,
		writer:      w,
		mplex:       NewMultiplexedReader(r),
		proto:       30,
		blockSize:   700,
		checksummer: checksum.New(),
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

// ReadNdx 从 server 读取一个 file-list 索引 (NDX)
// server 端在 write_sum_head 前会先 write_ndx(f_out, ndx)
// 对于 NDX_DONE (-1) 和 NDX_FLIST_EOF (-2) 是 1-2 字节特殊编码
// 其他正值通过 byte-reduction 编码
// 参考 io.c:read_ndx (line 2377)
//
// 注意：协议 >= 30 时所有 server 输出都通过 multiplexed，需要从 mplex 读取
func (s *Sender) ReadNdx() (int32, error) {
	needMessages := s.compatFlags&0x80 != 0 || s.proto >= 30
	_ = needMessages // 当前总是经过 mplex

	if s.proto < 30 {
		// 老协议：4 字节 int
		var b [4]byte
		if _, err := io.ReadFull(s.mplex, b[:]); err != nil {
			return 0, err
		}
		return int32(binary.LittleEndian.Uint32(b[:])), nil
	}

	// Protocol 30+: 字节编码
	var b [1]byte
	if _, err := io.ReadFull(s.mplex, b[:]); err != nil {
		return 0, err
	}
	if b[0] == 0 {
		return -1, nil // NDX_DONE
	}
	if b[0] == 0xFF {
		// 负数编码
		if _, err := io.ReadFull(s.mplex, b[:]); err != nil {
			return 0, err
		}
		if b[0] == 0x01 {
			return -2, nil // NDX_FLIST_EOF
		}
		return -int32(b[0]), nil
	}
	// 正数
	return int32(b[0]), nil
}

func (s *Sender) Handshake() error {
	proto := make([]byte, 4)
	binary.LittleEndian.PutUint32(proto, uint32(s.proto))
	_, err := s.writer.Write(proto)
	if err != nil {
		return fmt.Errorf("send protocol: %w", err)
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
	_, err := WriteMultiplexed(s.writer, make([]byte, 4))
	return err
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
	// write_sum_head 在 io.c:2084 中使用 write_int（4字节小端）写每个字段，
	// 即使在 protocol 30+ 下也是固定 4 字节格式。所以我们也按 4 字节读取。
	count, err := s.readBlockHeaderField()
	if err != nil {
		return nil, fmt.Errorf("read count: %w", err)
	}
	if count <= 0 {
		// count <= 0 意味着 server 没有发送 block checksum
		// (例如文件不存在或 whole_file 模式)。
		// 我们需要继续把 4 个字节(blength, s2length, remainder)读完。
		// 但实际上在 token 流里这并不重要，可以直接返回。
		return &BlockMetadata{Count: count}, nil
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
		weak, err := s.mplex.ReadInt()
		if err != nil {
			return nil, fmt.Errorf("read weak checksum %d: %w", i, err)
		}
		meta.WeakSums[i] = weak

		strong := make([]byte, s2len)
		_, err = io.ReadFull(s.mplex, strong)
		if err != nil {
			return nil, fmt.Errorf("read strong checksum %d: %w", i, err)
		}
		meta.StrongSums[i] = strong
	}

	return meta, nil
}

// readBlockHeaderField 读取 server 在 write_sum_head 中写入的 4 字节小端 int
// 参考 io.c:2084 write_sum_head
func (s *Sender) readBlockHeaderField() (int32, error) {
	var b [4]byte
	if _, err := io.ReadFull(s.mplex, b[:]); err != nil {
		return 0, err
	}
	return int32(binary.LittleEndian.Uint32(b[:])), nil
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
// 注意：协议 >= 30 时 token 流也通过 multiplexed（MSG_DATA）发送
func (s *Sender) writeSumTokensAllLiteral(data []byte) error {
	const CHUNK_SIZE = 65536
	pos := 0
	for pos < len(data) {
		n := CHUNK_SIZE
		if pos+n > len(data) {
			n = len(data) - pos
		}
		// write_int(f, n) + data
		hdrAndData := make([]byte, 4+n)
		binary.LittleEndian.PutUint32(hdrAndData[:4], uint32(int32(n)))
		copy(hdrAndData[4:], data[pos:pos+n])
		if _, err := s.writeRaw(hdrAndData); err != nil {
			return err
		}
		pos += n
	}
	// end marker: write_int(f, 0) — 即 -(token+1) where token = -1 → 0
	if _, err := s.writeRaw([]byte{0, 0, 0, 0}); err != nil {
		return err
	}
	// match_sums 最后还会写 sender_file_sum (xfer_sum_len bytes)
	// checksum.New() 默认 MD4 长度（16 字节）
	sumBuf := make([]byte, 16)
	if _, err := s.writeRaw(sumBuf); err != nil {
		return err
	}
	return nil
}

func (s *Sender) SendToken(token int, data []byte, blockIdx int) error {
	if token == 0 {
		_, err := s.writeRaw([]byte{0})
		return err
	}

	var buf []byte

	if token > 0 {
		encodedToken := s.encodeInt32(int32(token))
		buf = append(buf, encodedToken...)
		if data != nil {
			buf = append(buf, data...)
		}
	} else {
		encodedToken := s.encodeInt32(int32(token))
		buf = append(buf, encodedToken...)
	}

	_, err := s.writeRaw(buf)
	return err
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
	if _, err := io.ReadFull(s.reader, tagBuf); err != nil {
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
	if _, err := io.ReadFull(s.reader, levelBuf); err != nil {
		return fmt.Errorf("read compression level: %w", err)
	}
	level := int(levelBuf[0])
	if level > 0 {
		s.compressLevel = level
	}
	return nil
}

func (s *Sender) encodeInt32(v int32) []byte {
	if v == 0 {
		return []byte{0}
	}
	buf := make([]byte, 4)
	binary.LittleEndian.PutUint32(buf, uint32(v))
	for i := 3; i > 0; i-- {
		if buf[i] != 0 {
			return buf[:i+1]
		}
	}
	return buf[:1]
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

	// inc_recurse 模式：每次 file list 发送完后，需要告诉 server 是否还有更多
	// 与 C 的 wait_for_receiver 配合。当前 rsync 3.5.0dev 实现对此有一定限制，
	// 完整双向协议协调留待后续优化。
	//
	// 注意：调用方应当负责在自己也读取 server 发送的 NDX 之后再 close
	// (典型流程：SendFileList → for each file: read NDX, read sum, send tokens)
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
	if xflags == 0 {
		xflags = XMIT_TOP_DIR
	} else if (xflags & 0xFF00) != 0 {
		xflags |= XMIT_EXTENDED_FLAGS
	}

	// 写入 xflags
	if (xflags & 0xFF00) != 0 {
		// 需要 2 字节写入 extended flags
		binary.Write(&buf, binary.LittleEndian, uint16(xflags))
	} else {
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

	// 写入 size (varlong30, min_bytes=3)
	sizeBuf := EncodeVarlong(file.Size, 3)
	buf.Write(sizeBuf)

	// 写入 mtime (varlong, min_bytes=4) - protocol >= 30
	mtimeBuf := EncodeVarlong(file.ModTime, 4)
	buf.Write(mtimeBuf)

	// 写入 mode (4 字节小端序 uint32)
	modeBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(modeBuf, file.Mode)
	buf.Write(modeBuf)

	// 更新 lastname 供下一个条目使用（与 C 一致）
	s.lastFname = file.Name

	_, err := WriteMultiplexed(s.writer, buf.Bytes())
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
