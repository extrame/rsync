package rsync

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/extrame/rsync/lib/filter"
	"github.com/extrame/rsync/lib/flist"
	"github.com/extrame/rsync/lib/remote"
	"github.com/extrame/rsync/lib/syscompat"
)

type RsyncOptions struct {
	// Password 是 rsync daemon 认证口令（--password-file / RSYNC_PASSWORD）。
	Password      string
	Archive       bool
	Recursive     bool
	Verbose       bool
	Quiet         bool
	DryRun        bool
	Compress      bool
	CompressLevel int
	// ChecksumChoice / CompressChoice 显式算法选择（--checksum-choice /
	// --compress-choice）；为空时走线上协商。
	ChecksumChoice string
	CompressChoice string
	// FilterRules 完整过滤规则集（--filter/--include/--exclude/... 按命令行
	// 顺序构建）；push 本地过滤 + wire 发送，pull 线上发送 + delete 保护。
	FilterRules    *filter.RuleSet
	DeleteExcluded bool
	// HardLinks -H：保留硬链接（push 分组编码 + 远端落盘；pull 解析 + 本地 link）
	HardLinks bool
	// Devices -D：设备/特殊文件保留（push 编码 rdev + 远端 mknod；pull 解析 + 本地创建）。
	// 上游 'D' 绑定 devices+specials，Specials 独立字段仅为 CLI 完整性保留。
	Devices  bool
	Specials bool
	// Xattrs -X：扩展属性（长值走摘要 + 二次请求完整传输）
	Xattrs bool
	// Acls -A：ACL（access + 目录 default）。
	Acls         bool
	Delete       bool
	Partial      bool
	PartialDir   string
	Backup       bool
	BackupDir    string
	Suffix       string
	Update       bool
	UpdateLinks  bool
	PlacementLog string
	Progress     bool
	// ProgressMode 由 --progress / --info=progress2 决定：
	// PerFile（单文件实时行）、Total（全局全量进度行）、Off。
	ProgressMode ProgressMode
	Checksum     bool
	Stats        bool
	// BwLimit --bwlimit：输出带宽上限（rsync 语义，默认单位 KB/s，支持
	// K/M/G/T 后缀）。client 侧对线路写限速，并以 server option 形式转发
	// 给远端 rsync（options.c:server_options 会转发 --bwlimit）。
	BwLimit string
	// Inplace --inplace：直接写目标文件（不做 tmp+rename）。
	Inplace bool
	// Append --append / AppendVerify --append-verify：把目标文件当作源文件
	// 的前缀，只传尾部字面数据；append-verify 用 file sum 校验已有字节，
	// 失败回退全量。append 隐含 inplace（对齐 options.c）。
	Append       bool
	AppendVerify bool
	// Sparse -S/--sparse：写文件时把长零区间写成稀疏洞；append 场景保留
	// 目标已有前缀（对齐 aee8f3d）。
	Sparse bool
	Links  bool
	// CopyLinks -L/--copy-links：把符号链接 dereference 成它指向的目标
	// （普通文件/目录），而不是传输链接本身。sender 端展开 file list，
	// 并以 -L 转发给远端 receiver 保证两端语义一致。
	CopyLinks bool
	// CopyDirLinks -k/--copy-dirlinks：仅把指向目录的符号链接 dereference。
	CopyDirLinks bool
	// KeepDirLinks -K/--keep-dirlinks：接收端保留目标端目录链接。
	KeepDirLinks bool
	// SafeLinks --safe-links：接收端丢弃指向传输树外的链接。
	SafeLinks bool
	// CopyUnsafeLinks --copy-unsafe-links：sender 端 deref 越界链接。
	CopyUnsafeLinks bool
	// DestBasis 是 --link-dest / --copy-dest / --compare-dest 的基准目录集合：
	// 目标端命中一致文件时硬链接 / 复制 / 跳过，而不是重新传输。
	DestBasis DestBasis
	// SizeFilter --max-size / --min-size：按文件大小跳过条目（对齐 generator.c）。
	SizeFilter SizeFilter
	// Budget --file-transfer-budget：本地拷贝准入的常规文件长度上限（对齐 305e73b）。
	// 零值 TransferBudget{} 的 Remaining==0 是合法零预算，必须显式初始化为
	// NoTransferBudget() 表示"未设置"，否则所有文件都会被拒绝。
	Budget TransferBudget
	// ModifyWindow --modify-window：mtime 比较容差（秒），默认 0。
	ModifyWindow int64
	// FilesFrom --files-from：按文件列表选择传输项（含隐含父目录）。
	FilesFrom FilesFrom
	// DeleteTiming / DelayUpdates：delete 时机家族与 --delay-updates。
	DeleteTiming DeleteTiming
	DelayUpdates bool
	// Timeout --timeout：I/O 空闲超时（秒），0 = 不启用。
	// 触发后以 ErrIOTimeout 结束本次传输（对齐 C 端 RERR_TIMEOUT=30）。
	Timeout int
	// StopTime --stop-at / --stop-after：绝对截止时间（纯 client 侧）。
	// 到点后以 ErrStopLimit 结束传输（对齐 C 端 RERR_TIMEOUT=30）。
	StopTime StopTime
	// StreamSource --stream-source / --stream-size / --stream-timeout：
	// 单个本地 FIFO 的精确流式传输（对齐 60b2ccf）。启用时 Sync 走专用
	// 路径，绕过远程与目录递归逻辑。
	StreamSource StreamSource
	Perms        bool
	Owner        bool
	Group        bool
	Times        bool
	Port         int
	Source       []string
	Destination  string
}

type Rsync struct {
	options *RsyncOptions
	stats   *SyncStats
}

type SyncStats struct {
	StartTime     time.Time
	EndTime       time.Time
	FilesScanned  int
	FilesCopied   int
	FilesSkipped  int
	BytesCopied   int64
	TotalSize     int64
	Errors        int
	BlocksMatched int
	BlocksSent    int
	// Detail 为 --stats 输出的原版 rsync 风格统计（push/pull 远端路径填充，
	// 本地拷贝路径为 nil）。
	Detail *TransferStats
}

func NewRsync(opts *RsyncOptions) *Rsync {
	// SizeFilter 零值 {0,0} 表示"只允许空文件"，与"未设置"不同；
	// 库调用方很可能不填这个字段，这里把零值归一化为未设置。
	if opts != nil && opts.SizeFilter == (SizeFilter{}) {
		opts.SizeFilter = NoSizeFilter()
	}
	// TransferBudget 零值 Remaining==0 是合法零预算；用 Set 标记区分未设置，
	// 库调用方不填该字段时归一化为"未设置"。
	if opts != nil && !opts.Budget.Set && opts.Budget.Remaining == 0 {
		opts.Budget = NoTransferBudget()
	}
	return &Rsync{
		options: opts,
		stats:   &SyncStats{},
	}
}

// appendModeOf 把 CLI 的 Append/AppendVerify 组合映射为协议 append 模式
// （0=off, 1=--append, 2=--append-verify；对齐 options.c 的 append_mode）。
func appendModeOf(o *RsyncOptions) int {
	switch {
	case o.AppendVerify:
		return 2
	case o.Append:
		return 1
	}
	return 0
}

func (r *Rsync) Printf(format string, args ...interface{}) {
	if r.options.Verbose && !r.options.Quiet {
		fmt.Printf("[rsync] "+format+"\n", args...)
	}
}

// checkStop 检查 --stop-at / --stop-after 截止时间是否到达。到点时打印
// C 端同款信息并返回 ErrStopLimit（main.go 映射 RERR_TIMEOUT=30）。
func (r *Rsync) checkStop() error {
	if r.options.StopTime.Reached() {
		fmt.Fprintln(os.Stderr, "stopping at requested limit")
		return ErrStopLimit
	}
	return nil
}

func (r *Rsync) Sync() error {
	if len(r.options.Source) == 0 {
		return fmt.Errorf("no source specified")
	}
	if r.options.Destination == "" {
		return fmt.Errorf("no destination specified")
	}

	r.stats.StartTime = time.Now()

	// --stream-source：单源单目标纯本地 FIFO 传输，走专用路径（对齐
	// upstream 60b2ccf）。CLI 已校验恰好一个本地源、本地目标与互斥选项；
	// 这里直接执行精确读 + EOF 校验 + 原子发布，不走远程/递归逻辑。
	if r.options.StreamSource.Enabled {
		source := r.options.Source[0]
		if err := SyncStreamSource(source, r.options.Destination, r.options.StreamSource); err != nil {
			return err
		}
		r.stats.FilesCopied = 1
		r.stats.BytesCopied = r.options.StreamSource.Size
		r.stats.TotalSize = r.options.StreamSource.Size
		r.stats.EndTime = time.Now()
		r.printStats()
		return nil
	}

	source := r.options.Source[0]

	if r.options.Archive {
		r.Printf("Archive mode enabled (-a)")
		r.options.Recursive = true
		r.options.Links = true
		r.options.Perms = true
		r.options.Owner = true
		r.options.Group = true
		r.options.Times = true
	}

	if r.options.Compress {
		r.Printf("Compression enabled (-z)")
	}

	if r.options.DryRun {
		r.Printf("DRY RUN - no files will be transferred")
	}

	if r.options.Verbose {
		r.Printf("starting synchronization")
		r.Printf("source: %s", source)
		r.Printf("destination: %s", r.options.Destination)
	}

	isRemote := remote.IsRemotePath(r.options.Destination) || remote.IsRemotePath(source)

	if isRemote {
		return r.syncRemote(source, r.options.Destination)
	}

	return r.syncLocal(source, r.options.Destination)
}

func (r *Rsync) syncLocal(source, dest string) error {
	fl := flist.New()

	if r.options.Recursive {
		if err := fl.ScanDirectory(source); err != nil {
			return fmt.Errorf("failed to scan source directory: %w", err)
		}
		r.stats.FilesScanned = fl.CountFiles()
		if r.options.Verbose {
			r.Printf("found %d files to process", fl.CountFiles())
		}
	} else {
		info, err := os.Stat(source)
		if err != nil {
			return fmt.Errorf("failed to stat source: %w", err)
		}
		fl.AddEntry(source, info, "")
		r.stats.FilesScanned = 1
	}

	if r.options.DryRun {
		for _, entry := range fl.Entries {
			// dry-run 同样对 proposed regular-file transfers 应用预算（对齐
			// rsync.1.md："A dry run applies the same budget to its proposed
			// file transfers"）——但不修改目标端。
			if r.options.Budget.Set && r.options.Budget.Refused {
				continue
			}
			if entry.FileType == flist.FileTypeRegular && r.options.SizeFilter.Allows(entry.Size) {
				srcPath := filepath.Join(source, entry.Name)
				dstPath := filepath.Join(dest, entry.Name)
				if !r.entryNeedsTransfer(entry, srcPath, dstPath) {
					continue // 未改变的文件不计入 dry-run 预算
				}
				if !r.options.Budget.Admit(entry.Name, entry.Size) {
					continue
				}
			}
			r.Printf("would sync: %s", entry.Name)
		}
		if r.options.Budget.Refused {
			return ErrBudgetRefused
		}
		return nil
	}

	// --delete（本地路径）：计算实际会传输的名字集合（应用 files-from /
	// max-min-size 过滤），据此删除目标端多余条目。delete-before 在传输前，
	// delete-after 在传输后；其余 timing 结果等价，按 before 处理。
	var deleteKeep map[string]bool
	deleteEnabled := r.options.Delete && r.options.Recursive
	if deleteEnabled {
		deleteKeep = make(map[string]bool, len(fl.Entries))
		for _, e := range fl.Entries {
			name := filepath.ToSlash(e.Name)
			if r.options.FilesFrom.Enabled() && name != "." && !r.options.FilesFrom.Allow[name] {
				continue
			}
			if e.FileType == flist.FileTypeRegular && !r.options.SizeFilter.Allows(e.Size) {
				continue
			}
			deleteKeep[name] = true
		}
		if r.options.DeleteTiming != DeleteTimingAfter {
			if err := localDeleteExtraneous(dest, deleteKeep); err != nil {
				return err
			}
		}
	}

	if r.options.Recursive {
		if err := r.syncDirectory(source, dest, fl); err != nil {
			return err
		}
	} else {
		if err := r.syncFile(source, dest); err != nil {
			return err
		}
	}

	if deleteEnabled && r.options.DeleteTiming == DeleteTimingAfter {
		if err := localDeleteExtraneous(dest, deleteKeep); err != nil {
			return err
		}
	}

	r.stats.EndTime = time.Now()
	r.printStats()

	// --file-transfer-budget：即使被拒前已准入的文件全部完成，只要发生过
	// 预算拒绝，就以 RERR_PARTIAL=23 结束（对齐 C 端 exit status 23）。
	if r.options.Budget.Refused {
		return ErrBudgetRefused
	}
	return nil
}

// entryNeedsTransfer 判断一个常规文件是否真的需要传输（对齐 C 端 generator.c
// 的 destination_quick_check_ok）：目标不存在或不是常规文件 → 需要；-u 且目标
// 不旧于源 → 不需要；size 或 mtime（含 --modify-window 容差）不同 → 需要；
// --checksum 时内容不同 → 需要。仅用于 --file-transfer-budget 的准入计数，
// 使预算只对"实际会传输的文件"生效。
func (r *Rsync) entryNeedsTransfer(entry *flist.FileEntry, srcPath, dstPath string) bool {
	dstInfo, err := os.Stat(dstPath)
	if err != nil {
		return true // 目标不存在
	}
	if !dstInfo.Mode().IsRegular() {
		return true // 目标是目录/符号链接等，需替换
	}
	if r.options.Update && !entry.Mtime.After(dstInfo.ModTime()) {
		return false // -u：目标不旧于源，跳过
	}
	if entry.Size != dstInfo.Size() {
		return true
	}
	if !sameTime(entry.Mtime.Unix(), dstInfo.ModTime().Unix(), r.options.ModifyWindow) {
		return true
	}
	if r.options.Checksum && !r.compareFiles(srcPath, dstPath) {
		return true
	}
	return false
}

func (r *Rsync) syncDirectory(source, dest string, fl *flist.FileList) error {
	for _, entry := range fl.Entries {
		// --file-transfer-budget：第一个装不下的文件被拒后，不再调度任何
		// 后续条目（含目录/符号链接）——对齐 C 端 "no further files will
		// be scheduled" 与 "later directories are not created or replaced"。
		if r.options.Budget.Set && r.options.Budget.Refused {
			continue
		}
		// --files-from：只处理列表中的条目（及其隐含父目录）。
		if r.options.FilesFrom.Enabled() {
			if entry.Name != "." && !r.options.FilesFrom.Allow[filepath.ToSlash(entry.Name)] {
				continue
			}
		}
		srcPath := filepath.Join(source, entry.Name)
		dstPath := filepath.Join(dest, entry.Name)

		if r.options.Verbose {
			fmt.Printf("%s\n", entry.Name)
		}

		switch entry.FileType {
		case flist.FileTypeDirectory:
			if err := os.MkdirAll(dstPath, entry.Mode.Perm()); err != nil && !os.IsExist(err) {
				r.stats.Errors++
				r.Printf("failed to create directory %s: %v", dstPath, err)
			} else {
				if r.options.Times {
					os.Chtimes(dstPath, entry.Mtime, entry.Mtime)
				}
				if r.options.Verbose {
					fmt.Printf("created directory: %s\n", dstPath)
				}
			}

		case flist.FileTypeRegular:
			// --max-size / --min-size：跳过过大/过小的普通文件。
			if !r.options.SizeFilter.Allows(entry.Size) {
				r.stats.FilesSkipped++
				continue
			}
			// --file-transfer-budget：只对"确实需要传输"的文件按完整长度准入
			// （未改变的文件不计数、不传输，对齐 rsync.1.md："Unchanged files
			// do not count"）。装不下则跳过该文件，不修改目标端已存在的条目，
			// 并停止调度后续文件（见循环开头）。
			if r.options.Budget.Set {
				if !r.entryNeedsTransfer(entry, srcPath, dstPath) {
					r.stats.FilesSkipped++
					continue
				}
				if !r.options.Budget.Admit(entry.Name, entry.Size) {
					r.stats.FilesSkipped++
					continue
				}
			}
			// --link-dest / --copy-dest / --compare-dest：基准中已有一致文件时
			// 硬链接 / 复制 / 跳过，而不是重新复制。
			if !r.options.DestBasis.Empty() {
				handled, err := r.options.DestBasis.TryBasis(
					dest, entry.Name, dstPath, entry.Size, entry.Mtime.Unix(), srcPath, r.options.Checksum)
				if err != nil {
					r.stats.Errors++
					r.Printf("dest-basis %s: %v", entry.Name, err)
				} else if handled {
					r.stats.FilesSkipped++
					if r.options.Verbose {
						fmt.Printf("reused from dest-basis: %s\n", entry.Name)
					}
					continue
				}
			}
			if err := r.syncFile(srcPath, dstPath); err != nil {
				r.stats.Errors++
				r.Printf("failed to sync %s: %v", srcPath, err)
			} else {
				r.stats.FilesCopied++
				if r.options.Verbose {
					fmt.Printf("synced: %s (%d bytes)\n", entry.Name, entry.Size)
				}
			}

		case flist.FileTypeSymlink:
			if err := os.Symlink(entry.LinkTarget, dstPath); err != nil && !os.IsExist(err) {
				r.stats.Errors++
				r.Printf("failed to create symlink %s: %v", dstPath, err)
			} else if r.options.Verbose {
				fmt.Printf("created symlink: %s -> %s\n", dstPath, entry.LinkTarget)
			}
		}
	}

	return nil
}

func (r *Rsync) syncFile(src, dst string) error {
	// --stop-at / --stop-after：到达截止时间后停止（对齐 C 端 io.c:944
	// 打印 "stopping at requested limit" 后 RERR_TIMEOUT=30 退出）。
	if err := r.checkStop(); err != nil {
		return err
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}

	dstDir := filepath.Dir(dst)
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return fmt.Errorf("failed to create destination directory: %w", err)
	}

	if r.options.Update {
		if dstInfo, err := os.Stat(dst); err == nil {
			if !srcInfo.ModTime().After(dstInfo.ModTime()) {
				r.stats.FilesSkipped++
				r.Printf("skipped (not newer): %s", src)
				return nil
			}
		}
	}

	if r.options.Checksum {
		if r.compareFiles(src, dst) {
			r.stats.FilesSkipped++
			r.Printf("skipped (identical): %s", src)
			return nil
		}
	}

	if r.options.Verbose {
		fmt.Printf("copying: %s -> %s\n", src, dst)
	}

	r.stats.BytesCopied += srcInfo.Size()
	r.stats.TotalSize += srcInfo.Size()

	return r.copyFile(src, dst)
}

func (r *Rsync) copyFile(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}

	if r.options.Sparse && syscompat.SparseSupported() {
		// 纯本地 --sparse：整文件读入后稀疏写（长零区间成洞）。本地拷贝
		// 路径目前不支持 --append（既有边界），prefixLen=0。
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if _, _, err := syscompat.WriteSparseFile(dst, data, srcInfo.Mode().Perm(), 0); err != nil {
			return err
		}
		return os.Chmod(dst, srcInfo.Mode().Perm())
	}

	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()

	if r.options.Compress {
		fmt.Printf("  [using compression]\n")
	}

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}

	return os.Chmod(dst, srcInfo.Mode().Perm())
}

func (r *Rsync) compareFiles(file1, file2 string) bool {
	f1, err := os.Open(file1)
	if err != nil {
		return false
	}
	defer f1.Close()

	f2, err := os.Open(file2)
	if err != nil {
		return false
	}
	defer f2.Close()

	buf1 := make([]byte, 4096)
	buf2 := make([]byte, 4096)

	for {
		n1, err1 := f1.Read(buf1)
		n2, err2 := f2.Read(buf2)

		if n1 != n2 || !bytes.Equal(buf1[:n1], buf2[:n2]) {
			return false
		}

		if err1 == io.EOF && err2 == io.EOF {
			break
		}
	}

	return true
}

func (r *Rsync) printStats() {
	duration := r.stats.EndTime.Sub(r.stats.StartTime)

	// --stats：原版 rsync 风格统计块（替换默认的自定义统计）
	if r.options.Stats && r.stats.Detail != nil {
		r.stats.Detail.Duration = duration
		fmt.Print(r.stats.Detail.Format())
		return
	}

	fmt.Printf("\n[rsync] Transfer Statistics:\n")
	fmt.Printf("  Duration: %v\n", duration)
	fmt.Printf("  Files scanned: %d\n", r.stats.FilesScanned)
	fmt.Printf("  Files copied: %d\n", r.stats.FilesCopied)
	fmt.Printf("  Files skipped: %d\n", r.stats.FilesSkipped)
	fmt.Printf("  Bytes transferred: %d\n", r.stats.BytesCopied)
	fmt.Printf("  Total size: %d bytes\n", r.stats.TotalSize)

	if r.stats.TotalSize > 0 {
		ratio := float64(r.stats.BytesCopied) / float64(r.stats.TotalSize) * 100
		fmt.Printf("  Transfer ratio: %.1f%%\n", ratio)
	}

	if r.stats.Errors > 0 {
		fmt.Printf("  Errors: %d\n", r.stats.Errors)
	}
}

// localDeleteExtraneous 删除 dest 下存在、但 keep 集合中名字不在的条目
// （对应 C 版 delete_in_dir）。按深度递减删除，保证先删子项再删目录。
// keep 的名字是相对传输根的 Unix 风格路径；传输根 "." 永不删除。
func localDeleteExtraneous(dest string, keep map[string]bool) error {
	root := filepath.Clean(dest)
	type item struct {
		rel string
		abs string
		dir bool
	}
	var items []item
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		items = append(items, item{rel: rel, abs: path, dir: d.IsDir()})
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan dest for delete: %w", err)
	}
	sort.Slice(items, func(i, j int) bool {
		return strings.Count(items[i].rel, "/") > strings.Count(items[j].rel, "/")
	})
	for _, it := range items {
		if keep[it.rel] {
			continue
		}
		if err := os.RemoveAll(it.abs); err != nil {
			return fmt.Errorf("delete %s: %w", it.rel, err)
		}
	}
	return nil
}
