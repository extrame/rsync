package rsync

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gosync/gosync/lib/checksum"
)

type Receiver struct {
	reader        io.Reader
	writer        io.Writer
	mplex         *MultiplexedReader
	proto         int
	compatFlags   int32
	checksumSeed  uint32
	checksummer   *checksum.Checksum
	blockSize     int
	outputDir     string

	// NDX 增量编码状态（发送给 sender 时使用）
	prevNdxPositive int32
	prevNdxNegative int32

	// NDX 增量解码状态（从 sender 读取响应时使用，独立于发送状态）
	readPrevPositive int32
	readPrevNegative int32

	// 压缩相关
	compressLevel    int
	compressedReader *CompressedTokenReader // 持久压缩 token reader，跨文件复用
}

func NewReceiver(r io.Reader, w io.Writer, outputDir string) *Receiver {
	return &Receiver{
		reader:           r,
		writer:           w,
		mplex:            NewMultiplexedReader(r), // 初始化但不立即使用
		proto:            30,
		blockSize:        700,
		checksummer:      checksum.New(),
		outputDir:        outputDir,
		prevNdxPositive:  -1,
		prevNdxNegative:  1,
		readPrevPositive: -1,
		readPrevNegative: 1,
	}
}

func (r *Receiver) Handshake() error {
	// handshake 阶段使用 raw reader（不经过 multiplexed）
	// Step 1: 读取 server 的 protocol
	proto := make([]byte, 4)
	if _, err := io.ReadFull(r.reader, proto); err != nil {
		return fmt.Errorf("read protocol: %w", err)
	}
	remoteProto := binary.LittleEndian.Uint32(proto)

	if remoteProto > uint32(r.proto) {
		r.proto = int(remoteProto)
	}

	// Step 2: 发送 protocol 给 server
	_, err := r.writer.Write(proto)
	if err != nil {
		return fmt.Errorf("send protocol: %w", err)
	}

	// Step 3: 读取 server 的 compat_flags（varint）
	// C server 在 setup_protocol 中调用 write_varint(f_out, compat_flags)
	// 注意：只有 server 发送 compat_flags，client 不需要发送回去
	serverCompatFlags, err := r.readVarintRaw()
	if err != nil {
		return fmt.Errorf("read server compat_flags: %w", err)
	}
	fmt.Fprintf(os.Stderr, "[HS_TRACE] receiver got server compat_flags=0x%X\n", serverCompatFlags)

	r.compatFlags = serverCompatFlags

	// Step 4: 读取 server 的 checksum_seed（4 字节）
	// compat.c:829: write_int(f_out, checksum_seed)
	seedBuf := make([]byte, 4)
	if _, err := io.ReadFull(r.reader, seedBuf); err != nil {
		return fmt.Errorf("read checksum_seed: %w", err)
	}
	r.checksumSeed = binary.LittleEndian.Uint32(seedBuf)
	fmt.Fprintf(os.Stderr, "[HS_TRACE] receiver got checksum_seed=0x%08X\n", r.checksumSeed)

	return nil
}

// readVarintRaw 从 raw reader 读取 varint（不经过 multiplexed）
func (r *Receiver) readVarintRaw() (int32, error) {
	// 参考 io.c:read_varint 和 int_byte_extra 查找表
	var b [5]byte
	ch, err := r.readByteRaw()
	if err != nil {
		return 0, err
	}
	b[0] = ch

	extra := int_byte_extra[int(ch)/4]
	if extra > 0 {
		buf := make([]byte, extra)
		if _, err := io.ReadFull(r.reader, buf); err != nil {
			return 0, err
		}
		copy(b[1:], buf)
		b[extra] = ch & (byte(1)<<(8-extra) - 1)
	}

	// 解码为 int32
	result := int32(b[extra])
	for i := extra - 1; i >= 0; i-- {
		result = (result << 8) | int32(b[i])
	}
	return result, nil
}

// readByteRaw 从 raw reader 读取一个字节
func (r *Receiver) readByteRaw() (byte, error) {
	buf := make([]byte, 1)
	_, err := io.ReadFull(r.reader, buf)
	return buf[0], err
}

// int_byte_extra 查找表（与 C 代码 io.c:121-126 对应）
var int_byte_extra = []int{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // (00 - 3F)/4
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // (40 - 7F)/4
	1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, // (80 - BF)/4
	2, 2, 2, 2, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 5, 6, // (C0 - FF)/4
}

func (r *Receiver) Proto() int { return r.proto }

func (r *Receiver) SendFilterRules() error {
	// C sender 在 main.c:1295 启用 multiplexing 后才会读取 filter list
	// 所以 receiver 必须用 multiplexed 格式发送
	// 发送空 filter list：一个 4 字节的 0
	// 对应 exclude.c:send_filter_list 的 write_int(f_out, 0)
	zero := make([]byte, 4)
	_, err := WriteMultiplexed(r.writer, zero)
	return err
}

// SetCompressLevel 设置压缩级别
// level=0 表示不压缩
// level=1..9 表示 flate 压缩级别
func (r *Receiver) SetCompressLevel(level int) {
	r.compressLevel = level
}

// NotifyCompression 通知 sender 启用压缩
// 对应 io.c 中 receiver 在 file list 接收完后发送的特殊标记
// 格式：multiplexed 4 字节数据帧，载荷为 4 字节压缩级别（zlib 兼容）
// 之后所有 token 数据都通过压缩流传输
func (r *Receiver) NotifyCompression() error {
	if r.compressLevel <= 0 {
		return nil
	}
	levelBuf := make([]byte, 4)
	levelBuf[0] = byte(r.compressLevel)
	// 多路复用一帧 MSG_DATA，载荷为 4 字节的压缩级别
	tag := uint32(4&0xFFFFFF) | uint32((MPLEX_BASE+MSG_DATA)<<24)
	tagBytes := make([]byte, 4)
	binary.LittleEndian.PutUint32(tagBytes, tag)
	if _, err := r.writer.Write(tagBytes); err != nil {
		return err
	}
	_, err := r.writer.Write(levelBuf)
	return err
}

func (r *Receiver) SendNdx(ndx int32) error {
	// C sender 在 main.c:1295 启用 multiplexing 后调用 send_files
	// send_files 通过 read_ndx_and_attrs → read_ndx 从 multiplexed stream 读取 NDX
	// 所以 generator 发送的 NDX 必须封装成 multiplexed MSG_DATA 帧
	var buf bytes.Buffer
	if _, err := WriteNdx(&buf, ndx, &r.prevNdxPositive, &r.prevNdxNegative, r.proto >= 30); err != nil {
		return err
	}
	_, err := WriteMultiplexed(r.writer, buf.Bytes())
	return err
}

// SendIflags 写入 generator 在 NDX 之后的 iflags（对应 rsync write_shortint）。
// 对应 generator.c:itemize() 在 protocol >= 29 时无条件调用的 write_shortint。
// 调用本方法后再调用 SendBlockMetadata，否则 sender 端的 ReadBlockMetadata 会读到错误的 iflags 数据。
func (r *Receiver) SendIflags(iflags uint16) error {
	if r.proto < 29 {
		return nil
	}
	// iflags 也必须封装成 multiplexed frame
	data := make([]byte, 2)
	binary.LittleEndian.PutUint16(data, iflags)
	_, err := WriteMultiplexed(r.writer, data)
	return err
}

func (r *Receiver) SendBlockMetadata(localPath string, fileSize int64) error {
	var count, blength, s2length, remainder int32

	if fileSize == 0 {
		count = 0
	} else {
		localData, err := os.ReadFile(localPath)
		if err != nil {
			count = 0
		} else {
			blength = int32(r.blockSize)
			s2length = 16
			count = int32(fileSize / int64(r.blockSize))
			if fileSize%int64(r.blockSize) != 0 {
				count++
			}
			remainder = int32(fileSize % int64(r.blockSize))
			if remainder == 0 && fileSize > 0 {
				remainder = int32(r.blockSize)
			}

			weakSums := make([]uint32, count)
			strongSums := make([][]byte, count)

			for i := int32(0); i < count; i++ {
				offset := int(i) * r.blockSize
				end := offset + r.blockSize
				if end > len(localData) {
					end = len(localData)
				}
				block := localData[offset:end]
				weakSums[i] = r.checksummer.WeakChecksum(block)
				sum := r.checksummer.MD4Sum(block)
				strongSums[i] = sum[:]
			}

			hdr := make([]byte, 16)
			binary.LittleEndian.PutUint32(hdr[0:4], uint32(count))
			binary.LittleEndian.PutUint32(hdr[4:8], uint32(blength))
			binary.LittleEndian.PutUint32(hdr[8:12], uint32(s2length))
			binary.LittleEndian.PutUint32(hdr[12:16], uint32(remainder))

			if _, err := WriteMultiplexed(r.writer, hdr); err != nil {
				return err
			}

			for i := 0; i < int(count); i++ {
				weakBuf := make([]byte, 4)
				binary.LittleEndian.PutUint32(weakBuf, weakSums[i])
				if _, err := WriteMultiplexed(r.writer, weakBuf); err != nil {
					return err
				}
				if _, err := WriteMultiplexed(r.writer, strongSums[i]); err != nil {
					return err
				}
			}
			return nil
		}
	}

	// count==0 / fileSize==0 / 文件读取失败：写 sum_head(NULL) 即全 0
	// 完全对应 io.c:write_sum_head(NULL)：
	//   write_int(f, 0); write_int(f, 0); write_int(f, 0); write_int(f, 0)
	return r.writeMultiplexedSumHead(count, blength, s2length, remainder)
}

// writeMultiplexedSumHead 把 4 个 sum_head 字段打包进一个 multiplexed MSG_DATA 帧
// （对应 io.c:write_sum_head 一次性写入 4 个 write_int + 自动 multiplex）。
func (r *Receiver) writeMultiplexedSumHead(count, blength, s2length, remainder int32) error {
	var hdr [16]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(count))
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(blength))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(s2length))
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(remainder))
	_, err := WriteMultiplexed(r.writer, hdr[:])
	return err
}

func (r *Receiver) ReceiveTokens(fileSize int64) ([]byte, error) {
	var result []byte

	if fileSize == 0 {
		return result, nil
	}

	if r.compressLevel > 0 {
		return r.receiveCompressedTokens()
	}

	// 非压缩模式：读取 4 字节 int32 token（对应 write_int）
	rdr := r.mplex
	for {
		buf := make([]byte, 4)
		if _, err := io.ReadFull(rdr, buf); err != nil {
			return nil, fmt.Errorf("read token: %w", err)
		}
		token := int32(binary.LittleEndian.Uint32(buf))

		fmt.Fprintf(os.Stderr, "[RT_TRACE] token=%d (bytes=%x)\n", token, buf)

		if token == 0 {
			// token=0 后 sender 会紧跟发送 xfer_sum_len 字节的文件校验和
			// (match.c:458 write_buf(f, sender_file_sum, xfer_sum_len))
			// protocol >= 30 默认 MD5 = 16 字节。必须消费掉，否则后续数据错位。
			fileSum := make([]byte, 16)
			if _, err := io.ReadFull(rdr, fileSum); err != nil {
				return nil, fmt.Errorf("read file checksum: %w", err)
			}
			break
		}

		if token > 0 {
			data := make([]byte, token)
			if _, err := io.ReadFull(rdr, data); err != nil {
				return nil, fmt.Errorf("read literal data: %w", err)
			}
			fmt.Fprintf(os.Stderr, "[RT_TRACE]   literal data (%d bytes): %q\n", token, data)
			result = append(result, data...)
		} else {
			// 负 token：块匹配
			// 对应 token.c:simple_send_token 的 write_int(f, -(token+1))
			// receiver 需要从本地文件复制对应块
			// 简化：不支持 incremental 传输，遇到负 token 直接跳过
			fmt.Fprintf(os.Stderr, "[RT_TRACE]   negative token %d (block match), skipping\n", token)
			return nil, fmt.Errorf("negative token not supported: %d", token)
		}
	}

	return result, nil
}

// receiveCompressedTokens 读取压缩 token 流并解压
// 使用持久的 CompressedTokenReader，每个文件通过 ResetFile 重置状态
func (r *Receiver) receiveCompressedTokens() ([]byte, error) {
	if r.compressedReader == nil {
		cr, err := NewCompressedTokenReader(r.mplex)
		if err != nil {
			return nil, fmt.Errorf("create compressed reader: %w", err)
		}
		r.compressedReader = cr
	}
	// 每个文件重置 reader 状态（对应 C 的 inflateReset）
	r.compressedReader.ResetFile(r.mplex)

	var result []byte
	for {
		n, data, err := r.compressedReader.NextToken()
		if err != nil {
			return nil, fmt.Errorf("read compressed token: %w", err)
		}
		if n == 0 {
			// END_FLAG 后 sender 会紧跟发送 xfer_sum_len 字节的文件校验和
			// (match.c:458 write_buf(f, sender_file_sum, xfer_sum_len))
			// 这个校验和在压缩流之外，通过 multiplexed 直接发送
			fileSum := make([]byte, 16)
			if _, err := io.ReadFull(r.mplex, fileSum); err != nil {
				return nil, fmt.Errorf("read file checksum: %w", err)
			}
			break
		}
		if n > 0 {
			result = append(result, data...)
		} else {
			return nil, fmt.Errorf("match token not supported in compressed mode: %d", n)
		}
	}
	return result, nil
}

func (r *Receiver) ReceiveFileList() ([]FileToSend, error) {
	var files []FileToSend
	flReader := NewFileListReader(r.mplex, r.compatFlags)

	flist, err := flReader.ReadFileList()
	if err != nil {
		return nil, fmt.Errorf("read file list: %w", err)
	}

	for _, entry := range flist.Entries {
		files = append(files, FileToSend{
			Name:    entry.Name,
			Size:    entry.Size,
			Mode:    entry.Mode,
			ModTime: entry.ModTime,
		})
	}

	return files, nil
}

func (r *Receiver) ReceiveFiles() error {
	files, err := r.ReceiveFileList()
	if err != nil {
		return fmt.Errorf("receive file list: %w", err)
	}

	fmt.Fprintf(os.Stderr, "[RF_TRACE] received %d files:\n", len(files))
	for i, file := range files {
		fmt.Fprintf(os.Stderr, "[RF_TRACE]   [%d] name=%s mode=0x%X size=%d\n", i, file.Name, file.Mode, file.Size)
	}

	// 接收完 file list 后，如果启用压缩，发送压缩通知给 sender
	// 对应 C 端 sender 在 file list 后等待 receiver 的压缩级别消息
	if err := r.NotifyCompression(); err != nil {
		return fmt.Errorf("notify compression: %w", err)
	}

	for i, file := range files {
		// 跳过目录（C sender 会发送 "." 作为第一个条目）
		if file.Mode&0xF000 == 0x4000 { // S_IFDIR
			fmt.Printf("skip directory: %s\n", file.Name)
			continue
		}

		localPath := filepath.Join(r.outputDir, file.Name)

		if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
			return fmt.Errorf("create dir for %s: %w", file.Name, err)
		}

		// 发送传输请求：NDX + iflags + sum_head
		if err := r.SendNdx(int32(i)); err != nil {
			return fmt.Errorf("send ndx for %s: %w", file.Name, err)
		}

		if err := r.SendIflags(ITEM_TRANSFER); err != nil {
			return fmt.Errorf("send iflags for %s: %w", file.Name, err)
		}

		if err := r.SendBlockMetadata(localPath, file.Size); err != nil {
			return fmt.Errorf("send block metadata for %s: %w", file.Name, err)
		}

		// C sender 会写回 NDX+iflags+sum_head（sender.c:442-443）
		// Go receiver 需要读取这个响应（使用独立的解码状态）
		_, err := ReadNdx(r.mplex, &r.readPrevPositive, &r.readPrevNegative, r.proto >= 30)
		if err != nil {
			return fmt.Errorf("read response ndx for %s: %w", file.Name, err)
		}

		if r.proto >= 29 {
			_, err := ReadShortInt(r.mplex)
			if err != nil {
				return fmt.Errorf("read response iflags for %s: %w", file.Name, err)
			}
		}

		// 读取 sender 写回的 sum_head（内容与请求相同，忽略）
		_, _, _, _, err = ReadSumHead(r.mplex)
		if err != nil {
			return fmt.Errorf("read response sum_head for %s: %w", file.Name, err)
		}

		// 现在可以读取 token 数据了
		data, err := r.ReceiveTokens(file.Size)
		if err != nil {
			return fmt.Errorf("receive tokens for %s: %w", file.Name, err)
		}

		if err := os.WriteFile(localPath, data, os.FileMode(file.Mode&0777)); err != nil {
			return fmt.Errorf("write %s: %w", file.Name, err)
		}

		if err := os.Chtimes(localPath, time.Unix(file.ModTime, 0), time.Unix(file.ModTime, 0)); err != nil {
			return fmt.Errorf("set mtime for %s: %w", file.Name, err)
		}

		fmt.Printf("received: %s (%d bytes)\n", file.Name, len(data))
	}

	return r.SendNdx(-1)
}

func (r *Receiver) Run() error {
	if err := r.Handshake(); err != nil {
		return fmt.Errorf("handshake: %w", err)
	}

	if err := r.SendFilterRules(); err != nil {
		return fmt.Errorf("send filter rules: %w", err)
	}

	return r.ReceiveFiles()
}
