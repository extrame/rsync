package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/extrame/rsync/lib/filter"
)

type Options struct {
	ShowHelp     bool
	ShowVersion  bool
	Verbose      int
	Quiet        bool
	Archive      bool
	Recursive    bool
	Relative     bool
	Update       bool
	UpdateLinks  bool
	PlacementLog string
	Delete       bool
	// delete-timing：--delete-before/during/delay/after（互斥；0=未指定=默认）
	DeleteBefore bool
	DeleteDuring bool
	DeleteDelay  bool
	DeleteAfter  bool
	// --delay-updates：更新先落临时目录，传输结束后统一替换。
	DelayUpdates bool
	DryRun       bool
	Compress     bool
	// --checksum-choice / --compress-choice 显式算法选择。
	ChecksumChoice string
	CompressChoice string
	Progress       bool
	// --info=... 细粒度信息开关；目前支持 progress2（全局全量进度行）
	Info          string
	InfoProgress2 bool
	Partial       bool
	PartialDir    string
	WholeFile     bool
	Checksum      bool
	Inplace       bool
	Append        bool
	AppendVerify  bool
	// Sparse -S/--sparse：写文件时把长零区间写成稀疏洞；与 --inplace /
	// --append 组合时保留目标已有前缀（对齐 aee8f3d）。
	Sparse bool
	Backup        bool
	BackupDir     string
	Suffix        string
	Links         bool
	CopyLinks     bool
	// -k/--copy-dirlinks：仅把“指向目录”的符号链接 dereference 成目录。
	CopyDirLinks bool
	// -K/--keep-dirlinks：接收端把已存在的“指向目录的符号链接”当作目录，
	// 把内容写进其目标，而不是替换成真实目录。
	KeepDirLinks bool
	// --safe-links：接收端丢弃指向传输树外部的符号链接。
	SafeLinks bool
	// --copy-unsafe-links：把指向传输树外部的符号链接 dereference 成目标。
	CopyUnsafeLinks bool
	// 增量备份基准目录（相对目标目录或绝对路径），可重复指定：
	//   --link-dest    命中时硬链接到基准文件
	//   --copy-dest    命中时从基准复制
	//   --compare-dest 命中时只比较、不落地
	LinkDest       []string
	CopyDest       []string
	CompareDest    []string
	Perms          bool
	Times          bool
	Owner          bool
	Group          bool
	Devices        bool
	Specials       bool
	Xattrs         bool
	Acls           bool
	Existing       bool
	IgnoreExisting bool
	MaxSize        string
	MinSize        string
	// FileTransferBudget --file-transfer-budget：本地拷贝准入的常规文件
	// 完整长度上限（纯 local 选项，不转发 server）。
	FileTransferBudget string
	// ModifyWindow --modify-window/-@：mtime 比较容差（秒）；0 为精确比较。
	ModifyWindow int
	BwLimit      string
	Timeout      int
	// StopAt / StopAfter：--stop-at=y-m-dTh:m / --stop-after=MINS（别名 --time-limit）。
	// 都是纯 client 侧选项，归约为绝对截止时间后在 IO 读循环检查。
	StopAt    string
	StopAfter string
	// StreamSource / StreamSize / StreamTimeout：--stream-source 单 FIFO 精确
	// 流式传输家族（对齐 60b2ccf）。StreamTimeout 默认 30 秒。
	StreamSource   bool
	StreamSize     string
	StreamTimeout  int
	Stats          bool
	ItemizeChanges bool
	Rsh            string
	Port           int
	PasswordFile   string
	Exclude        []string
	Include        []string
	ExcludeFrom    []string
	IncludeFrom    []string
	Filter         []string
	CvsExclude     bool
	DeleteExcluded bool
	HardLinks      bool
	FilesFrom      string
	From0          bool
	// FilterRules 是按命令行出现顺序构建的完整过滤规则集
	//（--filter/--include/--exclude/... 交叉顺序保留），push 本地过滤、
	// pull 线上发送与 delete 保护共用。运行时字段，不对应单个 flag。
	FilterRules *filter.RuleSet
	Source      []string
	Destination string
}

type Parser struct {
	cmd     *cobra.Command
	options *Options
	rawArgs []string
}

func NewParser(args []string) (*Parser, error) {
	p := &Parser{
		options: &Options{},
		rawArgs: args,
	}

	p.cmd = &cobra.Command{
		Use:   "rsync [OPTIONS] SOURCE... DESTINATION",
		Short: "rsync — a fast, versatile file copying tool (Go implementation)",
		Long: `rsync is a Go reimplementation of the rsync file synchronization tool.

WARNING: This is NOT a complete implementation of rsync.
Many features are not yet available. Use with caution.

Quick install:
  go install github.com/extrame/rsync/cmd/rsync@latest

Core features:
  - Local and remote file synchronization via SSH
  - Delta transfer with checksum matching
  - Compressed transmission (-z)
  - Archive mode (-a)`,
		SilenceUsage:       true,
		SilenceErrors:      true,
		DisableFlagParsing: false,
		Args:               cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			p.options.Source = args[:len(args)-1]
			p.options.Destination = args[len(args)-1]
			return nil
		},
	}

	p.setupFlags()
	// cobra.Execute() 默认解析 os.Args[1:]，CLI 下恰好等价，但测试与库
	// 调用方传入的是完整 argv——显式 SetArgs 让解析源与入参一致。
	if len(args) > 1 {
		p.cmd.SetArgs(args[1:])
	} else {
		p.cmd.SetArgs([]string{})
	}
	return p, nil
}

func (p *Parser) setupFlags() {
	fs := p.cmd.Flags()

	fs.BoolVarP(&p.options.ShowHelp, "help", "h", false, "show help")
	fs.BoolVar(&p.options.ShowVersion, "version", false, "show version")
	fs.CountVarP(&p.options.Verbose, "verbose", "v", "increase verbosity")
	fs.BoolVarP(&p.options.Quiet, "quiet", "q", false, "suppress non-error messages")
	fs.BoolVarP(&p.options.DryRun, "dry-run", "n", false, "perform a trial run")
	fs.BoolVarP(&p.options.Progress, "progress", "P", false, "show progress during transfer")
	// 复刻原版 rsync --info=progress2：全局单行全量进度（总字节/百分比/速率/xfr#/to-chk）
	fs.StringVar(&p.options.Info, "info", "", "fine-grained informational verbosity (supported: progress2)")
	fs.BoolVarP(&p.options.Archive, "archive", "a", false, "archive mode")
	fs.BoolVarP(&p.options.Recursive, "recursive", "r", false, "recurse into directories")
	fs.BoolVarP(&p.options.Relative, "relative", "R", false, "use relative paths")
	fs.BoolVarP(&p.options.Update, "update", "u", false, "skip newer files")
	// 复刻官方 rsync 88610d3：--update-links 独立于 -u，仅作用于符号链接——
	// 目标端存在 mtime 更新的同名链接时跳过替换。
	fs.BoolVar(&p.options.UpdateLinks, "update-links", false, "skip newer destination symlinks independently of --update")
	// 复刻官方 rsync 30f649d：--placement-log 由 receiver 记录已落到最终
	// 文件名的普通文件清单（每行一个相对路径），供监控进程做后处理。
	fs.StringVar(&p.options.PlacementLog, "placement-log", "", "log files that reached their final destination name to FILE")
	fs.BoolVar(&p.options.Delete, "delete", false, "delete extraneous files")
	fs.BoolVar(&p.options.DeleteBefore, "delete-before", false, "delete before transfer")
	fs.BoolVar(&p.options.DeleteDuring, "delete-during", false, "delete during transfer")
	fs.BoolVar(&p.options.DeleteDelay, "delete-delay", false, "delete after transfer, during it")
	fs.BoolVar(&p.options.DeleteAfter, "delete-after", false, "delete after transfer")
	fs.BoolVar(&p.options.DelayUpdates, "delay-updates", false, "put all updated files into place at end")
	fs.BoolVar(&p.options.DeleteExcluded, "delete-excluded", false, "also delete excluded files on the receiving side")
	fs.BoolVarP(&p.options.HardLinks, "hard-links", "H", false, "preserve hard links")
	fs.BoolVarP(&p.options.Compress, "compress", "z", false, "compress data")
	fs.StringVar(&p.options.ChecksumChoice, "checksum-choice", "", "checksum algorithm (xxh128/xxh3/xxh64/md5); default: negotiate")
	fs.StringVar(&p.options.CompressChoice, "compress-choice", "", "compression algorithm (zstd/lz4/zlib); default: negotiate")
	fs.BoolVar(&p.options.WholeFile, "whole-file", false, "copy whole file")
	fs.BoolVar(&p.options.Checksum, "checksum", false, "skip based on checksum")
	fs.BoolVar(&p.options.Partial, "partial", false, "keep partial files")
	fs.StringVar(&p.options.PartialDir, "partial-dir", "", "partial file directory")
	fs.BoolVar(&p.options.Inplace, "inplace", false, "update files in-place")
	// --append / --append-verify：目标文件当作源文件前缀，只传尾部字面数据；
	// verify 用 file sum 校验已有字节，失败回退全量。append 隐含 inplace。
	fs.BoolVar(&p.options.Append, "append", false, "append data onto shorter files (implies --inplace)")
	fs.BoolVar(&p.options.AppendVerify, "append-verify", false, "like --append, but verify existing data (old w/ --append)")
	fs.BoolVarP(&p.options.Sparse, "sparse", "S", false, "transform holes into sparse files")
	fs.BoolVar(&p.options.Backup, "backup", false, "make backups (default suffix ~)")
	fs.StringVar(&p.options.BackupDir, "backup-dir", "", "backup directory")
	fs.StringVar(&p.options.Suffix, "suffix", "", "backup suffix (default ~, or empty with --backup-dir)")
	fs.BoolVarP(&p.options.Links, "links", "l", false, "copy symlinks as symlinks")
	fs.BoolVarP(&p.options.CopyLinks, "copy-links", "L", false, "transform symlinks into referent files/dirs")
	fs.BoolVarP(&p.options.CopyDirLinks, "copy-dirlinks", "k", false, "transform symlink to a dir into referent dir")
	fs.BoolVarP(&p.options.KeepDirLinks, "keep-dirlinks", "K", false, "treat symlinked dir on receiver as dir")
	fs.BoolVar(&p.options.SafeLinks, "safe-links", false, "ignore symlinks that point outside the copied tree")
	fs.BoolVar(&p.options.CopyUnsafeLinks, "copy-unsafe-links", false, "transform unsafe symlinks into referent files")
	fs.StringArrayVar(&p.options.LinkDest, "link-dest", nil, "hardlink unchanged files from DIR")
	fs.StringArrayVar(&p.options.CopyDest, "copy-dest", nil, "copy unchanged files from DIR")
	fs.StringArrayVar(&p.options.CompareDest, "compare-dest", nil, "skip transferring files unchanged vs DIR")
	fs.BoolVarP(&p.options.Perms, "perms", "p", false, "preserve permissions")
	fs.BoolVarP(&p.options.Times, "times", "t", false, "preserve times")
	fs.BoolVarP(&p.options.Owner, "owner", "o", false, "preserve owner")
	fs.BoolVarP(&p.options.Group, "group", "g", false, "preserve group")
	fs.BoolVar(&p.options.Devices, "devices", false, "preserve devices")
	fs.BoolVar(&p.options.Specials, "specials", false, "preserve specials")
	fs.BoolVarP(&p.options.Devices, "D", "D", false, "preserve devices and specials (-D)")
	fs.BoolVarP(&p.options.Xattrs, "xattrs", "X", false, "preserve extended attributes")
	fs.BoolVarP(&p.options.Acls, "acls", "A", false, "preserve ACLs")
	fs.BoolVar(&p.options.Existing, "existing", false, "skip creating new files")
	fs.BoolVar(&p.options.IgnoreExisting, "ignore-existing", false, "skip existing files")
	fs.StringVar(&p.options.MaxSize, "max-size", "", "max file size")
	fs.StringVar(&p.options.MinSize, "min-size", "", "min file size")
	fs.StringVar(&p.options.FileTransferBudget, "file-transfer-budget", "", "limit total admitted regular-file length (local copy only)")
	fs.IntVarP(&p.options.ModifyWindow, "modify-window", "@", 0, "mtime comparison window in seconds")
	fs.StringVar(&p.options.BwLimit, "bwlimit", "", "bandwidth limit")
	fs.IntVar(&p.options.Timeout, "timeout", 0, "I/O timeout")
	fs.StringVar(&p.options.StopAt, "stop-at", "", "stop rsync at the specified point in time")
	fs.StringVar(&p.options.StopAfter, "stop-after", "", "stop rsync after MINS minutes have elapsed")
	fs.StringVar(&p.options.StopAfter, "time-limit", "", "earlier name for --stop-after")
	fs.BoolVar(&p.options.StreamSource, "stream-source", false, "copy a local FIFO as a regular file (Linux)")
	fs.StringVar(&p.options.StreamSize, "stream-size", "", "exact byte count expected from the FIFO")
	fs.IntVar(&p.options.StreamTimeout, "stream-timeout", 30, "maximum wait for FIFO data or EOF (seconds)")
	fs.BoolVar(&p.options.Stats, "stats", false, "show stats")
	fs.BoolVarP(&p.options.ItemizeChanges, "itemize-changes", "i", false, "itemize changes")
	fs.StringVarP(&p.options.Rsh, "rsh", "e", "", "specify remote shell")
	fs.IntVar(&p.options.Port, "port", 0, "remote port")
	fs.StringVar(&p.options.PasswordFile, "password-file", "", "password file")
	fs.StringArrayVar(&p.options.Exclude, "exclude", nil, "exclude pattern")
	fs.StringArrayVar(&p.options.Include, "include", nil, "include pattern")
	fs.StringArrayVar(&p.options.ExcludeFrom, "exclude-from", nil, "exclude from file")
	fs.StringArrayVar(&p.options.IncludeFrom, "include-from", nil, "include from file")
	fs.StringArrayVarP(&p.options.Filter, "filter", "f", nil, "add a filter rule (rsync filter syntax)")
	fs.BoolVarP(&p.options.CvsExclude, "cvs-exclude", "C", false, "CVS exclude")
	fs.StringVar(&p.options.FilesFrom, "files-from", "", "files from file")
	fs.BoolVar(&p.options.From0, "from0", false, "null-terminated filenames")
}

func (p *Parser) Parse() (*Options, error) {
	if err := p.cmd.Execute(); err != nil {
		return nil, err
	}

	// 过滤规则必须按命令行出现顺序构建（--include/--exclude/--filter 的
	// 交叉顺序决定语义）。cobra/pflag 不保留跨 flag 顺序，这里用 pflag
	// 自身的 arity 信息预扫原始 argv 重建顺序。
	if err := p.buildFilterRules(); err != nil {
		return nil, err
	}

	if p.options.Archive {
		p.options.Recursive = true
		p.options.Perms = true
		p.options.Links = true
		p.options.Times = true
		p.options.Group = true
		p.options.Owner = true
		p.options.Devices = true
		p.options.Specials = true
	}

	// 传输模式冲突校验（对齐 options.c:2399-2440）：
	//   --append/-verify 与 --whole-file 互斥（append 依赖逐文件增量请求）
	//   --append/-verify 隐含 --inplace
	//   inplace/append 与 --partial-dir 互斥（inplace 直接写目标文件，
	//   partial-dir 的副本恢复语义无法共存）
	if p.options.AppendVerify {
		p.options.Append = true
	}
	if p.options.Append {
		if p.options.WholeFile {
			return nil, fmt.Errorf("--append cannot be used with --whole-file")
		}
		p.options.Inplace = true
	}
	if p.options.Inplace && p.options.PartialDir != "" {
		return nil, fmt.Errorf("--%s cannot be used with --partial-dir",
			map[bool]string{true: "append", false: "inplace"}[p.options.Append])
	}

	// 解析 --info=progress2（逗号/空格分隔，兼容原版语法）。
	// progress2 优先于 --progress（对齐原版：progress2 覆盖 progress1 行为）。
	if p.options.Info != "" {
		for _, tok := range strings.FieldsFunc(p.options.Info, func(r rune) bool {
			return r == ',' || r == ' '
		}) {
			switch tok {
			case "progress2":
				p.options.InfoProgress2 = true
			case "progress":
				p.options.Progress = true
			}
		}
	}

	return p.options, nil
}

func (p *Parser) PrintHelp() error {
	return p.cmd.Help()
}

func BuildArgv(options *Options, source []string, dest string) []string {
	var argv []string

	if options.Verbose > 0 {
		for i := 0; i < options.Verbose; i++ {
			argv = append(argv, "-v")
		}
	}
	if options.Quiet {
		argv = append(argv, "-q")
	}
	if options.DryRun {
		argv = append(argv, "-n")
	}
	if options.Archive {
		argv = append(argv, "-a")
	}
	if options.Recursive {
		argv = append(argv, "-r")
	}
	if options.Compress {
		argv = append(argv, "-z")
	}
	if options.Links {
		argv = append(argv, "-l")
	}
	if options.Perms {
		argv = append(argv, "-p")
	}
	if options.Times {
		argv = append(argv, "-t")
	}
	if options.Owner {
		argv = append(argv, "-o")
	}
	if options.Group {
		argv = append(argv, "-g")
	}
	if options.Progress {
		argv = append(argv, "-P")
	}
	if options.Update {
		argv = append(argv, "-u")
	}

	if options.WholeFile {
		argv = append(argv, "--whole-file")
	}
	if options.Checksum {
		argv = append(argv, "--checksum")
	}
	if options.ChecksumChoice != "" {
		argv = append(argv, "--checksum-choice="+options.ChecksumChoice)
	}
	if options.CompressChoice != "" {
		argv = append(argv, "--compress-choice="+options.CompressChoice)
	}
	if options.Inplace {
		argv = append(argv, "--inplace")
	}
	if options.Delete {
		argv = append(argv, "--delete")
	}
	if options.DeleteBefore {
		argv = append(argv, "--delete-before")
	}
	if options.DeleteDuring {
		argv = append(argv, "--delete-during")
	}
	if options.DeleteDelay {
		argv = append(argv, "--delete-delay")
	}
	if options.DeleteAfter {
		argv = append(argv, "--delete-after")
	}
	if options.DelayUpdates {
		argv = append(argv, "--delay-updates")
	}
	if options.Partial {
		argv = append(argv, "--partial")
	}
	if options.PartialDir != "" {
		argv = append(argv, "--partial-dir="+options.PartialDir)
	}
	if options.Backup {
		argv = append(argv, "--backup")
	}
	if options.BackupDir != "" {
		argv = append(argv, "--backup-dir="+options.BackupDir)
	}
	if options.Suffix != "" {
		argv = append(argv, "--suffix="+options.Suffix)
	}
	if options.CopyLinks {
		argv = append(argv, "--copy-links")
	}
	for _, d := range options.LinkDest {
		argv = append(argv, "--link-dest="+d)
	}
	for _, d := range options.CopyDest {
		argv = append(argv, "--copy-dest="+d)
	}
	for _, d := range options.CompareDest {
		argv = append(argv, "--compare-dest="+d)
	}
	if options.Existing {
		argv = append(argv, "--existing")
	}
	if options.IgnoreExisting {
		argv = append(argv, "--ignore-existing")
	}
	if options.MaxSize != "" {
		argv = append(argv, "--max-size="+options.MaxSize)
	}
	if options.MinSize != "" {
		argv = append(argv, "--min-size="+options.MinSize)
	}
	if options.ModifyWindow != 0 {
		argv = append(argv, fmt.Sprintf("--modify-window=%d", options.ModifyWindow))
	}
	if options.BwLimit != "" {
		argv = append(argv, "--bwlimit="+options.BwLimit)
	}
	if options.Timeout > 0 {
		argv = append(argv, fmt.Sprintf("--timeout=%d", options.Timeout))
	}
	if options.Stats {
		argv = append(argv, "--stats")
	}
	if options.ItemizeChanges {
		argv = append(argv, "-i")
	}
	if options.Devices {
		argv = append(argv, "--devices")
	}
	if options.Specials {
		argv = append(argv, "--specials")
	}
	if options.Xattrs {
		argv = append(argv, "--xattrs")
	}
	if options.Acls {
		argv = append(argv, "--acls")
	}

	// filter 规则不经 argv 转发：官方 rsync 的 server_options 不携带
	// --exclude/--include/--filter，规则由客户端通过 socket 在 file list
	// 之前发送（exclude.c:send_filter_list → recv_filter_list）。
	// --cvs-exclude 例外：官方转发 'C' 短项，由远端自行展开 CVS 列表。
	if options.CvsExclude {
		argv = append(argv, "--cvs-exclude")
	}
	if options.FilesFrom != "" {
		argv = append(argv, "--files-from="+options.FilesFrom)
	}
	if options.From0 {
		argv = append(argv, "--from0")
	}
	if options.Rsh != "" {
		argv = append(argv, "-e="+options.Rsh)
	}
	if options.Port > 0 {
		argv = append(argv, fmt.Sprintf("--port=%d", options.Port))
	}
	if options.PasswordFile != "" {
		argv = append(argv, "--password-file="+options.PasswordFile)
	}

	argv = append(argv, "--")
	argv = append(argv, source...)
	argv = append(argv, dest)

	return argv
}

func ContainsRemotePath(paths []string) bool {
	for _, path := range paths {
		if strings.Contains(path, ":") && !strings.HasPrefix(path, "./") {
			return true
		}
	}
	return false
}

func FileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// filterFlagKinds 标记 filter 相关 flag 的种类，用于按出现顺序重建规则。
type filterFlagKind int

const (
	ffNone filterFlagKind = iota
	ffFilter
	ffInclude
	ffExclude
	ffIncludeFrom
	ffExcludeFrom
	ffCvsExclude
)

func filterKindForLong(name string) filterFlagKind {
	switch name {
	case "filter":
		return ffFilter
	case "include":
		return ffInclude
	case "exclude":
		return ffExclude
	case "include-from":
		return ffIncludeFrom
	case "exclude-from":
		return ffExcludeFrom
	case "cvs-exclude":
		return ffCvsExclude
	}
	return ffNone
}

func filterKindForShort(sh string) filterFlagKind {
	switch sh {
	case "f":
		return ffFilter
	case "C":
		return ffCvsExclude
	}
	return ffNone
}

// buildFilterRules 按命令行出现顺序构建过滤规则集。预扫逻辑与 pflag 的
// 解析规则一致：--name=value / --name value / -fvalue / -f value /
// 短选项捆绑（布尔短项可连写，取值短项截断捆绑）、"--" 后全是位置参数。
func (p *Parser) buildFilterRules() error {
	fs := p.cmd.Flags()
	rs := filter.NewRuleSet()
	found := false

	addRule := func(kind filterFlagKind, value string) error {
		found = true
		switch kind {
		case ffFilter:
			return rs.AddRule(value, filter.ParseFull)
		case ffInclude:
			return rs.AddRule(value, filter.ParseOldInclude)
		case ffExclude:
			return rs.AddRule(value, filter.ParseOldExclude)
		case ffCvsExclude:
			rs.AddCVSIgnore()
			return nil
		}
		return nil
	}
	addFrom := func(kind filterFlagKind, file string) error {
		found = true
		mode := filter.ParseOldExclude
		if kind == ffIncludeFrom {
			mode = filter.ParseOldInclude
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("failed to open %s: %w", file, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimRight(line, "\r")
			if line == "" {
				continue
			}
			if err := rs.AddRule(line, mode); err != nil {
				return err
			}
		}
		return nil
	}

	args := p.rawArgs
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break // "--" 之后全是位置参数
		}
		if strings.HasPrefix(a, "--") {
			name := a[2:]
			value := ""
			hasValue := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				value, hasValue = name[eq+1:], true
				name = name[:eq]
			}
			kind := filterKindForLong(name)
			f := fs.Lookup(name)
			if f == nil {
				continue // 未知 flag 交给 cobra 报错
			}
			takesValue := f.NoOptDefVal == ""
			if takesValue && !hasValue {
				if i+1 >= len(args) {
					break
				}
				i++
				value = args[i]
			} else if !takesValue && !hasValue {
				value = ""
			}
			switch kind {
			case ffFilter, ffInclude, ffExclude:
				if err := addRule(kind, value); err != nil {
					return err
				}
			case ffIncludeFrom, ffExcludeFrom:
				if err := addFrom(kind, value); err != nil {
					return err
				}
			case ffCvsExclude:
				if err := addRule(kind, ""); err != nil {
					return err
				}
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 && a != "-" {
			// 短选项捆绑：布尔短项可连写；取值短项吃掉捆绑剩余或下一参数。
			for j := 1; j < len(a); j++ {
				sh := string(a[j])
				kind := filterKindForShort(sh)
				f := fs.ShorthandLookup(sh)
				if f == nil {
					break
				}
				if f.NoOptDefVal == "" { // 取值短项
					var value string
					if j+1 < len(a) {
						value = a[j+1:]
					} else if i+1 < len(args) {
						i++
						value = args[i]
					}
					if kind == ffFilter {
						if err := addRule(kind, value); err != nil {
							return err
						}
					}
					break // 取值短项终止捆绑
				}
				if kind == ffCvsExclude {
					if err := addRule(kind, ""); err != nil {
						return err
					}
				}
			}
			continue
		}
		// 位置参数：记录但继续（pflag 允许 flag 与位置参数交错）。
	}
	if found {
		p.options.FilterRules = rs
	}
	return nil
}
