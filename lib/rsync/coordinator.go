package rsync

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type SyncCoordinator struct {
	protocol  *Protocol
	sender    *Sender
	sshConfig *SSHConfig
	stats     *SyncStats
	verbose   bool

	// 选项
	archive       bool
	compressLevel int
	deleteMode    bool
}

func NewSyncCoordinator(sshConfig *SSHConfig) *SyncCoordinator {
	return &SyncCoordinator{
		sshConfig: sshConfig,
		stats:     &SyncStats{},
	}
}

func (sc *SyncCoordinator) Connect(remotePath string, isSender bool) error {
	sc.protocol = NewProtocol()
	sc.protocol.archive = sc.archive
	sc.protocol.compress = sc.compressLevel > 0
	sc.protocol.deleteMode = sc.deleteMode
	if err := sc.protocol.Connect(sc.sshConfig, remotePath, isSender); err != nil {
		return err
	}

	if isSender {
		// 注意：SSH 模式下 handshake 必须在 transport setup 之后立即执行，
		// 否则 server 输出会错位。所以由 Protocol 完成 handshake，
		// 然后把协商结果传给 Sender。
		// Sender 负责 handshake 之后的所有协议逻辑（file list、NDX loop 等）。
		sc.sender = NewSender(sc.protocol.GetReader(), sc.protocol.GetWriter())
		sc.sender.proto = sc.protocol.Proto()
		sc.sender.compatFlags = sc.protocol.CompatFlags()
		sc.sender.checksumSeed = sc.protocol.ChecksumSeed()
		sc.sender.deleteMode = sc.deleteMode
		sc.sender.SetArchive(sc.archive)
		if sc.compressLevel > 0 {
			sc.sender.SetCompressLevel(sc.compressLevel)
		}
	}

	return nil
}

// SetCompressLevel 启用压缩传输
func (sc *SyncCoordinator) SetCompressLevel(level int) {
	sc.compressLevel = level
	if sc.sender != nil {
		sc.sender.SetCompressLevel(level)
	}
}

// SetDelete 启用 --delete 模式
func (sc *SyncCoordinator) SetDelete(v bool) {
	sc.deleteMode = v
}

func (sc *SyncCoordinator) Close() error {
	if sc.protocol != nil {
		return sc.protocol.Close()
	}
	return nil
}

func (sc *SyncCoordinator) SendLocalFileList(localPath string) error {
	files, err := sc.collectFilesToSend(localPath)
	if err != nil {
		return err
	}

	sc.stats.FilesScanned = len(files)
	return sc.sender.SendFileList(files)
}

func (sc *SyncCoordinator) ReadRemoteFileList() ([]FileInfo, error) {
	return sc.protocol.ReadFileList()
}

func (sc *SyncCoordinator) collectFilesToSend(path string) ([]FileToSend, error) {
	var files []FileToSend

	err := filepath.Walk(path, func(filePath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		relPath, _ := filepath.Rel(path, filePath)

		if relPath == "." {
			return nil
		}

		relPath = filepath.ToSlash(relPath)

		mode := FileModeToUnixMode(info.Mode())

		var data []byte
		if info.Mode().IsRegular() {
			data, err = os.ReadFile(filePath)
			if err != nil {
				return fmt.Errorf("read %s: %w", filePath, err)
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

func (sc *SyncCoordinator) SyncFile(localPath, remoteName string) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return fmt.Errorf("read local file: %w", err)
	}

	if sc.verbose {
		fmt.Printf("  %s: %d bytes\n", remoteName, len(data))
	}

	meta, err := sc.sender.ReadBlockMetadata()
	if err != nil {
		return fmt.Errorf("read block metadata for %s: %w", remoteName, err)
	}

	if err := sc.sender.SendTokens(meta, data); err != nil {
		return fmt.Errorf("send tokens for %s: %w", remoteName, err)
	}

	sc.stats.FilesCopied++
	sc.stats.TotalSize += int64(len(data))
	sc.stats.BytesCopied += int64(len(data))

	return nil
}

func (sc *SyncCoordinator) SyncAllFiles(localPath string) error {
	fmt.Fprintf(os.Stderr, "[COORD] SyncAllFiles start: %s\n", localPath)
	files, err := sc.collectFilesToSend(localPath)
	if err != nil {
		return err
	}

	sc.stats.FilesScanned = len(files)
	fmt.Fprintf(os.Stderr, "[COORD] collected %d files\n", len(files))

	// 1. 发送 filter rules（单向：sender 发送，receiver 接收）
	fmt.Fprintf(os.Stderr, "[COORD] sending filter rules...\n")
	if err := sc.sender.SendFilterRules(); err != nil {
		return fmt.Errorf("send filter rules: %w", err)
	}
	fmt.Fprintf(os.Stderr, "[COORD] filter rules sent\n")

	// 2. 发送 file list
	fmt.Fprintf(os.Stderr, "[COORD] sending file list...\n")
	if err := sc.sender.SendFileList(files); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}
	fmt.Fprintf(os.Stderr, "[COORD] file list sent\n")

	// 3. 设置内部 generator→sender 通道。
	// Go 端同时作为 generator 和 sender。简化设计：
	// - generator 端只把 NDX 写到内部通道（不包括 iflags/sum_head）
	// - sender 从通道读 NDX，知道处理哪个文件
	// - sender 不读 sum_head（直接用 BuildBlockMetadata 已经算好的 checksums）
	// - sender 不读 iflags（直接用 ITEM_TRANSFER）
	//
	// 使用 bytes.Buffer 而不是 io.Pipe，避免 Write 阻塞的同步问题。
	var genBuf bytes.Buffer
	genMplexR := NewMultiplexedReader(&genBuf)
	sc.sender.SetMplex(genMplexR)

	sc.sender.EnableRawLog()

	// 辅助函数：把 NDX 写入 generator 缓冲区（mplex 包装）
	genWriteNdx := func(ndx int32) error {
		ndxBytes := EncodeNdx(ndx, sc.sender.PrevNdxPositive(), sc.sender.PrevNdxNegative(), sc.sender.Protocol() >= 30)
		return WriteMultiplexedToBuffer(&genBuf, ndxBytes)
	}

	for ndxIdx, file := range files {
		ndx := int32(ndxIdx + 1) // NDX 从 1 开始（0 是 "."）
		meta := sc.sender.BuildBlockMetadata(file.Data)

		// 1. generator 写入 NDX
		if err := genWriteNdx(ndx); err != nil {
			return fmt.Errorf("generator write for %s: %w", file.Name, err)
		}

		// 2. sender 从 generator buffer 读 NDX
		readNdx, err := sc.sender.ReadNdx()
		if err != nil {
			return fmt.Errorf("read ndx for %s: %w", file.Name, err)
		}
		if readNdx != ndx {
			return fmt.Errorf("ndx mismatch: generated=%d read=%d", ndx, readNdx)
		}
		fmt.Fprintf(os.Stderr, "[COORD] ndx=%d file=%s size=%d\n", ndx, file.Name, len(file.Data))

		// 3. 转发 NDX 给 receiver
		if err := sc.sender.ForwardNdx(readNdx); err != nil {
			return fmt.Errorf("forward ndx for %s: %w", file.Name, err)
		}

		// 4. 转发 iflags 给 receiver（不需要从 generator 读）
		if sc.sender.Protocol() >= 29 {
			iflags := uint16(ITEM_TRANSFER | ITEM_LOCAL_CHANGE)
			if err := sc.sender.ForwardIflags(iflags); err != nil {
				return fmt.Errorf("forward iflags for %s: %w", file.Name, err)
			}
		}

		// 5. 转发 sum_head 给 receiver（不包含 checksums）
		if err := sc.sender.ForwardSumHead(meta); err != nil {
			return fmt.Errorf("forward sum_head for %s: %w", file.Name, err)
		}

		// 6. 计算并发送 tokens（sender 用 meta 计算 match tokens）
		fmt.Fprintf(os.Stderr, "[COORD] sending tokens for %s (size=%d)...\n", file.Name, len(file.Data))
		if err := sc.sender.SendTokens(meta, file.Data); err != nil {
			return fmt.Errorf("send tokens for %s: %w", file.Name, err)
		}

		// 7. Flush
		if err := sc.sender.Flush(); err != nil {
			time.Sleep(500 * time.Millisecond)
			return fmt.Errorf("flush after tokens for %s: %w", file.Name, err)
		}

		sc.stats.FilesCopied++
		sc.stats.TotalSize += int64(len(file.Data))
		sc.stats.BytesCopied += int64(len(file.Data))
	}

	// 8. 发送 NDX_DONE
	if err := WriteMultiplexedToBuffer(&genBuf, []byte{0}); err != nil {
		return fmt.Errorf("write NDX_DONE: %w", err)
	}
	ndxDone, err := sc.sender.ReadNdx()
	if err != nil {
		return fmt.Errorf("read NDX_DONE: %w", err)
	}
	if ndxDone != NDX_DONE {
		return fmt.Errorf("expected NDX_DONE, got %d", ndxDone)
	}
	if err := sc.sender.ForwardNdx(ndxDone); err != nil {
		return fmt.Errorf("forward NDX_DONE: %w", err)
	}
	if err := sc.sender.Flush(); err != nil {
		return fmt.Errorf("flush NDX_DONE: %w", err)
	}

	// 9. 关闭压缩流
	if err := sc.sender.FinishCompression(); err != nil {
		return fmt.Errorf("finish compression: %w", err)
	}

	return nil
}

// WriteMultiplexedToBuffer 把 mplex 帧写入 bytes.Buffer（不阻塞）
func WriteMultiplexedToBuffer(buf *bytes.Buffer, data []byte) error {
	tag := uint32(len(data)&0xFFFFFF) | uint32((MPLEX_BASE+MSG_DATA)<<24)
	var tagBytes [4]byte
	binary.LittleEndian.PutUint32(tagBytes[:], tag)
	buf.Write(tagBytes[:])
	buf.Write(data)
	return nil
}

func (sc *SyncCoordinator) printStats() {
	duration := sc.stats.EndTime.Sub(sc.stats.StartTime)

	fmt.Printf("\n[rsync] Delta Sync Statistics:\n")
	fmt.Printf("  Duration: %v\n", duration)
	fmt.Printf("  Files scanned: %d\n", sc.stats.FilesScanned)
	fmt.Printf("  Files synced: %d\n", sc.stats.FilesCopied)
	fmt.Printf("  Files skipped: %d\n", sc.stats.FilesSkipped)
	fmt.Printf("  Bytes transferred: %d\n", sc.stats.BytesCopied)

	if sc.stats.BlocksMatched > 0 {
		fmt.Printf("  Blocks matched: %d\n", sc.stats.BlocksMatched)
	}
	if sc.stats.BlocksSent > 0 {
		fmt.Printf("  Blocks sent: %d\n", sc.stats.BlocksSent)
	}

	if sc.stats.Errors > 0 {
		fmt.Printf("  Errors: %d\n", sc.stats.Errors)
	}
}
