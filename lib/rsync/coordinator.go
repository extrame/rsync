package rsync

import (
	"fmt"
	"os"
	"path/filepath"
)

type SyncCoordinator struct {
	protocol  *Protocol
	sender    *Sender
	sshConfig *SSHConfig
	stats     *SyncStats
	verbose   bool
}

func NewSyncCoordinator(sshConfig *SSHConfig) *SyncCoordinator {
	return &SyncCoordinator{
		sshConfig: sshConfig,
		stats:     &SyncStats{},
	}
}

func (sc *SyncCoordinator) Connect(remotePath string, isSender bool) error {
	sc.protocol = NewProtocol()
	if err := sc.protocol.Connect(sc.sshConfig, remotePath, isSender); err != nil {
		return err
	}

	if isSender {
		sc.sender = NewSender(sc.protocol.GetReader(), sc.protocol.GetWriter())
		sc.sender.proto = sc.protocol.Proto()
		sc.sender.compatFlags = sc.protocol.CompatFlags()
	}

	return nil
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

		if info.IsDir() {
			return nil
		}

		relPath, _ := filepath.Rel(path, filePath)
		if relPath == "" {
			relPath = filepath.Base(filePath)
		}

		data, err := os.ReadFile(filePath)
		if err != nil {
			return fmt.Errorf("read %s: %w", filePath, err)
		}

		files = append(files, FileToSend{
			Name:    relPath,
			Size:    info.Size(),
			Mode:    FileModeToUnixMode(info.Mode()),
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
	files, err := sc.collectFilesToSend(localPath)
	if err != nil {
		return err
	}

	sc.stats.FilesScanned = len(files)

	if err := sc.sender.SendFileList(files); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}

	for _, file := range files {
		if len(file.Data) == 0 {
			continue
		}

		if sc.verbose {
			fmt.Printf("  %s: %d bytes\n", file.Name, len(file.Data))
		}

		meta, err := sc.sender.ReadBlockMetadata()
		if err != nil {
			return fmt.Errorf("read block metadata for %s: %w", file.Name, err)
		}

		if err := sc.sender.SendTokens(meta, file.Data); err != nil {
			return fmt.Errorf("send tokens for %s: %w", file.Name, err)
		}

		sc.stats.FilesCopied++
		sc.stats.TotalSize += int64(len(file.Data))
		sc.stats.BytesCopied += int64(len(file.Data))
	}

	return nil
}

func (sc *SyncCoordinator) printStats() {
	duration := sc.stats.EndTime.Sub(sc.stats.StartTime)

	fmt.Printf("\n[gosync] Delta Sync Statistics:\n")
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
