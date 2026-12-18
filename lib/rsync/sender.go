package rsync

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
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

type Sender struct {
	reader       io.Reader
	writer       io.Writer
	mplex        *MultiplexedReader
	proto        int
	compatFlags  int32
	checksumSeed uint32
	blockSize    int
	checksummer  *checksum.Checksum
	lastFname    string // 上一个文件名，用于 SAME_NAME 优化

	// preserve 选项（对应 -a 的各个子选项）
	preserveUID    bool
	preserveGID    bool
	preserveAtime  bool
	preserveLinks  bool
	preserveDevs   bool
	preserveSpecs  bool
	preserveXattrs bool     // -X：扩展属性（长值走摘要 + 二次请求完整传输）
	preserveAcls   bool     // -A：ACL（access + 目录 default）
	aclCacheState  aclCache // ACL 去重缓存（每条 file list 独立）
	// -H 硬链接保留：非目录且 nlink>1 的条目参与分组（flist.c:1471）
	preserveHardLinks bool
	numericIDs        bool // --numeric-ids，不发送/接收用户名组名

	// 上一个文件的 uid/gid/atime，用于 SAME_* 优化
	prevUID       uint32
	prevGID       uint32
	prevAtime     int64
	prevRdevMajor uint32 // 上一个设备条目的 rdev major（XMIT_SAME_RDEV_MAJOR 优化）

	// id list：收集所有出现过的 uid/gid，用于发送 id list
	uidList map[uint32]string
	gidList map[uint32]string

	// daemon 服务端 pull 模式（daemon_server.go 设置）：本进程是 server
	// sender，SendFiles 前先读 client receiver 的 filter list 终止标记。
	serverMode bool

	// NDX 增量编码状态（对应 C 代码 read_ndx 中的静态变量）
	prevNdxPositive int32
	prevNdxNegative int32

	// 转发给 receiver 时的 NDX 编码状态（独立于读 generator 的状态）
	fwdPrevPositive int32
	fwdPrevNegative int32

	// Generator 端的 NDX 编码状态（独立：模拟 C 代码中 generator 进程维护的状态）
	genPrevPositive int32
	genPrevNegative int32

	// 压缩相关
	compressLevel    int         // 0 表示不压缩；>0 表示 flate 压缩级别
	compressedWriter tokenWriter // 压缩 token 流 writer，懒加载（按协商 codec 选择实现）

	// --delete 模式
	deleteMode bool
	// --delete-excluded：plain 规则按 sender-side 处理（wire 发送时剔除）
	deleteExcluded bool
	// 过滤规则集（push 本地 flist 过滤 + --delete 时线上发送给 receiver）
	filterRules *filter.RuleSet
	// --max-size / --min-size：本地收集后按大小剔除普通文件
	sizeFilter SizeFilter
	// --files-from：本地收集后按白名单筛选普通文件
	filesFrom FilesFrom

	// 传输统计（SendFiles 成功后填充，供上层展示）
	filesSent int
	bytesSent int64
	// bytesTotal 是本次 file list 的文件总大小（对应原版 "total size is N"），
	// 供收尾统计使用。
	bytesTotal int64

	// 实时进度（--progress / --info=progress2）。仅 client push 侧注入；
	// server.go 创建的 sender 不设置，避免打印污染协议流。
	progress *ProgressReporter

	// 协商后的校验和与压缩参数（握手后由上层注入；默认对齐 protocol>=30 的
	// md5 / 16 字节 / seed 后置）
	checksumKind    ChecksumKind
	xferSumLen      int32
	properSeedOrder bool
	compressCodec   string // "" / "zlib" / "zstd" / "lz4"

	// --stats 统计：literal/match 字节、file list 字节与耗时、文件清单规模。
	literalBytes     int64
	matchedBytes     int64
	fileListBytes    int64
	fileListGenTime  time.Duration
	fileListXferTime time.Duration
	statTotalFiles   int
	statRegFiles     int
	statDirFiles     int
	statLinkFiles    int
	// 线路字节计数（--stats 的 Total bytes sent/received），
	// 由 client 侧（coordinator）注入，server.go 不设置。
	wireOut *countingWriter
	wireIn  *countingReader

	// --append 模式（0=off, 1=--append, 2=--append-verify）：push 时
	// generator 只发 sum_head 不发块和，sender 发送目标长度之后的尾部
	// 字面数据（match.c:match_sums append 分支）。
	appendMode int

	// 单文件源时不发送伪造的 "." 顶层目录条目：上游 main.c:768 在目标是
	// 具体文件时要求 file_total==1，多发 "." 会被算成 2 个文件而报错。
	// 零值 false 保持目录源/内部桥接路径的既有行为。
	omitTopDir bool

	// linkPolicy 汇总 -L/--copy-links、-k/--copy-dirlinks、
	// --copy-unsafe-links：决定符号链接是作为链接发送，还是 dereference
	// 成目标后发送。对应 C 端 copy_links / copy_dirlinks / copy_unsafe_links。
	linkPolicy LinkPolicy
}

// SetCopyLinks 设置 -L/--copy-links（须在 SendFiles 前调用）。
func (s *Sender) SetCopyLinks(v bool) { s.linkPolicy.CopyLinks = v }

// SetCopyDirLinks 设置 -k/--copy-dirlinks（须在 SendFiles 前调用）。
func (s *Sender) SetCopyDirLinks(v bool) { s.linkPolicy.CopyDirLinks = v }

// SetCopyUnsafeLinks 设置 --copy-unsafe-links（须在 SendFiles 前调用）。
func (s *Sender) SetCopyUnsafeLinks(v bool) { s.linkPolicy.CopyUnsafeLinks = v }

// SetLinkPolicy 一次性设置完整 link policy（须在 SendFiles 前调用）。
func (s *Sender) SetLinkPolicy(p LinkPolicy) { s.linkPolicy = p }

// SetAppendMode 设置 --append 模式（须在 NDX 循环前调用）。
func (s *Sender) SetAppendMode(v int) { s.appendMode = v }

// SetProgressReporter 注入实时进度报告器（client 侧 opt-in）。
func (s *Sender) SetProgressReporter(p *ProgressReporter) { s.progress = p }

// SetWireCounters 注入线路字节计数器（--stats 用，client 侧 opt-in）。
func (s *Sender) SetWireCounters(out *countingWriter, in *countingReader) {
	s.wireOut, s.wireIn = out, in
}

// FilesSent 返回本轮成功发送 token 的文件数
func (s *Sender) FilesSent() int { return s.filesSent }

// BytesSent 返回本轮实际传输的字节数
func (s *Sender) BytesSent() int64 { return s.bytesSent }

// ServerErrors 返回对端经 mplex 报告的错误/警告文本（如权限拒绝）。
// 调用方在传输收尾时检查，有错则非零退出，避免静默失败。
func (s *Sender) ServerErrors() []string { return s.mplex.ServerErrors() }

func NewSender(r io.Reader, w io.Writer) *Sender {
	return &Sender{
		reader:      r,
		writer:      w,
		mplex:       NewMultiplexedReader(r),
		proto:       30,
		blockSize:   700,
		checksummer: checksum.New(),
		// 默认 md5 / 16 字节（protocol>=30 语义）；SSH client 侧由
		// SetChecksumParams 按协商结果覆盖，server.go 内部桥接保持默认。
		checksumKind:    ChecksumMD5,
		xferSumLen:      16,
		prevNdxPositive: -1,
		prevNdxNegative: 1,
		fwdPrevPositive: -1,
		fwdPrevNegative: 1,
		genPrevPositive: -1,
		genPrevNegative: 1,
		uidList:         make(map[uint32]string),
		gidList:         make(map[uint32]string),
		// SizeFilter 零值是 {0,0}（= 只允许空文件），必须显式初始化为未设置，
		// 否则任何忘记调用 SetSizeFilter 的路径都会丢掉所有非空文件。
		sizeFilter: NoSizeFilter(),
	}
}

func (s *Sender) Protocol() int        { return s.proto }
func (s *Sender) CompatFlags() int32   { return s.compatFlags }
func (s *Sender) ChecksumSeed() uint32 { return s.checksumSeed }

// ReplaceMplex 替换 sender 的 multiplexed reader（用于内部 generator→sender pipe），
// 返回之前的底层 reader（server SSH stdout）。调用方可用该返回值启动 drain goroutine
// 消费 server→client 方向的 mplex 消息（MSG_INFO、MSG_STATS、校验和确认等），
// 避免 SSH 双向流控死锁。
func (s *Sender) ReplaceMplex(m *MultiplexedReader) io.Reader {
	old := s.mplex.src
	s.mplex = m
	return old
}

// Deprecated: use ReplaceMplex instead (it returns the old src for draining).
func (s *Sender) SetMplex(m *MultiplexedReader) {
	s.mplex = m
}

// PrevNdxPositive 返回 NDX 增量编码的 prev 状态（用于 generator）
func (s *Sender) PrevNdxPositive() *int32 { return &s.genPrevPositive }

// PrevNdxNegative 返回 NDX 增量编码的 prev 状态（用于 generator）
func (s *Sender) PrevNdxNegative() *int32 { return &s.genPrevNegative }

// ForwardSumHead 把 sum_head 转发给 receiver（multiplexed 包装）
// 注意：receiver 端的 read_sum_head 只读 16 字节 sum_head，**不读** checksums。
// checksums 是 generator→sender 的内部数据，receiver 不需要。
// 参考 io.c:write_sum_head (line 2054) — 只写 4 个 int32。
func (s *Sender) ForwardSumHead(meta *BlockMetadata) error {
	var buf bytes.Buffer
	WriteSumHead(&buf, meta.Count, meta.BlockLength, meta.S2Length, meta.Remainder)
	_, err := WriteMultiplexed(s.writer, buf.Bytes())
	return err
}

// BlockSize 返回 block size（每个块字节数）
func (s *Sender) BlockSize() int { return s.blockSize }

// BuildBlockMetadata 为一段数据计算 checksums（每块一个 weak+strong）
// 返回的 meta 可用于 BuildGeneratorRequest
func (s *Sender) BuildBlockMetadata(data []byte) *BlockMetadata {
	if len(data) == 0 {
		return &BlockMetadata{Count: 0, BlockLength: int32(s.blockSize), S2Length: 16}
	}
	// 计算每块 weak/strong checksum
	// 使用 sender 自带的 checksummer（已设 seed）
	blockSize := s.blockSize
	numBlocks := (len(data) + blockSize - 1) / blockSize
	meta := &BlockMetadata{
		Count:       int32(numBlocks),
		BlockLength: int32(blockSize),
		S2Length:    16, // MD5
		Remainder:   int32(len(data) % blockSize),
		WeakSums:    make([]uint32, 0, numBlocks),
		StrongSums:  make([][]byte, 0, numBlocks),
	}
	for i := 0; i < numBlocks; i++ {
		off := i * blockSize
		end := off + blockSize
		if end > len(data) {
			end = len(data)
		}
		block := data[off:end]
		weak := s.checksummer.WeakChecksum(block)
		strong := s.checksummer.MD4Sum(block)
		meta.WeakSums = append(meta.WeakSums, weak)
		meta.StrongSums = append(meta.StrongSums, strong[:])
	}
	return meta
}

func (s *Sender) SetProto(proto int)          { s.proto = proto }
func (s *Sender) SetCompatFlags(flags int32)  { s.compatFlags = flags }
func (s *Sender) SetChecksumSeed(seed uint32) { s.checksumSeed = seed }

// SetPreserveUID 设置是否保留 UID（对应 -o 或 -a）
func (s *Sender) SetPreserveUID(v bool) { s.preserveUID = v }

// SetPreserveGID 设置是否保留 GID（对应 -g 或 -a）
func (s *Sender) SetPreserveGID(v bool) { s.preserveGID = v }

// SetPreserveAtime 设置是否保留 atime（对应 -A 或 -a）
func (s *Sender) SetPreserveAtime(v bool) { s.preserveAtime = v }

// SetPreserveLinks 设置是否保留符号链接（对应 -l 或 -a）
func (s *Sender) SetPreserveLinks(v bool) { s.preserveLinks = v }

// SetPreserveDevices 设置是否保留设备文件（对应 -D 或 -a）
func (s *Sender) SetPreserveDevices(v bool) { s.preserveDevs = v }

// SetPreserveXattrs 设置 -X（扩展属性）。
func (s *Sender) SetPreserveXattrs(v bool) { s.preserveXattrs = v }

// SetPreserveAcls 设置 -A（ACL）。
func (s *Sender) SetPreserveAcls(v bool) { s.preserveAcls = v }

// SetNumericIDs 设置是否使用数字 ID（对应 --numeric-ids）
// 启用后不发送用户名/组名，只发送数字 uid/gid
func (s *Sender) SetNumericIDs(v bool) { s.numericIDs = v }

// SetArchive 设置 archive 模式（对应 -a）
// 等价于 -rlptgoD：recursive + links + perms + times + group + owner + devices
func (s *Sender) SetArchive(v bool) {
	s.preserveUID = v
	s.preserveGID = v
	s.preserveLinks = v
	s.preserveDevs = v
	// perms 和 times 默认已支持（mode 和 mtime 总是发送）
}

// SetDelete 设置 --delete 模式
// 启用后 sender 会发送 filter list 给 receiver，receiver 会删除目标端多余文件
func (s *Sender) SetDelete(v bool) { s.deleteMode = v }

// SetDeleteExcluded 设置 --delete-excluded 模式（影响 wire 规则剔除）
func (s *Sender) SetDeleteExcluded(v bool) { s.deleteExcluded = v }

// SetFilterRules 注入过滤规则集（push 本地过滤 + wire 发送共用）
func (s *Sender) SetFilterRules(rs *filter.RuleSet) { s.filterRules = rs }

// SetSizeFilter 注入 --max-size / --min-size（本地收集时跳过不符文件）。
func (s *Sender) SetSizeFilter(f SizeFilter) { s.sizeFilter = f }

// SetFilesFrom 注入 --files-from 白名单（本地收集后筛选）。
func (s *Sender) SetFilesFrom(f FilesFrom) { s.filesFrom = f }

// SetPreserveHardLinks 设置 -H：保留硬链接
func (s *Sender) SetPreserveHardLinks(v bool) { s.preserveHardLinks = v }

// markHardLinkGroups 在排序后的 files 上按 (dev,ino) 分组并标注硬链接信息。
// 对齐 flist.c:1471-1479（tmp_dev 设置条件：非目录且 nlink>1）与
// send_file_entry 的 first_hlink_ndx 语义（proto>=30 组首 XMIT_HLINK_FIRST，
// 后续条目缩写为 varint(组首 ndx)）。
// 组首 ndx 是排序后 file list 的绝对槽位："." 顶层条目占 0，普通条目从 1 起。
func markHardLinkGroups(files []FileToSend) {
	type hkey struct{ dev, ino uint64 }
	leaders := make(map[hkey]int32)
	for i := range files {
		f := &files[i]
		f.HlinkLeaderNdx = -1
		if f.Nlink <= 1 || f.Mode&0o170000 == 0o040000 {
			continue // 目录与单链接条目不参与
		}
		key := hkey{f.Dev, f.Ino}
		if idx, ok := leaders[key]; ok {
			// 后续条目：缩写条目，仅引用组首 ndx
			f.HlinkLeaderNdx = idx
			f.HlinkFirst = false
		} else {
			idx := int32(1 + i) // "." 条目占 ndx 0
			leaders[key] = idx
			f.HlinkLeaderNdx = idx
			f.HlinkFirst = true
		}
	}
}

func (s *Sender) EnableRawLog() {
	s.mplex.EnableRawLog()
}

func (s *Sender) GetRawLog() []byte {
	return s.mplex.GetRawLog()
}

func (s *Sender) MplexBufRemaining() int {
	return s.mplex.BufRemaining()
}

// SetCompressLevel 设置压缩级别
// level=0 表示不压缩（默认）
// level=1..9 表示 flate 压缩级别
// SetChecksumParams 注入协商后的校验和参数。
func (s *Sender) SetChecksumParams(kind ChecksumKind, xferSumLen int32, properSeedOrder bool) {
	s.checksumKind = kind
	s.xferSumLen = xferSumLen
	s.properSeedOrder = properSeedOrder
}

// SetCompressCodec 注入协商后的压缩算法（须与 SetCompressLevel 配合）。
func (s *Sender) SetCompressCodec(name string) { s.compressCodec = name }

// tokenWriter 是三种压缩 token 流的统一接口（deflate/zstd/lz4）。
// 三者 envelope 相同（DEFLATED_DATA + match flag + END_FLAG），仅压缩实现不同。
type tokenWriter interface {
	WriteLiteral(data []byte) error
	WriteMatchToken(token int, matchedData []byte) error
	WriteEnd() error
	Close() error
}

// newTokenWriter 按协商出的 codec 创建压缩 writer。
// zlib/zlibx/空 → deflate；zstd/lz4 → 对应实现。
func (s *Sender) newTokenWriter() (tokenWriter, error) {
	w := &mplexWriterAdapter{inner: s.writer}
	switch s.compressCodec {
	case "zstd":
		return NewZstdTokenWriter(w)
	case "lz4":
		return NewLz4TokenWriter(w)
	default: // "", "zlib", "zlibx"
		return NewCompressedTokenWriter(w, s.compressLevel)
	}
}

// sumLen 返回文件级 file sum 的线上字节数。手动构造的 Sender（单测）
// 未走构造函数时 xferSumLen 为 0，回退到 md5 默认的 16 字节。
func (s *Sender) sumLen() int {
	if s.xferSumLen > 0 {
		return int(s.xferSumLen)
	}
	return 16
}

func (s *Sender) SetCompressLevel(level int) {
	s.compressLevel = level
}

const (
	NDX_DONE      = int32(-1) // rsync.h:308
	NDX_FLIST_EOF = int32(-2) // rsync.h:309
	NDX_DEL_STATS = int32(-3) // rsync.h:310
)

// ReadNdx 从 server 读取一个 file-list 索引 (NDX)
// 完全对应 rsync 3.2.7 io.c:read_ndx (protocol >= 30)
// 使用增量编码：
//
//	0x00        → NDX_DONE
//	0x01-0xFD   → diff = b[0], num = diff + prev_positive (或 prev_negative)
//	0xFE        → 大 diff 编码（2 字节或 4 字节）
//	0xFF        → 负数前缀，后面跟 1 字节 diff
//
// 注意：协议 >= 30 时所有 server 输出都通过 multiplexed，需要从 mplex 读取
//
// 实现已迁移到 multiplex.go 的包级 ReadNdx，本方法只负责选择正确的 reader
// 并维护 prev_positive / prev_negative 状态。
func (s *Sender) ReadNdx() (int32, error) {
	return ReadNdx(s.mplex, &s.prevNdxPositive, &s.prevNdxNegative, s.proto >= 30)
}

func (s *Sender) Handshake() error {
	proto := make([]byte, 4)
	binary.LittleEndian.PutUint32(proto, uint32(s.proto))
	_, err := s.writer.Write(proto)
	if err != nil {
		return fmt.Errorf("send protocol: %w", err)
	}
	if f, ok := s.writer.(interface{ Flush() error }); ok {
		if err := f.Flush(); err != nil {
			return fmt.Errorf("flush protocol: %w", err)
		}
	}
	debugf("[HS_TRACE] sent proto=%d\n", s.proto)

	protoResp := make([]byte, 4)
	_, err = io.ReadFull(s.reader, protoResp)
	if err != nil {
		return fmt.Errorf("read protocol: %w", err)
	}
	remoteProto := binary.LittleEndian.Uint32(protoResp)
	debugf("[HS_TRACE] got remoteProto=%d (bytes %x)\n", remoteProto, protoResp)
	s.proto = int(remoteProto)

	s.compatFlags, err = ReadVarintRaw(s.reader)
	if err != nil {
		return fmt.Errorf("read compat_flags: %w", err)
	}
	debugf("[HS_TRACE] handshake: proto=%d compatFlags=0x%X\n", s.proto, s.compatFlags)

	seedBuf := make([]byte, 4)
	_, err = io.ReadFull(s.reader, seedBuf)
	if err != nil {
		return fmt.Errorf("read checksum_seed: %w", err)
	}
	s.checksumSeed = binary.LittleEndian.Uint32(seedBuf)
	debugf("[HS_TRACE] seed=0x%08X (%d)\n", s.checksumSeed, s.checksumSeed)

	return nil
}

func (s *Sender) SendFilterRules() error {
	// server receiver 只在 receiver_wants_list = prune_empty_dirs ||
	// (delete_mode && (!delete_excluded || proto>=29)) 时读取 filter list。
	// gosync 无 --prune-empty-dirs，proto>=31，等价于：仅 --delete 时发送。
	// 参考 exclude.c:1676-1687 和 main.c:1210。
	//
	// 规则编码（exclude.c:send_rules）：每条 write_int(len) + 前缀 + pattern
	// [+ '/']，最后 write_int(0) 终止；全部走 multiplexed MSG_DATA。
	// sender-side 规则（H/S）只作用于本地 flist 构建，不上线；
	// --delete-excluded 使 plain 规则退化为 sender-side（parse_rule_tok），
	// 同样不上线；receiver-side 规则（P/R）始终上线。
	if !s.deleteMode {
		return nil
	}

	if s.filterRules != nil {
		for _, ruleStr := range s.filterRules.WireStrings(true, s.deleteExcluded) {
			data := make([]byte, 4, 4+len(ruleStr))
			binary.LittleEndian.PutUint32(data, uint32(len(ruleStr)))
			data = append(data, ruleStr...)
			if _, err := WriteMultiplexed(s.writer, data); err != nil {
				return err
			}
		}
	}

	// 终止标记：write_int(0) = 4 字节 LE 0
	endMarker := make([]byte, 4) // 00 00 00 00
	_, err := WriteMultiplexed(s.writer, endMarker)
	return err
}

func (s *Sender) ReadFilterRules() error {
	// 读取 receiver 发送的 filter list，当前忽略内容
	// receiver 发送的 filter list 以 0 字节结束
	for {
		b, err := s.mplex.ReadByte()
		if err != nil {
			return err
		}
		if b == 0 {
			break
		}
	}
	return nil
}

type BlockMetadata struct {
	Count       int32
	BlockLength int32
	S2Length    int32
	Remainder   int32
	WeakSums    []uint32
	StrongSums  [][]byte
	// AppendOnly 标记 --append 模式的 sum_head：generator 只发 head 不发
	// 块和 body（generator.c:786），BasisLen 是由 head 推出的目标文件长度
	// （sender.c:89：flength = count*blength - (remainder? blength-remainder)）。
	AppendOnly bool
	BasisLen   int64
}

// ReadIflags 读取 generator 在 NDX 之后写入的 iflags 字段（对应 rsync
// read_shortint，在 read_ndx_and_attrs 中由 protocol >= 29 触发）。
// 协议 < 29 时不需要读取，由调用方根据 s.proto 决定是否调用。
func (s *Sender) ReadIflags() (uint16, error) {
	return ReadShortInt(s.mplex)
}

// ReadBlockMetadata 读取 generator 发送的 sum_head（4 个固定 4 字节 LE int32）。
// 完全对应 io.c:read_sum_head：使用 read_int（固定 4 字节 LE），不是 varint。
// 即使 count==0 也要读取全部 4 个字段。
//
// 注意：调用前必须先调用 ReadIflags（protocol >= 29）来消费 iflags 字节，
// 否则 sum_head 的前几个字节会被错误地解析为 iflags 数据。
func (s *Sender) ReadBlockMetadata() (*BlockMetadata, error) {
	count, blength, s2length, remainder, err := ReadSumHead(s.mplex)
	if err != nil {
		return nil, fmt.Errorf("read sum_head: %w", err)
	}

	// --append：generator 只发 sum_head 不发块和 body（generator.c:786
	// append_mode > 0 时 write_sum_head 后直接 return）。sender 由 head
	// 推出目标文件长度（sender.c:89 receive_sums append 分支），后续
	// match.c 直接从该偏移发送尾部字面数据。
	if s.appendMode > 0 && count > 0 {
		flength := int64(count) * int64(blength)
		if remainder != 0 {
			flength -= int64(blength) - int64(remainder)
		}
		return &BlockMetadata{
			Count:       count,
			BlockLength: blength,
			S2Length:    s2length,
			Remainder:   remainder,
			AppendOnly:  true,
			BasisLen:    flength,
		}, nil
	}

	if count <= 0 {
		// count <= 0 意味着 server 没有发送 block checksum
		// (例如文件不存在或 whole_file 模式)。
		return &BlockMetadata{
			Count:       count,
			BlockLength: blength,
			S2Length:    s2length,
			Remainder:   remainder,
		}, nil
	}

	s2len := int(s2length)
	meta := &BlockMetadata{
		Count:       count,
		BlockLength: blength,
		S2Length:    s2length,
		Remainder:   remainder,
		WeakSums:    make([]uint32, count),
		StrongSums:  make([][]byte, count),
	}

	for i := 0; i < int(count); i++ {
		weak, err := ReadFixedInt32(s.mplex)
		if err != nil {
			return nil, fmt.Errorf("read weak checksum %d: %w", i, err)
		}
		meta.WeakSums[i] = uint32(weak)

		strong := make([]byte, s2len)
		_, err = io.ReadFull(s.mplex, strong)
		if err != nil {
			return nil, fmt.Errorf("read strong checksum %d: %w", i, err)
		}
		meta.StrongSums[i] = strong
	}

	return meta, nil
}

type Token struct {
	Type     int
	Data     []byte
	BlockIdx int
}

func (s *Sender) SendTokens(meta *BlockMetadata, localData []byte) error {
	s.ResetCompression()
	// --append：generator 只发 sum_head（BasisLen=目标文件长度），不发块和。
	// 对应 match.c:match_sums append 分支（last_match = s->flength; count=0）：
	// 从 BasisLen 起把剩余字节作为字面数据发送，file sum 仍覆盖整个源文件
	// （append-verify 时 receiver 用已有字节+新字节重算后与该 sum 比对）。
	if meta != nil && meta.AppendOnly {
		tail := localData
		if meta.BasisLen >= 0 && meta.BasisLen <= int64(len(localData)) {
			tail = localData[meta.BasisLen:]
		} else {
			// 目标比源还长（源文件在 generator 扫描后被截断）：sender.c:402
			// 会跳过该文件（MSG_NO_SEND）；gosync 保守回退为全量发送，
			// 让 receiver 的长度校验暴露问题而非静默出错。
			debugf("[SEND] append basis %d exceeds source %d, sending full\n",
				meta.BasisLen, len(localData))
			tail = localData
		}
		if err := s.writeSumTokensAllLiteral(tail); err != nil {
			return err
		}
		return s.sendFileChecksum(localData)
	}
	if meta.Count <= 0 {
		// server 没有发送 block checksum，整个文件作为 literal 发送
		// 参考 token.c:simple_send_token 与 match.c:match_sums (count=0 分支)
		// 格式：每块 write_int(size) + data，最后 write_int(0)
		// 注意：token 不是 multiplexed，是 raw 数据
		if err := s.writeSumTokensAllLiteral(localData); err != nil {
			return err
		}
		// 必须发送 file_sum：C 端 match_sums 在 count==0 时仍会
		// sum_end + write_buf(f, sender_file_sum, xfer_sum_len) (match.c:443,458)
		// receiver 端 receive_data 末尾会 read_buf 等待这 16 字节 MD5
		// (receiver.c:514)，不发会导致 server 阻塞、文件不写入。
		return s.sendFileChecksum(localData)
	}

	blockSize := int(meta.BlockLength)
	s2len := int(meta.S2Length)
	var literalBuffer []byte

	// flushLiteral 把累积的 literal 数据按 CHUNK_SIZE=32768 分块发送。
	// 对应 token.c:simple_send_token 的分块逻辑：
	//   while (len < n) { n1 = MIN(CHUNK_SIZE, n-len); write_int(n1); write_buf(...); }
	// rsync.h:158 #define CHUNK_SIZE (32*1024)。部分 rsync 构建版本会拒绝
	// 超过 CHUNK_SIZE 的单个 literal token，必须分块。
	flushLiteral := func() error {
		for len(literalBuffer) > 0 {
			n1 := len(literalBuffer)
			if n1 > 32*1024 {
				n1 = 32 * 1024
			}
			if err := s.SendToken(n1, literalBuffer[:n1], 0); err != nil {
				return err
			}
			literalBuffer = literalBuffer[n1:]
		}
		return nil
	}

	weakSumMap := make(map[uint32][]int)
	for i, weak := range meta.WeakSums {
		weakSumMap[weak] = append(weakSumMap[weak], i)
	}

	weakHits, strongHits := 0, 0
	defer func() {
		if meta.Count > 0 {
			debugf("[DELTA] weakHits=%d/%d strongHits=%d\n", weakHits, meta.Count, strongHits)
		}
	}()

	offset := 0
	dataLen := len(localData)

	for offset < dataLen {
		blockData := localData[offset:]
		if len(blockData) > blockSize {
			blockData = blockData[:blockSize]
		}

		weak := s.checksummer.WeakChecksum(blockData)

		found := false
		if indices, ok := weakSumMap[weak]; ok {
			weakHits++
			// 计算块强校验和：算法由协商结果决定（默认 md5）。
			// md5 的 seed 顺序由 properSeedOrder（CF_CHKSUM_SEED_FIX）决定，
			// xxhash 系 seed 直接作为哈希参数、无顺序问题。
			// 严格对齐官方 checksum.c:get_checksum2（见 blocksum.go）。
			strongFull := strongChecksumFor(s.checksumKind, s.checksumSeed, blockData, s.properSeedOrder)
			// 截断到 s2length 字节与远程比较
			strongCompare := strongFull
			if len(strongCompare) > s2len {
				strongCompare = strongCompare[:s2len]
			}

			for _, idx := range indices {
				if idx < len(meta.StrongSums) && bytes.Equal(strongCompare, meta.StrongSums[idx]) {
					if len(literalBuffer) > 0 {
						if err := flushLiteral(); err != nil {
							return err
						}
					}
					if err := s.SendToken(-(idx + 1), blockData, idx); err != nil {
						return err
					}
					found = true
					strongHits++
					break
				}
			}
		}

		if !found {
			literalBuffer = append(literalBuffer, blockData...)
		}

		offset += blockSize
	}

	if len(literalBuffer) > 0 {
		if err := flushLiteral(); err != nil {
			return err
		}
	}

	if err := s.SendToken(0, nil, 0); err != nil {
		return err
	}

	return s.sendFileChecksum(localData)
}

// sendFileChecksum 发送文件整体校验和（sender_file_sum）
// 对应 match.c:match_sums 末尾的 write_buf(f, sender_file_sum, xfer_sum_len)
// file sum 直接通过 multiplexed MSG_DATA 发送，不在 token 流内
func (s *Sender) sendFileChecksum(data []byte) error {
	// 文件级 file sum：算法与协商出的块校验和一致（xfer_sum_nni ==
	// file_sum_nni，见官方 checksum.c:parse_checksum_choice）。sum_init
	// 对所有算法都不写 seed，输出长度 = xferSumLen（16/8）。
	fileSum := fileChecksumFor(s.checksumKind, data)
	if len(fileSum) > s.sumLen() {
		fileSum = fileSum[:s.sumLen()]
	}
	_, err := WriteMultiplexed(s.writer, fileSum)
	return err
}

// writeSumTokensAllLiteral 将整个文件作为 literal 块写入
// 对应 token.c:simple_send_token 的 whole-file 分支
//
// 重要：simple_send_token 使用 write_int（固定 4 字节 LE int），
// 不是 write_varint！这是 token 流和 file list 流的关键区别。
// write_int 在所有 protocol 版本中都是固定 4 字节 SIVAL 格式。
func (s *Sender) writeSumTokensAllLiteral(data []byte) error {
	const CHUNK_SIZE = 32 * 1024 // 32768, must match C rsync's CHUNK_SIZE
	pos := 0

	if s.compressLevel > 0 {
		// 压缩模式：按协商 codec 选择 writer（deflate/zstd/lz4）
		if s.compressedWriter == nil {
			cw, err := s.newTokenWriter()
			if err != nil {
				return err
			}
			s.compressedWriter = cw
		}

		for pos < len(data) {
			n := CHUNK_SIZE
			if pos+n > len(data) {
				n = len(data) - pos
			}
			// 写 literal 数据（自动压缩成 DEFLATED_DATA 块）
			if err := s.compressedWriter.WriteLiteral(data[pos : pos+n]); err != nil {
				return err
			}
			s.progress.AddFileBytes(int64(n))
			s.literalBytes += int64(n)
			pos += n
		}
		// end marker: WriteEnd 写 END_FLAG
		if err := s.compressedWriter.WriteEnd(); err != nil {
			return err
		}
	} else {
		// 非压缩模式：使用 write_int 格式
		for pos < len(data) {
			n := CHUNK_SIZE
			if pos+n > len(data) {
				n = len(data) - pos
			}
			// write_int(f, n1) — 固定 4 字节 LE int
			hdr := make([]byte, 4)
			binary.LittleEndian.PutUint32(hdr, uint32(n))
			hdrAndData := make([]byte, 4+n)
			copy(hdrAndData, hdr)
			copy(hdrAndData[4:], data[pos:pos+n])
			if _, err := s.writeRaw(hdrAndData); err != nil {
				return err
			}
			s.progress.AddFileBytes(int64(n))
			s.literalBytes += int64(n)
			pos += n
		}
		// end marker: write_int(f, 0) — 固定 4 字节 LE 0x00000000
		endMarker := make([]byte, 4)
		if _, err := s.writeRaw(endMarker); err != nil {
			return err
		}
	}

	// file_sum 由调用方 SendTokens 统一发送（无论 count 是否为 0），
	// 对应 C 端 match_sums 末尾的 write_buf(f, sender_file_sum, xfer_sum_len)。
	// 不在此处发送是为了避免与 count>0 分支重复。
	return nil
}

// SendToken 发送单个 token（literal 数据或块匹配）
// 对应 token.c:simple_send_token
// 重要：token 流使用 write_int（固定 4 字节 LE int），不是 varint
func (s *Sender) SendToken(token int, data []byte, blockIdx int) error {
	// 压缩模式：使用 CompressedTokenWriter
	if s.compressLevel > 0 {
		err := s.sendTokenCompressed(token, data, blockIdx)
		if err == nil && token != 0 {
			// token=0 是结束标记不携带数据；literal/match 的原始字节数
			// 等于文件字节数，直接计数
			s.progress.AddFileBytes(int64(len(data)))
			if token > 0 {
				s.literalBytes += int64(len(data))
			} else {
				s.matchedBytes += int64(len(data))
			}
		}
		return err
	}

	// 非压缩模式：使用原始 write_int 格式
	// token=0 是结束标记：write_int(f, 0) = 4 字节 LE 0x00000000
	if token == 0 {
		endMarker := make([]byte, 4)
		_, err := s.writeRaw(endMarker)
		return err
	}

	var buf []byte

	if token > 0 {
		// literal token: write_int(f, n) + data
		encodedToken := make([]byte, 4)
		binary.LittleEndian.PutUint32(encodedToken, uint32(token))
		buf = append(buf, encodedToken...)
		if data != nil {
			buf = append(buf, data...)
		}
	} else {
		// match token: caller passes token = -(blockIdx+1), which is the
		// wire value (negative int = match). Write it directly.
		// Corresponds to C simple_send_token: write_int(f, -(token+1))
		// where token is the block index (>= 0). Since our caller already
		// negated it to -(idx+1), we just write it as-is.
		encodedVal := int32(token)
		encodedToken := make([]byte, 4)
		binary.LittleEndian.PutUint32(encodedToken, uint32(encodedVal))
		buf = append(buf, encodedToken...)
	}

	_, err := s.writeRaw(buf)
	if err == nil {
		s.progress.AddFileBytes(int64(len(data)))
		if token > 0 {
			s.literalBytes += int64(len(data))
		} else {
			s.matchedBytes += int64(len(data))
		}
	}
	return err
}

// sendTokenCompressed 压缩模式下发送 token
func (s *Sender) sendTokenCompressed(token int, data []byte, blockIdx int) error {
	// 懒加载压缩 writer（按协商 codec）
	if s.compressedWriter == nil {
		cw, err := s.newTokenWriter()
		if err != nil {
			return err
		}
		s.compressedWriter = cw
	}

	if token == 0 {
		// 结束标记
		return s.compressedWriter.WriteEnd()
	}

	if token > 0 {
		// literal 数据
		return s.compressedWriter.WriteLiteral(data)
	}

	// match token
	return s.compressedWriter.WriteMatchToken(blockIdx, data)
}

// Flush 将缓冲区中的数据发送到底层 writer
func (s *Sender) Flush() error {
	if f, ok := s.writer.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	return nil
}

// Writer 返回底层的 writer（用于直接写 multiplexed 帧给 receiver）
func (s *Sender) Writer() io.Writer {
	return s.writer
}

// BuildGeneratorRequest 构造 generator 写到 receiver 的 NDX+iflags+sum_head 字节
//
// 在 SSH 模式下，Go 端既当 generator 又当 sender，必须自己生成这些字节
// 而不是从某个 generator 进程读。
//
// 参数：
//
//	ndx - 文件索引（NDX_DONE 表示结束）
//	iflags - 标志位，proto < 29 时忽略
//	meta - sum_head + checksums
//	prevPositive/prevNegative - NDX 增量编码的 prev 状态（首次调用前 -1/1）
//	useIncremental - proto >= 30 时 true；false 时 NDX 用 4 字节 LE
//
// 返回：完整字节序列。caller 通过 WriteMultiplexed 发送
func BuildGeneratorRequest(ndx int32, iflags uint16, meta *BlockMetadata, prevPositive, prevNegative *int32, useIncremental bool) ([]byte, error) {
	var buf bytes.Buffer

	// NDX
	ndxBytes := EncodeNdx(ndx, prevPositive, prevNegative, useIncremental)
	buf.Write(ndxBytes)

	// NDX_DONE 不带 iflags/sum_head
	if ndx == NDX_DONE {
		return buf.Bytes(), nil
	}

	// iflags（proto >= 29 时才有）
	// 简化：useIncremental 隐含 proto >= 30，但 proto 29 也写 iflags
	// 这里按 useIncremental 判定：false 时不写 iflags
	if useIncremental {
		flagsBuf := make([]byte, 2)
		binary.LittleEndian.PutUint16(flagsBuf, iflags)
		buf.Write(flagsBuf)
	}

	// sum_head
	if _, err := WriteSumHead(&buf, meta.Count, meta.BlockLength, meta.S2Length, meta.Remainder); err != nil {
		return nil, err
	}

	// checksums: count 个 (weak 4 + strong s2length)
	for i := int32(0); i < meta.Count; i++ {
		if i >= int32(len(meta.WeakSums)) || i >= int32(len(meta.StrongSums)) {
			break
		}
		wb := make([]byte, 4)
		binary.LittleEndian.PutUint32(wb, meta.WeakSums[i])
		buf.Write(wb)
		buf.Write(meta.StrongSums[i])
	}

	return buf.Bytes(), nil
}

// ForwardToReceiver 转发 NDX+iflags+sum_head 给 receiver。
// 在 rsync 协议中，sender 从 generator 收到 NDX+iflags+sum_head 后，
// 必须把它们转发给 receiver，receiver 才知道要接收哪个文件。
// 参考 sender.c:442-443: write_ndx_and_attrs + write_sum_head
// 数据通过 multiplexed MSG_DATA 帧发送（receiver 的 f_in 是 multiplexed）。
// 注意：NDX 编码使用独立的 prev 状态（fwdPrevPositive/fwdPrevNegative），
// 因为 receiver 的 read_ndx 有自己独立的 prev 状态，与 sender 读 generator 的 prev 无关。
func (s *Sender) ForwardToReceiver(ndx int32, iflags uint16, meta *BlockMetadata, xattrs []syscompat.XAttr, reqNums []int32) error {
	var buf bytes.Buffer

	// 写 NDX（使用给 receiver 的独立 prev 状态）
	ndxBytes := EncodeNdx(ndx, &s.fwdPrevPositive, &s.fwdPrevNegative, s.proto >= 30)
	buf.Write(ndxBytes)

	// 写 iflags（protocol >= 29 时，2 字节 LE short int）
	if s.proto >= 29 {
		iflagsBuf := make([]byte, 2)
		binary.LittleEndian.PutUint16(iflagsBuf, iflags)
		buf.Write(iflagsBuf)
	}

	// ITEM_REPORT_XATTR：sender.c:191 的 write_ndx_and_attrs 在写 sum_head
	// **之前** 调用 send_xattr_request(fname, file, f_out)，把 generator 请求的
	// abbrev 完整值发给 receiver（receiver.c:608 recv_xattr_request 期待此序）。
	// 顺序至关重要：旧代码把终止字节写在 sum_head 之后，只在 whole-file
	// （sum_head 全 0）时碰巧不错位；delta 传输 count≠0 时会把 sum_head 首字节
	// 误当成 num 差。这里按上游正确顺序：xattr 响应 → sum_head。
	if s.preserveXattrs && iflags&ITEM_REPORT_XATTR != 0 {
		wantXattrOptim := s.proto >= 31
		hasXnameLocal := iflags&ITEM_XNAME_FOLLOWS != 0 && iflags&ITEM_LOCAL_CHANGE != 0
		if !(wantXattrOptim && hasXnameLocal) {
			writeXattrResponse(&buf, xattrs, reqNums)
		}
	}

	// 写 sum_head（仅当 meta 非 nil 时）
	// 参考 sender.c:292-311: iflags 不含 ITEM_TRANSFER 时，不写 sum_head
	if meta != nil {
		WriteSumHead(&buf, meta.Count, meta.BlockLength, meta.S2Length, meta.Remainder)
	}

	// 通过 multiplexed MSG_DATA 帧发送
	_, err := WriteMultiplexed(s.writer, buf.Bytes())
	return err
}

// writeXattrResponse 按 xattrs.c:623 send_xattr_request 的 sender 侧格式写
// abbrev 完整值响应：对每个请求的 num 写 varint(num 差) + varint(真实长度) +
// 完整值，最后 varint(0) 终止。reqNums 已是 1-based xattr 编号（相对增量累加后）。
// 无请求时只写终止 0（对应 upstream 空列表）。
func writeXattrResponse(buf *bytes.Buffer, xattrs []syscompat.XAttr, reqNums []int32) {
	prior := int32(0)
	for _, num := range reqNums {
		idx := int(num) - 1
		if idx < 0 || idx >= len(xattrs) || xattrs[idx].Digest == nil {
			// 请求的 num 不是 abbrev（理论上不会发生）：上游此时会
			// "could not find xattr" 退出；gosync 保守跳过该条。
			debugf("[XATTR] request num %d has no abbrev value (have %d xattrs)\n", num, len(xattrs))
			continue
		}
		xa := xattrs[idx]
		buf.Write(EncodeVarint(num - prior))
		prior = num
		buf.Write(EncodeVarint(int32(len(xa.Value))))
		buf.Write(xa.Value)
		debugf("[XATTR] respond num=%d name=%s len=%d\n", num, xa.Name, len(xa.Value))
	}
	// 终止标记
	buf.Write(EncodeVarint(0))
}

// readXattrRequest 读取 generator 发来的 xattr 请求（xattrs.c:623 的
// send_xattr_request(NULL,...) 分支）：varint(num 相对差) 列表 + varint(0) 终止。
// 相对差累加得到 1-based 的 xattr 编号，对应 file.Xattrs 列表索引+1。
func (s *Sender) readXattrRequest() ([]int32, error) {
	var nums []int32
	num := int32(0)
	for {
		diff, err := s.mplex.ReadVarint()
		if err != nil {
			return nil, err
		}
		if diff == 0 {
			break
		}
		num += diff
		nums = append(nums, num)
	}
	return nums, nil
}

// ForwardNdx 只转发 NDX 给 receiver（不含 iflags、sum_head）。
// 对应 C 代码 sender.c 中 read_ndx(f_in, NDX_DONE, f_out) 自动把 NDX 转发给 f_out。
// 用于 NDX_DONE（不带 iflags）以及 NDX+iflags 分两次转发的场景。
func (s *Sender) ForwardNdx(ndx int32) error {
	ndxBytes := EncodeNdx(ndx, &s.fwdPrevPositive, &s.fwdPrevNegative, s.proto >= 30)
	_, err := WriteMultiplexed(s.writer, ndxBytes)
	return err
}

// ForwardIflags 只转发 iflags 给 receiver（不含 NDX、sum_head）。
// 对应 C 代码 sender.c: write_shortint(f_out, iflags)。
func (s *Sender) ForwardIflags(iflags uint16) error {
	if s.proto < 29 {
		return nil
	}
	buf := make([]byte, 2)
	binary.LittleEndian.PutUint16(buf, iflags)
	_, err := WriteMultiplexed(s.writer, buf)
	return err
}

// EncodeNdx 编码文件列表索引（增量编码），对应 io.c:write_ndx
func EncodeNdx(ndx int32, prevPositive, prevNegative *int32, useIncremental bool) []byte {
	if !useIncremental {
		// protocol < 30: 固定 4 字节
		b := make([]byte, 4)
		binary.LittleEndian.PutUint32(b, uint32(ndx))
		return b
	}

	if ndx == NDX_DONE {
		*prevPositive = -1
		return []byte{0}
	}

	if ndx >= 0 {
		diff := ndx - *prevPositive
		*prevPositive = ndx
		return encodeNdxPositive(ndx, diff)
	}

	// negative ndx
	absNdx := -ndx
	diff := absNdx - *prevNegative
	*prevNegative = absNdx
	var buf []byte
	buf = append(buf, 0xFF)
	buf = append(buf, encodeNdxPositivePayload(absNdx, diff)...)
	return buf
}

func encodeNdxPositive(ndx, diff int32) []byte {
	return encodeNdxPositivePayload(ndx, diff)
}

func encodeNdxPositivePayload(ndx, diff int32) []byte {
	if diff > 0 && diff < 0xFE {
		return []byte{byte(diff)}
	}
	if diff < 0 || diff > 0x7FFF {
		return []byte{
			0xFE,
			byte((ndx>>24)&0xFF) | 0x80,
			byte(ndx & 0xFF),
			byte((ndx >> 8) & 0xFF),
			byte((ndx >> 16) & 0xFF),
		}
	}
	return []byte{
		0xFE,
		byte((diff >> 8) & 0xFF),
		byte(diff & 0xFF),
	}
}

// writeRaw 把一段字节通过 multiplexed 发出
// 注意：压缩模式下不应使用此方法，应使用 CompressedTokenWriter
func (s *Sender) writeRaw(data []byte) (int, error) {
	return WriteMultiplexed(s.writer, data)
}

// mplexWriterAdapter 把 writeRaw 的输出包装为 multiplexed MSG_DATA 帧
// （当压缩启用时，deflate block 数据通过 multiplexed 帧发送，与非压缩的
// literal/match token 一致——receiver 端 multiplexed 剥帧后是 raw stream）
type mplexWriterAdapter struct {
	inner io.Writer
}

func (m *mplexWriterAdapter) Write(p []byte) (int, error) {
	if _, err := WriteMultiplexed(m.inner, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// FinishCompression 关闭压缩流，把最后的同步标记发送给 receiver
// 在所有文件 token 发送完后调用
func (s *Sender) FinishCompression() error {
	if s.compressedWriter == nil {
		return nil
	}
	return s.compressedWriter.Close()
}

// ResetCompression 重置压缩流状态（每个新文件开始前调用）。
// 语义对齐 C token.c:last_token==-1 分支：
//   - deflate：deflateReset → 每文件新建 writer（清空历史）
//   - lz4：无状态，每文件新建无妨
//   - zstd：C 端 last_token==-1 仅 flush_pending=0，不 reset zstd_cctx，
//     压缩流跨文件连续（会话级）。因此 zstd writer 必须跨文件复用，
//     这里不置 nil；文件边界由 WriteEnd 的 END_FLAG 划分。
func (s *Sender) ResetCompression() {
	if s.compressCodec == "zstd" {
		return
	}
	s.compressedWriter = nil
}

// WaitCompression 等待 receiver 发送的压缩启用通知
// 协议：receiver 发送一帧 multiplexed MSG_DATA，载荷为 4 字节压缩级别
// sender 在 file list 写完后、token 阶段开始前调用
func (s *Sender) WaitCompression() error {
	// 官方协议没有 CF_COMPRESS_LEVEL compat flag（0x20 实为
	// CF_CHKSUM_SEED_FIX），压缩级别协商走 negotiated strings（gosync
	// 当前握手未启用）。因此永远不等通知，直接继续（原分支恒不触发）。
	return nil
}

// encodeInt32 使用 rsync varint 编码（protocol >= 30 的 write_int 格式）
func (s *Sender) encodeInt32(v int32) []byte {
	return EncodeVarint(v)
}

type FileToSend struct {
	Name    string
	Size    int64
	Mode    uint32
	ModTime int64
	UID     uint32
	GID     uint32
	Data    []byte
	// LinkTarget 是符号链接的目标路径（仅 S_IFLNK 条目有效）。
	// 对应 rsync flist.c 中 symlink_name：在 file entry 的 gid/rdev 之后
	// 以 varint30 长度 + 原始字节写入（send_file_entry / recv_file_entry）。
	LinkTarget string
	IsSymlink  bool

	// -D 设备文件的 rdev（仅 S_IFCHR/S_IFBLK 条目有效；fifo/socket 在
	// proto>=31 不携带 rdev 字段，见 send_file_entry flist.c:621-635）。
	RdevMajor uint32
	RdevMinor uint32
	// -X 扩展属性（≤32 字节值直接发；长值带摘要，完整值供二次请求响应）。
	Xattrs []syscompat.XAttr
	// -A ACL（access + 目录 default）。
	AccessACL  *syscompat.ACL
	DefaultACL *syscompat.ACL

	// -H 硬链接信息（CollectFilesToSend 填充，SendFileList 分组后标注）
	Dev   uint64
	Ino   uint64
	Nlink uint64
	// HlinkLeaderNdx 是组首条目在排序后 file list 中的绝对 NDX
	//（"." 顶层条目占 ndx 0，普通条目从 1 开始）；-1 表示非硬链接条目。
	// 组首条目自身也记录自己的 ndx（对应 C 端 F_HL_GNUM=own）。
	HlinkLeaderNdx int32
	// HlinkFirst 标记组首条目（XMIT_HLINK_FIRST）。
	HlinkFirst bool
}

func (s *Sender) SendFileList(files []FileToSend) error {
	s.aclCacheState.reset()
	// 关键：按 rsync 排序语义排序后再发送。
	// server 收到 flist 后会调用 flist_sort_and_clean 排序，其 generator
	// 回传的 NDX 引用的是"排序后"的数组位置（wire 顺序 ≠ 索引顺序，
	// 参见 flist.c:send_file_list 的遍历序发送 + flist.c:2544 的发送后排序）。
	// sort.SliceStable 原地排序，调用方（如 SendFiles）持有的同一底层数组
	// 也会变成有序状态，从而 fileIdx = ndx-1 的映射保持正确。
	SortFileToSendList(files)

	// -H：排序后按 (dev,ino) 分组，组首记 XMIT_HLINK_FIRST、
	// 后续条目缩写为 varint(组首 ndx)。分组必须在排序之后：
	// ndx 引用的是排序后槽位，且 gosync 按排序后顺序发送（C 收端
	// 收到的顺序即最终顺序，wire ndx = 排序后槽位）。
	if s.preserveHardLinks {
		markHardLinkGroups(files)
	}

	// 发送顶层目录条目 "."
	// 参考 flist.c:2477-2493: send_file_name(..., FLAG_TOP_DIR | FLAG_CONTENT_DIR | flags, ...)
	// 当 --delete 启用时，receiver 端的 generator 需要这个目录条目来执行 delete
	// 目录条目带 XMIT_TOP_DIR（不设 XMIT_NO_CONTENT_DIR），receiver 会设置 FLAG_CONTENT_DIR
	// 单文件源必须省略：上游 main.c:768 在目标为具体文件时要求 file_total==1。
	if !s.omitTopDir {
		dotDir := FileToSend{
			Name: ".",
			Mode: 0x41ED, // S_IFDIR | 0755
			UID:  s.prevUID,
			GID:  s.prevGID,
			// 显式置 -1：零值 0 会被 sendOneFileEntry 的 follower 条件
			// （HlinkLeaderNdx >= 0）误判为硬链接缩写条目，导致远端
			// "hard-link reference out of range: 0 (0)"。
			HlinkLeaderNdx: -1,
		}
		if err := s.sendOneFileEntry(dotDir); err != nil {
			return err
		}
	}

	for _, file := range files {
		if err := s.sendOneFileEntry(file); err != nil {
			return err
		}
	}

	// 终止 file list — 参考 flist.c:write_end_of_flist (line 2112)
	// 协议 >= 30 且 compatFlags 含 CF_VARINT_FLIST_FLAGS: varint 0 + varint io_error
	// 否则（byte flag 模式）：单字节 0（io_error=0 时）
	// 老协议 (< 30) 的 raw 4-byte io_error 已被废弃，不再支持
	xferFlagsAsVarint := s.compatFlags&CF_VARINT_FLIST_FLAGS != 0

	if xferFlagsAsVarint {
		// varint 模式：flags=0 + io_error=0
		flagsEnd := EncodeVarint(0)
		ioError := EncodeVarint(0)
		end := append(flagsEnd, ioError...)
		if _, err := WriteMultiplexed(s.writer, end); err != nil {
			return err
		}
	} else {
		// byte 模式：只发一个 0 字节即可
		if _, err := WriteMultiplexed(s.writer, []byte{0}); err != nil {
			return err
		}
	}

	// 确保所有 file list 数据都发送到 server，否则 server 会阻塞在 recv_file_list
	if f, ok := s.writer.(interface{ Flush() error }); ok {
		if err := f.Flush(); err != nil {
			return fmt.Errorf("flush file list: %w", err)
		}
	}

	// 发送 id list（uid list + gid list）
	// 只有当 numericIDs 为 false 时才需要发送（numericIDs 模式下 receiver 不读取 id list）
	// 参考 flist.c:2548-2549 和 uidlist.c:407-414
	if !s.numericIDs {
		debugf("[FLIST_TRACE] sending id lists (preserveUID=%v, preserveGID=%v)...\n", s.preserveUID, s.preserveGID)
		if err := s.SendIDLists(); err != nil {
			return fmt.Errorf("send id lists: %w", err)
		}
		debugf("[FLIST_TRACE] id lists sent\n")
	} else {
		debugf("[FLIST_TRACE] skipping id lists (numericIDs)\n")
	}

	// 确保 id list 数据也发送到 server，否则 server 会阻塞在 recv_id_list
	if f, ok := s.writer.(interface{ Flush() error }); ok {
		if err := f.Flush(); err != nil {
			return fmt.Errorf("flush id lists: %w", err)
		}
	}

	return nil
}

// SendIDLists 发送 uid 和 gid 列表
// 参考 uidlist.c:send_id_lists 和 send_one_list
// 格式：
//
//	uid list（如果 preserveUID）: 多个 id+name 条目，以 id=0 结束
//	gid list（如果 preserveGID）: 多个 id+name 条目，以 id=0 结束
//
// 每个条目：id (varint30) + name_len (byte) + name (name_len bytes)
func (s *Sender) SendIDLists() error {
	// uid list
	if s.preserveUID {
		if err := s.sendOneIDList(s.uidList, true); err != nil {
			return fmt.Errorf("send uid list: %w", err)
		}
	}

	// gid list
	if s.preserveGID {
		if err := s.sendOneIDList(s.gidList, false); err != nil {
			return fmt.Errorf("send gid list: %w", err)
		}
	}

	return nil
}

// sendOneIDList 发送单个 id 列表（uid 或 gid）
// 参考 uidlist.c:send_one_list
func (s *Sender) sendOneIDList(idList map[uint32]string, isUser bool) error {
	var buf bytes.Buffer

	// 发送所有非 0 的 id 条目
	for id, name := range idList {
		if id == 0 {
			continue
		}
		sendOneIDName(&buf, id, name)
	}

	// 发送结束标记：id=0
	// 注意：xmit_id0_names 由 CF_ID0_NAMES compat flag 控制
	// 我们当前没有设置这个 flag，所以只发送 id=0（不带 name）
	xmitID0Names := s.compatFlags&0x100 != 0 // CF_ID0_NAMES = 1<<8 = 0x100
	if xmitID0Names {
		// 发送 id=0 及其名称
		name := ""
		if isUser {
			name = "root"
		} else {
			name = "root"
		}
		sendOneIDName(&buf, 0, name)
	} else {
		// 只发送 id=0
		id0Buf := EncodeVarint(0)
		buf.Write(id0Buf)
	}

	_, err := WriteMultiplexed(s.writer, buf.Bytes())
	return err
}

// sendOneIDName 编码单个 id + name 条目
// 参考 uidlist.c:send_one_name
func sendOneIDName(buf *bytes.Buffer, id uint32, name string) {
	// id (varint30)
	idBuf := EncodeVarint(int32(id))
	buf.Write(idBuf)

	// name_len (byte)
	nameLen := len(name)
	if nameLen > 255 {
		nameLen = 255
	}
	buf.WriteByte(byte(nameLen))

	// name (name_len bytes)
	if nameLen > 0 {
		buf.WriteString(name[:nameLen])
	}
}

// sendOneFileEntry 发送单个文件条目
// 完全对应 flist.c:send_file_entry (line 392)
//
// 重要：C 代码约定 xflags 不能为 0，否则会被误认为文件列表结束。
// 因此如果原本计算出的 xflags == 0，会通过 XMIT_TOP_DIR 或 XMIT_EXTENDED_FLAGS
// 添加一个无害的 bit 来避免歧义。
func (s *Sender) sendOneFileEntry(file FileToSend) error {
	var buf bytes.Buffer

	xflags := uint16(0)
	lastName := s.lastFname
	nameLen := len(file.Name)

	// 目录条目特殊处理：设置 XMIT_TOP_DIR（不设 XMIT_NO_CONTENT_DIR）
	// 参考 flist.c:424-425:
	//   if (file->flags & FLAG_CONTENT_DIR)
	//       xflags = file->flags & FLAG_TOP_DIR;
	// receiver 端通过 absence of XMIT_NO_CONTENT_DIR 来设置 FLAG_CONTENT_DIR (flist.c:1113-1116)
	// 这样 generator 才会对该目录执行 delete
	if file.Mode&0o040000 != 0 { // S_IFDIR
		xflags = XMIT_TOP_DIR
	}

	// 计算 l1: 与上一个文件名共享的前缀长度 (上限 255)
	l1 := 0
	for l1 < len(lastName) && l1 < nameLen && l1 < 255 && lastName[l1] == file.Name[l1] {
		l1++
	}
	l2 := nameLen - l1

	if l1 > 0 {
		xflags |= XMIT_SAME_NAME
	}
	if l2 > 255 {
		xflags |= XMIT_LONG_NAME
	}

	// 保证 xflags != 0（避免被识别为列表结束标记）
	// 参考 C 代码 flist.c:561-575：
	//   if (!xflags && !S_ISDIR(mode))
	//       xflags |= XMIT_TOP_DIR;
	//   if ((xflags & 0xFF00) || !xflags) {
	//       xflags |= XMIT_EXTENDED_FLAGS;
	//       write_shortint(f, xflags);
	//   } else
	//       write_byte(f, xflags);
	// 对于 protocol >= 30 的普通文件，xflags==0 时添加 XMIT_TOP_DIR(=0x01)
	// 而非 XMIT_EXTENDED_FLAGS，因为后者会触发 reader 读第二个字节

	// 根据 preserve 选项决定是否发送 uid/gid/atime
	// 如果启用 preserve 且与上一个不同，则不设置 SAME_* 标志，发送实际值
	// 如果启用 preserve 且与上一个相同，或未启用 preserve，则设置 SAME_* 标志
	if s.preserveUID {
		if file.UID == s.prevUID {
			xflags |= XMIT_SAME_UID
		}
		// 收集 uid 到 id list
		if !s.numericIDs {
			s.uidList[file.UID] = ""
		}
	} else {
		// 不 preserve uid，设置 SAME_UID 避免 receiver 读取
		xflags |= XMIT_SAME_UID
	}

	if s.preserveGID {
		if file.GID == s.prevGID {
			xflags |= XMIT_SAME_GID
		}
		// 收集 gid 到 id list
		if !s.numericIDs {
			s.gidList[file.GID] = ""
		}
	} else {
		// 不 preserve gid，设置 SAME_GID 避免 receiver 读取
		xflags |= XMIT_SAME_GID
	}

	if s.preserveAtime {
		if file.ModTime == s.prevAtime {
			xflags |= XMIT_SAME_ATIME
		}
	} else {
		// 不 preserve atime，设置 SAME_ATIME 避免 receiver 读取
		xflags |= XMIT_SAME_ATIME
	}

	// -D 设备条目：rdev major 与上一设备条目相同时置位 XMIT_SAME_RDEV_MAJOR
	// （flist.c:435-448：static rdev_major 仅在设备条目间比较/更新；
	// proto>=31 的 fifo/socket 条目不携带 rdev 字段，不参与此优化）
	isDevice := file.Mode&0170000 == 0020000 || file.Mode&0170000 == 0060000
	if isDevice && s.preserveDevs {
		if file.RdevMajor == s.prevRdevMajor {
			xflags |= XMIT_SAME_RDEV_MAJOR
		} else {
			s.prevRdevMajor = file.RdevMajor
		}
	}

	// 如果没有 SAME_NAME 标志且 xflags 低字节为 0，添加 XMIT_TOP_DIR
	if (xflags & 0xFF) == 0 {
		xflags |= XMIT_TOP_DIR
	}

	// -H 硬链接标志（flist.c:516-542）：
	//   组首条目 XMIT_HLINKED|XMIT_HLINK_FIRST（继续正常字段）；
	//   后续条目仅 XMIT_HLINKED（缩写条目，名字后只跟 varint 组首 ndx）。
	followerAbbrev := false
	if s.preserveHardLinks && file.HlinkLeaderNdx >= 0 {
		xflags |= XMIT_HLINKED
		if file.HlinkFirst {
			xflags |= XMIT_HLINK_FIRST
		} else {
			followerAbbrev = true
		}
	}

	// 写入 xflags
	// varint 模式（xfer_flags_as_varint，client_info 'v' 协商启用）：
	//   flist.c:2649: write_varint(f, xflags ? xflags : XMIT_EXTENDED_FLAGS)
	//   —— 全部 flag 位直接进一个 varint，无 XMIT_EXTENDED_FLAGS 第二字节。
	// byte 模式参考 flist.c:553-557 (send_file_entry):
	//   if ((xflags & 0xFF00) || !xflags) {
	//       xflags |= XMIT_EXTENDED_FLAGS;
	//       write_shortint(f, xflags);
	//   } else
	//       write_byte(f, xflags);
	// 关键点：当高字节非零（如 XMIT_SAME_ATIME=0x8000）或 xflags==0 时，
	// 必须设置 XMIT_EXTENDED_FLAGS(0x04)，这样 receiver 才会读第二个字节。
	if s.compatFlags&CF_VARINT_FLIST_FLAGS != 0 {
		v := xflags
		if v == 0 {
			v = XMIT_EXTENDED_FLAGS
		}
		buf.Write(EncodeVarint(int32(v)))
	} else if (xflags&0xFF00) != 0 || xflags == 0 {
		xflags |= XMIT_EXTENDED_FLAGS
		b := make([]byte, 2)
		binary.LittleEndian.PutUint16(b, uint16(xflags))
		buf.Write(b)
	} else {
		buf.WriteByte(byte(xflags))
	}

	// 写入 l1 (如果 XMIT_SAME_NAME)
	if xflags&XMIT_SAME_NAME != 0 {
		buf.WriteByte(byte(l1))
	}

	// 写入 l2 (varint30 如果 XMIT_LONG_NAME，否则单字节)
	if xflags&XMIT_LONG_NAME != 0 {
		l2enc := EncodeVarint(int32(l2))
		buf.Write(l2enc)
	} else {
		buf.WriteByte(byte(l2))
	}

	// 写入文件名（l2 字节）
	buf.WriteString(file.Name[l1:])

	// -H 后续条目（缩写）：名字后写 varint(组首 ndx) 即结束条目
	// （proto>=30 不传 dev/ino，收端按 gnum 分组；字段顺序见
	// flist.c:recv_file_entry 的 XMIT_HLINKED 分支）。
	if followerAbbrev {
		buf.Write(EncodeVarint(file.HlinkLeaderNdx))

		// 缩写条目仍更新跨条目状态（上游在 flags 计算阶段更新 uid/gid
		// 等 static，lastname 在 the_end 更新），保持后续条目 SAME_* 一致。
		if s.preserveUID {
			s.prevUID = file.UID
		}
		if s.preserveGID {
			s.prevGID = file.GID
		}
		if s.preserveAtime {
			s.prevAtime = file.ModTime
		}
		s.lastFname = file.Name

		data := buf.Bytes()
		debugf("[FLIST_TRACE] send(hlink-follower) %s -> ndx %d: xflags=0x%04X\n",
			file.Name, file.HlinkLeaderNdx, xflags)
		_, err := WriteMultiplexed(s.writer, data)
		return err
	}

	// 写入 size (varlong30, min_bytes=3) - 总是发送
	sizeBuf := EncodeVarlong(file.Size, 3)
	buf.Write(sizeBuf)

	// 写入 mtime (varlong, min_bytes=4) - protocol >= 30
	// 参考 flist.c:592-597
	mtimeBuf := EncodeVarlong(file.ModTime, 4)
	buf.Write(mtimeBuf)

	// 写入 mode (4 字节小端序 uint32)
	// 参考 flist.c:605-606
	modeBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(modeBuf, file.Mode)
	buf.Write(modeBuf)

	// 写入 atime (如果 preserveAtime 且不是 SAME_ATIME)
	// 注意：atime 只对非目录文件有意义，这里简化处理
	if s.preserveAtime && xflags&XMIT_SAME_ATIME == 0 {
		atimeBuf := EncodeVarlong(file.ModTime, 4)
		buf.Write(atimeBuf)
	}

	// 写入 uid (如果 preserveUID 且不是 SAME_UID)
	// protocol >= 30: varint
	if s.preserveUID && xflags&XMIT_SAME_UID == 0 {
		uidBuf := EncodeVarint(int32(file.UID))
		buf.Write(uidBuf)
		// 注意：XMIT_USER_NAME_FOLLOWS 暂不支持（numericIDs 模式下不发送名字）
	}

	// 写入 gid (如果 preserveGID 且不是 SAME_GID)
	// protocol >= 30: varint
	if s.preserveGID && xflags&XMIT_SAME_GID == 0 {
		gidBuf := EncodeVarint(int32(file.GID))
		buf.Write(gidBuf)
		// 注意：XMIT_GROUP_NAME_FOLLOWS 暂不支持
	}

	// 写入 rdev（-D 设备条目，flist.c:621-635）：
	//   major 在 XMIT_SAME_RDEV_MAJOR 未置位时写 varint30；minor 总是写 varint。
	//   proto>=31 时 fifo/socket 条目不携带 rdev 字段（C 端 IS_SPECIAL 分支
	//   仅 protocol_version < 31 才写），gosync 协商的协议为 30+，照此实现。
	if s.preserveDevs && isDevice {
		if xflags&XMIT_SAME_RDEV_MAJOR == 0 {
			buf.Write(EncodeVarint(int32(file.RdevMajor)))
		}
		buf.Write(EncodeVarint(int32(file.RdevMinor)))
	}

	// 写入 symlink 目标 (flist.c:651-653 send_file_entry)
	// 仅当 preserve_links 且条目为 S_IFLNK 时写：varint30(len) + 原始字节。
	// 对端 recv_file_entry (flist.c:953) 在 preserve_links && S_ISLNK 时读取，
	// 双方必须一致，否则 file list 之后的所有字节错位（-a 场景会死锁）。
	// 注意：此处不写结尾 '\0'：wire 的 symlink_len 是 strlen（不含 NUL），
	// C 侧 read 时会 +1 自行补 NUL。
	if file.IsSymlink && s.preserveLinks {
		link := []byte(file.LinkTarget)
		buf.Write(EncodeVarint(int32(len(link)))) // varint30 与 varint 等价（ReadVarint30→ReadVarint）
		buf.Write(link)
	}

	// 写入 ACL（flist.c:1654 send_acl，位于 symlink 之后、xattr 之前）：
	// 非符号链接条目恒写 access ACL，目录额外写 default ACL。
	if s.preserveAcls && !file.IsSymlink {
		acc := file.AccessACL
		if acc == nil {
			acc = fakeACL(file.Mode)
		}
		writeRSyncACL(&buf, acc, &s.aclCacheState.access)
		if file.Mode&0170000 == 0040000 {
			def := file.DefaultACL
			if def == nil {
				def = &syscompat.ACL{UserObj: aclNoEntry, GroupObj: aclNoEntry, MaskObj: aclNoEntry, OtherObj: aclNoEntry}
			}
			writeRSyncACL(&buf, def, &s.aclCacheState.defaultACL)
		}
	}

	// 写入 xattr（flist.c:1660 send_xattr，位于 entry 尾部）：
	// 始终写 varint(0) 表示 literal follows（不做去重，C 端 ndx=0 分支合法），
	// 后跟 varint(count) + 每条 varint(name_len) + varint(datum_len) +
	// name(含 '\0') + value。
	// 长值（Digest 非 nil）：datum_len 写真实长度，value 位置写 16 字节摘要
	// （xattrs.c:525 write_buf(f, rxa->datum+1, xattr_sum_len)），完整值留给
	// 后续的 send_xattr_request 二次请求响应。
	if s.preserveXattrs {
		buf.Write(EncodeVarint(0))
		buf.Write(EncodeVarint(int32(len(file.Xattrs))))
		for _, xa := range file.Xattrs {
			name := xa.Name + "\x00"
			buf.Write(EncodeVarint(int32(len(name))))
			buf.Write(EncodeVarint(int32(len(xa.Value))))
			buf.WriteString(name)
			if xa.Digest != nil {
				buf.Write(xa.Digest)
			} else {
				buf.Write(xa.Value)
			}
		}
	}

	// 更新上一个文件的 uid/gid/atime 供下一个条目使用
	if s.preserveUID {
		s.prevUID = file.UID
	}
	if s.preserveGID {
		s.prevGID = file.GID
	}
	if s.preserveAtime {
		s.prevAtime = file.ModTime
	}

	// 更新 lastname 供下一个条目使用（与 C 一致）
	s.lastFname = file.Name

	data := buf.Bytes()
	debugf("[FLIST_TRACE] send %s: xflags=0x%04X data=%x\n", file.Name, xflags, data)
	_, err := WriteMultiplexed(s.writer, data)
	return err
}

// collectXattrs 读取 path 上的 xattr，返回按 wire 名字排序的列表。
//
// ≤32 字节的值直接发送（Digest=nil，Value=真实值）。超过 MAX_FULL_DATUM(32)
// 的值按上游 XSTATE_ABBREV 处理：wire 上只发 16 字节 MD5 摘要（Digest 非 nil，
// Value 仍保留完整值供 sender 响应二次请求时使用）。摘要即裸 md5(value)——
// 上游 sum_init(xattr_sum_nni=MD5, seed) 对 MD5 不写入 seed（checksum.c:599）。
func collectXattrs(path string) []syscompat.XAttr {
	names, err := syscompat.ListXattrs(path)
	if err != nil || len(names) == 0 {
		return nil
	}
	var out []syscompat.XAttr
	for _, name := range names {
		value, err := syscompat.GetXattr(path, name)
		if err != nil {
			continue
		}
		xa := syscompat.XAttr{Name: syscompat.XattrNameForWire(name), Value: value}
		if len(value) > xattrMaxFullDatum {
			sum := md5.Sum(value)
			xa.Digest = sum[:]
			debugf("[XATTR] abbrev long value %s on %s (%d bytes, digest %x)\n",
				name, path, len(value), xa.Digest)
		}
		out = append(out, xa)
	}
	// 与上游 rsync_xal_get 的 qsort(rsync_xal_compare_names) 对齐：wire 上
	// xattr 按名字排序，receiver 分配的 num（1-based 序号）依赖此顺序。
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func CollectFilesToSend(srcDir string, rules *filter.RuleSet, preserveXattrs, preserveAcls bool) ([]FileToSend, error) {
	return collectFilesToSendPolicy(srcDir, rules, preserveXattrs, preserveAcls, LinkPolicy{})
}

// dirID 是目录的 (dev,ino) 标识，用于 dereference 目录链接时的循环保护。
type dirID struct{ dev, ino uint64 }

// derefForPolicy 判断一个符号链接是否应被 dereference，并返回目标的 stat。
//
// 优先级对齐 C 端 flist.c:link_stat + readlink_stat：
//  1. copy_links (-L)：无条件 deref（link_stat 直接 x_stat）；
//  2. copy_dirlinks (-k)：仅当目标是目录时 deref；
//  3. copy_unsafe_links：仅当链接不安全（越出传输树）时 deref。
//
// 断链（目标不存在）时返回 ok=false，保留为 symlink 条目——与既有 -L 行为
// 及上游遇错跳过一致。
func derefForPolicy(absPath, relPath string, policy LinkPolicy) (os.FileInfo, bool) {
	if !policy.Enabled() {
		return nil, false
	}
	if _, err := os.Lstat(absPath); err != nil {
		return nil, false
	}
	targetInfo, err := os.Stat(absPath)
	if err != nil {
		return nil, false
	}
	if policy.CopyLinks {
		return targetInfo, true
	}
	if policy.CopyDirLinks && targetInfo.IsDir() {
		return targetInfo, true
	}
	if policy.CopyUnsafeLinks {
		if link, e := os.Readlink(absPath); e == nil && unsafeSymlink(link, relPath) {
			return targetInfo, true
		}
	}
	return nil, false
}

// collectFilesToSendPolicy 是文件收集的实现。policy 对应 link policy 家族
// （-L / -k / --copy-unsafe-links），决定符号链接是作为链接发送，还是
// dereference 成目标（文件或目录）后发送。
//
// 相比 filepath.Walk，这里用自定义递归，原因有二：
//  1. filepath.Walk 不会进入符号链接目录；-L/-k 需要递归进入被解引用的目录。
//  2. 需要 (dev,ino) 循环保护，避免链接成环时无限递归。
func collectFilesToSendPolicy(srcDir string, rules *filter.RuleSet, preserveXattrs, preserveAcls bool, policy LinkPolicy) ([]FileToSend, error) {
	var files []FileToSend
	// mergeStack 承载 per-dir merge 规则（':'/dir-merge）；普通 exclude/include
	// 规则仍在 base RuleSet 中。二者统一经 mergeStack.Check 求值（子目录规则优先）。
	mergeStack, err := filter.NewMergeStack(rules)
	if err != nil {
		return nil, err
	}
	hasRules := mergeStack.HasRules()
	// ancestors 记录当前递归链上的目录 (dev,ino)，只用于拦截真正的环
	// （如 d/sub/loop -> d）。不能做成全局 visited 集合：-k/-L 下同一个
	// 真实目录可能通过不同链接以不同名字出现多次（rsync 会把它们都发送），
	// 全局去重会静默丢失条目。
	ancestors := make(map[dirID]bool)

	// emit 构造并追加一个 file entry。info 是“最终语义”的 stat：
	// 对未被 deref 的符号链接是 lstat 结果，对 deref 的是目标 stat。
	emit := func(absPath, relPath string, info os.FileInfo) error {
		mode := FileModeToUnixMode(info.Mode())

		var data []byte
		var linkTarget string
		size := info.Size()
		isSpecial := !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0
		if info.Mode().IsRegular() {
			// os.ReadFile 会跟随符号链接；deref 后正需要读目标内容。
			var err error
			data, err = os.ReadFile(absPath)
			if err != nil {
				return err
			}
		} else if info.Mode()&os.ModeSymlink != 0 {
			// 未 deref 的符号链接：读取链接目标，作为 symlink_name 发送。
			// 不能用 os.ReadFile（会跟随链接），必须 os.Readlink。
			var err error
			linkTarget, err = os.Readlink(absPath)
			if err != nil {
				return err
			}
		} else if isSpecial {
			// 设备/特殊文件：上游 make_file 将 st_size 置 0（flist.c:1450-1453），
			// fifo/socket/block 设备的 st_size 值无意义且对端忽略。
			size = 0
		}

		// 设备号（-D）：仅字符/块设备有效，fifo/socket 忽略
		var rdevMajor, rdevMinor uint32
		if mode&0170000 == 0020000 || mode&0170000 == 0060000 {
			if maj, min, ok := syscompat.StatRdev(info); ok {
				rdevMajor, rdevMinor = maj, min
			}
		}

		// 扩展属性（-X）：≤32 字节值直接发；长值发摘要，完整值留给
		// send_xattr_request 二次请求响应（collectXattrs 已处理）。
		var xattrs []syscompat.XAttr
		if preserveXattrs {
			xattrs = collectXattrs(absPath)
		}

		// ACL（-A）：读取 access ACL；目录额外读 default ACL。
		var accACL, defACL *syscompat.ACL
		if preserveAcls && !info.IsDir() && info.Mode()&os.ModeSymlink != 0 {
			// 符号链接：上游 preserve_acls && !S_ISLNK 才发送，跳过。
		} else if preserveAcls {
			accACL, _ = syscompat.GetFileACL(absPath)
			if info.IsDir() {
				defACL, _ = syscompat.GetDefaultACL(absPath)
			}
			// strip_perms：去掉可从 mode 推导的 obj perms（flist.c:send_acl）。
			if accACL != nil {
				stripACL(accACL, mode)
				sortACLNames(accACL)
			}
			if defACL != nil {
				sortACLNames(defACL)
			}
		}

		// 获取 uid/gid（平台差异收敛在 syscompat 适配层）
		uid, gid, _ := syscompat.StatOwner(info)

		// -H 硬链接分组依据（dev, ino, nlink）；目录不参与硬链接
		dev, ino, _ := syscompat.StatDevIno(info)
		nlink := uint64(1)
		if !info.IsDir() {
			nlink = syscompat.StatNlink(info)
		}

		files = append(files, FileToSend{
			Name:       relPath,
			Size:       size,
			Mode:       mode,
			ModTime:    info.ModTime().Unix(),
			UID:        uid,
			GID:        gid,
			Data:       data,
			LinkTarget: linkTarget,
			IsSymlink:  info.Mode()&os.ModeSymlink != 0,
			RdevMajor:  rdevMajor,
			RdevMinor:  rdevMinor,
			Xattrs:     xattrs,
			AccessACL:  accACL,
			DefaultACL: defACL,
			Dev:        dev,
			Ino:        ino,
			Nlink:      nlink,
		})
		return nil
	}

	// walkDir 遍历一个真实目录（可能是被 deref 的目录链接的路径）的子项。
	// absDir 允许是符号链接路径：os.ReadDir/os.Lstat 会按其解析到实际目录。
	var walkDir func(absDir, relDir string) error
	// walk 处理单个条目：按 link policy 解析类型，emit 后若为目录则递归。
	var walk func(absPath, relPath string, linfo os.FileInfo) error

	walkDir = func(absDir, relDir string) error {
		info, err := os.Stat(absDir)
		if err != nil {
			return err
		}
		dev, ino, _ := syscompat.StatDevIno(info)
		id := dirID{dev, ino}
		if ancestors[id] {
			// 目录已成环（如 dirlink 指回祖先）：跳过，避免无限递归。
			return nil
		}
		ancestors[id] = true
		// 退出本层时移出祖先链：同一 inode 在不同分支可再次进入。
		defer delete(ancestors, id)

		// 进入目录时加载本目录的 per-dir merge 文件；退出时弹栈。
		// 根目录（relDir==""）也在 PushDir 中登记一层（通常为 NULL 规则）。
		if err := mergeStack.PushDir(absDir, relDir); err != nil {
			return err
		}
		defer mergeStack.PopDir()

		entries, err := os.ReadDir(absDir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			childAbs := filepath.Join(absDir, e.Name())
			childRel := e.Name()
			if relDir != "" {
				childRel = relDir + "/" + e.Name()
			}
			childLinfo, err := os.Lstat(childAbs)
			if err != nil {
				return err
			}
			if err := walk(childAbs, childRel, childLinfo); err != nil {
				return err
			}
		}
		return nil
	}

	walk = func(absPath, relPath string, linfo os.FileInfo) error {
		info := linfo
		if linfo.Mode()&os.ModeSymlink != 0 {
			if targetInfo, ok := derefForPolicy(absPath, relPath, policy); ok {
				info = targetInfo
			}
		}

		// 过滤规则（exclude.c 语义：第一条命中的规则生效；排除目录剪枝）
		// 经 MergeStack 求值：per-dir merge 按目录压栈、子目录规则优先；
		// 无 per-dir merge 时等价于原 RuleSet.Check。
		if hasRules {
			switch mergeStack.Check(relPath, info.IsDir(), true) {
			case -1:
				return nil
			}
		}

		if err := emit(absPath, relPath, info); err != nil {
			return err
		}
		if info.IsDir() {
			return walkDir(absPath, relPath)
		}
		return nil
	}

	// 用 Lstat 判断源本身：符号链接源在未 deref 时是单文件条目，
	// 而不是目录源（不能对它的目标做“目录内容”遍历）。
	srcInfo, err := os.Lstat(srcDir)
	if err != nil {
		return nil, err
	}

	if srcInfo.IsDir() {
		// 目录源：跳过顶层 "." 条目（SendFileList 会单独发送它），
		// 直接从子项开始。根目录由 walkDir 自身登记 visited，
		// 链接成环指回根时会被正确拦截。
		if err := walkDir(srcDir, ""); err != nil {
			return nil, err
		}
		return files, nil
	}

	// 单文件/单链接源：以 basename 作为条目名发出。deref 后若是目录，
	// walk 会继续递归其内容（对应 `rsync -L linkdir dest` → dest/linkdir/...）。
	if err := walk(srcDir, filepath.Base(srcDir), srcInfo); err != nil {
		return nil, err
	}
	return files, nil
}

// SendFiles 执行完整的 client sender 推送流程：
//  1. 收集本地文件
//  2. 发送 filter rules（仅 --delete 模式）
//  3. 发送 file list
//  4. 等待 receiver 的压缩启用通知
//  5. NDX 循环：从 server generator 读 NDX → 读 iflags → 读 sum_head
//     → 转发 NDX+iflags+sum_head 给 receiver → 发送 tokens
//  6. 处理 NDX_DONE、关闭压缩流
//
// 适用于 cgo bridge 模式：C rsync --server 是完整 server（含 generator 进程），
// NDX 从 server stdout 读出，token 写到 server stdin（receiver）。
// 这与 SSH 模式下 SyncCoordinator.SyncAllFiles 的"client 端模拟 generator"不同。
//
// 关键：本方法是测试与生产共用的 sender 高层入口，避免在调用方重新编排协议步骤。
func (s *Sender) SendFiles(srcDir string) error {
	// daemon 服务端 pull：client receiver 在 setup 后无条件发送 filter list
	// 终止标记 write_int(0)（exclude.c:1645，am_sender=false 时 f_out 有效）。
	// 必须先消费掉，否则与后续 NDX 流错位。
	if s.serverMode {
		if err := readDaemonFilterRules(s.mplex); err != nil {
			return fmt.Errorf("read filter rules: %w", err)
		}
	}

	flGenStart := time.Now()
	srcInfo, err := os.Lstat(srcDir)
	if err != nil {
		return fmt.Errorf("stat source: %w", err)
	}
	// 单文件源省略 "." 顶层目录（上游 main.c:768：目标是文件时 file_total 必须为 1）。
	s.omitTopDir = !srcInfo.IsDir()
	files, err := collectFilesToSendPolicy(srcDir, s.filterRules, s.preserveXattrs, s.preserveAcls, s.linkPolicy)
	if err != nil {
		return fmt.Errorf("collect files: %w", err)
	}
	files = filterFilesBySize(files, s.sizeFilter)
	if s.filesFrom.Enabled() {
		files = filterEntriesByFilesFrom(files, s.filesFrom.Allow)
	}
	s.fileListGenTime = time.Since(flGenStart)
	debugf("[SEND] collected %d files (omitTopDir=%v)\n", len(files), s.omitTopDir)
	// --stats 文件清单规模：files 为普通文件+符号链接，目录源另有 "." 顶层目录
	topDirCount := 1
	if s.omitTopDir {
		topDirCount = 0
	}
	s.statTotalFiles = len(files) + topDirCount
	s.statDirFiles = topDirCount
	for _, f := range files {
		s.bytesTotal += f.Size
		// FileToSend 无 IsDir 字段，类型从 Mode 的 S_IFxxx 位判断
		switch {
		case f.IsSymlink:
			s.statLinkFiles++
		case f.Mode&0170000 == 0040000:
			s.statDirFiles++
		default:
			s.statRegFiles++
		}
	}
	s.progress.Init(len(files))

	// 1. 发送 filter rules（仅 --delete 时 server receiver 才读取）
	if err := s.SendFilterRules(); err != nil {
		return fmt.Errorf("send filter rules: %w", err)
	}

	// 2. 发送 file list（含 id lists）
	var flWireBefore int64
	if s.wireOut != nil {
		flWireBefore = s.wireOut.n
	}
	flXferStart := time.Now()
	if err := s.SendFileList(files); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}
	s.fileListXferTime = time.Since(flXferStart)
	if s.wireOut != nil {
		s.fileListBytes = s.wireOut.n - flWireBefore
	}
	if err := s.Flush(); err != nil {
		return fmt.Errorf("flush file list: %w", err)
	}

	// 3. 等待 receiver 发送的压缩启用通知（CF_COMPRESS_LEVEL 时才有）
	if err := s.WaitCompression(); err != nil {
		return fmt.Errorf("wait compression: %w", err)
	}

	// 4. NDX 循环（NDX 由 server 端 generator 写入，sender 读取并转发给 receiver）
	// 目录源：SendFileList 先发 "." 目录（ndx=0），然后 files[0]（ndx=1）；
	// 单文件源：省略 "."，files[0] 即 ndx=0。下面用 s.omitTopDir 归一化。
	//
	// phase 语义（对应 sender.c:send_files，protocol >= 29 时 max_phase=2）：
	//   generator 会依次发送多个 NDX_DONE（proto>=31 时最多 4 个）：
	//   phase1 主列表结束、phase2 同步完成、之后是 delay/delete-done 通知。
	//   sender 收到每个 NDX_DONE 都转发给 receiver，直到收到第 3 个
	//   （++phase > max_phase）才退出循环，循环外再补发一个最终
	//   NDX_DONE 给 receiver（对应 sender.c 末尾的 write_ndx(f_out, NDX_DONE)）。
	phase := 0
	maxPhase := 1 // protocol < 29 时 1 个 phase
	if s.proto >= 29 {
		maxPhase = 2
	}
	for {
		ndx, err := s.ReadNdx()
		if err != nil {
			// generator 结束（EOF）：已经至少转发过一次 DONE 时按正常收尾处理
			if phase >= 1 {
				break
			}
			return fmt.Errorf("read ndx: %w", err)
		}
		debugf("[SEND] got ndx=%d (phase=%d)\n", ndx, phase)

		if ndx == NDX_DONE {
			// 对应 C sender.c:256：先 ++phase 判断，超过 max_phase 就 break，
			// 不再回写该 DONE。多回写会让 receiver 的 recv_files 提前退出
			// （其 max_phase 同为 2），generator 等不到 echo 而报 EOF/code 12。
			phase++
			if phase > maxPhase {
				break
			}
			if err := s.ForwardNdx(NDX_DONE); err != nil {
				return fmt.Errorf("forward NDX_DONE: %w", err)
			}
			if err := s.Flush(); err != nil {
				return fmt.Errorf("flush NDX_DONE: %w", err)
			}
			debugf("[SEND] NDX_DONE forwarded (phase=%d)\n", phase)
			continue
		}

		// 负数 NDX（除 NDX_DONE）：generator→sender 的内部报告消息，
		// 不转发给 receiver。NDX_DEL_STATS(-3, rsync.h:310) 带 5 个 varint
		// 的删除统计 payload（main.c:write_del_stats），必须消费掉，
		// 否则字节流错位。NDX_FLIST_EOF(-2) 无 payload（inc_recurse 才会出现）。
		if ndx < 0 {
			if ndx == NDX_DEL_STATS {
				for i := 0; i < 5; i++ {
					if _, err := s.mplex.ReadVarint(); err != nil {
						return fmt.Errorf("read del_stats: %w", err)
					}
				}
			}
			debugf("[SEND] negative ndx=%d ignored (internal report)\n", ndx)
			continue
		}

		// file list 布局：目录源 "." 占 ndx=0、文件从 1 开始；单文件源省略
		// "."，文件从 ndx=0 开始。fileIdx 归一化为 files 数组下标。
		topDirCount := 1
		if s.omitTopDir {
			topDirCount = 0
		}
		fileIdx := int(ndx) - topDirCount
		// 目录源时 fileIdx==-1 对应 "." 条目（合法，只转发不取文件）；
		// 单文件源没有 "."，下界为 0。
		if fileIdx < -topDirCount || fileIdx >= len(files) {
			return fmt.Errorf("ndx %d out of range (expected %d..%d)",
				ndx, 0, topDirCount+len(files)-1)
		}
		// 当前条目 generator 请求的 abbrev xattr 编号（1-based，相对增量已累加）。
		xattrReqNums := []int32(nil)

		// 4a. 读 iflags（protocol >= 29 时 generator 在 NDX 之后写 iflags）
		// 注意：generator 对每个要处理的条目（目录/链接/普通文件）都会发 NDX，
		// 只有 iflags 含 ITEM_TRANSFER 的条目才需要读 sum_head 并发送 token。
		var iflags uint16
		if s.proto >= 29 {
			iflags, err = s.ReadIflags()
			if err != nil {
				return fmt.Errorf("read iflags for ndx=%d: %w", ndx, err)
			}
			// 消费 iflags 的可选 payload（对应 sender.c:read_ndx_and_attrs）：
			//   ITEM_BASIS_TYPE_FOLLOWS → fnamecmp_type（proto>=30 为 varint）；
			//   ITEM_XNAME_FOLLOWS → vstring。-H 时硬链接条目的 itemize 恒带
			//   ITEM_LOCAL_CHANGE|ITEM_XNAME_FOLLOWS（hlink.c:maybe_hard_link，
			//   xname 为组首名字或空串），不消费会导致 ndx 流错位。
			if iflags&ITEM_BASIS_TYPE_FOLLOWS != 0 {
				// rsync.c:386 fnamecmp_type 统一 read_byte（与协议版本无关）
				var b [1]byte
				if _, err := io.ReadFull(s.mplex, b[:]); err != nil {
					return fmt.Errorf("read fnamecmp_type byte for ndx=%d: %w", ndx, err)
				}
			}
			if iflags&ITEM_XNAME_FOLLOWS != 0 {
				if _, err := readVString(s.mplex); err != nil {
					return fmt.Errorf("read xname for ndx=%d: %w", ndx, err)
				}
			}
			// ITEM_REPORT_XATTR：generator 在 itemize 后附 send_xattr_request
			// 序列（xattrs.c:623：varint(num 差) 列表 + byte(0) 终止）。
			//
			// 关键：C 端 generator.c:593-598 里 send_xattr_request 的 fd 为
			//   iflags&ITEM_REPORT_XATTR && !(want_xattr_optim && XNAME&&LOCAL)
			//       ? sock_f_out : -1;
			// fd==-1 时只把 XSTATE_ABBREV 改成 XSTATE_DONE，**不写任何字节**
			// （xattrs.c:686 `if (f_out >= 0) write_byte(f_out, 0)`）。
			// 因此 sender 只有看到 ITEM_REPORT_XATTR 时才能去读请求列表——
			// 早前这里把 ITEM_TRANSFER 也算进条件，导致普通文件（TRANSFER
			// 但无 REPORT_XATTR）把 sum_head 当 xattr 请求读，流错位卡死。
			// gosync 的 eFlag 无 'x'，proto>=31 → want_xattr_optim=1。
			//
			// 列表是「相对上一个请求的 num 差」，累加得到 1-based 的 xattr
			// 编号（对应 file 的 Xattrs 列表索引+1）。gosync 作为 sender 要
			// 响应这些请求：重读完整值发回 receiver（send_xattr_request）。
			wantXattrOptim := s.proto >= 31
			hasXnameLocal := iflags&ITEM_XNAME_FOLLOWS != 0 && iflags&ITEM_LOCAL_CHANGE != 0
			generatorSendsXattrReq := s.preserveXattrs &&
				iflags&ITEM_REPORT_XATTR != 0 &&
				!(wantXattrOptim && hasXnameLocal)
			if generatorSendsXattrReq {
				reqNums, err := s.readXattrRequest()
				if err != nil {
					return fmt.Errorf("read xattr request for ndx=%d: %w", ndx, err)
				}
				xattrReqNums = reqNums
				debugf("[SEND] xattr request ndx=%d nums=%v\n", ndx, reqNums)
			}
			debugf("[SEND] got iflags=0x%04X for ndx=%d\n", iflags, ndx)
		}

		// 4d. 仅当 iflags 含 ITEM_TRANSFER 时才读 sum_head 并发送 token；
		// 目录等条目只转发 NDX+iflags（对应 sender.c：无 ITEM_TRANSFER 时不写 sum_head）
		if iflags&ITEM_TRANSFER != 0 {
			if fileIdx < 0 {
				return fmt.Errorf("ndx %d (top dir) reported ITEM_TRANSFER — protocol desync", ndx)
			}
			file := files[fileIdx]

			// 4b. 读 sum_head（count==0 也必须读 4 个 int32）
			fileStartTime := time.Now()
			// 官方 1915782 语义：只有确认传输的文件才计入 progress2 总量。
			if s.progress.Enabled() {
				s.progress.ExpectFile(int64(len(file.Data)))
				s.progress.FileStart(file.Name, int64(len(file.Data)))
			}
			meta, err := func() (*BlockMetadata, error) {
				// --append 是两阶段协议（sender.c:318-330）：phase 2 时
				// generator 重发 phase 1 已传输的文件并期待普通 delta——
				// sender 此时要关闭 append（append_mode 取负），否则
				// sum_head 之后的块和 body 不会被消费，流错位。
				savedAppend := s.appendMode
				if phase >= 1 {
					s.appendMode = 0
				}
				defer func() { s.appendMode = savedAppend }()
				return s.ReadBlockMetadata()
			}()
			if err != nil {
				return fmt.Errorf("read block metadata for %s: %w", file.Name, err)
			}
			debugf("[SEND] got meta: count=%d blength=%d s2length=%d remainder=%d\n",
				meta.Count, meta.BlockLength, meta.S2Length, meta.Remainder)

			// 4c. 转发 NDX+iflags+[xattr 响应]+sum_head 给 receiver（multiplexed MSG_DATA 帧）
			if err := s.ForwardToReceiver(ndx, iflags, meta, file.Xattrs, xattrReqNums); err != nil {
				return fmt.Errorf("forward to receiver for %s: %w", file.Name, err)
			}
			if err := s.Flush(); err != nil {
				return fmt.Errorf("flush after forward for %s: %w", file.Name, err)
			}

			if err := s.SendTokens(meta, file.Data); err != nil {
				return fmt.Errorf("send tokens for %s: %w", file.Name, err)
			}
			if err := s.Flush(); err != nil {
				return fmt.Errorf("flush after tokens for %s: %w", file.Name, err)
			}
			s.filesSent++
			s.bytesSent += int64(len(file.Data))
			// 对齐原版 rsync 输出：文件名 + 大小/百分比/速度/耗时/(xfr#, to-chk)。
			// --progress 模式下传输开始时已打印文件名行，这里只落最终统计行。
			if s.progress.Enabled() {
				s.progress.FileDone(int64(len(file.Data)),
					time.Since(fileStartTime), s.filesSent, len(files)-1-fileIdx, len(files))
			} else {
				PrintFileTransfer(file.Name, int64(len(file.Data)),
					time.Since(fileStartTime), s.filesSent, len(files)-1-fileIdx, len(files))
			}
			debugf("[SEND] sent tokens for %s (%d bytes)\n",
				file.Name, len(file.Data))
		} else {
			// 无 ITEM_TRANSFER：只转发 NDX+iflags+[xattr 响应]，不读 sum_head、不发 token
			// 目录/符号链接也可能带 abbrev xattr（generator 会请求完整值）。
			var xattrs []syscompat.XAttr
			if fileIdx >= 0 {
				xattrs = files[fileIdx].Xattrs
			}
			if err := s.ForwardToReceiver(ndx, iflags, nil, xattrs, xattrReqNums); err != nil {
				return fmt.Errorf("forward ndx=%d to receiver: %w", ndx, err)
			}
			if err := s.Flush(); err != nil {
				return fmt.Errorf("flush after forward ndx=%d: %w", ndx, err)
			}
			debugf("[SEND] skip transfer for ndx=%d (no ITEM_TRANSFER)\n", ndx)
		}
		// generator 每检查完一个条目（传输或跳过）都递减 progress2 的 to-chk
		s.progress.MarkChecked()
	}

	// 4z. 发送最终 NDX_DONE 给 receiver（对应 sender.c 末尾的
	// write_ndx(f_out, NDX_DONE)：receiver 用它结束自己的接收循环）
	// progress2：传输全部结束后打印最终全局行。
	s.progress.Finish()
	if err := s.ForwardNdx(NDX_DONE); err != nil {
		return fmt.Errorf("forward final NDX_DONE: %w", err)
	}
	if err := s.Flush(); err != nil {
		return fmt.Errorf("flush final NDX_DONE: %w", err)
	}

	// 5. 关闭压缩流（把最后的同步标记发送给 receiver）
	if err := s.FinishCompression(); err != nil {
		return fmt.Errorf("finish compression: %w", err)
	}

	// 6. server 模式：发送 stats（对应 do_server_sender 尾部 handle_stats(f_out)）。
	//    C 的顺序是 send_files → handle_stats → read_final_goodbye；stats 必须在
	//    goodbye 之前，否则 C client 的 handle_stats 会把 goodbye 帧当成 stats 读，
	//    表现为 "connection unexpectedly closed" / code 12。
	if s.serverMode {
		if err := s.SendServerStats(); err != nil {
			return fmt.Errorf("send server stats: %w", err)
		}
		debugf("[SEND] sent server stats\n")
	}

	// 7. final goodbye 握手（main.c:read_final_goodbye）。
	// 这是 push 收尾 code 12 / sibling code 16 的根因：
	// send_files() 的 phase 循环只消费 phase DONE，generator 在
	// do_recv() 末尾还会写一个 final goodbye DONE（main.c:1159），
	// client sender 必须读掉它、回写一个 DONE、再读掉 echo DONE。
	// 若不握手，generator 的 wait_for_receiver() 会读到 EOF →
	// RERR_STREAMIO(code 12)；本地 cgo 模式则表现为主进程 wait 到
	// 异常退出的 generator → sibling terminated(code 16)。
	if err := s.ReadFinalGoodbye(); err != nil {
		return fmt.Errorf("read final goodbye: %w", err)
	}

	return nil
}

// ReadFinalGoodbye 完成 push 收尾的 goodbye 握手。
// 对应 C main.c:read_final_goodbye 在 am_sender 分支的行为：
//
//	i = read_ndx_and_attrs(f_in, f_out, ...)
//	if (proto>=31 && i == NDX_DONE) {
//	    write_ndx(f_out, NDX_DONE);          // sender 回写
//	    i = read_ndx_and_attrs(...)          // 再读 echo
//	}
//	if (i != NDX_DONE) → RERR_PROTOCOL
//
// 数据方向：从 s.mplex 读 generator 的 goodbye，通过 s.writer 回写 DONE。
// 允许 EOF：generator 写完 goodbye 后 flush 即退出，echo 阶段可能直接 EOF。
func (s *Sender) ReadFinalGoodbye() error {
	if s.proto < 24 {
		return nil
	}

	i, err := s.ReadNdx()
	if err != nil {
		// generator 可能在写完 goodbye 后立即关闭连接；视为正常收尾
		if isEOLError(err) {
			debugf("[GOODBYE] first read EOF, treat as clean close\n")
			return nil
		}
		return fmt.Errorf("read goodbye ndx: %w", err)
	}
	debugf("[GOODBYE] first ndx=%d (proto=%d)\n", i, s.proto)

	// NDX_DEL_STATS(-3) 在 --delete 时可能先于 goodbye 到来，消费 5 个 varint
	if i == -3 {
		for k := 0; k < 5; k++ {
			if _, err := s.mplex.ReadVarint(); err != nil {
				return fmt.Errorf("goodbye del_stats varint %d: %w", k, err)
			}
		}
		i, err = s.ReadNdx()
		if err != nil {
			if isEOLError(err) {
				return nil
			}
			return fmt.Errorf("read goodbye ndx after del_stats: %w", err)
		}
	}

	if i != NDX_DONE {
		return fmt.Errorf("expected goodbye NDX_DONE, got %d", i)
	}

	// proto>=31 且 am_sender：回写一个 DONE，再读掉 echo DONE
	if s.proto >= 31 {
		if err := s.ForwardNdx(NDX_DONE); err != nil {
			return fmt.Errorf("write goodbye echo DONE: %w", err)
		}
		if err := s.Flush(); err != nil {
			return fmt.Errorf("flush goodbye echo DONE: %w", err)
		}
		debugf("[GOODBYE] wrote echo DONE (proto>=31)\n")

		if s.serverMode {
			// C 的 do_server_sender 在 stats 之后只 echo 一个 DONE 就退出
			// （client 不再发后续包，server 读到 EOF）。这里发完 echo 即返回，
			// 由 ServeConn 关闭连接；继续读会与 client 的 receiver 子进程
			// 抢帧、且会让对端多读一个 DONE。
			debugf("[GOODBYE] serverMode: echo sent, stop here\n")
			return nil
		}

		echo, echoErr := s.ReadNdx()
		if echoErr != nil {
			// 回写 echo DONE 后 generator/receiver 立即退出，echo 方向的
			// 读取通常是 EOF（cgo 桥接收不到数据、SSH 通道半关闭）。
			// 这属于正常收尾：握手的关键动作（读 goodbye + 回写 echo）
			// 已经完成，echo 只是可选的二次确认，不应让整个 push 失败。
			debugf("[GOODBYE] echo read err=%v, treat as clean close\n", echoErr)
			return nil
		}
		if echo != NDX_DONE {
			return fmt.Errorf("expected goodbye echo NDX_DONE, got %d", echo)
		}
		debugf("[GOODBYE] got echo DONE, handshake complete\n")
	}

	return nil
}

// SendServerStats 发送 server sender 的统计块，对应 C main.c:handle_stats
// 的 am_server && am_sender 分支：5 个 write_varlong30(...,3)。
// 顺序：total_read / total_written / total_size / flist_buildtime / flist_xfertime。
// client 侧按相反顺序读前两项（total_written 先、total_read 后），属于 rsync
// 的历史约定，本端按 sender 顺序发送即可。
func (s *Sender) SendServerStats() error {
	var totalRead, totalWritten int64
	if s.wireIn != nil {
		totalRead = s.wireIn.n
	}
	if s.wireOut != nil {
		totalWritten = s.wireOut.n
	}
	buf := make([]byte, 0, 24)
	buf = append(buf, EncodeVarlong(totalRead, 3)...)
	buf = append(buf, EncodeVarlong(totalWritten, 3)...)
	buf = append(buf, EncodeVarlong(s.bytesTotal, 3)...) // total_size：文件总大小
	buf = append(buf, EncodeVarlong(int64(s.fileListGenTime/time.Millisecond), 3)...)
	buf = append(buf, EncodeVarlong(int64(s.fileListXferTime/time.Millisecond), 3)...)
	if _, err := WriteMultiplexed(s.writer, buf); err != nil {
		return err
	}
	return s.Flush()
}

func (s *Sender) SendFile(filePath string) error {
	info, err := os.Stat(filePath)
	if err != nil {
		return fmt.Errorf("stat file: %w", err)
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("read file: %w", err)
	}

	// 获取 uid/gid（平台差异收敛在 syscompat 适配层）
	uid, gid, _ := syscompat.StatOwner(info)

	file := FileToSend{
		Name:    filepath.Base(filePath),
		Size:    info.Size(),
		Mode:    FileModeToUnixMode(info.Mode()),
		ModTime: info.ModTime().Unix(),
		UID:     uid,
		GID:     gid,
		Data:    data,
	}

	if err := s.SendFileList([]FileToSend{file}); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}

	if s.proto >= 29 {
		if _, err := s.ReadIflags(); err != nil {
			return fmt.Errorf("read iflags: %w", err)
		}
	}

	meta, err := s.ReadBlockMetadata()
	if err != nil {
		return fmt.Errorf("read block metadata: %w", err)
	}

	return s.SendTokens(meta, data)
}
