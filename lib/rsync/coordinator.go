package rsync

import (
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

	// 3. 进入 NDX 循环（压缩已在握手阶段协商）
	sc.sender.EnableRawLog()

	// 4. 循环读取 NDX，发送 tokens
	firstNdx := true
	for {
		fmt.Fprintf(os.Stderr, "[COORD] waiting for NDX...\n")
		if sc.sender.MplexBufRemaining() > 0 {
			fmt.Fprintf(os.Stderr, "[COORD] mplex has %d bytes buffered\n", sc.sender.MplexBufRemaining())
		}

		var ndx int32
		var err error
		if firstNdx {
			ndxChan := make(chan struct{ ndx int32; err error }, 1)
			go func() {
				n, e := sc.sender.ReadNdx()
				ndxChan <- struct{ ndx int32; err error }{n, e}
			}()
			select {
			case res := <-ndxChan:
				ndx, err = res.ndx, res.err
			case <-time.After(10 * time.Second):
				raw := sc.sender.GetRawLog()
				fmt.Fprintf(os.Stderr, "[COORD] TIMEOUT waiting for first NDX. Raw received (%d bytes):\n% x\n", len(raw), raw)
				return fmt.Errorf("timeout waiting for first NDX after 10s (%d bytes received)", len(raw))
			}
			firstNdx = false
		} else {
			ndx, err = sc.sender.ReadNdx()
		}
		if err != nil {
			return fmt.Errorf("read ndx: %w", err)
		}
		fmt.Fprintf(os.Stderr, "[COORD] got ndx=%d\n", ndx)
		if ndx == NDX_DONE {
			fmt.Fprintf(os.Stderr, "[COORD] NDX_DONE received, finishing...\n")
			break
		}
		if ndx < 0 {
			return fmt.Errorf("unexpected ndx: %d", ndx)
		}
		// NDX=0 对应 "." 目录条目（在 SendFileList 中自动添加）
		// NDX>0 对应 files[ndx-1]
		var fileData []byte
		var fileName string
		if ndx == 0 {
			fileName = "."
		} else {
			idx := int(ndx) - 1
			if idx >= len(files) {
				return fmt.Errorf("ndx %d out of range (max %d)", ndx, len(files))
			}
			fileData = files[idx].Data
			fileName = files[idx].Name
		}

		fmt.Fprintf(os.Stderr, "[COORD] ndx=%d file=%s size=%d\n", ndx, fileName, len(fileData))

		if sc.verbose {
			fmt.Printf("  %s: %d bytes\n", fileName, len(fileData))
		}

		// 协议 >= 29 时 generator 在 NDX 之后会发送 iflags（itemize 输出），
		// 必须消费掉这些字节，否则 ReadBlockMetadata 会读到错误的 iflags 数据。
		var iflags uint16
		if sc.sender.Protocol() >= 29 {
			iflags, err = sc.sender.ReadIflags()
			if err != nil {
				return fmt.Errorf("read iflags for %s: %w", fileName, err)
			}
			fmt.Fprintf(os.Stderr, "[COORD] iflags=0x%04X (ITEM_TRANSFER=%v)\n", iflags, iflags&ITEM_TRANSFER != 0)
		}

		// 目录条目（iflags 不含 ITEM_TRANSFER）：
		// 不读 sum_head，不发 token，直接跳过
		// 参考 sender.c:292-311
		if iflags&ITEM_TRANSFER == 0 {
			fmt.Fprintf(os.Stderr, "[COORD] skip dir (no transfer): %s\n", fileName)
			continue
		}

		meta, err := sc.sender.ReadBlockMetadata()
		if err != nil {
			return fmt.Errorf("read block metadata for %s: %w", fileName, err)
		}
		fmt.Fprintf(os.Stderr, "[COORD] sum_head: count=%d blength=%d s2length=%d remainder=%d\n",
			meta.Count, meta.BlockLength, meta.S2Length, meta.Remainder)

		fmt.Fprintf(os.Stderr, "[COORD] sending tokens for %s...\n", fileName)
		if err := sc.sender.SendTokens(meta, fileData); err != nil {
			return fmt.Errorf("send tokens for %s: %w", fileName, err)
		}
		fmt.Fprintf(os.Stderr, "[COORD] tokens sent for %s\n", fileName)

		// Flush 确保 token 数据发送到服务器
		if err := sc.sender.Flush(); err != nil {
			return fmt.Errorf("flush after sending tokens for %s: %w", fileName, err)
		}

		sc.stats.FilesCopied++
		sc.stats.TotalSize += int64(len(fileData))
		sc.stats.BytesCopied += int64(len(fileData))
	}

	// 5. 关闭压缩流
	if err := sc.sender.FinishCompression(); err != nil {
		return fmt.Errorf("finish compression: %w", err)
	}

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
