package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/extrame/rsync/lib/cli"
	"github.com/extrame/rsync/lib/remote"
	"github.com/extrame/rsync/lib/rsync"
	"github.com/extrame/rsync/lib/syscompat"
)

const (
	version         = "0.19.0"
	protocolVersion = 32
)

func main() {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	errChan := make(chan error, 1)
	go func() {
		errChan <- run(os.Args)
	}()

	select {
	case err := <-errChan:
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			// --timeout 触发的 I/O 空闲超时、以及 --stop-at/--stop-after
			// 到点都对齐 C 端 RERR_TIMEOUT=30（errcode.h），便于脚本按
			// 退出码识别"超时/到点"而非普通失败。
			if rsync.IsIOTimeout(err) || rsync.IsStopLimit(err) {
				os.Exit(30)
			}
			// --file-transfer-budget 拒绝文件时对齐 C 端 RERR_PARTIAL=23：
			// 已准入的文件正常完成，但有文件因预算未传输。
			if rsync.IsBudgetRefused(err) {
				os.Exit(23)
			}
			os.Exit(1)
		}
	case sig := <-sigChan:
		fmt.Fprintf(os.Stderr, "\nReceived signal %v, shutting down...\n", sig)
		os.Exit(0)
	}
}

func run(args []string) error {
	if len(args) > 1 && args[1] == "--version" {
		return printVersion()
	}

	// daemon 服务端模式：gosync --daemon --config=<rsyncd.conf> [--port=N]
	if len(args) > 1 && args[1] == "--daemon" {
		return runDaemon(args[2:])
	}

	parser, err := cli.NewParser(args)
	if err != nil {
		return fmt.Errorf("failed to create parser: %w", err)
	}

	options, err := parser.Parse()
	if err != nil {
		return fmt.Errorf("failed to parse arguments: %w", err)
	}

	if options.ShowVersion {
		return printVersion()
	}

	if options.ShowHelp {
		return parser.PrintHelp()
	}

	// --max-size / --min-size：解析非法值直接报错（对齐 C 端拒绝非法参数）。
	sizeFilter, err := rsync.BuildSizeFilter(options.MaxSize, options.MinSize)
	if err != nil {
		return err
	}
	// --file-transfer-budget：解析大小参数（与 --max-size 同一套后缀语法）。
	budget, err := rsync.ParseTransferBudget(options.FileTransferBudget)
	if err != nil {
		return err
	}
	if budget.Enabled() {
		// 对齐 options.c:3058/2464 + main.c:1637：预算是纯 local 拷贝特性，
		// 且与删除/备份/partial/in-place/基准/设备/硬链接等模式互斥。
		if options.Delete || options.Backup || options.Partial || options.PartialDir != "" ||
			options.Inplace || len(options.LinkDest) > 0 || len(options.CopyDest) > 0 ||
			len(options.CompareDest) > 0 || options.HardLinks || options.Devices {
			return fmt.Errorf("--file-transfer-budget requires ordinary local temporary-file transfers; deletion, backup, partial, basis, device and hard-link modes are incompatible")
		}
		for _, p := range append([]string{}, options.Source...) {
			if remote.IsRemotePath(p) {
				return fmt.Errorf("--file-transfer-budget requires a local copy")
			}
		}
		if remote.IsRemotePath(options.Destination) {
			return fmt.Errorf("--file-transfer-budget requires a local copy")
		}
	}
	// --files-from：读取文件列表并构建白名单（含隐含父目录）。
	filesFrom, err := rsync.LoadFilesFrom(options.FilesFrom, options.From0)
	if err != nil {
		return err
	}
	// delete-timing 家族互斥解析（对齐 options.c:2209，多于一个报错）。
	deleteTiming, err := buildDeleteTiming(options)
	if err != nil {
		return err
	}
	// --stop-at / --stop-after：解析为绝对截止时间（含溢出/非法值校验，
	// 对齐 options.c 的 parse_time / OPT_STOP_AFTER）。
	stopTime, err := rsync.BuildStopTime(options.StopAt, options.StopAfter)
	if err != nil {
		return err
	}

	// daemon 认证口令：--password-file 优先，其次 RSYNC_PASSWORD 环境变量。
	password := os.Getenv("RSYNC_PASSWORD")
	if options.PasswordFile != "" {
		data, err := os.ReadFile(options.PasswordFile)
		if err != nil {
			return fmt.Errorf("read password file: %w", err)
		}
		password = strings.TrimRight(string(data), "\r\n")
	}

	opts := &rsync.RsyncOptions{
		Password:        password,
		Verbose:         options.Verbose > 0,
		Quiet:           options.Quiet,
		Archive:         options.Archive,
		Recursive:       options.Recursive,
		Compress:        options.Compress,
		CompressLevel:   6,
		ChecksumChoice:  options.ChecksumChoice,
		CompressChoice:  options.CompressChoice,
		FilterRules:     options.FilterRules,
		DeleteExcluded:  options.DeleteExcluded,
		HardLinks:       options.HardLinks,
		Devices:         options.Devices,
		Specials:        options.Specials,
		Xattrs:          options.Xattrs,
		Acls:            options.Acls,
		DryRun:          options.DryRun,
		Delete:          options.Delete || deleteTiming.IsDelete(),
		DeleteTiming:    deleteTiming,
		DelayUpdates:    options.DelayUpdates,
		Partial:         options.Partial,
		PartialDir:      options.PartialDir,
		Backup:          options.Backup,
		BackupDir:       options.BackupDir,
		Suffix:          options.Suffix,
		Update:          options.Update,
		UpdateLinks:     options.UpdateLinks,
		PlacementLog:    options.PlacementLog,
		Progress:        options.Progress,
		ProgressMode:    progressMode(options),
		Checksum:        options.Checksum,
		Stats:           options.Stats,
		BwLimit:         options.BwLimit,
		Inplace:         options.Inplace,
		Append:          options.Append,
		AppendVerify:    options.AppendVerify,
		Perms:           options.Perms,
		Owner:           options.Owner,
		Group:           options.Group,
		Times:           options.Times,
		Links:           options.Links,
		CopyLinks:       options.CopyLinks,
		CopyDirLinks:    options.CopyDirLinks,
		KeepDirLinks:    options.KeepDirLinks,
		SafeLinks:       options.SafeLinks,
		CopyUnsafeLinks: options.CopyUnsafeLinks,
		DestBasis:       buildDestBasis(options),
		SizeFilter:      sizeFilter,
		Budget:          budget,
		ModifyWindow:    int64(options.ModifyWindow),
		FilesFrom:       filesFrom,
		Timeout:         options.Timeout,
		StopTime:        stopTime,
		Port:            options.Port,
		Source:          options.Source,
		Destination:     options.Destination,
	}

	sync := rsync.NewRsync(opts)
	return sync.Sync()
}

// buildDestBasis 把 CLI 的 --link-dest/--copy-dest/--compare-dest 汇总为
// 按顺序尝试的基准集合。pflag 不保留跨 flag 的原始顺序，这里按
// link → copy → compare 归组；实际使用中通常只用其中一种。
func buildDestBasis(o *cli.Options) rsync.DestBasis {
	var b rsync.DestBasis
	for _, d := range o.LinkDest {
		b.Entries = append(b.Entries, rsync.DestBasisEntry{Kind: rsync.DestBasisLink, Dir: d})
	}
	for _, d := range o.CopyDest {
		b.Entries = append(b.Entries, rsync.DestBasisEntry{Kind: rsync.DestBasisCopy, Dir: d})
	}
	for _, d := range o.CompareDest {
		b.Entries = append(b.Entries, rsync.DestBasisEntry{Kind: rsync.DestBasisCompare, Dir: d})
	}
	b.ModifyWindow = int64(o.ModifyWindow)
	return b
}

// buildDeleteTiming 解析互斥的 delete-timing 选项（对齐 options.c:2209：
// 多于一个 --delete-before/during/delay/after 报错）。
func buildDeleteTiming(o *cli.Options) (rsync.DeleteTiming, error) {
	flags := []struct {
		on bool
		t  rsync.DeleteTiming
	}{
		{o.DeleteBefore, rsync.DeleteTimingBefore},
		{o.DeleteDuring, rsync.DeleteTimingDuring},
		{o.DeleteDelay, rsync.DeleteTimingDelay},
		{o.DeleteAfter, rsync.DeleteTimingAfter},
	}
	var result rsync.DeleteTiming
	count := 0
	for _, f := range flags {
		if f.on {
			count++
			result = f.t
		}
	}
	if count > 1 {
		return 0, fmt.Errorf("only one of --delete-before, --delete-during, --delete-delay, --delete-after may be specified")
	}
	return result, nil
}

// progressMode 决定实时进度模式：
// --info=progress2 优先（全局全量进度行），其次 --progress（单文件实时行）。
// 对齐原版语义：progress2 覆盖 progress1 的逐文件行为。
func progressMode(options *cli.Options) rsync.ProgressMode {
	if options.InfoProgress2 {
		return rsync.ProgressTotal
	}
	if options.Progress {
		return rsync.ProgressPerFile
	}
	return rsync.ProgressOff
}

// runDaemon 启动 daemon 服务端（gosync --daemon --config=<rsyncd.conf>）。
// 参数解析保持最小：--config、--port、--no-detach（当前恒为前台运行）。
func runDaemon(args []string) error {
	configPath := ""
	port := 0
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--config" && i+1 < len(args):
			i++
			configPath = args[i]
		case strings.HasPrefix(args[i], "--config="):
			configPath = strings.TrimPrefix(args[i], "--config=")
		case args[i] == "--port" && i+1 < len(args):
			i++
			if p, err := strconv.Atoi(args[i]); err == nil {
				port = p
			}
		case strings.HasPrefix(args[i], "--port="):
			if p, err := strconv.Atoi(strings.TrimPrefix(args[i], "--port=")); err == nil {
				port = p
			}
		}
	}
	if configPath == "" {
		return fmt.Errorf("--daemon requires --config=<rsyncd.conf>")
	}
	cfg, err := rsync.ParseDaemonConfig(configPath)
	if err != nil {
		return fmt.Errorf("parse daemon config: %w", err)
	}
	if port == 0 {
		port = cfg.Port // rsyncd.conf 全局 port
	}
	// proxy protocol = true 但没配 hosts 时所有连接都会被拒（fail-closed），
	// 启动时明确提示，避免运维以为是客户端问题（对齐 upstream 的启动告警）。
	if warn := cfg.ProxyProtocolWarning(); warn != "" {
		fmt.Fprintf(os.Stderr, "gosync daemon: %s\n", warn)
	}

	srv := rsync.NewDaemonServer(cfg)

	// inetd / socket activation：stdin 已是 accept 好的连接时，直接用它跑
	// 一次会话（读写同一个 socket），不监听端口、不打印横幅（避免污染协议流）。
	// peer 类别由 DescribePeer 从 conn 还原，因此 PROXY 信任与 hosts ACL 的
	// unix: 规则在 inetd 路径下同样生效。
	if conn, ok := syscompat.InetdConn(); ok {
		defer conn.Close()
		if err := srv.ServeConn(conn); err != nil {
			// 会话级错误只记录，不让 inetd 进程返回非零（对齐 upstream）。
			fmt.Fprintf(os.Stderr, "[gosync-daemon] %v\n", err)
		}
		return nil
	}

	addr := fmt.Sprintf(":%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	fmt.Printf("gosync daemon started, listening on %s (%d modules)\n", addr, len(cfg.Modules))
	return srv.Serve(ln)
}

func printVersion() error {
	fmt.Printf("rsync version %s\n", version)
	fmt.Printf("protocol version %d\n", protocolVersion)
	fmt.Println()
	fmt.Println("⚠️  WARNING: This is a Go reimplementation of rsync.")
	fmt.Println("    Not all features are fully implemented.")
	fmt.Println("    Use with caution in production environments.")
	fmt.Println()
	fmt.Println("Quick install:")
	fmt.Println("  go install github.com/extrame/rsync/cmd/rsync@latest")
	fmt.Println()
	fmt.Println("Core modules:")
	fmt.Println("  - checksum: Pure Go MD4/MD5 checksum implementation")
	fmt.Println("  - flist: File list generation and comparison")
	fmt.Println("  - match: Delta synchronization")
	fmt.Println("  - remote: SSH remote synchronization")
	return nil
}
