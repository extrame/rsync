package rsync

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DeleteTiming 对应 rsync 的 delete 时机家族（generator.c）。
type DeleteTiming int

const (
	DeleteTimingDefault DeleteTiming = iota // 未显式指定，按 --delete 处理（before）
	DeleteTimingBefore                      // --delete-before
	DeleteTimingDuring                      // --delete-during / --del
	DeleteTimingDelay                       // --delete-delay
	DeleteTimingAfter                       // --delete-after
)

// IsDelete 表示该 timing 隐含启用 --delete（C 里 delete-before/during/after 均置 delete_mode）。
func (t DeleteTiming) IsDelete() bool { return t != DeleteTimingDefault }

// deleteExtraneous 实现接收端 --delete：删除本地 outputDir 下存在、
// 但 sender 的 file list 中没有的条目。对应 C 版 generator.c 的
// delete_in_dir/do_delete_pass（这里采用 delete_before 语义：在 generator
// 循环开始前一次性比对整棵本地树，简单且与 NDX 循环解耦）。
//
// 参数 entries 是 sender 发来的 file list（已排序、去重、含 "." 顶层目录）。
// file list 中的名字以 "/" 分隔、相对传输根目录，与本地相对路径一一对应。
//
// 删除时按类型累计统计（对应 rsync stats.deleted_*），供收尾阶段
// NDX_DEL_STATS 上报。只统计"确实删除"的条目。
func (r *Receiver) deleteExtraneous(entries []FileEntry) error {
	// 构建 file list 名字集合。失活（去重后）条目也占槽位，名字仍有效。
	keep := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.Name == "." || e.Name == "" {
			continue
		}
		keep[filepath.ToSlash(e.Name)] = true
	}

	// 收集本地相对路径 -> 绝对路径 + 类型，按深度递减排序，保证先删子项再删目录。
	type item struct {
		rel  string
		abs  string
		info fs.FileInfo
	}
	// --backup-dir 位于传输目录内部时，备份树不属于传输内容，
	// 对齐原版 rsync 自动 exclude backup-dir 的行为，避免把旧备份
	// 当作多余条目再次删除（backup -> backup/backup 自我嵌套）。
	var skipBackupRoot string
	if r.backup.Enabled && r.backup.Dir != "" {
		bd := r.backup.Dir
		if !filepath.IsAbs(bd) {
			bd = filepath.Join(r.outputDir, bd)
		}
		bd = filepath.Clean(bd)
		root := filepath.Clean(r.outputDir)
		if bd != root && strings.HasPrefix(bd, root+string(os.PathSeparator)) {
			skipBackupRoot = bd
		}
	}
	var items []item
	err := filepath.WalkDir(r.outputDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if skipBackupRoot != "" && path == skipBackupRoot && d.IsDir() {
			return fs.SkipDir
		}
		rel, err := filepath.Rel(r.outputDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil // 传输根目录本身永不删除
		}
		// 过滤规则保护（receiver 视角）：被排除的条目不删除；
		// 排除的目录整棵剪枝（其子项也不收集，从而一并受保护）。
		// sender-side 专属规则（H/S）在此不生效（sideApplicable(false)）。
		if r.filterRules != nil && len(r.filterRules.Rules()) > 0 {
			switch r.filterRules.Check(rel, d.IsDir(), false) {
			case -1:
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		items = append(items, item{rel: rel, abs: path, info: info})
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk local tree for delete: %w", err)
	}

	// 深度大的先处理，保证目录在子项删空后才尝试删除。
	sort.Slice(items, func(i, j int) bool {
		return depthOf(items[i].rel) > depthOf(items[j].rel)
	})

	for _, it := range items {
		if keep[it.rel] {
			continue
		}
		mode := it.info.Mode()
		switch {
		case mode&os.ModeSymlink != 0:
			r.deletedSymlinks++
		case mode.IsDir():
			r.deletedDirs++
		case mode&os.ModeDevice != 0:
			r.deletedDevices++
		default:
			// 普通文件与命名管道/socket 等归入 files/specials。
			// rsync 把 fifo/socket 计入 deleted_specials。
			if mode&os.ModeNamedPipe != 0 || mode&os.ModeSocket != 0 {
				r.deletedSpecials++
			} else {
				r.deletedFiles++
			}
		}
		// --backup --delete：删除前先把条目移到备份位置（对齐原版
		// --backup 与 --delete 组合语义：被删文件进备份而非彻底消失）。
		backedUp, err := r.backupExisting(it.rel, it.abs)
		if err != nil {
			return err
		}
		if backedUp {
			debugf("[DELETE] backed up %s (%s) instead of removing\n", it.rel, modeType(mode))
			continue
		}
		debugf("[DELETE] remove %s (%s)\n", it.rel, modeType(mode))
		if err := os.RemoveAll(it.abs); err != nil {
			return fmt.Errorf("delete %s: %w", it.rel, err)
		}
	}

	// deleted_files 在 rsync 里是"非目录/符号链接/设备/特殊"的净数，
	// write_del_stats 第一个 varint = deleted_files - dirs - symlinks - devices - specials。
	// 这里 r.deletedFiles 已经只统计普通文件（净数），因此直接可用。
	return nil
}

// SendDelStats 按 C 版 write_del_stats（main.c:226）上报删除统计：
//
//	write_ndx(NDX_DEL_STATS) + 5 个 varint
//	  v1 = 普通文件数（deleted_files - dirs - symlinks - devices - specials 的净数）
//	  v2 = 目录数, v3 = 符号链接数, v4 = 设备数, v5 = 特殊文件数
//
// C sender 的 read_ndx_and_attrs 读到 NDX_DEL_STATS 会消费这 5 个 varint
// 并（am_sender && am_server 时）转发给 receiver，然后继续等后续 DONE。
func (r *Receiver) SendDelStats() error {
	var buf bytes.Buffer
	// NDX_DEL_STATS 用有符号 NDX 增量编码（与 write_ndx 一致，维护 prev 状态）
	if _, err := WriteNdx(&buf, NDX_DEL_STATS, &r.prevNdxPositive, &r.prevNdxNegative, r.proto >= 30); err != nil {
		return fmt.Errorf("encode NDX_DEL_STATS: %w", err)
	}
	// 第一个 varint 是普通文件净数（deletedFiles 已在 deleteExtraneous 中只计普通文件）
	vals := []int32{
		int32(r.deletedFiles),
		int32(r.deletedDirs),
		int32(r.deletedSymlinks),
		int32(r.deletedDevices),
		int32(r.deletedSpecials),
	}
	for _, v := range vals {
		buf.Write(EncodeVarint(v))
	}
	debugf("[DELETE] SendDelStats files=%d dirs=%d symlinks=%d devices=%d specials=%d\n",
		r.deletedFiles, r.deletedDirs, r.deletedSymlinks, r.deletedDevices, r.deletedSpecials)
	if _, err := WriteMultiplexed(r.writer, buf.Bytes()); err != nil {
		return fmt.Errorf("write del stats: %w", err)
	}
	r.flushWriter()
	return nil
}

// depthOf 返回以 "/" 分隔的相对路径深度。
func depthOf(rel string) int {
	n := 0
	for _, c := range rel {
		if c == '/' {
			n++
		}
	}
	return n
}

func modeType(mode fs.FileMode) string {
	switch {
	case mode&os.ModeSymlink != 0:
		return "symlink"
	case mode.IsDir():
		return "dir"
	case mode&os.ModeDevice != 0:
		return "device"
	case mode&os.ModeNamedPipe != 0:
		return "fifo"
	case mode&os.ModeSocket != 0:
		return "socket"
	default:
		return "file"
	}
}
