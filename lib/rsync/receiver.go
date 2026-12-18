package rsync

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/extrame/rsync/lib/checksum"
	"github.com/extrame/rsync/lib/filter"
	"github.com/extrame/rsync/lib/syscompat"
)

type Receiver struct {
	reader       io.Reader
	writer       io.Writer
	mplex        *MultiplexedReader
	proto        int
	compatFlags  int32
	checksumSeed uint32
	checksummer  *checksum.Checksum
	blockSize    int
	outputDir    string

	// preserve 选项（决定是否读取 server 发来的 id lists，以及是否落盘）
	preserveUID   bool
	preserveGID   bool
	preservePerms bool
	// preserveLinks 决定 sender 是否在 file entry 内写符号链接目标；
	// receiver 据此决定是否读取，缺失会导致 file list 解析错位死锁。
	preserveLinks bool
	// preserveDevs 决定设备/特殊文件是否落地（-D）。远端 sender 带 'D'
	// 时 flist 中才会有设备条目，两端必须一致。
	preserveDevs   bool
	preserveXattrs bool
	preserveAcls   bool
	xattrSumLen    int // 缩写 xattr 值摘要字节数（与协商 checksum 一致）
	// metaWarns 限制 -X/-A 落地失败的告警条数（上游 rsync 每文件一条，
	// 这里前 20 条原样打印，之后只计数，避免刷屏掩盖真正的问题）。
	metaWarns     int
	metaWarnTotal int

	// --backup 选项：覆盖/删除前把旧条目移到备份位置
	backup BackupMode

	// --delete 选项：删除本地存在但 server file list 中没有的条目
	deleteMode bool
	// --delete-excluded：影响 wire 规则剔除与本地 delete 保护语义
	deleteExcluded bool
	// 过滤规则集：pull 时按 sender 视角上线发送给 C sender（构建 flist），
	// 本地 delete 扫描按 receiver 视角保护被排除条目
	filterRules *filter.RuleSet
	// -H 硬链接保留：与远端 sender 的 'H' 选项一致，决定 flist reader
	// 是否解析 XMIT_HLINKED 条目
	preserveHardLinks bool
	// --safe-links：落地符号链接前忽略指向传输树外部的链接。
	safeLinks bool
	// -K/--keep-dirlinks：目标端目录链接保留为目录，内容写进其目标。
	keepDirLinks bool
	// DestBasis 是 --link-dest/--copy-dest/--compare-dest 的基准集合。
	destBasis DestBasis
	// --modify-window：mtime 比较容差（秒），0 为精确。
	modifyWindow int64
	// --max-size / --min-size：接收端作为 generator 时，超出范围的文件
	// 直接跳过（不请求、不落地），对齐 generator.c:1707/1715 的 goto cleanup。
	// C 端 push 时 generator 在远端（daemon 侧），因此 daemon receiver 必须
	// 自己应用该过滤；pull 时 client 就是 generator。
	sizeFilter SizeFilter
	// delete 时机家族与 --delay-updates。
	deleteTiming DeleteTiming
	delayUpdates bool
	// --partial / --partial-dir：传输中断时保留已接收的部分文件
	keepPartial bool
	partialDir  string
	// 删除统计（对应 rsync stats.deleted_*，用于 NDX_DEL_STATS 上报）
	deletedFiles    int
	deletedDirs     int
	deletedSymlinks int
	deletedDevices  int
	deletedSpecials int

	// 拉取统计
	filesPulled int
	bytesPulled int64

	// 传输报告（对齐原版 rsync 输出）：文件列表总条目与已处理条目数，
	// 用于生成 (xfr#N, to-chk=X/Y) 进度计数。
	totalEntries int
	entriesSeen  int

	// 复刻官方 rsync 88610d3：--update-links —— 目标端存在 mtime 更新的
	// 同名符号链接时独立跳过替换（不依赖 --update）。
	updateLinks bool

	// daemon 服务端 push 模式（daemon_server.go 设置）：本进程是 server
	// receiver，PullFromRemote 的 filter list 时序走 server 侧分支。
	serverMode bool

	// 复刻官方 rsync 30f649d：--placement-log —— 已落到最终文件名的
	// 普通文件清单（每行一个相对路径），供监控进程后处理。
	placementLog *os.File

	// NDX 增量编码状态（发送给 sender 时使用）
	prevNdxPositive int32
	prevNdxNegative int32

	// NDX 增量解码状态（从 sender 读取响应时使用，独立于发送状态）
	readPrevPositive int32
	readPrevNegative int32

	// 压缩相关
	compressLevel    int
	compressedReader *CompressedTokenReader // 持久压缩 token reader，跨文件复用
	compressCodec    string                 // "" / "zlib" / "zstd" / "lz4"
	zstdSession      *zstdSessionReader     // zstd 会话级解码器（跨文件连续）

	// 协商后的校验和参数（默认 md5 / 16 字节 / seed 后置；SSH client 侧
	// 由 SetChecksumParams 按协商结果覆盖，server.go 内部桥接保持默认）。
	checksumKind    ChecksumKind
	xferSumLen      int32
	properSeedOrder bool

	// 实时进度（--progress / --info=progress2）。仅 client pull 侧注入；
	// server.go 创建的 receiver 不设置，避免打印污染协议流。
	progress *ProgressReporter

	// --stats 统计：literal/match 字节、新建计数、文件清单规模与总大小。
	literalBytes     int64
	matchedBytes     int64
	createdFiles     int
	createdDirs      int
	createdLinks     int
	statTotalFiles   int
	statRegFiles     int
	statDirFiles     int
	statLinkFiles    int
	totalFileSize    int64
	fileListBytes    int64
	fileListXferTime time.Duration
	// 线路字节计数（--stats 的 Total bytes sent/received），
	// 由 client 侧（syncRemoteToLocal）注入，server.go 不设置。
	wireOut *countingWriter
	wireIn  *countingReader

	// --inplace / --append（0=off, 1=--append, 2=--append-verify）：
	// append 时 generator 只发 sum_head 不发块和（generator.c:786），sender
	// 发送目标长度之后的尾部字面数据；append-verify 用 token 流尾部的 file
	// sum 校验「已有字节+新字节」，失败回退全量重传（对应 C 的 phase 2）。
	// inplace/append 落盘直接写目标文件，不做 tmp+rename。
	inplace     bool
	appendMode  int
	lastFileSum []byte

	// --sparse：写文件时把长零区间写成稀疏洞（syscompat.WriteSparseFile）。
	// append 时PrefixLen=已有 basis 长度，保留前缀不被截断（aee8f3d）。
	sparse bool
}

// SetInplace 设置 --inplace（落盘直接写目标文件，须在 PullFromRemote 前调用）。
func (r *Receiver) SetInplace(v bool) { r.inplace = v }

// SetAppendMode 设置 --append 模式（须在 PullFromRemote 前调用）。
func (r *Receiver) SetAppendMode(v int) { r.appendMode = v }

// SetSparse 设置 --sparse（须在 PullFromRemote 前调用）。
func (r *Receiver) SetSparse(v bool) { r.sparse = v }

// writeRegularFile 是普通文件的统一定盘入口：根据 --sparse 选择稀疏写
// （syscompat.WriteSparseFile）或普通 os.WriteFile。prefixLen>0 表示这是
// append 场景、data 的前 prefixLen 字节是目标端已有前缀；稀疏写时该段
// 原样写入、洞从 prefixLen 之后开始，对齐 upstream aee8f3d 的
// "preserve destination prefixes during sparse append"。
func (r *Receiver) writeRegularFile(path string, data []byte, perm os.FileMode, prefixLen int64) error {
	if r.sparse && syscompat.SparseSupported() {
		_, _, err := syscompat.WriteSparseFile(path, data, perm, prefixLen)
		return err
	}
	// 非稀疏平台也写出正确内容（全零），仅不省盘。
	return os.WriteFile(path, data, perm)
}

// SetChecksumParams 注入协商后的校验和参数。
// properSeedOrder 对外只影响 md5 块校验和的 seed 顺序（CF_CHKSUM_SEED_FIX）。
func (r *Receiver) SetChecksumParams(kind ChecksumKind, xferSumLen int32, properSeedOrder bool) {
	r.checksumKind = kind
	r.xferSumLen = xferSumLen
	r.properSeedOrder = properSeedOrder
}

// SetCompressCodec 注入协商后的压缩算法（须与 SetCompressLevel 配合）。
func (r *Receiver) SetCompressCodec(name string) { r.compressCodec = name }

// sumLen 返回文件级 file sum 的线上字节数。手动构造的 Receiver（单测）
// 未走构造函数时 xferSumLen 为 0，回退到 md5 默认的 16 字节。
func (r *Receiver) sumLen() int {
	if r.xferSumLen > 0 {
		return int(r.xferSumLen)
	}
	return 16
}

// SetProgressReporter 注入实时进度报告器（client 侧 opt-in）。
func (r *Receiver) SetProgressReporter(p *ProgressReporter) { r.progress = p }

// SetWireCounters 注入线路字节计数器（--stats 用，client 侧 opt-in）。
func (r *Receiver) SetWireCounters(out *countingWriter, in *countingReader) {
	r.wireOut, r.wireIn = out, in
}

// ServerErrors 返回对端经 mplex 报告的错误/警告文本。
// 调用方在传输收尾时检查，有错则非零退出，避免静默失败。
func (r *Receiver) ServerErrors() []string { return r.mplex.ServerErrors() }

func NewReceiver(r io.Reader, w io.Writer, outputDir string) *Receiver {
	return &Receiver{
		reader:           r,
		writer:           w,
		mplex:            NewMultiplexedReader(r), // 初始化但不立即使用
		proto:            30,
		blockSize:        700,
		checksummer:      checksum.New(),
		outputDir:        outputDir,
		checksumKind:     ChecksumMD5,
		xferSumLen:       16,
		prevNdxPositive:  -1,
		prevNdxNegative:  1,
		readPrevPositive: -1,
		readPrevNegative: 1,
		// SizeFilter 零值 {0,0} 是"只允许空文件"，必须显式初始化为未设置。
		sizeFilter: NoSizeFilter(),
	}
}

func (r *Receiver) Handshake() error {
	// handshake 阶段使用 raw reader（不经过 multiplexed）
	// Step 1: 读取 server 的 protocol
	proto := make([]byte, 4)
	if _, err := io.ReadFull(r.reader, proto); err != nil {
		return fmt.Errorf("read protocol: %w", err)
	}
	remoteProto := binary.LittleEndian.Uint32(proto)

	if remoteProto > uint32(r.proto) {
		r.proto = int(remoteProto)
	}

	// Step 2: 发送 protocol 给 server
	_, err := r.writer.Write(proto)
	if err != nil {
		return fmt.Errorf("send protocol: %w", err)
	}

	// Step 3: 读取 server 的 compat_flags（varint）
	// C server 在 setup_protocol 中调用 write_varint(f_out, compat_flags)
	// 注意：只有 server 发送 compat_flags，client 不需要发送回去
	serverCompatFlags, err := r.readVarintRaw()
	if err != nil {
		return fmt.Errorf("read server compat_flags: %w", err)
	}
	debugf("[HS_TRACE] receiver got server compat_flags=0x%X\n", serverCompatFlags)

	r.compatFlags = serverCompatFlags

	// Step 4: 读取 server 的 checksum_seed（4 字节）
	// compat.c:829: write_int(f_out, checksum_seed)
	seedBuf := make([]byte, 4)
	if _, err := io.ReadFull(r.reader, seedBuf); err != nil {
		return fmt.Errorf("read checksum_seed: %w", err)
	}
	r.checksumSeed = binary.LittleEndian.Uint32(seedBuf)
	debugf("[HS_TRACE] receiver got checksum_seed=0x%08X\n", r.checksumSeed)

	return nil
}

// readVarintRaw 从 raw reader 读取 varint（不经过 multiplexed）
func (r *Receiver) readVarintRaw() (int32, error) {
	// 参考 io.c:read_varint 和 int_byte_extra 查找表
	var b [5]byte
	ch, err := r.readByteRaw()
	if err != nil {
		return 0, err
	}
	b[0] = ch

	extra := int_byte_extra[int(ch)/4]
	if extra > 0 {
		buf := make([]byte, extra)
		if _, err := io.ReadFull(r.reader, buf); err != nil {
			return 0, err
		}
		copy(b[1:], buf)
		b[extra] = ch & (byte(1)<<(8-extra) - 1)
	}

	// 解码为 int32
	result := int32(b[extra])
	for i := extra - 1; i >= 0; i-- {
		result = (result << 8) | int32(b[i])
	}
	return result, nil
}

// readByteRaw 从 raw reader 读取一个字节
func (r *Receiver) readByteRaw() (byte, error) {
	buf := make([]byte, 1)
	_, err := io.ReadFull(r.reader, buf)
	return buf[0], err
}

// int_byte_extra 查找表（与 C 代码 io.c:121-126 对应）
var int_byte_extra = []int{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // (00 - 3F)/4
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // (40 - 7F)/4
	1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, // (80 - BF)/4
	2, 2, 2, 2, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 5, 6, // (C0 - FF)/4
}

func (r *Receiver) Proto() int { return r.proto }

func (r *Receiver) SendFilterRules() error {
	// C sender 在 main.c:1295 启用 multiplexing 后读取 filter list
	// （recv_filter_list：am_sender 恒读取），所以 pull 端必须总是发送
	// 终止标记，规则以 write_int(len)+prefix+pattern 逐条发送。
	// 视角为 am_sender=false（exclude.c:send_rules elide 语义）：
	//   sender-side 规则（H/S）→ 上线（C sender 构建 flist 时使用）；
	//   receiver-side 规则（P/R）→ 本地专用，不上线；
	//   plain 规则 → 上线（--delete-excluded 时退化为 sender-side，仍上线）。
	// 发送格式：每条 write_int(len)+字符串，最后 write_int(0)，全部 multiplexed。
	if r.filterRules != nil {
		for _, ruleStr := range r.filterRules.WireStrings(false, r.deleteExcluded) {
			data := make([]byte, 4, 4+len(ruleStr))
			binary.LittleEndian.PutUint32(data, uint32(len(ruleStr)))
			data = append(data, ruleStr...)
			if _, err := WriteMultiplexed(r.writer, data); err != nil {
				return err
			}
		}
	}
	zero := make([]byte, 4)
	_, err := WriteMultiplexed(r.writer, zero)
	r.flushWriter()
	return err
}

// flushWriter 刷新底层 bufio 缓冲（若有）。Receiver 的所有发送方法
// 必须调用，否则数据滞留本地缓冲导致 server 端阻塞等待。
func (r *Receiver) flushWriter() {
	if f, ok := r.writer.(interface{ Flush() error }); ok {
		f.Flush()
	}
}

// SetCompressLevel 设置压缩级别
// level=0 表示不压缩
// level=1..9 表示 flate 压缩级别
func (r *Receiver) SetCompressLevel(level int) {
	r.compressLevel = level
}

// SetPreserveUIDGID 设置 preserve uid/gid 选项（对应 -o/-g 或 -a）。
// 决定是否读取 server 发来的 uid/gid id lists，以及落盘时是否 chown。
func (r *Receiver) SetPreserveUIDGID(uid, gid bool) {
	r.preserveUID = uid
	r.preserveGID = gid
}

// SetPreservePerms 设置 preserve permissions 选项（对应 -p 或 -a）。
// 决定落盘时是否 chmod 还原 mode（含 setuid/setgid/sticky 位）。
func (r *Receiver) SetPreservePerms(v bool) {
	r.preservePerms = v
}

// SetPreserveLinks 设置 preserve links 选项（对应 -l 或 -a）。
// 决定 file list 中符号链接目标字段是否被读取，必须与 sender 端选项一致。
func (r *Receiver) SetPreserveLinks(v bool) {
	r.preserveLinks = v
}

// SetDelete 启用 --delete：删除本地存在但 sender file list 中没有的条目。
func (r *Receiver) SetDelete(v bool) {
	r.deleteMode = v
}

// SetDeleteExcluded 设置 --delete-excluded 模式。
func (r *Receiver) SetDeleteExcluded(v bool) { r.deleteExcluded = v }

// SetFilterRules 注入过滤规则集（pull 线上发送 + 本地 delete 保护共用）。
func (r *Receiver) SetFilterRules(rs *filter.RuleSet) { r.filterRules = rs }

// SetPreserveHardLinks 设置 -H（须与远端命令的 'H' 一致）。
// FileListReader 在 PullFromRemote 创建时读取此标志。
func (r *Receiver) SetPreserveHardLinks(v bool) { r.preserveHardLinks = v }

// SetSafeLinks 设置 --safe-links：落地符号链接前用 unsafeSymlink 判断，
// 指向传输树外部的链接被忽略（对齐 generator.c:1558）。
func (r *Receiver) SetSafeLinks(v bool) { r.safeLinks = v }

// SetKeepDirLinks 设置 -K/--keep-dirlinks：目标端已存在“指向目录的符号链接”、
// 且源条目是目录时，保留该链接并把内容写进其目标，而不是替换成真实目录。
func (r *Receiver) SetKeepDirLinks(v bool) { r.keepDirLinks = v }

// SetDestBasis 设置增量备份基准（--link-dest/--copy-dest/--compare-dest）。
func (r *Receiver) SetDestBasis(b DestBasis) { r.destBasis = b }

// SetModifyWindow 设置 --modify-window：mtime 比较容差（秒）。
func (r *Receiver) SetModifyWindow(v int64) { r.modifyWindow = v }

// SetSizeFilter 注入 --max-size / --min-size：接收端充当 generator 时，
// 超出大小的普通文件不请求、不落地（对齐 generator.c 的 skip 分支）。
func (r *Receiver) SetSizeFilter(f SizeFilter) { r.sizeFilter = f }

// SetDeleteTiming 设置 --delete-before/during/delay/after 的时机。
func (r *Receiver) SetDeleteTiming(t DeleteTiming) { r.deleteTiming = t }

// SetDelayUpdates 设置 --delay-updates。
func (r *Receiver) SetDelayUpdates(v bool) { r.delayUpdates = v }

// symlinkAllowed 判断一条符号链接是否应被落地。未启用 --safe-links 时恒为 true；
// 启用时用 unsafeSymlink 检查目标是否逃出传输树，逃出则丢弃（对齐
// generator.c:1558）。linkName 是链接目标，entryName 是链接相对传输根的路径。
func (r *Receiver) symlinkAllowed(linkName, entryName string) bool {
	if !r.safeLinks {
		return true
	}
	return !unsafeSymlink(linkName, entryName)
}

// SetPreserveDevices 设置 -D（设备 + 特殊文件）。须与远端命令的 'D' 一致。
func (r *Receiver) SetPreserveDevices(v bool) { r.preserveDevs = v }

// SetPreserveAcls 设置 -A。
func (r *Receiver) SetPreserveAcls(v bool) { r.preserveAcls = v }

// SetPreserveXattrs 设置 -X。sumLen 为协商 checksum 的字节数（缩写值摘要长度）。
func (r *Receiver) SetPreserveXattrs(v bool, sumLen int) {
	r.preserveXattrs = v
	r.xattrSumLen = sumLen
}

// SetPartial 启用 --partial：传输中断时保留已接收的部分文件。
// partialDir 为空时（纯 --partial）按官方语义以真实文件名保留，
// 下次传输自动将其作为 delta basis；指定 --partial-dir 时保留到该目录。
// 仅普通文件的 token 流中断生效（压缩路径无法逐 token 捕获，中断即丢弃）。
func (r *Receiver) SetPartial(keep bool, dir string) {
	r.keepPartial = keep
	r.partialDir = dir
}

// SetBackup 配置 --backup 策略（对齐 rsync 原版：backup-dir 优先，
// 否则用 suffix 后缀；两者可叠加）。由 Sync 层按选项构造后传入。
func (r *Receiver) SetBackup(mode BackupMode) {
	r.backup = mode
}

// SetUpdateLinks 复刻官方 rsync 88610d3：目标端存在 mtime 更新的同名
// 符号链接时独立跳过替换（不依赖 --update）。
func (r *Receiver) SetUpdateLinks(v bool) {
	r.updateLinks = v
}

// SetPlacementLog 复刻官方 rsync 30f649d：打开用于记录已落盘文件的
// 追加日志。打开失败降级为关闭（不影响传输），返回错误供上层提示。
func (r *Receiver) SetPlacementLog(path string) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("open placement log %s: %w", path, err)
	}
	r.placementLog = f
	return nil
}

// recordPlacement 在文件成功落到最终名字后追加一行相对路径。
// 对应 C 版 --placement-log 只记录 verified regular files。
func (r *Receiver) recordPlacement(name string) {
	if r.placementLog == nil {
		return
	}
	if _, err := r.placementLog.WriteString(name + "\n"); err != nil {
		debugf("[PULL] warning: write placement log: %v\n", err)
	}
}

// SendCompressNotify 发送压缩级别通知给 sender（CF_COMPRESS_LEVEL 协商路径）
func (r *Receiver) SendCompressNotify(level int) error {
	if level <= 0 {
		return nil
	}
	levelBuf := make([]byte, 4)
	levelBuf[0] = byte(level)
	// 一帧 multiplexed MSG_DATA，载荷为 4 字节压缩级别
	tag := uint32(4&0xFFFFFF) | uint32((MPLEX_BASE+MSG_DATA)<<24)
	tagBytes := make([]byte, 4)
	binary.LittleEndian.PutUint32(tagBytes, tag)
	if _, err := r.writer.Write(tagBytes); err != nil {
		return err
	}
	_, err := r.writer.Write(levelBuf)
	r.flushWriter()
	return err
}

// NotifyCompression 通知 sender 启用压缩
// 对应 io.c 中 receiver 在 file list 接收完后发送的特殊标记
// 格式：multiplexed 4 字节数据帧，载荷为 4 字节压缩级别（zlib 兼容）
// 之后所有 token 数据都通过压缩流传输
func (r *Receiver) NotifyCompression() error {
	if r.compressLevel <= 0 {
		return nil
	}
	levelBuf := make([]byte, 4)
	levelBuf[0] = byte(r.compressLevel)
	// 多路复用一帧 MSG_DATA，载荷为 4 字节的压缩级别
	tag := uint32(4&0xFFFFFF) | uint32((MPLEX_BASE+MSG_DATA)<<24)
	tagBytes := make([]byte, 4)
	binary.LittleEndian.PutUint32(tagBytes, tag)
	if _, err := r.writer.Write(tagBytes); err != nil {
		return err
	}
	_, err := r.writer.Write(levelBuf)
	return err
}

func (r *Receiver) SendNdx(ndx int32) error {
	// C sender 在 main.c:1295 启用 multiplexing 后调用 send_files
	// send_files 通过 read_ndx_and_attrs → read_ndx 从 multiplexed stream 读取 NDX
	// 所以 generator 发送的 NDX 必须封装成 multiplexed MSG_DATA 帧
	var buf bytes.Buffer
	if _, err := WriteNdx(&buf, ndx, &r.prevNdxPositive, &r.prevNdxNegative, r.proto >= 30); err != nil {
		return err
	}
	_, err := WriteMultiplexed(r.writer, buf.Bytes())
	r.flushWriter()
	return err
}

// SendIflags 写入 generator 在 NDX 之后的 iflags（对应 rsync write_shortint）。
// 对应 generator.c:itemize() 在 protocol >= 29 时无条件调用的 write_shortint。
// 调用本方法后再调用 SendBlockMetadata，否则 sender 端的 ReadBlockMetadata 会读到错误的 iflags 数据。
func (r *Receiver) SendIflags(iflags uint16) error {
	if r.proto < 29 {
		return nil
	}
	// iflags 也必须封装成 multiplexed frame
	data := make([]byte, 2)
	binary.LittleEndian.PutUint16(data, iflags)
	_, err := WriteMultiplexed(r.writer, data)
	r.flushWriter()
	return err
}

// sendXattrRequest 发送 generator 的 xattr 完整值请求（xattrs.c:623
// send_xattr_request(NULL, file, fd) 分支）：varint(num 相对差) 列表 + varint(0)。
// nums 是 1-based 的 abbrev xattr 编号（对应 entry.Xattrs 索引+1）。
// 须在 SendIflags 之后、SendBlockMetadata 之前调用（generator.c:591 顺序）。
func (r *Receiver) sendXattrRequest(nums []int32) error {
	var buf bytes.Buffer
	prior := int32(0)
	for _, num := range nums {
		buf.Write(EncodeVarint(num - prior))
		prior = num
	}
	buf.Write(EncodeVarint(0)) // 终止
	if _, err := WriteMultiplexed(r.writer, buf.Bytes()); err != nil {
		return err
	}
	r.flushWriter()
	return nil
}

// recvXattrResponse 读取 sender 的 xattr 完整值响应（xattrs.c:681
// recv_xattr_request 的 receiver 分支）：varint(num 相对差)+varint(len)+data
// ... + varint(0) 终止。把 entry.Xattrs 中对应 num 的摘要替换为完整值。
// 须在读 echo iflags 之后、ReadSumHead 之前调用（receiver.c:608 顺序）。
func (r *Receiver) recvXattrResponse(entry *FileEntry) error {
	num := int32(0)
	for {
		diff, err := r.mplex.ReadVarint()
		if err != nil {
			return err
		}
		if diff == 0 {
			break
		}
		num += diff
		dataLen, err := r.mplex.ReadVarint()
		if err != nil {
			return err
		}
		buf := make([]byte, dataLen)
		if _, err := io.ReadFull(r.mplex, buf); err != nil {
			return err
		}
		idx := int(num) - 1
		if idx < 0 || idx >= len(entry.Xattrs) {
			return fmt.Errorf("xattr response num %d out of range for %s (%d xattrs)",
				num, entry.Name, len(entry.Xattrs))
		}
		xa := &entry.Xattrs[idx]
		debugf("[PULL] xattr response num=%d name=%s len=%d digest=%x\n",
			num, xa.Name, len(buf), xa.Digest)
		xa.Value = buf
		xa.Digest = nil // 已是完整值
	}
	return nil
}

// abbrevXattrNums 返回 entry.Xattrs 中所有缩写值的 num（1-based 序号）。
func abbrevXattrNums(entry *FileEntry) []int32 {
	var nums []int32
	for i := range entry.Xattrs {
		if entry.Xattrs[i].Digest != nil {
			nums = append(nums, int32(i+1))
		}
	}
	return nums
}

func (r *Receiver) SendBlockMetadata(localPath string, fileSize int64) error {
	var count, blength, s2length, remainder int32

	if fileSize == 0 {
		count = 0
	} else {
		localData, err := os.ReadFile(localPath)
		if err != nil {
			count = 0
		} else {
			// 对齐官方 generator.c:generate_and_send_sums(fd, s.st_size)：
			// count/blength/remainder 全部基于本地 basis 文件长度计算，
			// 而非远端新文件大小（basis 比远端小时按远端算会越界 panic，
			// 且与官方语义不符）。s2length 取协商出的校验和线上长度
			//（md5/xxh128=16，xxh64/xxh3=8）。
			basisLen := int64(len(localData))
			blength = int32(r.blockSize)
			s2length = r.xferSumLen
			if basisLen > 0 {
				remainder = int32(basisLen % int64(r.blockSize))
				count = int32(basisLen / int64(r.blockSize))
				if remainder != 0 {
					count++
				}
			}

			weakSums := make([]uint32, count)
			strongSums := make([][]byte, count)

			for i := int32(0); i < count; i++ {
				offset := int(i) * r.blockSize
				if offset >= len(localData) {
					break
				}
				end := offset + r.blockSize
				if end > len(localData) {
					end = len(localData)
				}
				block := localData[offset:end]
				weakSums[i] = r.checksummer.WeakChecksum(block)
				strong := strongChecksumFor(r.checksumKind, r.checksumSeed, block, r.properSeedOrder)
				if len(strong) > int(s2length) {
					strong = strong[:s2length]
				}
				strongSums[i] = strong
			}

			hdr := make([]byte, 16)
			binary.LittleEndian.PutUint32(hdr[0:4], uint32(count))
			binary.LittleEndian.PutUint32(hdr[4:8], uint32(blength))
			binary.LittleEndian.PutUint32(hdr[8:12], uint32(s2length))
			binary.LittleEndian.PutUint32(hdr[12:16], uint32(remainder))

			if _, err := WriteMultiplexed(r.writer, hdr); err != nil {
				return err
			}

			for i := 0; i < int(count); i++ {
				weakBuf := make([]byte, 4)
				binary.LittleEndian.PutUint32(weakBuf, weakSums[i])
				if _, err := WriteMultiplexed(r.writer, weakBuf); err != nil {
					return err
				}
				if _, err := WriteMultiplexed(r.writer, strongSums[i]); err != nil {
					return err
				}
			}
			r.flushWriter()
			return nil
		}
	}

	// count==0 / fileSize==0 / 文件读取失败：写 sum_head(NULL) 即全 0
	// 完全对应 io.c:write_sum_head(NULL)：
	//   write_int(f, 0); write_int(f, 0); write_int(f, 0); write_int(f, 0)
	err := r.writeMultiplexedSumHead(count, blength, s2length, remainder)
	r.flushWriter()
	return err
}

// sendBlockMetadataAppendOnly 发送 --append 模式的 sum_head：按 basis 长度
// 计算 count/blength/remainder（与普通分块一致），但不发送块和 body——
// 对应 generator.c:generate_and_send_sums 的 append 分支（write_sum_head
// 之后直接 return）。sender 由 head 推出 basis 长度并发送尾部字面数据。
func (r *Receiver) sendBlockMetadataAppendOnly(basisLen int64) error {
	var count, blength, s2length, remainder int32
	blength = int32(r.blockSize)
	s2length = r.xferSumLen
	if basisLen > 0 {
		remainder = int32(basisLen % int64(r.blockSize))
		count = int32(basisLen / int64(r.blockSize))
		if remainder != 0 {
			count++
		}
	}
	if err := r.writeMultiplexedSumHead(count, blength, s2length, remainder); err != nil {
		return err
	}
	r.flushWriter()
	return nil
}

// writeMultiplexedSumHead 把 4 个 sum_head 字段打包进一个 multiplexed MSG_DATA 帧
// （对应 io.c:write_sum_head 一次性写入 4 个 write_int + 自动 multiplex）。
func (r *Receiver) writeMultiplexedSumHead(count, blength, s2length, remainder int32) error {
	var hdr [16]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(count))
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(blength))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(s2length))
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(remainder))
	_, err := WriteMultiplexed(r.writer, hdr[:])
	return err
}

func (r *Receiver) ReceiveTokens(fileSize int64, basisPath string, blength int) ([]byte, error) {
	var result []byte

	if r.compressLevel > 0 {
		return r.receiveCompressedTokens(basisPath, blength)
	}

	// 非压缩模式：读取 4 字节 int32 token（对应 write_int）
	rdr := r.mplex
	for {
		buf := make([]byte, 4)
		if _, err := io.ReadFull(rdr, buf); err != nil {
			return nil, fmt.Errorf("read token: %w", err)
		}
		token := int32(binary.LittleEndian.Uint32(buf))

		debugf("[RT_TRACE] token=%d (bytes=%x)\n", token, buf)

		if token == 0 {
			// token=0 后 sender 会紧跟发送 xfer_sum_len 字节的文件校验和
			// (match.c:458 write_buf(f, sender_file_sum, xfer_sum_len))
			// protocol >= 30 默认 MD5 = 16 字节。必须消费掉，否则后续数据错位。
			fileSum := make([]byte, r.sumLen())
			if _, err := io.ReadFull(rdr, fileSum); err != nil {
				return nil, fmt.Errorf("read file checksum: %w", err)
			}
			break
		}

		if token > 0 {
			data := make([]byte, token)
			if _, err := io.ReadFull(rdr, data); err != nil {
				return nil, fmt.Errorf("read literal data: %w", err)
			}
			debugf("[RT_TRACE]   literal data (%d bytes): %q\n", token, data)
			result = append(result, data...)
		} else {
			// 负 token：块匹配
			// 对应 token.c:simple_send_token 的 write_int(f, -(token+1))
			// receiver 需要从本地文件复制对应块
			// 简化：不支持 incremental 传输，遇到负 token 直接跳过
			debugf("[RT_TRACE]   negative token %d (block match), skipping\n", token)
			return nil, fmt.Errorf("negative token not supported: %d", token)
		}
	}

	return result, nil
}

// receiveCompressedTokens 读取压缩 token 流并解压
// basisPath 为本地 basis 文件路径（server sender 的 match token 引用
// 客户端 sum_head 里的块，即本地源文件内容）；空字符串表示全 literal。
func (r *Receiver) receiveCompressedTokens(basisPath string, blength int) ([]byte, error) {
	if r.compressedReader == nil {
		r.compressedReader = NewCompressedTokenReader(r.mplex)
	}
	var basisData []byte
	if basisPath != "" {
		basisData, _ = os.ReadFile(basisPath)
	}

	// 状态机读完整文件的压缩 token 流（含 match token 的 fake stored
	// 历史注入），END_FLAG 之后的 16 字节文件校验和在流外，单独消费
	result, err := r.compressedReader.ReadFileContents(r.mplex, basisData, blength, 0)
	if err != nil {
		return nil, fmt.Errorf("read compressed token: %w", err)
	}
	fileSum := make([]byte, r.sumLen())
	if _, err := io.ReadFull(r.mplex, fileSum); err != nil {
		return nil, fmt.Errorf("read file checksum: %w", err)
	}
	return result, nil
}

func (r *Receiver) ReceiveFileList() ([]FileToSend, error) {
	var files []FileToSend
	flReader := NewFileListReader(r.mplex, r.compatFlags)
	flReader.SetPreserveFlags(r.preserveUID, r.preserveGID, r.preserveLinks, r.preserveDevs, r.preserveDevs)
	flReader.SetPreserveXattrs(r.preserveXattrs, r.xattrSumLen)
	flReader.SetPreserveAcls(r.preserveAcls)

	flist, err := flReader.ReadFileList()
	if err != nil {
		return nil, fmt.Errorf("read file list: %w", err)
	}

	for _, entry := range flist.Entries {
		files = append(files, FileToSend{
			Name:       entry.Name,
			Size:       entry.Size,
			Mode:       entry.Mode,
			ModTime:    entry.ModTime,
			UID:        entry.UID,
			GID:        entry.GID,
			LinkTarget: entry.LinkName,
			IsSymlink:  entry.IsSymlink,
		})
	}

	return files, nil
}

func (r *Receiver) ReceiveFiles() error {
	files, err := r.ReceiveFileList()
	if err != nil {
		return fmt.Errorf("receive file list: %w", err)
	}

	debugf("[RF_TRACE] received %d files:\n", len(files))
	for i, file := range files {
		debugf("[RF_TRACE]   [%d] name=%s mode=0x%X size=%d\n", i, file.Name, file.Mode, file.Size)
	}

	// 接收完 file list 后，如果启用压缩，发送压缩通知给 sender
	// 对应 C 端 sender 在 file list 后等待 receiver 的压缩级别消息
	if err := r.NotifyCompression(); err != nil {
		return fmt.Errorf("notify compression: %w", err)
	}

	for i, file := range files {
		// 目录：本实现不在此处落盘元数据（由子项 MkdirAll 隐含创建），
		// 但需要处理 -K/--keep-dirlinks：目标端若是指向目录的符号链接，
		// 启用 -K 时保留，否则删除链接并创建真实目录。顶层 "." 不处理。
		if file.Mode&0xF000 == 0x4000 { // S_IFDIR
			if file.Name != "." {
				dirPath := filepath.Join(r.outputDir, file.Name)
				if fi, statErr := os.Lstat(dirPath); statErr == nil && fi.Mode()&os.ModeSymlink != 0 {
					if ti, e := os.Stat(dirPath); e != nil || !ti.IsDir() || !r.keepDirLinks {
						if err := os.Remove(dirPath); err != nil {
							return fmt.Errorf("replace dirlink %s: %w", file.Name, err)
						}
					}
				}
				if err := os.MkdirAll(dirPath, 0755); err != nil {
					return fmt.Errorf("mkdir %s: %w", file.Name, err)
				}
			}
			continue
		}

		// 符号链接：直接创建链接，不走 token 传输。
		// 但仍需发 NDX(i) + 无 ITEM_TRANSFER 的 iflags，并消费 sender 回写的
		// ndx+iflags echo（无 sum_head），否则响应流与后续文件错位。
		if file.IsSymlink {
			if !r.preserveLinks {
				// 对齐原版：未启用 -l/-a 时不落地符号链接（file list 中
				// 也没有链接目标字段）；仍回 NDX echo 保持流一致。
				debugf("[RECV] skipping non-regular file %s\n", file.Name)
				if err := r.sendNonTransferRequest(i, file.Name, ITEM_LOCAL_CHANGE|ITEM_IS_NEW, nil); err != nil {
					return err
				}
				continue
			}
			// --safe-links：链接指向传输树外部时直接丢弃，不落地。
			// 对齐 generator.c:1558 的 safe_symlinks 分支（itemize 后 cleanup）。
			if !r.symlinkAllowed(file.LinkTarget, file.Name) {
				debugf("[RECV] ignoring unsafe symlink %s -> %s\n", file.Name, file.LinkTarget)
				if err := r.sendNonTransferRequest(i, file.Name, ITEM_LOCAL_CHANGE|ITEM_IS_NEW, nil); err != nil {
					return err
				}
				continue
			}
			linkPath := filepath.Join(r.outputDir, file.Name)
			if err := os.MkdirAll(filepath.Dir(linkPath), 0755); err != nil {
				return fmt.Errorf("create dir for symlink %s: %w", file.Name, err)
			}
			os.Remove(linkPath) // 覆盖已存在的同名条目
			if err := os.Symlink(file.LinkTarget, linkPath); err != nil {
				return fmt.Errorf("create symlink %s -> %s: %w", file.Name, file.LinkTarget, err)
			}
			r.applyFileMetadata(linkPath, file.Mode, file.UID, file.GID, true)
			if err := r.sendNonTransferRequest(i, file.Name, ITEM_LOCAL_CHANGE|ITEM_IS_NEW, nil); err != nil {
				return err
			}
			fmt.Printf("created symlink: %s -> %s\n", file.Name, file.LinkTarget)
			continue
		}

		localPath := filepath.Join(r.outputDir, file.Name)

		// --max-size / --min-size：generator 直接跳过该文件——不发 NDX、
		// 不请求传输、也不在目标端创建（对齐 generator.c:1707/1715：
		// 判断后 goto cleanup，协议上什么都不发）。仅对普通文件生效，
		// 设备/特殊文件不受影响。
		if r.sizeFilter.Enabled() && isRegularFileMode(file.Mode) && !r.sizeFilter.Allows(file.Size) {
			debugf("[RECV] skip %s: size %d outside [%d,%d]\n",
				file.Name, file.Size, r.sizeFilter.Min, r.sizeFilter.Max)
			continue
		}

		// --link-dest / --copy-dest / --compare-dest：基准中已有一致文件时
		// 本地硬链接 / 复制 / 跳过，不向 sender 请求传输。
		if !r.destBasis.Empty() {
			handled, basisErr := r.destBasis.TryBasis(
				r.outputDir, file.Name, localPath, file.Size, file.ModTime, "", false)
			if basisErr != nil {
				return fmt.Errorf("dest-basis %s: %w", file.Name, basisErr)
			}
			if handled {
				fmt.Printf("reused from dest-basis: %s\n", file.Name)
				continue
			}
		}

		if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
			return fmt.Errorf("create dir for %s: %w", file.Name, err)
		}

		// 发送传输请求：NDX + iflags + sum_head
		if err := r.SendNdx(int32(i)); err != nil {
			return fmt.Errorf("send ndx for %s: %w", file.Name, err)
		}

		if err := r.SendIflags(ITEM_TRANSFER); err != nil {
			return fmt.Errorf("send iflags for %s: %w", file.Name, err)
		}

		if err := r.SendBlockMetadata(localPath, file.Size); err != nil {
			return fmt.Errorf("send block metadata for %s: %w", file.Name, err)
		}

		// C sender 会写回 NDX+iflags+sum_head（sender.c:442-443）
		// Go receiver 需要读取这个响应（使用独立的解码状态）
		_, err := ReadNdx(r.mplex, &r.readPrevPositive, &r.readPrevNegative, r.proto >= 30)
		if err != nil {
			return fmt.Errorf("read response ndx for %s: %w", file.Name, err)
		}

		if r.proto >= 29 {
			_, err := ReadShortInt(r.mplex)
			if err != nil {
				return fmt.Errorf("read response iflags for %s: %w", file.Name, err)
			}
		}

		// 读取 sender 写回的 sum_head（内容与请求相同，忽略）
		_, _, _, _, err = ReadSumHead(r.mplex)
		if err != nil {
			return fmt.Errorf("read response sum_head for %s: %w", file.Name, err)
		}

		// 现在可以读取 token 数据了
		data, err := r.ReceiveTokens(file.Size, localPath, r.blockSize)
		if err != nil {
			return fmt.Errorf("receive tokens for %s: %w", file.Name, err)
		}

		// --backup：覆盖前先备份旧文件
		if _, err := r.backupExisting(file.Name, localPath); err != nil {
			return err
		}
		if err := r.writeRegularFile(localPath, data, os.FileMode(file.Mode&0777), 0); err != nil {
			return fmt.Errorf("write %s: %w", file.Name, err)
		}

		if err := os.Chtimes(localPath, time.Unix(file.ModTime, 0), time.Unix(file.ModTime, 0)); err != nil {
			return fmt.Errorf("set mtime for %s: %w", file.Name, err)
		}
		r.applyFileMetadata(localPath, file.Mode, file.UID, file.GID, false)

		fmt.Printf("received: %s (%d bytes)\n", file.Name, len(data))
	}

	return r.SendNdx(-1)
}

func (r *Receiver) Run() error {
	if err := r.Handshake(); err != nil {
		return fmt.Errorf("handshake: %w", err)
	}

	if err := r.SendFilterRules(); err != nil {
		return fmt.Errorf("send filter rules: %w", err)
	}

	return r.ReceiveFiles()
}

// readOneIDList 读取一个 id list（uid 或 gid），以 id=0 结束。
// 参考 uidlist.c:recv_id_list —— protocol >= 30 时 id 为 varint，
// 每个条目跟 1 字节名字长度 + 名字。
func (r *Receiver) readOneIDList() error {
	for {
		id, err := r.mplex.ReadVarint()
		if err != nil {
			return fmt.Errorf("read id: %w", err)
		}
		if id == 0 {
			return nil
		}
		nameLen, err := r.mplex.ReadByte()
		if err != nil {
			return fmt.Errorf("read id name len: %w", err)
		}
		if nameLen > 0 {
			nameBuf := make([]byte, nameLen)
			if _, err := io.ReadFull(r.mplex, nameBuf); err != nil {
				return fmt.Errorf("read id name: %w", err)
			}
		}
	}
}

// readIDLists 读取 server sender 发来的 uid/gid list（preserve uid/gid 时发送）。
// 必须消费掉，否则后续 NDX 流会错位。
func (r *Receiver) readIDLists() error {
	if r.preserveUID {
		if err := r.readOneIDList(); err != nil {
			return fmt.Errorf("read uid list: %w", err)
		}
	}
	if r.preserveGID {
		if err := r.readOneIDList(); err != nil {
			return fmt.Errorf("read gid list: %w", err)
		}
	}
	return nil
}

// PullFromRemote 对接真实 rsync --server --sender 的完整拉取流程。
// 本地扮演 generator + receiver 双角色（对应 rsync client pull 模式）：
//  1. 读取 server sender 的 file list（含 "." 顶层目录条目）
//  2. 读取 id lists（server preserve uid/gid 时）
//  3. 对每个普通文件：generator 发 NDX+iflags(ITEM_TRANSFER)+sum_head
//     （含本地 basis 文件的块校验和）→ 读取 sender 回写的 NDX+iflags+sum_head
//     → receiver 接收 token 流（literal + match 块）重建文件
//  4. 目录/符号链接：本地直接创建（不发 NDX）
//  5. 结束时发 NDX_DONE，server sender 收到后退出
func (r *Receiver) PullFromRemote() error {
	// 复刻官方 rsync 30f649d：placement log 在整个传输结束后关闭。
	if r.placementLog != nil {
		defer r.placementLog.Close()
	}

	// 0. filter list 时序分流：
	//   - client pull（默认）：发送 filter list 终止标记——server sender 在
	//     do_server_sender 之前会无条件调用 recv_filter_list(f_in)
	//     （exclude.c 中 am_sender 条件恒成立），必须发送 write_int(0)
	//     （multiplexed 帧）终止标记，否则 server 永远阻塞。
	//   - daemon server push（serverMode）：本进程是 server receiver，
	//     不向 client sender 发任何东西；仅当参数含 --delete 时按
	//     do_server_recv 的顺序先读 client 的规则流（exclude.c:1672，
	//     receiver_wants_list 条件）。
	if r.serverMode {
		if r.deleteMode {
			if err := readDaemonFilterRules(r.mplex); err != nil {
				return fmt.Errorf("read filter rules: %w", err)
			}
		}
	} else {
		if err := r.SendFilterRules(); err != nil {
			return fmt.Errorf("send filter rules: %w", err)
		}
	}

	// 1. 读取 file list
	// --stats：file list 传输耗时与线路字节（含紧随其后的 id lists）
	var flWireBefore int64
	if r.wireIn != nil {
		flWireBefore = r.wireIn.n
	}
	flXferStart := time.Now()
	flReader := NewFileListReader(r.mplex, r.compatFlags)
	flReader.SetPreserveFlags(r.preserveUID, r.preserveGID, r.preserveLinks, r.preserveDevs, r.preserveDevs)
	flReader.SetPreserveHardLinks(r.preserveHardLinks)
	flReader.SetPreserveXattrs(r.preserveXattrs, r.xattrSumLen)
	flReader.SetPreserveAcls(r.preserveAcls)
	fl, err := flReader.ReadFileList()
	if err != nil {
		return fmt.Errorf("read file list: %w", err)
	}
	r.fileListXferTime = time.Since(flXferStart)
	debugf("[PULL] received %d file list entries\n", len(fl.Entries))
	r.totalEntries = len(fl.Entries)
	r.entriesSeen = 0
	r.progress.Init(r.totalEntries)
	if r.wireIn != nil {
		r.fileListBytes = r.wireIn.n - flWireBefore
	}

	// --stats 文件清单规模与总大小（按条目类型分桶）
	r.statTotalFiles = len(fl.Entries)
	for i := range fl.Entries {
		entry := &fl.Entries[i]
		if entry.IsDir {
			r.statDirFiles++
		} else if entry.IsSymlink {
			r.statLinkFiles++
		} else {
			r.statRegFiles++
			r.totalFileSize += entry.Size
		}
	}

	// 2. 读取 id lists（server 选项含 -a/-o/-g 时发送）
	debugf("[PULL] after flist: mplex remaining=%d\n", r.mplex.BufRemaining())
	if err := r.readIDLists(); err != nil {
		return err
	}
	debugf("[PULL] after idlists: mplex remaining=%d\n", r.mplex.BufRemaining())
	r.mplex.EnableRawLog()

	// 2b. --delete：删除本地存在但 sender file list 中没有的条目。
	// 采用 delete_before 语义（一次性比对整棵本地树），与后续 generator
	// NDX 循环解耦。必须在读取 basis 文件之前完成，避免 basis 引用已删文件。
	// 目标目录不存在时先创建（对齐原版 rsync 目标端目录不存在即新建的行为），
	// 否则 delete 扫描会因 lstat 失败直接报错退出。
	if r.deleteMode {
		if err := os.MkdirAll(r.outputDir, 0755); err != nil {
			return fmt.Errorf("create output dir: %w", err)
		}
		// --delete-after：删除推迟到传输完成后（收尾 NDX_DONE 之前）。
		// 其余 timing（before/during/delay/default）在循环前一次性删除：
		// 对最终文件系统状态与 C 端各 timing 一致（删除集合相同）。
		if r.deleteTiming != DeleteTimingAfter {
			if err := r.deleteExtraneous(fl.Entries); err != nil {
				return fmt.Errorf("delete extraneous: %w", err)
			}
		}
	}

	// 3. 压缩通知（仅在 negotiated strings 协商出压缩级别时发送）。
	// 注意：官方协议没有 CF_COMPRESS_LEVEL 这个 compat flag（0x20 实为
	// CF_CHKSUM_SEED_FIX），压缩级别协商走 negotiated strings（client_info
	// 请求 'v'）。gosync 当前握手未启用 negotiated strings，因此不发通知，
	// 压缩走 zlib 默认路径（与原版行为一致，e2e 已验证）。

	// -p/-o/-g 落盘：目录权限统一延后到所有文件传输完成后再应用，
	// 否则把目录 chmod 成只读（如 0555）会导致后续子项写入失败。
	// 对应 rsync 对目录 set_file_attrs 的延后处理；按深度递减应用。
	type pendingDirMeta struct {
		path     string
		mode     uint32
		uid, gid uint32
	}
	var pendingDirs []pendingDirMeta

	// 4. generator + receiver 循环
	// 注意：fl.Entries 已按 rsync 排序语义排好序（SortAndClean），
	// 槽位（含去重失活的槽位）与 server 端排序后的数组一一对应，
	// 因此循环下标 i 就是 NDX 索引。失活条目跳过传输但保留索引位置。
	//
	// 重要：目录/符号链接条目也必须发 NDX（真实 generator 的行为，
	// generator.c:itemize — 新条目带 ITEM_IS_NEW、mtime 变化带 ITEM_REPORT_TIME，
	// 都属于 SIGNIFICANT_ITEM_FLAGS）。sender 对非 ITEM_TRANSFER 的请求只回写
	// ndx+iflags echo（sender.c:write_ndx_and_attrs，无 sum_head/token），
	// 必须消费掉，否则 NDX 增量编码状态与响应流全部错位。
	//
	// -H 硬链接后续条目收集：实际 os.Link 延后到主循环结束后统一执行，
	// 因为排序序不保证组首条目先被处理（如 a.txt 引用 b.txt 的组首）。
	type hlinkFollower struct{ name, leader string }
	var pendingHlinks []hlinkFollower
	// -X 扩展属性落地：主循环只收集，循环后统一设置（此时文件/目录已就位）。
	type xattrApply struct {
		path   string
		xattrs []syscompat.XAttr
	}
	var pendingXattrs []xattrApply
	// -A ACL 落地：同样延后到主循环结束后统一设置。
	type aclApply struct {
		path  string
		mode  uint32
		isDir bool
		acc   *syscompat.ACL
		def   *syscompat.ACL
	}
	var pendingACLs []aclApply
	for i := range fl.Entries {
		entry := &fl.Entries[i]
		if !entry.Active {
			continue
		}
		// 收集 xattr（所有类型：普通文件/目录/符号链接/设备）。
		if r.preserveXattrs && len(entry.Xattrs) > 0 {
			pendingXattrs = append(pendingXattrs, xattrApply{
				path:   filepath.Join(r.outputDir, entry.Name),
				xattrs: entry.Xattrs,
			})
		}
		// 收集 ACL（非符号链接）。
		if r.preserveAcls && !entry.IsSymlink && entry.AccessACL != nil {
			pendingACLs = append(pendingACLs, aclApply{
				path:  filepath.Join(r.outputDir, entry.Name),
				mode:  entry.Mode,
				isDir: entry.IsDir,
				acc:   entry.AccessACL,
				def:   entry.DefaultACL,
			})
		}
		r.entriesSeen++
		// generator 每检查完一个条目（传输或跳过）都递减 progress2 的 to-chk
		r.progress.MarkChecked()

		// --max-size / --min-size：generator 对超出范围的普通文件直接跳过——
		// 不发 NDX、不请求传输、也不在目标端创建（对齐 generator.c:1707/1715
		// 判断后 goto cleanup，协议上什么都不发）。目录/符号链接/设备不受影响。
		if r.sizeFilter.Enabled() && !entry.IsDir && !entry.IsSymlink &&
			!entry.IsDevice && !entry.IsSpecial && !r.sizeFilter.Allows(entry.Size) {
			debugf("[PULL] skip %s: size %d outside [%d,%d]\n",
				entry.Name, entry.Size, r.sizeFilter.Min, r.sizeFilter.Max)
			continue
		}

		switch {
		case entry.IsDir:
			dirPath := filepath.Join(r.outputDir, entry.Name)
			destInfo, statErr := os.Lstat(dirPath)
			isNew := statErr != nil
			// -K/--keep-dirlinks：目标端是“指向目录的符号链接”且源是目录时，
			// 保留该链接（内容写进其目标），不替换成真实目录。
			// 未启用 -K 时对齐原版：删除该链接并创建真实目录。
			// 顶层 "." 永不删除，避免误删目标根。
			keepLink := false
			if statErr == nil && destInfo.Mode()&os.ModeSymlink != 0 && entry.Name != "." {
				if ti, e := os.Stat(dirPath); e == nil && ti.IsDir() && r.keepDirLinks {
					keepLink = true
				} else if err := os.Remove(dirPath); err != nil {
					return fmt.Errorf("replace dirlink %s: %w", entry.Name, err)
				}
			}
			// 目录权限延后应用：先用属主可写模式创建，避免只读 mode 阻断子项写入。
			// keepLink 时目录已由链接目标提供，无需（也不应）创建。
			if !keepLink {
				if err := os.MkdirAll(dirPath, 0700); err != nil {
					return fmt.Errorf("mkdir %s: %w", entry.Name, err)
				}
			}
			ctimeErr := os.Chtimes(dirPath, time.Unix(entry.ModTime, 0), time.Unix(entry.ModTime, 0))
			if ctimeErr != nil {
				return fmt.Errorf("chtimes dir %s: %w", entry.Name, err)
			}
			if isNew {
				r.createdDirs++
			}
			pendingDirs = append(pendingDirs, pendingDirMeta{
				path: dirPath, mode: entry.Mode, uid: entry.UID, gid: entry.GID,
			})
			// 对应 itemize(): 新目录 ITEM_IS_NEW；已存在但 mtime 变化 ITEM_REPORT_TIME；
			// 完全一致则不发 NDX（真实 generator 行为）
			var iflags uint16
			if isNew {
				iflags = ITEM_IS_NEW
			} else if !sameTime(time.Unix(entry.ModTime, 0).Unix(), dirMtime(dirPath), r.modifyWindow) {
				iflags = ITEM_REPORT_TIME
			} else {
				fmt.Printf("created dir: %s (unchanged, no ndx)\n", entry.Name)
				continue
			}
			if err := r.sendNonTransferRequest(i, entry.Name, iflags, entry); err != nil {
				return err
			}
			fmt.Printf("created dir: %s\n", entry.Name)

		case entry.IsSymlink:
			linkPath := filepath.Join(r.outputDir, entry.Name)
			destInfo, statErr := os.Lstat(linkPath)
			isNew := statErr != nil
			if !r.preserveLinks {
				// 对齐原版：未启用 -l/-a 时不落地符号链接（sender 端也不发
				// 链接目标，LinkName 为空）；但 isNew 时仍回 NDX echo，
				// 保持响应流与 sender 侧 itemize 序列一致。
				debugf("[PULL] skipping non-regular file %s\n", entry.Name)
				if isNew {
					if err := r.sendNonTransferRequest(i, entry.Name, ITEM_LOCAL_CHANGE|ITEM_IS_NEW, nil); err != nil {
						return err
					}
				}
				continue
			}
			// 复刻官方 rsync 88610d3（generator.c destination_link_is_newer）：
			// --update-links 时，若目标端同名条目存在、类型为符号链接（dest 是
			// 目录则不适用）且其 mtime 比源条目新，则跳过替换、不发 NDX
			// （对应 C 中在 itemize 之前 goto cleanup）。
			if statErr == nil && r.updateLinks &&
				destInfo.Mode()&os.ModeSymlink != 0 &&
				destInfo.ModTime().After(time.Unix(entry.ModTime, 0)) {
				fmt.Printf("%s is newer\n", entry.Name)
				continue
			}
			// --safe-links：链接指向传输树外部时丢弃，但仍按 isNew 回
			// NDX echo 保持响应流与 sender 的 itemize 序列一致。
			if !r.symlinkAllowed(entry.LinkName, entry.Name) {
				debugf("[PULL] ignoring unsafe symlink %s -> %s\n", entry.Name, entry.LinkName)
				if isNew {
					if err := r.sendNonTransferRequest(i, entry.Name, ITEM_LOCAL_CHANGE|ITEM_IS_NEW, nil); err != nil {
						return err
					}
				}
				continue
			}
			os.Remove(linkPath) // 已存在则先删除
			if err := os.Symlink(entry.LinkName, linkPath); err != nil {
				debugf("[PULL] warning: symlink %s -> %s: %v\n", linkPath, entry.LinkName, err)
			} else {
				// 符号链接只 chown（lchown，不改目标），不做 chmod。
				r.applyFileMetadata(linkPath, entry.Mode, entry.UID, entry.GID, true)
				r.createdLinks++
				fmt.Printf("created symlink: %s -> %s\n", entry.Name, entry.LinkName)
			}
			if isNew {
				// 对应 generator.c:1038 itemize(..., ITEM_LOCAL_CHANGE, ...) + ITEM_IS_NEW
				if err := r.sendNonTransferRequest(i, entry.Name, ITEM_LOCAL_CHANGE|ITEM_IS_NEW, entry); err != nil {
					return err
				}
			}

		case r.preserveHardLinks && entry.HlinkIndex >= 0 && !entry.HlinkFirst && !entry.IsDir && !entry.IsSymlink:
			// -H 硬链接后续条目：只回非传输 NDX echo（isNew 时），实际
			// os.Link 延后到主循环结束后统一执行（见 pendingHlinks）。
			// symlink follower 走上面的正常 symlink 分支（macOS 禁止链接 symlink）。
			linkPath := filepath.Join(r.outputDir, entry.Name)
			_, statErr := os.Lstat(linkPath)
			if statErr != nil {
				if err := r.sendNonTransferRequest(i, entry.Name, ITEM_LOCAL_CHANGE|ITEM_IS_NEW, nil); err != nil {
					return err
				}
			}
			pendingHlinks = append(pendingHlinks, hlinkFollower{name: entry.Name, leader: entry.HlinkLeaderName})

		case (entry.IsDevice || entry.IsSpecial) && r.preserveDevs:
			// -D 设备/特殊文件落地（generator.c:1615-1673：设备用 rdev
			// mknod，fifo 用 mkfifo，socket 用 mknod(S_IFSOCK)；后两者
			// 与设备通常都需要 root，失败时降级为警告而非中断）。
			// 不请求传输：generator 对这类条目只 itemize 本地创建结果。
			nodePath := filepath.Join(r.outputDir, entry.Name)
			destInfo, statErr := os.Lstat(nodePath)
			isNew := statErr != nil
			if statErr == nil {
				// 已存在：类型一致且 mtime 未变则跳过（quick_check_ok），
				// 否则删除重建。
				wantType := destInfo.Mode() & os.ModeType
				gotType := nodeModeType(entry.Mode)
				if wantType == gotType &&
					sameTime(destInfo.ModTime().Unix(), entry.ModTime, r.modifyWindow) {
					continue
				}
				if err := os.Remove(nodePath); err != nil {
					return fmt.Errorf("remove stale node %s: %w", entry.Name, err)
				}
			}
			if entry.IsDevice {
				if err := syscompat.Mknod(nodePath, entry.Mode, entry.RdevMajor, entry.RdevMinor); err != nil {
					debugf("[PULL] warning: mknod %s (0%o, %d:%d): %v\n",
						nodePath, entry.Mode, entry.RdevMajor, entry.RdevMinor, err)
					continue
				}
			} else if entry.Mode&0170000 == 0010000 {
				if err := syscompat.Mkfifo(nodePath, entry.Mode&07777); err != nil {
					debugf("[PULL] warning: mkfifo %s: %v\n", nodePath, err)
					continue
				}
			} else {
				if err := syscompat.Mknod(nodePath, entry.Mode, 0, 0); err != nil {
					debugf("[PULL] warning: mknod socket %s: %v\n", nodePath, err)
					continue
				}
			}
			r.applyFileMetadata(nodePath, entry.Mode, entry.UID, entry.GID, false)
			fmt.Printf("created %s: %s\n", nodeKindName(entry.Mode), entry.Name)
			if isNew {
				if err := r.sendNonTransferRequest(i, entry.Name, ITEM_LOCAL_CHANGE|ITEM_IS_NEW, entry); err != nil {
					return err
				}
			}

		default:
			// 普通文件（未启用 -D 时的设备/特殊文件条目也走这里跳过）
			if !entry.IsDir && !entry.IsSymlink && (entry.IsDevice || entry.IsSpecial) {
				debugf("[PULL] warning: skipping %s (device/special not supported)\n", entry.Name)
				continue
			}
			// --link-dest / --copy-dest / --compare-dest：基准中已有与源条目
			// 一致的文件时，按动作硬链接 / 复制 / 跳过，不向 sender 请求传输。
			// 与 rsync 相同，命中比较只用 flist 的 size/mtime（--checksum 的
			// 内容比较需要远端 flist 携带文件校验和，暂不支持）。
			if !r.destBasis.Empty() {
				dstPath := filepath.Join(r.outputDir, entry.Name)
				handled, err := r.destBasis.TryBasis(
					r.outputDir, entry.Name, dstPath, entry.Size, entry.ModTime, "", false)
				if err != nil {
					return fmt.Errorf("dest-basis %s: %w", entry.Name, err)
				}
				if handled {
					fmt.Printf("reused from dest-basis: %s\n", entry.Name)
					continue
				}
			}
			if err := r.pullOneFile(i, entry); err != nil {
				return err
			}
		}
	}

	// 4b. 目录元数据延后应用：按深度递减，保证子目录先于父目录应用。
	// 这样即使父目录最终是只读 mode，子目录/文件的写入也都已在此前完成。
	if len(pendingDirs) > 0 {
		sort.Slice(pendingDirs, func(i, j int) bool {
			return depthOf(pendingDirs[i].path) > depthOf(pendingDirs[j].path)
		})
		for _, d := range pendingDirs {
			r.applyFileMetadata(d.path, d.mode, d.uid, d.gid, false)
		}
	}

	// 4c. -H 硬链接落地：把每个 follower 硬链接到其组首条目。
	// 此时组首文件（无论传输还是本地已存在）都已就位。若 follower 本地
	// 已存在且与 leader 同 inode（比如已硬链接过），则跳过。
	for _, h := range pendingHlinks {
		if h.leader == "" {
			return fmt.Errorf("hard link follower %q has empty leader", h.name)
		}
		leaderPath := filepath.Join(r.outputDir, h.leader)
		linkPath := filepath.Join(r.outputDir, h.name)
		leaderDev, leaderIno, ok := syscompat.StatDevInoFromPath(leaderPath)
		if !ok {
			return fmt.Errorf("hard link leader %q missing on disk", h.leader)
		}
		if dev, ino, ok2 := syscompat.StatDevInoFromPath(linkPath); ok2 && dev == leaderDev && ino == leaderIno {
			continue // 已经是同一个 inode，无需重复链接
		}
		if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s before hardlink: %w", h.name, err)
		}
		if err := os.Link(leaderPath, linkPath); err != nil {
			return fmt.Errorf("hardlink %s -> %s: %w", h.leader, h.name, err)
		}
		r.createdLinks++
		fmt.Printf("created hardlink: %s => %s\n", h.name, h.leader)
	}

	// 4d. -X 扩展属性落地：对文件/目录上存在的条目设置 user.* xattr。
	// 符号链接用 lsetxattr 语义（x/sys/unix.Setxattr 默认不跟随链接吗？
	// 为避免跟随，符号链接跳过 xattr 落地——与上游 -X 对 symlink 的行为
	// 差异可接受，且 macOS 符号链接 xattr 支持有限）。
	for _, xa := range pendingXattrs {
		if _, err := os.Lstat(xa.path); err != nil {
			continue // 条目未落地（如权限不足设备），跳过
		}
		for _, attr := range xa.xattrs {
			if attr.Digest != nil {
				// 缩写值未取得完整值（非传输条目如目录/符号链接不会发
				// 二次请求）：绝不能把 16 字节摘要当真实值写入。
				debugf("[XATTR] skip unresolved abbrev %s on %s\n", attr.Name, xa.path)
				continue
			}
			localName := syscompat.XattrNameFromWire(attr.Name)
			if err := syscompat.SetXattr(xa.path, localName, attr.Value); err != nil {
				r.warnMeta("set_xattr %s on %s: %v", localName, xa.path, err)
			}
		}
	}

	// 4e. -A ACL 落地：先补齐可从 mode 推导的 obj perms
	// （user_obj=mode>>6、other_obj=mode&7，group_obj/mask 按上游恢复），
	// 再写入 access ACL；目录的 default ACL 单独处理。
	for _, a := range pendingACLs {
		if _, err := os.Lstat(a.path); err != nil {
			continue
		}
		acc := a.acc
		if acc != nil {
			acc = &syscompat.ACL{UserObj: acc.UserObj, GroupObj: acc.GroupObj, MaskObj: acc.MaskObj, OtherObj: acc.OtherObj, Names: acc.Names}
			if acc.UserObj == aclNoEntry {
				acc.UserObj = int((a.mode >> 6) & 7)
			}
			if acc.OtherObj == aclNoEntry {
				acc.OtherObj = int(a.mode & 7)
			}
			if acc.GroupObj == aclNoEntry {
				acc.GroupObj = int((a.mode >> 3) & 7)
			}
			if acc.MaskObj == aclNoEntry && len(acc.Names) > 0 {
				acc.MaskObj = int((a.mode >> 3) & 7)
			}
			if err := syscompat.SetFileACL(a.path, acc); err != nil {
				r.warnMeta("set_acl %s: %v", a.path, err)
			}
		}
		if a.isDir && a.def != nil {
			if a.def.UserObj == aclNoEntry && len(a.def.Names) == 0 {
				if err := syscompat.RemoveDefaultACL(a.path); err != nil {
					r.warnMeta("del_def_acl %s: %v", a.path, err)
				}
			} else if err := syscompat.SetDefaultACL(a.path, a.def); err != nil {
				r.warnMeta("set_def_acl %s: %v", a.path, err)
			}
		}
	}
	if r.metaWarnTotal > r.metaWarns {
		fmt.Fprintf(os.Stderr, "rsync warning: %d more -X/-A metadata warnings suppressed\n",
			r.metaWarnTotal-r.metaWarns)
	}

	// progress2：传输全部结束后打印最终全局行。
	r.progress.Finish()

	// --delete-after：传输完成后再删除多余条目（在 del stats 上报前完成，
	// 保证统计数字正确）。
	if r.deleteMode && r.deleteTiming == DeleteTimingAfter {
		if err := r.deleteExtraneous(fl.Entries); err != nil {
			return fmt.Errorf("delete extraneous (after): %w", err)
		}
	}

	// 5. 生成器收尾 NDX_DONE 序列（对应 generator.c:generate_files 末尾，
	// proto 31、无 --delay-updates、--delete during/无删除的选项组合）：
	//   EARLY_DELAY_DONE_MSG() = !delay_updates = true
	//   EARLY_DELETE_DONE_MSG() = !(delete_during==2 || delete_after) = true
	//   2392: write DONE                      (phase1)
	//   2395: proto>=29 && EARLY_DELAY  → DONE (phase2)
	//   2398: proto>=31 && EARLY_DELETE → [write_del_stats（--delete 时）] + DONE (phase3)
	// server sender 收到第 3 个 DONE 后 ++phase(3) > max_phase(2) 退出并回写
	// 最终 NDX_DONE（由调用方 drain）。只发 1 个会导致 server 报
	// "connection unexpectedly closed"。
	if r.proto >= 29 {
		for i := 0; i < 2; i++ {
			if err := r.SendNdx(NDX_DONE); err != nil {
				return fmt.Errorf("send NDX_DONE phase%d: %w", i+1, err)
			}
		}
		if r.proto >= 31 {
			// --delete：在 phase2 DONE 之后、phase3 DONE 之前上报删除统计。
			// 对应 generator.c:2398-2401（proto>=31 && EARLY_DELETE_DONE_MSG）：
			//   write_del_stats(f_out) + write_ndx(NDX_DONE)。
			// C sender 的 read_ndx_and_attrs 读到 NDX_DEL_STATS 会消费 5 个
			// varint 并转发给 receiver（rsync.c:340-344），然后继续等 DONE。
			if r.deleteMode {
				if err := r.SendDelStats(); err != nil {
					return fmt.Errorf("send del stats: %w", err)
				}
			}
			if err := r.SendNdx(NDX_DONE); err != nil {
				return fmt.Errorf("send NDX_DONE phase3: %w", err)
			}
		}
	} else {
		if err := r.SendNdx(NDX_DONE); err != nil {
			return fmt.Errorf("send NDX_DONE: %w", err)
		}
	}
	if f, ok := r.writer.(interface{ Flush() error }); ok {
		if err := f.Flush(); err != nil {
			return fmt.Errorf("flush NDX_DONE: %w", err)
		}
	}

	// 6. final goodbye（main.c:read_final_goodbye，proto>=31）：
	// server sender 收到第 3 个 DONE 退出 send_files 循环后，回写最终
	// NDX_DONE（--delete 时前面可能带 NDX_DEL_STATS），然后等待 goodbye：
	// client 再发 2 个 NDX_DONE，server 对第 1 个回 echo DONE，
	// 读完第 2 个后干净退出。
	if r.proto >= 31 {
		finalNdx, err := r.readFinalNdx()
		if err != nil {
			return fmt.Errorf("read final DONE: %w", err)
		}
		if finalNdx != NDX_DONE {
			return fmt.Errorf("expected final NDX_DONE, got %d", finalNdx)
		}
		for i := 0; i < 2; i++ {
			if err := r.SendNdx(NDX_DONE); err != nil {
				return fmt.Errorf("send goodbye DONE %d: %w", i+1, err)
			}
			echoNdx, err := r.readFinalNdx()
			if err != nil {
				// server 读到第 2 个 DONE 后立即退出，EOF 属正常收尾
				if i == 1 && (err == io.EOF || isEOLError(err)) {
					return nil
				}
				return fmt.Errorf("read goodbye echo %d: %w", i+1, err)
			}
			if echoNdx != NDX_DONE {
				return fmt.Errorf("goodbye echo %d: expected DONE, got %d", i+1, echoNdx)
			}
		}
	}

	return nil
}

// readFinalNdx 读取收尾阶段的一个 NDX，自动跳过 NDX_DEL_STATS(-3)。
// 对应 C 版 read_ndx_and_attrs：server sender 在 send_files 循环里读到
// generator 的 del_stats 后会消费 5 个 varint 并把 del_stats 原样转发回来
// （rsync.c:340-344，am_sender && am_server 时 write_del_stats(f_out)），
// 因此 client 收尾阶段读到的字节流里会混进一个 -3，必须消费掉才不会与
// 后续 DONE echo 错位。
func (r *Receiver) readFinalNdx() (int32, error) {
	for {
		ndx, err := ReadNdx(r.mplex, &r.readPrevPositive, &r.readPrevNegative, true)
		if err != nil {
			return 0, err
		}
		if ndx == NDX_DEL_STATS {
			for i := 0; i < 5; i++ {
				if _, err := r.mplex.ReadVarint(); err != nil {
					return 0, fmt.Errorf("read del_stats varint: %w", err)
				}
			}
			debugf("[DELETE] consumed forwarded del_stats in final handshake\n")
			continue
		}
		return ndx, nil
	}
}

// isEOLError 判断错误是否为连接 EOF（含 mplex 包装后的形式）
func isEOLError(err error) bool {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return true
	}
	return false
}

// sendNonTransferRequest 发送目录/符号链接/设备等非传输条目的 generator 请求
// （NDX + iflags），并消费 sender 回写的 ndx+iflags echo。
// 对应 sender.c：iflags 无 ITEM_TRANSFER 时 write_ndx_and_attrs 只回写
// ndx+iflags（无 sum_head/token），不消费会导致响应流错位。
// echo 若带 ITEM_BASIS_TYPE_FOLLOWS（1 字节 fnamecmp_type）或
// ITEM_XNAME_FOLLOWS（vstring，-H 硬链接条目恒带，值为组首名字），
// 必须一并消费（sender.c:write_ndx_and_attrs）。
//
// entry 非 nil 且启用 -X 时，若条目含缩写 xattr（Digest 非 nil），按
// generator.c:593-598 置 ITEM_REPORT_XATTR 并在 iflags 之后发二次请求，
// 再在 echo iflags 之后消费 sender 的完整值响应（sender.c:197）。此前该
// 路径漏发请求：只有目录带长 xattr（无传输文件共享 xattrCache）时摘要
// 无法解析，落地阶段会 skip unresolved abbrev，xattr 静默丢失。
// 跳过的条目（不落地）传 nil，避免请求无人消费的 xattr 响应。
func (r *Receiver) sendNonTransferRequest(ndx int, name string, iflags uint16, entry *FileEntry) error {
	if err := r.SendNdx(int32(ndx)); err != nil {
		return fmt.Errorf("send ndx for %s: %w", name, err)
	}
	var xattrNums []int32
	if r.preserveXattrs && entry != nil {
		xattrNums = abbrevXattrNums(entry)
		if len(xattrNums) > 0 {
			iflags |= ITEM_REPORT_XATTR
		}
	}
	if err := r.SendIflags(iflags); err != nil {
		return fmt.Errorf("send iflags for %s: %w", name, err)
	}
	if len(xattrNums) > 0 {
		if err := r.sendXattrRequest(xattrNums); err != nil {
			return fmt.Errorf("send xattr request for %s: %w", name, err)
		}
		debugf("[PULL] xattr request (non-transfer) %s nums=%v\n", name, xattrNums)
	}
	echoNdx, err := ReadNdx(r.mplex, &r.readPrevPositive, &r.readPrevNegative, r.proto >= 30)
	if err != nil {
		return fmt.Errorf("read echo ndx for %s: %w", name, err)
	}
	if echoNdx != int32(ndx) {
		return fmt.Errorf("echo ndx mismatch for %s: got %d, want %d", name, echoNdx, ndx)
	}
	var echoIflags uint16
	if r.proto >= 29 {
		echoIflags, err = ReadShortInt(r.mplex)
		if err != nil {
			return fmt.Errorf("read echo iflags for %s: %w", name, err)
		}
	}
	if echoIflags&ITEM_BASIS_TYPE_FOLLOWS != 0 {
		var b [1]byte
		if _, err := io.ReadFull(r.mplex, b[:]); err != nil {
			return fmt.Errorf("read echo fnamecmp_type for %s: %w", name, err)
		}
	}
	if echoIflags&ITEM_XNAME_FOLLOWS != 0 {
		if _, err := readVString(r.mplex); err != nil {
			return fmt.Errorf("read echo xname for %s: %w", name, err)
		}
	}
	if echoIflags&ITEM_REPORT_XATTR != 0 && len(xattrNums) > 0 && entry != nil {
		if err := r.recvXattrResponse(entry); err != nil {
			return fmt.Errorf("read xattr response for %s: %w", name, err)
		}
	}
	return nil
}

// dirMtime 返回目录的 mtime（秒），失败返回 0。
func dirMtime(path string) int64 {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	return fi.ModTime().Unix()
}

// pullOneFile 拉取单个普通文件：
// 发送 generator 请求（NDX+iflags+sum_head+块校验和），
// 读取 sender 响应，接收 token 流并重建本地文件。
// savePartialFile 按 --partial 语义保留传输中断时的部分数据。
// 官方行为（receiver.c:finish_transfer + util1.c:partial_dir_fname）：
//   - 无 --partial-dir：以真实文件名保留（下次传输自动作为 delta basis）
//   - 有 --partial-dir：保留到 <partial-dir>/<相对路径>
//
// 仅在 keepPartial 且已收到非空数据时保留。调用后传输随即中止
// （token 流错位无法继续），与流式协议的恢复能力一致。
func (r *Receiver) savePartialFile(entry *FileEntry, localPath string, data []byte) {
	if !r.keepPartial || len(data) == 0 {
		return
	}
	dest := localPath
	if r.partialDir != "" {
		// 相对 --partial-dir 相对于传输目标根解析（官方语义）；
		// 绝对路径按原样使用（官方要求该目录专用于 partial，不做安全检查）。
		pdir := r.partialDir
		if !filepath.IsAbs(pdir) {
			pdir = filepath.Join(r.outputDir, pdir)
		}
		dest = filepath.Join(pdir, entry.Name)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			fmt.Fprintf(os.Stderr, "rsync warning: cannot create partial dir for %s: %v\n", entry.Name, err)
			return
		}
	}
	if err := os.WriteFile(dest, data, os.FileMode(entry.Mode&0777)); err != nil {
		fmt.Fprintf(os.Stderr, "rsync warning: cannot save partial file for %s: %v\n", entry.Name, err)
		return
	}
	fmt.Fprintf(os.Stderr, "rsync warning: partial transfer for %s (kept %d bytes)\n", entry.Name, len(data))
}

// errAppendVerifyFailed 标记 --append-verify 的 file sum 校验失败，
// 由 pullOneFile 捕获并回退为全量重传（对应 C 的 phase 2 重传语义）。
var errAppendVerifyFailed = errors.New("append verify failed")

func (r *Receiver) pullOneFile(ndx int, entry *FileEntry) error {
	// --append：目标已不小于源时无事可做，跳过且不发 NDX（generator.c:1845
	// append_mode > 0 && st.st_size >= F_LENGTH(file) → goto cleanup）。
	if r.appendMode > 0 && !entry.IsDir && !entry.IsSymlink {
		if st, err := os.Lstat(filepath.Join(r.outputDir, entry.Name)); err == nil && st.Size() >= entry.Size {
			return nil
		}
	}
	if err := r.transferOneFile(ndx, entry, r.appendMode); err != nil {
		if r.appendMode == 2 && errors.Is(err, errAppendVerifyFailed) {
			// 对应 receiver.c phase 2：append 校验失败后以非 append 模式
			// 重传同一文件（generator 对 FLAG_FILE_SENT 条目重复发 NDX 合法）。
			r.warnMeta("append verify failed for %s, retrying with full transfer", entry.Name)
			return r.transferOneFile(ndx, entry, 0)
		}
		return err
	}
	return nil
}

// transferOneFile 完成"generator 请求 → 接收 token → 落盘"单个普通文件的
// 完整流程。appendMode>0 且本地已有更短前缀时按 append 语义请求：
// sum_head 之后不发块和 body（generator.c:786），sender 只发尾部字面数据。
func (r *Receiver) transferOneFile(ndx int, entry *FileEntry, appendMode int) error {
	startTime := time.Now()
	// 官方 1915782 语义：只有确认传输的文件才计入 progress2 总量。
	// --progress 模式下传输开始即打印文件名行（对齐原版 progress.c）。
	if r.progress.Enabled() {
		r.progress.ExpectFile(entry.Size)
		r.progress.FileStart(entry.Name, entry.Size)
	}
	localPath := filepath.Join(r.outputDir, entry.Name)

	// 确保父目录存在
	if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
		return fmt.Errorf("create dir for %s: %w", entry.Name, err)
	}

	// 发送 generator 请求：NDX + iflags + [xattr request] + sum_head
	if err := r.SendNdx(int32(ndx)); err != nil {
		return fmt.Errorf("send ndx for %s: %w", entry.Name, err)
	}
	// -X：若该文件含缩写 xattr（Digest 非 nil），置 ITEM_REPORT_XATTR 并
	// 在 sum_head 之前发 xattr 请求（generator.c:591 顺序）。sender 收到后
	// 会回送完整值，我们在 echo iflags 之后读取。
	xattrNums := abbrevXattrNums(entry)
	iflags := uint16(ITEM_TRANSFER)
	if r.preserveXattrs && len(xattrNums) > 0 {
		iflags |= ITEM_REPORT_XATTR
	}
	if err := r.SendIflags(iflags); err != nil {
		return fmt.Errorf("send iflags for %s: %w", entry.Name, err)
	}
	if len(xattrNums) > 0 {
		if err := r.sendXattrRequest(xattrNums); err != nil {
			return fmt.Errorf("send xattr request for %s: %w", entry.Name, err)
		}
		debugf("[PULL] xattr request %s nums=%v\n", entry.Name, xattrNums)
	}
	debugf("[PULL] before send ndx for %s: mplex remaining=%d\n", entry.Name, r.mplex.BufRemaining())
	// 块校验和：基于本地已有文件（basis）计算；文件不存在时 count=0（whole-file）。
	// --append 且本地已有更短前缀：只发 sum_head 不发块和 body
	// （generator.c:generate_and_send_sums append 分支），sender 由此推出
	// basis 长度并把剩余字节作为字面数据发送。
	basisData, _ := os.ReadFile(localPath)
	appendReq := appendMode > 0 && len(basisData) > 0 && int64(len(basisData)) < entry.Size
	if appendReq {
		if err := r.sendBlockMetadataAppendOnly(int64(len(basisData))); err != nil {
			return fmt.Errorf("send append sum_head for %s: %w", entry.Name, err)
		}
	} else if err := r.SendBlockMetadata(localPath, entry.Size); err != nil {
		return fmt.Errorf("send block metadata for %s: %w", entry.Name, err)
	}

	debugf("[PULL] before read response for %s: mplex remaining=%d rawlog=%d bytes\n", entry.Name, r.mplex.BufRemaining(), len(r.mplex.GetRawLog()))
	for i := 0; i < len(r.mplex.GetRawLog()) && i < 96; i += 32 {
		end := i + 32
		if end > len(r.mplex.GetRawLog()) {
			end = len(r.mplex.GetRawLog())
		}
		debugf("[RAW] %04x: %x\n", i, r.mplex.GetRawLog()[i:end])
	}
	// 读取 sender 回写的 NDX+iflags+sum_head（独立解码状态）
	respNdx, err := ReadNdx(r.mplex, &r.readPrevPositive, &r.readPrevNegative, r.proto >= 30)
	if err != nil {
		return fmt.Errorf("read response ndx for %s: %w", entry.Name, err)
	}
	if respNdx != int32(ndx) {
		return fmt.Errorf("response ndx mismatch for %s: got %d, want %d", entry.Name, respNdx, ndx)
	}
	if r.proto >= 29 {
		respIflags, err := ReadShortInt(r.mplex)
		if err != nil {
			return fmt.Errorf("read response iflags for %s: %w", entry.Name, err)
		}
		// 对应 receiver.c:557 read_ndx_and_attrs：echo 带 BASIS/XNAME 标志时
		// 消费 fnamecmp_type（1 字节）与 xname（vstring），否则流错位。
		if respIflags&ITEM_BASIS_TYPE_FOLLOWS != 0 {
			var b [1]byte
			if _, err := io.ReadFull(r.mplex, b[:]); err != nil {
				return fmt.Errorf("read response fnamecmp_type for %s: %w", entry.Name, err)
			}
		}
		if respIflags&ITEM_XNAME_FOLLOWS != 0 {
			if _, err := readVString(r.mplex); err != nil {
				return fmt.Errorf("read response xname for %s: %w", entry.Name, err)
			}
		}
		// -X：sender 在 echo iflags 里回 ITEM_REPORT_XATTR 时，紧接着发了
		// abbrev 完整值响应（sender.c:191 write_ndx_and_attrs），须在 sum_head
		// 之前读掉，否则 token 流错位（receiver.c:608 顺序）。
		if respIflags&ITEM_REPORT_XATTR != 0 && len(xattrNums) > 0 {
			if err := r.recvXattrResponse(entry); err != nil {
				return fmt.Errorf("read xattr response for %s: %w", entry.Name, err)
			}
		}
	}
	respCount, respBlength, respS2length, respRemainder, err := ReadSumHead(r.mplex)
	if err != nil {
		return fmt.Errorf("read response sum_head for %s: %w", entry.Name, err)
	}

	// 接收 token 流（literal + match 块），重建文件内容。
	// append 请求时 sender 只发尾部字面数据（count=0 → 无 match token），
	// 前缀来自本地文件。
	result, err := r.receiveTokensForPull(basisData, int(respBlength), int(respRemainder), entry.Size)
	if err != nil {
		var partial []byte
		if appendReq {
			partial = append(append([]byte{}, basisData...), result...)
		} else {
			partial = result
		}
		r.savePartialFile(entry, localPath, partial)
		return fmt.Errorf("receive tokens for %s: %w", entry.Name, err)
	}
	var data []byte
	if appendReq {
		data = make([]byte, 0, len(basisData)+len(result))
		data = append(data, basisData...)
		data = append(data, result...)
	} else {
		data = result
	}

	// 校验总大小
	if int64(len(data)) != entry.Size {
		r.savePartialFile(entry, localPath, data)
		return fmt.Errorf("size mismatch for %s: got %d, want %d", entry.Name, len(data), entry.Size)
	}

	// --append-verify：用 token 流尾部的 file sum 校验「已有字节 + 新字节」，
	// 失败不落盘，由 pullOneFile 回退为全量重传（receiver.c phase 2）。
	if appendReq && appendMode == 2 && len(r.lastFileSum) > 0 {
		if got := fileChecksumFor(r.checksumKind, data); !bytes.Equal(got, r.lastFileSum) {
			return fmt.Errorf("%w: file sum mismatch for %s", errAppendVerifyFailed, entry.Name)
		}
	}

	// 压缩 pull 路径的解压后字节无法逐 token 区分 literal/match，
	// --stats 按"全部 literal"保守记账（Matched data 记 0）。
	if r.compressLevel > 0 {
		r.literalBytes += int64(len(data))
	}

	// --backup：覆盖前先把旧文件移到备份位置（不影响已算好的 basisData）。
	if _, err := r.backupExisting(entry.Name, localPath); err != nil {
		return err
	}

	// 写入文件：--inplace / --append 直接写目标文件（原地更新语义——保持
	// inode、无 tmp+rename 的原子性，这正是 inplace 的定义）；默认仍走
	// 临时文件 + rename，避免半成品。
	// --sparse：改走 writeRegularFile（稀疏写）。append 时把已有 basis 长度
	// 作为 prefixLen 传入，前缀区的零不打洞、洞从 append 位置算起——对齐
	// upstream aee8f3d "preserve destination prefixes during sparse append"。
	var sparsePrefix int64
	if appendReq {
		sparsePrefix = int64(len(basisData))
	}
	if r.inplace || appendReq {
		if err := r.writeRegularFile(localPath, data, os.FileMode(entry.Mode&0777), sparsePrefix); err != nil {
			return fmt.Errorf("write in-place %s: %w", entry.Name, err)
		}
	} else {
		tmpPath := localPath + ".gosync-tmp"
		if err := r.writeRegularFile(tmpPath, data, os.FileMode(entry.Mode&0777), 0); err != nil {
			return fmt.Errorf("write %s: %w", entry.Name, err)
		}
		if err := os.Rename(tmpPath, localPath); err != nil {
			os.Remove(tmpPath)
			return fmt.Errorf("rename %s: %w", entry.Name, err)
		}
	}
	// 复刻官方 rsync 30f649d：文件已到达最终名字，记录到 placement log
	// （只记录普通文件；目录/符号链接不记）。
	r.recordPlacement(entry.Name)
	if err := os.Chtimes(localPath, time.Unix(entry.ModTime, 0), time.Unix(entry.ModTime, 0)); err != nil {
		return fmt.Errorf("set mtime for %s: %w", entry.Name, err)
	}

	// -p/-o/-g 落盘：chown 先行、chmod 随后（chown 会清掉 setuid/setgid），
	// 顺序对应 rsync.c:set_file_attrs。错误在 applyFileMetadata 内部降级处理。
	r.applyFileMetadata(localPath, entry.Mode, entry.UID, entry.GID, false)

	r.filesPulled++
	r.createdFiles++
	r.bytesPulled += int64(len(data))
	// 对齐原版 rsync 输出：文件名 + 大小/百分比/速度/耗时/(xfr#, to-chk) 统计行。
	// --progress 模式下文件名行已在传输开始时打印，这里只落最终统计行。
	if r.progress.Enabled() {
		r.progress.FileDone(int64(len(data)),
			time.Since(startTime), r.filesPulled, r.totalEntries-r.entriesSeen, r.totalEntries)
	} else {
		PrintFileTransfer(entry.Name, int64(len(data)),
			time.Since(startTime), r.filesPulled, r.totalEntries-r.entriesSeen, r.totalEntries)
	}
	_ = respCount
	_ = respS2length
	return nil
}

// receiveTokensForPull 接收 token 流并重建文件。
// match token（负数）：从本地 basis 数据中复制对应块；
// literal token（正数）：直接追加；
// token=0：结束标记，后跟 16 字节文件校验和（必须消费）。
func (r *Receiver) receiveTokensForPull(basisData []byte, blength, remainder int, fileSize int64) ([]byte, error) {
	var result []byte

	// 注意：即使 fileSize==0 也不能提前返回！
	// server 对空文件的响应仍然包含 token 结束标记（write_int(0)）+ 16 字节
	// file checksum（match.c:matched(-1) 无条件 write_int(0)，match.c:458
	// 无条件 write_buf(sender_file_sum)）。不消费会残留 20 字节，
	// 导致下一个请求的响应解析错位（表现为"echo ndx mismatch got -1"）。

	if r.compressLevel > 0 {
		data, err := r.compressedReaderPull(basisData, blength, remainder, int(fileSize))
		if err != nil {
			return nil, err
		}
		// 压缩流以 END_FLAG 结束（ReadFileContents 内部消费），
		// 流外紧跟 16 字节文件校验和（match.c:458），必须消费。
		// --append-verify 用它校验「已有字节+新字节」，先留存。
		fileSum := make([]byte, r.sumLen())
		if _, err := io.ReadFull(r.mplex, fileSum); err != nil {
			return nil, fmt.Errorf("read file checksum: %w", err)
		}
		r.lastFileSum = fileSum
		return data, nil
	}

	rdr := r.mplex
	for {
		buf := make([]byte, 4)
		if _, err := io.ReadFull(rdr, buf); err != nil {
			return result, fmt.Errorf("read token: %w", err)
		}
		token := int32(binary.LittleEndian.Uint32(buf))

		if token == 0 {
			// 消费文件校验和（protocol >= 30 默认 MD5，16 字节）。
			// --append-verify 用它校验「已有字节+新字节」，先留存。
			fileSum := make([]byte, r.sumLen())
			if _, err := io.ReadFull(rdr, fileSum); err != nil {
				return result, fmt.Errorf("read file checksum: %w", err)
			}
			r.lastFileSum = fileSum
			break
		}

		if token > 0 {
			data := make([]byte, token)
			if _, err := io.ReadFull(rdr, data); err != nil {
				// 返回已收到的部分数据，供 --partial 保留（--partial）
				return result, fmt.Errorf("read literal data: %w", err)
			}
			result = append(result, data...)
			r.progress.AddFileBytes(int64(token))
			r.literalBytes += int64(token)
		} else {
			// match token: -(blockIdx+1)，从 basis 数据复制对应块
			blockIdx := int(-token) - 1
			off := blockIdx * blength
			blockLen := blength
			if remainder > 0 && off+blength >= len(basisData) {
				blockLen = remainder
			}
			if off+blockLen > len(basisData) {
				return nil, fmt.Errorf("match token %d out of basis range (basis=%d, need %d+%d)",
					token, len(basisData), off, blockLen)
			}
			result = append(result, basisData[off:off+blockLen]...)
			r.progress.AddFileBytes(int64(blockLen))
			r.matchedBytes += int64(blockLen)
		}
	}

	return result, nil
}

// compressedReaderPull 按协商 codec 读取一个文件的压缩 token 流并重建内容。
// basisData 为本地 basis（match 内容来源），全 literal 时可为 nil。
// fileSize 用于 lz4/zstd 校验重建长度与推算 literal 总量。
func (r *Receiver) compressedReaderPull(basisData []byte, blength, remainder, fileSize int) ([]byte, error) {
	switch r.compressCodec {
	case "zstd":
		if r.zstdSession == nil {
			r.zstdSession = newZstdSessionReader()
		}
		data, err := zstdReadFile(r.mplex, r.zstdSession, basisData, blength, remainder, fileSize)
		if err != nil {
			return nil, fmt.Errorf("read zstd token: %w", err)
		}
		return data, nil
	case "lz4":
		data, err := lz4ReadFile(r.mplex, basisData, blength, remainder, fileSize)
		if err != nil {
			return nil, fmt.Errorf("read lz4 token: %w", err)
		}
		return data, nil
	default: // "", "zlib", "zlibx" → 现有 deflate 状态机
		if r.compressedReader == nil {
			r.compressedReader = NewCompressedTokenReader(r.mplex)
		}
		data, err := r.compressedReader.ReadFileContents(r.mplex, basisData, blength, remainder)
		if err != nil {
			return nil, fmt.Errorf("read compressed token: %w", err)
		}
		return data, nil
	}
}

// warnMeta 打印 -X/-A 落地失败告警：前 20 条原样输出，之后只累计，
// 收尾时打印被抑制的条数（避免大量同类失败刷屏）。
func (r *Receiver) warnMeta(format string, args ...any) {
	r.metaWarnTotal++
	if r.metaWarns >= 20 {
		return
	}
	r.metaWarns++
	fmt.Fprintf(os.Stderr, "rsync warning: "+format+"\n", args...)
}

// nodeModeType 将 wire 上的 Unix mode（S_IFxxx 位）映射为 Go os.FileMode
// 的类型位，用于 -D 设备/特殊文件的类型比对（quick_check_ok 语义）。
func nodeModeType(unixMode uint32) os.FileMode {
	switch unixMode & 0170000 {
	case 0020000: // S_IFCHR
		return os.ModeDevice | os.ModeCharDevice
	case 0060000: // S_IFBLK
		return os.ModeDevice
	case 0010000: // S_IFIFO
		return os.ModeNamedPipe
	case 0140000: // S_IFSOCK
		return os.ModeSocket
	default:
		return 0
	}
}

// nodeKindName 返回设备/特殊文件的可读类型名（创建日志用）。
func nodeKindName(unixMode uint32) string {
	switch unixMode & 0170000 {
	case 0020000:
		return "char device"
	case 0060000:
		return "block device"
	case 0010000:
		return "fifo"
	case 0140000:
		return "socket"
	default:
		return "node"
	}
}
