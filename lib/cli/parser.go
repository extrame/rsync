package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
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
	DryRun       bool
	Compress     bool
	// --checksum-choice / --compress-choice 显式算法选择。
	ChecksumChoice string
	CompressChoice string
	Progress       bool
	// --info=... 细粒度信息开关；目前支持 progress2（全局全量进度行）
	Info           string
	InfoProgress2  bool
	Partial        bool
	PartialDir     string
	WholeFile      bool
	Checksum       bool
	Inplace        bool
	Backup         bool
	BackupDir      string
	Suffix         string
	Links          bool
	CopyLinks      bool
	Perms          bool
	Times          bool
	Owner          bool
	Group          bool
	Devices        bool
	Specials       bool
	Existing       bool
	IgnoreExisting bool
	MaxSize        string
	MinSize        string
	BwLimit        string
	Timeout        int
	Stats          bool
	ItemizeChanges bool
	Rsh            string
	Port           int
	PasswordFile   string
	Exclude        []string
	Include        []string
	ExcludeFrom    []string
	CvsExclude     bool
	FilesFrom      string
	From0          bool
	Source         []string
	Destination    string
}

type Parser struct {
	cmd     *cobra.Command
	options *Options
}

func NewParser(args []string) (*Parser, error) {
	p := &Parser{
		options: &Options{},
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
	fs.BoolVarP(&p.options.Compress, "compress", "z", false, "compress data")
	fs.StringVar(&p.options.ChecksumChoice, "checksum-choice", "", "checksum algorithm (xxh128/xxh3/xxh64/md5); default: negotiate")
	fs.StringVar(&p.options.CompressChoice, "compress-choice", "", "compression algorithm (zstd/lz4/zlib); default: negotiate")
	fs.BoolVar(&p.options.WholeFile, "whole-file", false, "copy whole file")
	fs.BoolVar(&p.options.Checksum, "checksum", false, "skip based on checksum")
	fs.BoolVar(&p.options.Partial, "partial", false, "keep partial files")
	fs.StringVar(&p.options.PartialDir, "partial-dir", "", "partial file directory")
	fs.BoolVar(&p.options.Inplace, "inplace", false, "update files in-place")
	fs.BoolVar(&p.options.Backup, "backup", false, "make backups (default suffix ~)")
	fs.StringVar(&p.options.BackupDir, "backup-dir", "", "backup directory")
	fs.StringVar(&p.options.Suffix, "suffix", "", "backup suffix (default ~, or empty with --backup-dir)")
	fs.BoolVarP(&p.options.Links, "links", "l", false, "copy symlinks as symlinks")
	fs.BoolVar(&p.options.CopyLinks, "copy-links", false, "transform symlinks")
	fs.BoolVarP(&p.options.Perms, "perms", "p", false, "preserve permissions")
	fs.BoolVarP(&p.options.Times, "times", "t", false, "preserve times")
	fs.BoolVarP(&p.options.Owner, "owner", "o", false, "preserve owner")
	fs.BoolVarP(&p.options.Group, "group", "g", false, "preserve group")
	fs.BoolVar(&p.options.Devices, "devices", false, "preserve devices")
	fs.BoolVar(&p.options.Specials, "specials", false, "preserve specials")
	fs.BoolVar(&p.options.Existing, "existing", false, "skip creating new files")
	fs.BoolVar(&p.options.IgnoreExisting, "ignore-existing", false, "skip existing files")
	fs.StringVar(&p.options.MaxSize, "max-size", "", "max file size")
	fs.StringVar(&p.options.MinSize, "min-size", "", "min file size")
	fs.StringVar(&p.options.BwLimit, "bwlimit", "", "bandwidth limit")
	fs.IntVar(&p.options.Timeout, "timeout", 0, "I/O timeout")
	fs.BoolVar(&p.options.Stats, "stats", false, "show stats")
	fs.BoolVarP(&p.options.ItemizeChanges, "itemize-changes", "i", false, "itemize changes")
	fs.StringVarP(&p.options.Rsh, "rsh", "e", "", "specify remote shell")
	fs.IntVar(&p.options.Port, "port", 0, "remote port")
	fs.StringVar(&p.options.PasswordFile, "password-file", "", "password file")
	fs.StringArrayVar(&p.options.Exclude, "exclude", nil, "exclude pattern")
	fs.StringArrayVar(&p.options.Include, "include", nil, "include pattern")
	fs.StringArrayVar(&p.options.ExcludeFrom, "exclude-from", nil, "exclude from file")
	fs.BoolVar(&p.options.CvsExclude, "cvs-exclude", false, "CVS exclude")
	fs.StringVar(&p.options.FilesFrom, "files-from", "", "files from file")
	fs.BoolVar(&p.options.From0, "from0", false, "null-terminated filenames")
}

func (p *Parser) Parse() (*Options, error) {
	if err := p.cmd.Execute(); err != nil {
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

	for _, pattern := range options.Exclude {
		argv = append(argv, "--exclude="+pattern)
	}
	for _, pattern := range options.Include {
		argv = append(argv, "--include="+pattern)
	}
	for _, file := range options.ExcludeFrom {
		argv = append(argv, "--exclude-from="+file)
	}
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
