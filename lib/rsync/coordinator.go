package rsync

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/extrame/rsync/lib/filter"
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
	backup        bool
	backupDir     string
	suffix        string
	preservePerms bool
	preserveUID   bool
	preserveGID   bool
	// -H 硬链接保留（远端命令 + sender 分组编码）
	preserveHardLinks bool
	// -L/--copy-links：symlink dereference 成目标（远端命令 + sender file list）
	copyLinks bool
	// preserveLinks -l：远端 receiver 需据此在 flist 中读取 symlink_name 字段。
	// push 时必须转发，否则链接条目会与后续条目错位。
	preserveLinks bool
	// link policy 家族（-k / --copy-unsafe-links 为 sender 侧；-K / --safe-links
	// 为 receiver 侧，只影响远端命令转发）。
	copyDirLinks    bool
	keepDirLinks    bool
	safeLinks       bool
	copyUnsafeLinks bool
	// destBasis 是 push 时转发给远端 receiver 的增量备份基准。
	destBasis DestBasis
	// -D 设备/特殊文件保留（远端命令 + sender rdev 编码）
	preserveDevs bool
	// -X 扩展属性保留（远端命令 + sender xattr 字段）
	preserveXattrs bool
	// -A ACL 保留
	preserveAcls bool
	// 实时进度模式（--progress / --info=progress2），client push 侧传入
	progressMode ProgressMode
	// --stats 线路字节计数（client push 侧）
	wireOut *countingWriter
	wireIn  *countingReader
	// 显式算法选择（--checksum-choice / --compress-choice），Connect 前设置。
	checksumChoice string
	compressChoice string
	// 过滤规则集与 --delete-excluded（push 本地过滤 + wire 发送）
	filterRules    *filter.RuleSet
	deleteExcluded bool
	// --max-size / --min-size：本地收集后按大小剔除普通文件
	sizeFilter SizeFilter
	// --modify-window：mtime 比较容差（秒）
	modifyWindow int64
	// --files-from：本地收集后按白名单筛选
	filesFrom FilesFrom
	// delete 时机家族与 --delay-updates
	deleteTiming DeleteTiming
	delayUpdates bool
	// --timeout：I/O 空闲超时（秒），0 = 不启用
	timeout int
	// --stop-at / --stop-after：绝对截止时间（纯 client 侧）
	stopTime StopTime
	// --bwlimit：输出限速（rsync 语义）。空串/0 表示不限速。
	bwlimit string
	// --inplace / --append（appendMode: 0/1/2），push 时传给远端命令与 sender。
	inplace    bool
	appendMode int
	// --sparse：push 时转发给远端 receiver（落盘稀疏写）。
	sparse bool
	// daemon 模式目标（rsync://host:port/module/path）。非 nil 时走裸 TCP
	// + @RSYNCD 握手，而非 SSH exec。
	daemonTarget *DaemonTarget
}

// SetDaemonTarget 切换到 rsync daemon 客户端模式。
func (sc *SyncCoordinator) SetDaemonTarget(t *DaemonTarget) { sc.daemonTarget = t }

// SetBwLimit 设置 --bwlimit（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetBwLimit(v string) { sc.bwlimit = v }

// SetTransferMode 设置 --inplace / --append 模式（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetTransferMode(inplace bool, appendMode int) {
	sc.inplace = inplace
	sc.appendMode = appendMode
}

// SetSparse 设置 --sparse（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetSparse(v bool) { sc.sparse = v }

// SetFilterRules 注入过滤规则集（转发给 Sender）。
func (sc *SyncCoordinator) SetFilterRules(rs *filter.RuleSet) { sc.filterRules = rs }

// SetSizeFilter 注入 --max-size / --min-size（本地收集后过滤）。
func (sc *SyncCoordinator) SetSizeFilter(f SizeFilter) { sc.sizeFilter = f }

// SetModifyWindow 注入 --modify-window（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetModifyWindow(v int64) { sc.modifyWindow = v }

// SetFilesFrom 注入 --files-from 白名单（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetFilesFrom(f FilesFrom) { sc.filesFrom = f }

// SetDeleteTiming 注入 delete 时机家族（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetDeleteTiming(t DeleteTiming) { sc.deleteTiming = t }

// SetDelayUpdates 注入 --delay-updates（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetDelayUpdates(v bool) { sc.delayUpdates = v }

// SetTimeout 设置 --timeout（秒）——本地对传输连接强制 I/O 空闲超时，
// 并作为 server option 转发给远端 rsync。
func (sc *SyncCoordinator) SetTimeout(secs int) { sc.timeout = secs }

// SetStopTime 设置 --stop-at / --stop-after 的绝对截止时间（纯 client 侧，
// 不转发 server）。须在 Connect 前调用。
func (sc *SyncCoordinator) SetStopTime(s StopTime) { sc.stopTime = s }

// SetDeleteExcluded 设置 --delete-excluded（转发给 Sender）。
func (sc *SyncCoordinator) SetDeleteExcluded(v bool) { sc.deleteExcluded = v }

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
	sc.protocol.SetBackup(sc.backup, sc.backupDir, sc.suffix)
	sc.protocol.SetPreserveMetadata(sc.preservePerms, sc.preserveUID, sc.preserveGID)
	sc.protocol.SetPreserveHardLinks(sc.preserveHardLinks)
	sc.protocol.SetLinkPolicy(LinkPolicy{
		CopyLinks:       sc.copyLinks,
		CopyDirLinks:    sc.copyDirLinks,
		CopyUnsafeLinks: sc.copyUnsafeLinks,
	})
	sc.protocol.SetKeepDirLinks(sc.keepDirLinks)
	sc.protocol.SetSafeLinks(sc.safeLinks)
	sc.protocol.SetPreserveLinks(sc.preserveLinks)
	sc.protocol.SetDestBasis(sc.destBasis)
	sc.protocol.SetSizeFilter(sc.sizeFilter)
	sc.protocol.SetModifyWindow(sc.modifyWindow)
	sc.protocol.SetDeleteTiming(sc.deleteTiming)
	sc.protocol.SetDelayUpdates(sc.delayUpdates)
	sc.protocol.SetTimeout(sc.timeout)
	sc.protocol.SetStopTime(sc.stopTime)
	sc.protocol.SetPreserveDevices(sc.preserveDevs)
	sc.protocol.SetPreserveXattrs(sc.preserveXattrs)
	sc.protocol.SetPreserveAcls(sc.preserveAcls)
	sc.protocol.SetChecksumChoice(sc.checksumChoice)
	sc.protocol.SetCompressChoice(sc.compressChoice)
	sc.protocol.SetBwLimit(sc.bwlimit)
	sc.protocol.SetTransferMode(sc.inplace, sc.appendMode)
	sc.protocol.SetSparse(sc.sparse)
	if sc.daemonTarget != nil {
		if err := sc.protocol.ConnectDaemon(sc.daemonTarget, isSender); err != nil {
			return err
		}
	} else if err := sc.protocol.Connect(sc.sshConfig, remotePath, isSender); err != nil {
		return err
	}

	if isSender {
		// 注意：SSH 模式下 handshake 必须在 transport setup 之后立即执行，
		// 否则 server 输出会错位。所以由 Protocol 完成 handshake，
		// 然后把协商结果传给 Sender。
		// Sender 负责 handshake 之后的所有协议逻辑（file list、NDX loop 等）。
		// --stats 线路字节计数：包装协议读写（对读写完全透明）
		sc.wireIn = &countingReader{r: sc.protocol.GetReader()}
		// --bwlimit：client 写侧限速（push 的数据主体方向）。限速器在
		// countingWriter 内层，字节计数不受影响；Flush 经接口逐层透传到
		// SSH 通道上的 bufio.Writer。
		sc.wireOut = &countingWriter{w: newRateLimitedWriter(sc.protocol.GetWriter(), sc.bwlimit)}
		sc.sender = NewSender(sc.wireIn, sc.wireOut)
		sc.sender.SetWireCounters(sc.wireOut, sc.wireIn)
		// 实时进度：--progress / --info=progress2（client 侧才注入）
		sc.sender.SetProgressReporter(NewProgressReporter(sc.progressMode))
		sc.sender.proto = sc.protocol.Proto()
		sc.sender.compatFlags = sc.protocol.CompatFlags()
		sc.sender.checksumSeed = sc.protocol.ChecksumSeed()
		sc.sender.SetChecksumParams(sc.protocol.ChecksumKind(),
			sc.protocol.XferSumLen(), sc.protocol.ProperSeedOrder())
		sc.sender.SetCompressCodec(sc.protocol.CompressName())
		sc.sender.deleteMode = sc.deleteMode
		sc.sender.SetArchive(sc.archive)
		sc.sender.SetFilterRules(sc.filterRules)
		sc.sender.SetSizeFilter(sc.sizeFilter)
		sc.sender.SetFilesFrom(sc.filesFrom)
		sc.sender.SetDeleteExcluded(sc.deleteExcluded)
		sc.sender.SetPreserveHardLinks(sc.preserveHardLinks)
		sc.sender.SetLinkPolicy(LinkPolicy{
			CopyLinks:       sc.copyLinks,
			CopyDirLinks:    sc.copyDirLinks,
			CopyUnsafeLinks: sc.copyUnsafeLinks,
		})
		sc.sender.SetAppendMode(sc.appendMode)
		sc.sender.SetPreserveDevices(sc.preserveDevs)
		sc.sender.SetPreserveXattrs(sc.preserveXattrs)
		sc.sender.SetPreserveAcls(sc.preserveAcls)
		// 非 archive 模式下显式 -p/-o/-g 也要让 sender 发送对应元数据。
		if !sc.archive {
			sc.sender.SetPreserveUID(sc.preserveUID)
			sc.sender.SetPreserveGID(sc.preserveGID)
		}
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

// SetBackup 配置 --backup（push 时由远端 C receiver 执行备份）
func (sc *SyncCoordinator) SetBackup(enabled bool, dir, suffix string) {
	sc.backup = enabled
	sc.backupDir = dir
	sc.suffix = suffix
}

// SetPreserveMetadata 设置 -p/-o/-g（对应 archive 的子选项）。
func (sc *SyncCoordinator) SetPreserveMetadata(perms, uid, gid bool) {
	sc.preservePerms = perms
	sc.preserveUID = uid
	sc.preserveGID = gid
}

// SetPreserveHardLinks 设置 -H（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetPreserveHardLinks(v bool) { sc.preserveHardLinks = v }

// SetCopyLinks 设置 -L/--copy-links（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetCopyLinks(v bool) { sc.copyLinks = v }

// SetPreserveLinks 设置 -l/-a（须在 Connect 前调用）。push 时远端 receiver
// 必须知道 flist 是否携带 symlink_name 字段，否则解析错位。
func (sc *SyncCoordinator) SetPreserveLinks(v bool) { sc.preserveLinks = v }

// SetDestBasis 设置增量备份基准（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetDestBasis(b DestBasis) { sc.destBasis = b }

// SetLinkPolicy 设置 link policy 家族（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetLinkPolicy(p LinkPolicy, keepDirLinks, safeLinks bool) {
	sc.copyLinks = p.CopyLinks
	sc.copyDirLinks = p.CopyDirLinks
	sc.copyUnsafeLinks = p.CopyUnsafeLinks
	sc.keepDirLinks = keepDirLinks
	sc.safeLinks = safeLinks
}

// SetPreserveDevices 设置 -D（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetPreserveDevices(v bool) { sc.preserveDevs = v }

// SetPreserveXattrs 设置 -X（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetPreserveXattrs(v bool) { sc.preserveXattrs = v }

// SetPreserveAcls 设置 -A（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetPreserveAcls(v bool) { sc.preserveAcls = v }

// SetAlgorithmChoices 设置显式校验和/压缩算法（须在 Connect 前调用）。
func (sc *SyncCoordinator) SetAlgorithmChoices(checksum, compress string) {
	sc.checksumChoice = checksum
	sc.compressChoice = compress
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
	files = filterFilesBySize(files, sc.sizeFilter)
	if sc.filesFrom.Enabled() {
		files = filterEntriesByFilesFrom(files, sc.filesFrom.Allow)
	}

	sc.stats.FilesScanned = len(files)
	return sc.sender.SendFileList(files)
}

func (sc *SyncCoordinator) ReadRemoteFileList() ([]FileInfo, error) {
	return sc.protocol.ReadFileList()
}

func (sc *SyncCoordinator) collectFilesToSend(path string) ([]FileToSend, error) {
	var files []FileToSend

	// 与 CollectFilesToSend 一致：单文件源的 relPath=="." 不能跳过，
	// 否则 file list 为空（Files scanned: 0）。Lstat 保留 symlink 语义。
	srcInfo, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	singleSource := !srcInfo.IsDir()

	err = filepath.Walk(path, func(filePath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		relPath, _ := filepath.Rel(path, filePath)

		if relPath == "." {
			if !singleSource {
				return nil
			}
			relPath = filepath.Base(path)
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

// SyncAllFiles 完整复用 Sender.SendFiles() 高层入口。
//
// 这是与生产 main.go SSH 模式和 cgo 测试模式走同一份代码路径的关键：
// 不在 coordinator 层重新编排 NDX 循环、转发、压缩等协议步骤，避免与
// Sender.SendFiles() 产生偏差。
//
// 数据流（client sender push → server receiver）：
//
//	server generator (fork in --server) → mplex → client sender (ReadNdx/ReadIflags/ReadBlockMetadata)
//	client sender (ForwardToReceiver + SendTokens) → SSH stdin → server receiver
//
// server 端的标准 rsync --server 二进制会 fork generator + receiver，
// generator 通过 mplex 发 NDX+iflags+sum_head 给 client sender，
// sender 转发给同在 server 端的 receiver，receiver 完成后回 NDX_DONE。
//
// SendFiles() 完成后启动 drain goroutine 消费 server 收尾消息（MSG_STATS 等）
// 到 EOF，避免 SSH 窗口满导致双向死锁。drain 必须在 SendFiles 之后启动，
// 避免与 sender.mplex 并发读同一 reader。
func (sc *SyncCoordinator) SyncAllFiles(localPath string) error {
	debugf("[COORD] SyncAllFiles start: %s\n", localPath)

	// 统一入口：直接调用 Sender.SendFiles()，与 cgo 测试路径完全一致
	if err := sc.sender.SendFiles(localPath); err != nil {
		return fmt.Errorf("send files: %w", err)
	}

	// 对端（server receiver）经 mplex 报告的错误（权限拒绝、mkstemp 失败等）
	// 必须转成非零退出码，否则会静默报成功（对齐原版 exit code 23）。
	if errs := sc.sender.ServerErrors(); len(errs) > 0 {
		return fmt.Errorf("remote reported %d error(s); transfer incomplete", len(errs))
	}

	// 同步统计信息回 coordinator（供 CLI 层展示）
	sc.stats.FilesScanned = sc.sender.filesSent
	sc.stats.FilesCopied = sc.sender.filesSent
	sc.stats.TotalSize = sc.sender.bytesSent
	sc.stats.BytesCopied = sc.sender.bytesSent

	// 半关闭 SSH 写方向：server 端 rsync 读到 stdin EOF 后立即收尾退出，
	// 否则 server 会一直等待客户端数据，客户端 drain 阶段只能靠超时结束。
	if err := sc.protocol.CloseWrite(); err != nil {
		debugf("[COORD] warning: close write failed: %v\n", err)
	}

	// drain server 剩余消息（MSG_STATS 等）到 EOF。
	// CloseWrite 之后 server 会主动收尾，drain 通常立即结束；
	// 保留 10s 超时兜底（如 server 端异常挂起）。
	drainExited := make(chan struct{})
	go func() {
		defer close(drainExited)
		buf := make([]byte, 32768)
		for {
			n, err := sc.protocol.GetReader().Read(buf)
			if n > 0 {
				debugf("[COORD_DRAIN] %d bytes from server\n", n)
			}
			if err != nil {
				return
			}
		}
	}()

	select {
	case <-drainExited:
	case <-time.After(10 * time.Second):
		debugf("[COORD] WARNING: drain timeout 10s, server may not have closed cleanly\n")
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
