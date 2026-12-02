package rsync

import (
	"fmt"
	"os"
	"path/filepath"
)

// BackupMode 描述 --backup 的落盘策略（对齐 rsync 原版语义）：
//
//	--backup                   备份到同目录，文件名加 suffix（默认 "~"）
//	--backup --backup-dir=DIR  备份到 DIR 下、保留相对路径，文件名不加后缀
//	上述两者再叠加 --suffix=S  备份到 DIR 下、保留相对路径、文件名再加后缀 S
//
// chooseBackupSuffix 负责解析"是否显式给了 suffix"：原版在指定 backup-dir
// 且用户未显式给 --suffix 时把 suffix 置空（备份保留原名）。
type BackupMode struct {
	Enabled bool
	Dir     string // 备份根目录（绝对路径或相对 outputDir），为空表示同目录加后缀
	Suffix  string // 备份后缀；Dir 非空且用户未显式给 suffix 时为空
}

// newBackupMode 由选项构造备份策略，对齐原版 rsync 的 suffix 默认值：
//   - 未给 --suffix 且给了 --backup-dir：备份保留原名（suffix=""）
//   - 未给 --suffix 且未给 --backup-dir：同目录加默认后缀 "~"
//   - 显式给了 --suffix：一律用给定值
func newBackupMode(enabled bool, dir, suffix string) BackupMode {
	if !enabled {
		return BackupMode{}
	}
	if suffix == "" && dir == "" {
		suffix = "~"
	}
	return BackupMode{Enabled: true, Dir: dir, Suffix: suffix}
}

// backupPathFor 计算某个相对路径条目的备份目标绝对路径。
//
//	rel 为相对传输根目录的斜杠路径（如 "sub/a.txt"）。
//	abs 为该条目在当前本地树中的绝对路径。
//	outputDir 为接收端根目录，用于解析相对 backup-dir。
func (b BackupMode) backupPathFor(rel, abs, outputDir string) string {
	if b.Dir == "" {
		return abs + b.Suffix
	}
	dir := b.Dir
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(outputDir, dir)
	}
	return filepath.Join(dir, filepath.FromSlash(rel)) + b.Suffix
}

// backupExisting 在文件被覆盖或删除之前，把 abs 处的现有条目移到备份位置。
// 若备份目标已存在，先移除（原版 rsync 会用新备份覆盖旧备份）。
// 返回 (是否执行了备份, 错误)。文件不存在时静默跳过。
func (b *Receiver) backupExisting(rel, abs string) (bool, error) {
	if !b.backup.Enabled {
		return false, nil
	}
	if _, err := os.Lstat(abs); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}

	backupAbs := b.backup.backupPathFor(rel, abs, b.outputDir)
	if err := os.MkdirAll(filepath.Dir(backupAbs), 0755); err != nil {
		return false, fmt.Errorf("create backup dir for %s: %w", rel, err)
	}
	// 目标已存在则先清掉，保证本次备份是最新副本。
	if err := os.RemoveAll(backupAbs); err != nil {
		return false, fmt.Errorf("clear old backup %s: %w", backupAbs, err)
	}
	if err := os.Rename(abs, backupAbs); err != nil {
		return false, fmt.Errorf("backup %s -> %s: %w", abs, backupAbs, err)
	}
	debugf("[BACKUP] %s -> %s\n", rel, backupAbs)
	return true, nil
}
