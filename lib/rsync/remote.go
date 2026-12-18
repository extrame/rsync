package rsync

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/extrame/rsync/lib/remote"
)

func (r *Rsync) syncRemote(source, dest string) error {
	srcHost, srcPath := remote.ParseRemotePath(source)
	dstHost, dstPath := remote.ParseRemotePath(dest)

	r.Printf("remote synchronization")
	if srcHost != "" {
		r.Printf("source: %s:%s", srcHost, srcPath)
	} else {
		r.Printf("source: %s", source)
	}
	if dstHost != "" {
		r.Printf("destination: %s:%s", dstHost, dstPath)
	} else {
		r.Printf("destination: %s", dest)
	}

	if srcHost != "" && dstHost != "" {
		return fmt.Errorf("rsync does not support remote-to-remote sync")
	}

	var localPath, remotePath, remoteHost string
	if srcHost != "" {
		remoteHost = srcHost
		remotePath = srcPath
		localPath = dest
	} else {
		remoteHost = dstHost
		remotePath = dstPath
		localPath = source
	}

	// daemon 模式：rsync://host:port/module/path 或 host::module/path。
	// 优先识别，避免被 ParseRemotePath 的首个冒号误切（"rsync" 当主机）。
	// daemon 走裸 TCP，不需要 SSH config，但两个 sync 函数签名共享，
	// 传一个最小 config 占位（不会触发任何 SSH 连接）。
	if dt, ok := ParseDaemonTarget(source); ok {
		dt.Password = r.options.Password
		return r.syncRemoteToLocal(localPath, dt.daemonRemotePath(), &remote.SSHConfig{}, dt)
	}
	if dt, ok := ParseDaemonTarget(dest); ok {
		dt.Password = r.options.Password
		return r.syncLocalToRemote(localPath, dt.daemonRemotePath(), &remote.SSHConfig{}, dt)
	}

	config := remote.NewSSHConfig(remoteHost)
	// 显式 --port 优先级最高：覆盖 host 里的 :port 和 ~/.ssh/config 里的 Port。
	// 这是 --port 断裂 bug 的核心修复——此前 CLI 解析了 --port 却从未传到
	// RsyncOptions，导致端口完全依赖 ssh config；config 读取失败时会静默回退 22。
	if r.options.Port > 0 {
		config.Port = r.options.Port
	}

	r.Printf("connecting to %s:%d via SSH", config.Host, config.Port)

	r.stats.StartTime = time.Now()

	if srcHost != "" {
		return r.syncRemoteToLocal(localPath, remotePath, config, nil)
	}

	return r.syncLocalToRemote(localPath, remotePath, config, nil)
}

func (r *Rsync) syncLocalToRemote(localPath, remotePath string, config *remote.SSHConfig, dt *DaemonTarget) error {
	// daemon 模式无需 SSH mkdir：模块路径由服务端配置决定。
	if dt == nil {
		baseDir := filepath.Dir(remotePath)
		if baseDir != "/" && baseDir != "" && baseDir != "." {
			conn, err := config.Connect()
			if err == nil {
				defer conn.Close()
				if _, err := conn.Execute(fmt.Sprintf("mkdir -p %s", baseDir)); err != nil {
					r.Printf("warning: failed to create remote directory %s: %v", baseDir, err)
				}
			}
		}
	}

	if r.options.DryRun {
		fl := &fileList{}
		if r.options.Recursive {
			if err := scanDirectoryToFileList(localPath, fl); err != nil {
				return fmt.Errorf("failed to scan local directory: %w", err)
			}
		} else {
			info, err := os.Stat(localPath)
			if err != nil {
				return fmt.Errorf("failed to stat source: %w", err)
			}
			fl.Files = append(fl.Files, &fileEntry{
				Name: filepath.Base(localPath),
				Path: localPath,
				Size: info.Size(),
			})
		}
		for _, entry := range fl.Files {
			r.Printf("would sync: %s", entry.Name)
		}
		return nil
	}

	r.Printf("using rsync protocol for delta synchronization")

	sshConfig := &SSHConfig{
		User:             config.User,
		Host:             config.Host,
		Port:             config.Port,
		KeyFile:          config.KeyFile,
		Timeout:          60,
		AgentSignTimeout: 60,
		DialRetries:      3,
		DialRetryDelay:   2,
	}

	coordinator := NewSyncCoordinator(sshConfig)
	coordinator.verbose = r.options.Verbose
	coordinator.archive = r.options.Archive
	coordinator.progressMode = r.options.ProgressMode
	coordinator.SetDelete(r.options.Delete)
	coordinator.SetBackup(r.options.Backup, r.options.BackupDir, r.options.Suffix)
	coordinator.SetPreserveMetadata(r.options.Perms, r.options.Owner, r.options.Group)
	coordinator.SetAlgorithmChoices(r.options.ChecksumChoice, r.options.CompressChoice)
	coordinator.SetFilterRules(r.options.FilterRules)
	coordinator.SetDeleteExcluded(r.options.DeleteExcluded)
	coordinator.SetPreserveHardLinks(r.options.HardLinks)
	coordinator.SetLinkPolicy(LinkPolicy{
		CopyLinks:       r.options.CopyLinks,
		CopyDirLinks:    r.options.CopyDirLinks,
		CopyUnsafeLinks: r.options.CopyUnsafeLinks,
	}, r.options.KeepDirLinks, r.options.SafeLinks)
	// -l/-a：远端 receiver 据此在 flist 中读取 symlink_name 字段。
	coordinator.SetPreserveLinks(r.options.Links || r.options.Archive)
	// --link-dest / --copy-dest / --compare-dest：远端 receiver 执行基准命中。
	coordinator.SetDestBasis(r.options.DestBasis)
	coordinator.SetSizeFilter(r.options.SizeFilter)
	coordinator.SetModifyWindow(r.options.ModifyWindow)
	coordinator.SetFilesFrom(r.options.FilesFrom)
	coordinator.SetDeleteTiming(r.options.DeleteTiming)
	coordinator.SetDelayUpdates(r.options.DelayUpdates)
	coordinator.SetTimeout(r.options.Timeout)
	coordinator.SetStopTime(r.options.StopTime)
	coordinator.SetBwLimit(r.options.BwLimit)
	// --inplace/--append：appendMode 语义（0=off 1=append 2=append-verify），
	// append 隐含 inplace（对齐 options.c）。
	coordinator.SetTransferMode(r.options.Inplace, appendModeOf(r.options))
	coordinator.SetSparse(r.options.Sparse)
	// -D：上游 server_options 把 devices/specials 绑定为 'D'；任一开启
	// 都需远端处理设备/特殊文件条目（单独 --specials 上游走长参数，
	// gosync 统一按 'D' 绑定，两端行为一致）。
	coordinator.SetPreserveDevices(r.options.Devices || r.options.Specials)
	coordinator.SetPreserveXattrs(r.options.Xattrs)
	coordinator.SetPreserveAcls(r.options.Acls)
	if dt != nil {
		coordinator.SetDaemonTarget(dt)
	}
	if r.options.Compress {
		level := r.options.CompressLevel
		if level <= 0 {
			level = 6
		}
		coordinator.SetCompressLevel(level)
		r.Printf("compression enabled (level %d)", level)
	}
	if err := coordinator.Connect(remotePath, true); err != nil {
		return fmt.Errorf("rsync protocol connection failed: %w", err)
	}
	defer coordinator.Close()

	r.Printf("connected to remote rsync")

	if err := coordinator.SyncAllFiles(localPath); err != nil {
		return fmt.Errorf("sync failed: %w", err)
	}

	r.stats.EndTime = time.Now()
	r.stats.FilesScanned = coordinator.stats.FilesScanned
	r.stats.FilesCopied = coordinator.stats.FilesCopied
	r.stats.BytesCopied = coordinator.stats.BytesCopied
	// Total size 为 file list 的文件总大小（对应原版 "total size is N"）
	if coordinator.sender != nil {
		r.stats.TotalSize = coordinator.sender.bytesTotal
	}
	r.stats.BlocksMatched = coordinator.stats.BlocksMatched
	r.stats.BlocksSent = coordinator.stats.BlocksSent

	// --stats：push 侧 created/deleted 由远端 receiver 执行、客户端不可知
	// （原版经 MSG_STATS 回传，gosync 尚未解析），对应行省略。
	if sender := coordinator.sender; sender != nil {
		detail := &TransferStats{
			TotalFiles:          sender.statTotalFiles,
			RegFiles:            sender.statRegFiles,
			DirFiles:            sender.statDirFiles,
			LinkFiles:           sender.statLinkFiles,
			TransferredFiles:    sender.filesSent,
			TotalFileSize:       sender.bytesTotal,
			TransferredFileSize: sender.bytesSent,
			LiteralBytes:        sender.literalBytes,
			MatchedBytes:        sender.matchedBytes,
			FileListBytes:       sender.fileListBytes,
			FileListGenTime:     sender.fileListGenTime,
			FileListXferTime:    sender.fileListXferTime,
		}
		if coordinator.wireOut != nil {
			detail.BytesSent = coordinator.wireOut.n
			detail.BytesReceived = coordinator.wireIn.n
		}
		r.stats.Detail = detail
	}

	r.printStats()

	return nil
}

func (r *Rsync) syncRemoteToLocal(localPath, remotePath string, config *remote.SSHConfig, dt *DaemonTarget) error {
	r.Printf("downloading from remote server...")

	if r.options.DryRun {
		// 干跑：连接后仅列出远端文件
		sshConfig := &SSHConfig{
			User: config.User, Host: config.Host, Port: config.Port,
			KeyFile: config.KeyFile, Timeout: 60, AgentSignTimeout: 60,
			DialRetries: 3, DialRetryDelay: 2,
		}
		coordinator := NewSyncCoordinator(sshConfig)
		coordinator.archive = r.options.Archive
		if err := coordinator.Connect(remotePath, false); err != nil {
			return fmt.Errorf("failed to connect to remote rsync: %w", err)
		}
		defer coordinator.Close()
		files, err := coordinator.ReadRemoteFileList()
		if err != nil {
			return fmt.Errorf("failed to read remote file list: %w", err)
		}
		for _, fi := range files {
			r.Printf("would sync: %s (%d bytes)", fi.Name, fi.Size)
		}
		return nil
	}

	sshConfig := &SSHConfig{
		User:             config.User,
		Host:             config.Host,
		Port:             config.Port,
		KeyFile:          config.KeyFile,
		Timeout:          60,
		AgentSignTimeout: 60,
		DialRetries:      3,
		DialRetryDelay:   2,
	}

	r.stats.StartTime = time.Now()

	// 建立协议连接：远程启动 rsync --server --sender（远程是 sender）
	proto := NewProtocol()
	proto.archive = r.options.Archive
	proto.compress = r.options.Compress
	proto.deleteMode = false
	proto.SetPreserveMetadata(r.options.Perms, r.options.Owner, r.options.Group)
	proto.SetPreserveLinks(r.options.Links || r.options.Archive)
	proto.SetLinkPolicy(LinkPolicy{
		CopyLinks:       r.options.CopyLinks,
		CopyDirLinks:    r.options.CopyDirLinks,
		CopyUnsafeLinks: r.options.CopyUnsafeLinks,
	})
	proto.SetSafeLinks(r.options.SafeLinks)
	proto.SetChecksumChoice(r.options.ChecksumChoice)
	proto.SetCompressChoice(r.options.CompressChoice)
	// -H：远端 sender 据此在 flist 中发送 XMIT_HLINKED 条目（含缩写 follower）
	proto.SetPreserveHardLinks(r.options.HardLinks)
	// -D：远端 sender 据此在 flist 中携带设备/特殊文件条目
	proto.SetPreserveDevices(r.options.Devices || r.options.Specials)
	proto.SetPreserveXattrs(r.options.Xattrs)
	proto.SetPreserveAcls(r.options.Acls)
	// --inplace/--append / --bwlimit：pull 时远端 sender 是数据发送方，
	// append 模式与带宽上限都经 server option 转发。
	proto.SetTransferMode(r.options.Inplace, appendModeOf(r.options))
	proto.SetSparse(r.options.Sparse)
	proto.SetBwLimit(r.options.BwLimit)
	proto.SetSizeFilter(r.options.SizeFilter)
	proto.SetModifyWindow(r.options.ModifyWindow)
	proto.SetTimeout(r.options.Timeout)
	proto.SetStopTime(r.options.StopTime)
	if dt != nil {
		if err := proto.ConnectDaemon(dt, false); err != nil {
			return fmt.Errorf("rsync daemon connection failed: %w", err)
		}
	} else if err := proto.Connect(sshConfig, remotePath, false); err != nil {
		return fmt.Errorf("rsync protocol connection failed: %w", err)
	}
	defer proto.Close()

	// 构建 Go receiver（generator + receiver 双角色）
	// --stats 线路字节计数：包装协议读写（对读写完全透明）
	wireIn := &countingReader{r: proto.GetReader()}
	// --bwlimit：client 写侧限速（pull 时写入仅为 NDX 控制字节，量小，
	// 但与 rsync 的双侧限速语义一致）
	wireOut := &countingWriter{w: newRateLimitedWriter(proto.GetWriter(), r.options.BwLimit)}
	recv := NewReceiver(wireIn, wireOut, localPath)
	recv.SetWireCounters(wireOut, wireIn)
	// 实时进度：--progress / --info=progress2（client 侧才注入）
	recv.SetProgressReporter(NewProgressReporter(r.options.ProgressMode))
	recv.proto = proto.Proto()
	recv.compatFlags = proto.CompatFlags()
	recv.checksumSeed = proto.ChecksumSeed()
	recv.SetChecksumParams(proto.ChecksumKind(), proto.XferSumLen(), proto.ProperSeedOrder())
	recv.SetCompressCodec(proto.CompressName())
	recv.SetPreserveUIDGID(r.options.Owner, r.options.Group)
	recv.SetPreservePerms(r.options.Perms)
	recv.SetPreserveLinks(r.options.Links || r.options.Archive)
	// --safe-links：本地 receiver 过滤越界链接；-K：目标端目录链接保留。
	recv.SetSafeLinks(r.options.SafeLinks)
	recv.SetKeepDirLinks(r.options.KeepDirLinks)
	// --link-dest / --copy-dest / --compare-dest：本地 receiver 作为 generator
	// 直接按基准判断是否请求传输。
	recv.SetDestBasis(r.options.DestBasis)
	recv.SetModifyWindow(r.options.ModifyWindow)
	// --max-size / --min-size：pull 时 client 就是 generator，过滤在本端生效。
	recv.SetSizeFilter(r.options.SizeFilter)
	recv.SetDeleteTiming(r.options.DeleteTiming)
	recv.SetDelayUpdates(r.options.DelayUpdates)
	recv.SetDelete(r.options.Delete)
	recv.SetDeleteExcluded(r.options.DeleteExcluded)
	recv.SetFilterRules(r.options.FilterRules)
	recv.SetPreserveHardLinks(r.options.HardLinks)
	recv.SetPreserveDevices(r.options.Devices || r.options.Specials)
	// 缩写 xattr 值的摘要长度是固定 16（MD5_DIGEST_LEN），不是协商后的
	// file sum 长度：上游 compat.c:823 用 parse_csum_name(NULL,0)，
	// proto>=30 恒返回 implied_checksum_md5。用协商长度（xxh64=8）会少读
	// 8 字节，直接把后续 file entry 解析带偏。
	recv.SetPreserveXattrs(r.options.Xattrs, xattrAbbrevSumLen)
	recv.SetPreserveAcls(r.options.Acls)
	recv.SetPartial(r.options.Partial, r.options.PartialDir)
	recv.SetBackup(newBackupMode(r.options.Backup, r.options.BackupDir, r.options.Suffix))
	// --inplace/--append：append 落盘直接写目标文件（append 隐含 inplace）
	recv.SetInplace(r.options.Inplace)
	recv.SetAppendMode(appendModeOf(r.options))
	recv.SetSparse(r.options.Sparse)
	// 复刻官方 rsync 88610d3 / 30f649d
	recv.SetUpdateLinks(r.options.UpdateLinks)
	if err := recv.SetPlacementLog(r.options.PlacementLog); err != nil {
		r.Printf("warning: %v (transfers continue without placement log)", err)
	}
	if r.options.Compress {
		recv.SetCompressLevel(6)
	}

	if err := recv.PullFromRemote(); err != nil {
		return fmt.Errorf("pull failed: %w", err)
	}

	// 对端（server sender）经 mplex 报告的错误必须转成非零退出码，
	// 避免静默失败（对齐原版 exit code 23）。
	if errs := recv.ServerErrors(); len(errs) > 0 {
		return fmt.Errorf("remote reported %d error(s); transfer incomplete", len(errs))
	}

	// 半关闭写方向，drain server 收尾消息到 EOF
	if err := proto.CloseWrite(); err != nil {
		r.Printf("warning: close write failed: %v", err)
	}
	drainBuf := make([]byte, 32768)
	drainDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(drainDeadline) {
		n, err := proto.GetReader().Read(drainBuf)
		if n > 0 {
			debugf("[PULL_DRAIN] %d bytes from server\n", n)
		}
		if err != nil {
			break
		}
	}

	r.stats.EndTime = time.Now()
	r.stats.FilesScanned = recv.filesPulled
	r.stats.FilesCopied = recv.filesPulled
	r.stats.BytesCopied = recv.bytesPulled
	r.stats.TotalSize = recv.bytesPulled

	// --stats：pull 侧本地即 generator+receiver，created/deleted 计数可知。
	// 删除计数映射：reg = 文件+设备+特殊文件，dir，link。
	r.stats.Detail = &TransferStats{
		TotalFiles:          recv.statTotalFiles,
		RegFiles:            recv.statRegFiles,
		DirFiles:            recv.statDirFiles,
		LinkFiles:           recv.statLinkFiles,
		KnowsCreated:        true,
		CreatedFiles:        recv.createdFiles,
		CreatedDirs:         recv.createdDirs,
		CreatedLinks:        recv.createdLinks,
		KnowsDeleted:        recv.deleteMode,
		DeletedFiles:        recv.deletedFiles + recv.deletedDevices + recv.deletedSpecials,
		DeletedDirs:         recv.deletedDirs,
		DeletedLinks:        recv.deletedSymlinks,
		TransferredFiles:    recv.filesPulled,
		TotalFileSize:       recv.totalFileSize,
		TransferredFileSize: recv.bytesPulled,
		LiteralBytes:        recv.literalBytes,
		MatchedBytes:        recv.matchedBytes,
		FileListBytes:       recv.fileListBytes,
		FileListXferTime:    recv.fileListXferTime,
	}
	if recv.wireOut != nil {
		r.stats.Detail.BytesSent = recv.wireOut.n
		r.stats.Detail.BytesReceived = recv.wireIn.n
	}

	r.printStats()

	return nil
}

type fileList struct {
	Files []*fileEntry
}

type fileEntry struct {
	Name  string
	Path  string
	Size  int64
	Mtime time.Time
}

func scanDirectoryToFileList(path string, fl *fileList) error {
	return filepath.Walk(path, func(filePath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if info.IsDir() {
			return nil
		}

		relPath, err := filepath.Rel(path, filePath)
		if err != nil {
			relPath = filePath
		}

		fl.Files = append(fl.Files, &fileEntry{
			Name:  relPath,
			Path:  filePath,
			Size:  info.Size(),
			Mtime: info.ModTime(),
		})

		return nil
	})
}

var _ = strings.Builder{}
