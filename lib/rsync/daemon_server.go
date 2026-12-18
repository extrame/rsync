package rsync

// rsync daemon 服务端（v0.13 提前落地，用于交叉验证）：
// 监听 TCP，完成 @RSYNCD greeting / 模块查找 / AUTHREQD 认证 / 参数接收，
// 然后按 client 参数分流：
//
//   - push（client 带 flist/sender 角色，本进程不带 --sender）：
//     本进程 = generator + receiver（复用 Receiver.PullFromRemote 的
//     generator+receiver 循环，outputDir = module path）
//   - pull（client 参数带 --sender）：
//     本进程 = sender（复用 Sender.SendFiles，NDX echo/token 直接写给 client）
//
// 启用 "proxy protocol = true" 时，greeting 之前先校验直连对端并消费一段
// PROXY 头（见 proxyproto.go 与 docs/proxy-protocol.md）。
//
// 与 SSH 模式 server 的差异（均对拍 rsync 3.4.3 源码）：
//   - 版本已在 @RSYNCD greeting 阶段定案，setup_protocol 不做版本 int 交换
//     （compat.c:setup_protocol 的 remote_protocol != 0 分支）
//   - server 紧接着裸流写 compat_flags varint（proto>=30，compat.c:713），
//     negotiate strings，再裸流写 checksum_seed int
//   - start_server 之后（main.c:1261）才 io_start_multiplex_out/in：
//     此后本进程写 mux 帧、读 demux
//
// filter list 时序（exclude.c:1645/1672）：
//   - pull（本进程 am_sender）：client 无条件发 write_int(0) 终止标记，先读
//   - push（本进程 receiver）：仅当参数含 --delete 才读 client 的规则流

import (
	"bufio"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/extrame/rsync/lib/syscompat"
)

// DaemonModule 是 rsyncd.conf 里一个 module 的最小配置。
type DaemonModule struct {
	Name       string
	Path       string
	ReadOnly   bool
	AuthUser   string            // 原始 auth users 配置串（非空即启用认证）
	AuthRules  []AuthRule        // 解析后的有序授权规则（对齐 authenticate.c:auth_server）
	Secrets    map[string]string // user 或 @group -> password（来自 secrets file）
	userLookup SystemUserLookup  // 系统账号查询；nil 时用 osSystemUserLookup（便于测试注入）

	// hosts allow / hosts deny 与反向/正向解析开关（v0.18，access.go）。
	// ACL 为零值时向后兼容：无列表即放行，reverse/forward lookup 由
	// defaultHostACLConfig 提供 true 默认值。
	ACL hostACLConfig
}

// DaemonServerConfig 是 daemon 服务端配置。
type DaemonServerConfig struct {
	Port    int // 全局 port 项（rsyncd.conf）
	Modules []*DaemonModule
	// proxy protocol 家族（全局项，语义见 proxyproto.go）
	ProxyProtocol      bool
	ProxyProtocolHosts string
}

// ParseDaemonConfig 解析最小化 rsyncd.conf：支持全局 port、module 段的
// path / read only / auth users / secrets file。
func ParseDaemonConfig(path string) (*DaemonServerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &DaemonServerConfig{}
	// 全局 ACL 是各模块的默认值（rsyncd.conf 全局段即 local 参数默认值）。
	globalACL := defaultHostACLConfig()
	var cur *DaemonModule
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			cur = &DaemonModule{Name: line[1 : len(line)-1]}
			cfg.Modules = append(cfg.Modules, cur)
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:eq]))
		val := strings.TrimSpace(line[eq+1:])
		if cur == nil {
			// 全局项：port 与 proxy protocol 家族，以及 ACL 默认值。
			switch key {
			case "port":
				if p, pErr := strconv.Atoi(val); pErr == nil {
					cfg.Port = p
				}
			case "proxy protocol":
				cfg.ProxyProtocol = parseConfBool(val)
			case "proxy protocol hosts":
				cfg.ProxyProtocolHosts = val
			case "hosts allow":
				globalACL.allow, globalACL.allowSet = val, true
			case "hosts deny":
				globalACL.deny, globalACL.denySet = val, true
			case "reverse lookup":
				globalACL.reverseLookup, globalACL.reverseSet = parseConfBool(val), true
			case "forward lookup":
				globalACL.forwardLookup, globalACL.forwardSet = parseConfBool(val), true
			}
			continue
		}
		switch key {
		case "path":
			cur.Path = val
		case "read only":
			cur.ReadOnly = val == "yes" || val == "true"
		case "auth users":
			cur.AuthUser = val
			cur.AuthRules = parseAuthRules(val)
		case "secrets file":
			secrets, sErr := loadSecretsFile(val)
			if sErr == nil {
				cur.Secrets = secrets
			}
		case "hosts allow":
			cur.ACL.allow, cur.ACL.allowSet = val, true
		case "hosts deny":
			cur.ACL.deny, cur.ACL.denySet = val, true
		case "reverse lookup":
			cur.ACL.reverseLookup, cur.ACL.reverseSet = parseConfBool(val), true
		case "forward lookup":
			cur.ACL.forwardLookup, cur.ACL.forwardSet = parseConfBool(val), true
		}
	}
	for _, m := range cfg.Modules {
		if m.Path == "" {
			return nil, fmt.Errorf("daemon module [%s] missing path", m.Name)
		}
		m.ACL = m.ACL.inherit(globalACL)
	}
	return cfg, nil
}

// parseConfBool 按 loadparm 的布尔语义解析配置值：yes/true/1 为真，其余为假。
func parseConfBool(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "yes", "true", "1":
		return true
	}
	return false
}

func loadSecretsFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.Index(line, ":"); idx > 0 {
			out[line[:idx]] = line[idx+1:]
		}
	}
	return out, nil
}

// DaemonServer 是监听态 daemon 服务端。
type DaemonServer struct {
	cfg      *DaemonServerConfig
	ourProto int
}

func NewDaemonServer(cfg *DaemonServerConfig) *DaemonServer {
	return &DaemonServer{cfg: cfg, ourProto: 32}
}

// Serve 阻塞式 accept 循环；单个连接的错误只影响该连接。
func (s *DaemonServer) Serve(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer conn.Close()
			if err := s.ServeConn(conn); err != nil {
				fmt.Fprintf(os.Stderr, "[gosync-daemon] %v\n", err)
			}
		}()
	}
}

func (s *DaemonServer) findModule(name string) *DaemonModule {
	for _, m := range s.cfg.Modules {
		if m.Name == name {
			return m
		}
	}
	return nil
}

// daemonArgs 是从 client 参数流解析出的会话语义。
type daemonArgs struct {
	clientPull   bool   // client 参数带 --sender：client 要拉取
	clientInfo   string // -e.<flags> 能力串（C/v/f/x/I/u）
	module       string
	subPath      string
	deleteMode   bool
	compress     bool
	compressZstd bool
	sparse       bool // -S：receiver 落盘稀疏写
	preserveUID  bool
	preserveGID  bool
	// preserve 位（影响 flist 解析/发送），从短选项簇与独立参数共同提取
	preserveLinks     bool
	preserveHardLinks bool
	preserveDevs      bool
	preservePerms     bool
	preserveXattrs    bool // -X：扩展属性（server sender 收集 + receiver 落地）
	preserveAcls      bool // -A：ACL（server sender 收集 + receiver 落地）
	copyLinks         bool // -L：server sender 端 dereference symlink
	// link policy 家族（命名对应本地端最终语义，见 parseDaemonServerArgs）
	copyDirLinks    bool // -k：sender 端仅 deref 目录链接
	keepDirLinks    bool // -K：receiver 端保留目标端目录链接
	safeLinks       bool // --safe-links：receiver 端丢弃越界链接
	copyUnsafeLinks bool // --copy-unsafe-links：sender 端 deref 越界链接
	// 增量备份基准（--link-dest/--copy-dest/--compare-dest），receiver 侧。
	destBasis DestBasis
	// --max-size / --min-size：client 转发的字节数（纯整数）。
	sizeFilter SizeFilter
	// --modify-window：mtime 比较容差（秒）。
	modifyWindow int64
	// delete 时机家族与 --delay-updates。
	deleteTiming DeleteTiming
	delayUpdates bool
	// timeout：client 转发的 --timeout（秒），0 = 未设置。
	// 对齐 C 端：daemon 进程解析 client 参数后同样把 io_timeout 套到本端 socket。
	timeout int
}

// parseDaemonServerArgs 解析 daemon 参数流。C client 会把短选项合并成
// 单个簇参数（如 "-vlogDtpre.iLsfxCIvu"），其中 'e' 之后的剩余部分是
// client_info 能力串（compat.c:client_info，前导 '.' 要去掉）。
// 位置参数依次为 "." 与 "module/path"。
func parseDaemonServerArgs(args []string) (*daemonArgs, error) {
	// sizeFilter 必须初始化为"未设置"：零值 {0,0} 会过滤掉所有非空文件。
	a := &daemonArgs{sizeFilter: NoSizeFilter()}
	rest := make([]string, 0, 2)
	for _, arg := range args {
		switch {
		case arg == "--server" || arg == ".":
			continue
		case arg == "--sender":
			a.clientPull = true
		case arg == "-L":
			a.copyLinks = true
		case arg == "--copy-links":
			a.copyLinks = true
		case arg == "--copy-unsafe-links":
			a.copyUnsafeLinks = true
		case arg == "--safe-links":
			a.safeLinks = true
		case strings.HasPrefix(arg, "--link-dest="):
			a.destBasis.Entries = append(a.destBasis.Entries, DestBasisEntry{
				Kind: DestBasisLink, Dir: strings.TrimPrefix(arg, "--link-dest=")})
		case strings.HasPrefix(arg, "--copy-dest="):
			a.destBasis.Entries = append(a.destBasis.Entries, DestBasisEntry{
				Kind: DestBasisCopy, Dir: strings.TrimPrefix(arg, "--copy-dest=")})
		case strings.HasPrefix(arg, "--compare-dest="):
			a.destBasis.Entries = append(a.destBasis.Entries, DestBasisEntry{
				Kind: DestBasisCompare, Dir: strings.TrimPrefix(arg, "--compare-dest=")})
		case strings.HasPrefix(arg, "--max-size="):
			v, _ := strconv.ParseInt(strings.TrimPrefix(arg, "--max-size="), 10, 64)
			a.sizeFilter.Max = v
		case strings.HasPrefix(arg, "--min-size="):
			v, _ := strconv.ParseInt(strings.TrimPrefix(arg, "--min-size="), 10, 64)
			a.sizeFilter.Min = v
		case strings.HasPrefix(arg, "--modify-window="):
			v, _ := strconv.ParseInt(strings.TrimPrefix(arg, "--modify-window="), 10, 64)
			a.modifyWindow = v
		case strings.HasPrefix(arg, "-@"):
			v, _ := strconv.ParseInt(strings.TrimPrefix(arg, "-@"), 10, 64)
			a.modifyWindow = v
		case arg == "--sparse":
			a.sparse = true
		case arg == "--delete":
			a.deleteMode = true
		case arg == "--delete-before":
			a.deleteMode = true
			a.deleteTiming = DeleteTimingBefore
		case arg == "--delete-during" || arg == "--del":
			a.deleteMode = true
			a.deleteTiming = DeleteTimingDuring
		case arg == "--delete-delay":
			a.deleteMode = true
			a.deleteTiming = DeleteTimingDelay
		case arg == "--delete-after":
			a.deleteMode = true
			a.deleteTiming = DeleteTimingAfter
		case arg == "--delay-updates":
			a.delayUpdates = true
		case strings.HasPrefix(arg, "--timeout="):
			v, _ := strconv.Atoi(strings.TrimPrefix(arg, "--timeout="))
			a.timeout = v
		case arg == "--compress-choice=zstd":
			a.compress = true
			a.compressZstd = true
		case strings.HasPrefix(arg, "--"):
			continue // 其余长参数对本实现无影响
		case strings.HasPrefix(arg, "-"):
			// 短选项簇：逐字符扫描，'e' 消费剩余部分作 client_info
			for i := 1; i < len(arg); i++ {
				switch arg[i] {
				case 'e':
					a.clientInfo = strings.TrimPrefix(arg[i+1:], ".")
					i = len(arg) // 'e' 吞掉簇剩余部分，跳出簇循环
				case 'o':
					a.preserveUID = true
				case 'g':
					a.preserveGID = true
				case 'l':
					a.preserveLinks = true
				case 'L': // copy-links（簇中 'e' 之前的 'L'）
					a.copyLinks = true
				case 'k': // copy-dirlinks（sender 侧）
					a.copyDirLinks = true
				case 'K': // keep-dirlinks（receiver 侧）
					a.keepDirLinks = true
				case 'H':
					a.preserveHardLinks = true
				case 'D':
					a.preserveDevs = true
				case 'p':
					a.preservePerms = true
				case 'X':
					a.preserveXattrs = true
				case 'A':
					a.preserveAcls = true
				case 'z':
					a.compress = true
				case 'S': // sparse：receiver 落盘稀疏写（aee8f3d 前缀保护）
					a.sparse = true
				}
			}
		default:
			rest = append(rest, arg)
		}
	}
	return parseRest(a, rest)
}

// parseRest 从剩余位置参数提取 module/path。
func parseRest(a *daemonArgs, rest []string) (*daemonArgs, error) {
	if len(rest) < 1 {
		return nil, fmt.Errorf("daemon args: missing module path")
	}
	// 末个位置参数 = module/path；前面的位置参数（若有）忽略
	tail := rest[len(rest)-1]
	idx := strings.Index(tail, "/")
	if idx < 0 {
		a.module = tail
	} else {
		a.module = tail[:idx]
		a.subPath = tail[idx+1:]
	}
	return a, nil
}

// verifyProxyPeer 校验直连对端是否有资格提供 PROXY 头，然后读取并校验头。
// 返回客户端地址：优先用头里的转发地址，头里没有地址时退回直连对端地址。
//
// 任何一步失败都返回 error 让调用方断开连接——头解析失败时"猜"一个地址
// 继续握手会让代理信任边界失效。
func (s *DaemonServer) verifyProxyPeer(conn net.Conn, br *bufio.Reader) (string, error) {
	peer := syscompat.DescribePeer(conn)
	if peer.Kind == syscompat.PeerKindUnixPath {
		peer.Addr = "unix:" // 与 upstream 一致：Unix 传输用固定标记参与匹配与日志
	}

	switch peer.Kind {
	case syscompat.PeerKindUnixAbstract:
		return "", fmt.Errorf("proxy protocol rejected from abstract Unix socket")
	case syscompat.PeerKindOther:
		return "", fmt.Errorf("proxy protocol rejected: no verifiable socket peer")
	}
	if peer.Addr == "" {
		return "", fmt.Errorf("proxy protocol rejected: cannot read socket peer address")
	}
	if !proxyPeerAllowed(s.cfg.ProxyProtocolHosts, peer) {
		// 与 upstream 日志一致：proxy 信任检查关闭正向 DNS，主机名恒为 UNDETERMINED。
		return "", fmt.Errorf("proxy protocol rejected from untrusted peer UNDETERMINED (%s)", peer.Addr)
	}

	// 头是未认证输入：握手阶段必须有期限，否则对端可以只连不发把进程挂住。
	_ = conn.SetReadDeadline(time.Now().Add(daemonHandshakeTimeout * time.Second))
	forwarded, ok := readProxyProtocolHeader(br)
	_ = conn.SetReadDeadline(time.Time{})
	if !ok {
		return "", fmt.Errorf("invalid proxy protocol header from %s", peer.Addr)
	}
	if forwarded == "" {
		forwarded = peer.Addr
	}
	return forwarded, nil
}

// ServeConn 处理一条 daemon 连接（greeting → module → auth → args → 传输）。
func (s *DaemonServer) ServeConn(conn net.Conn) error {
	// 包装层先以"未启用"状态套上，等解析出 client 的 --timeout 后再激活；
	// 这样既能覆盖后续的 mux 传输，又不影响握手阶段的既有行为。
	ic := newIdleConn(conn, 0)
	br := bufio.NewReader(ic)
	bw := bufio.NewWriter(ic)

	// 0. 直连对端身份：ACL 的 unix: 规则只认"命名 Unix 直连"，PROXY
	//    转发后的地址则来自头里的转发地址（upstream start_daemon_session
	//    在读 PROXY 头后把 named_unix 强制置 False）。
	peer := syscompat.DescribePeer(conn)
	identity := AccessIdentity{NamedUnix: peer.Kind == syscompat.PeerKindUnixPath}
	if peer.Kind == syscompat.PeerKindUnixPath {
		identity.Addr = "unix:"
	} else {
		identity.Addr = peer.Addr
	}

	// PROXY protocol：必须在 greeting 之前完成。头是未认证的对端输入，
	// 所以先验证直连对端是否受信任，再限时读头（见 proxyproto.go）。
	if s.cfg.ProxyProtocol {
		clientAddr, err := s.verifyProxyPeer(conn, br)
		if err != nil {
			return err
		}
		debugf("[DSRV] client addr %s (via proxy protocol)\n", clientAddr)
		// 转发客户端取代直连对端参与模块 ACL；传输不再是命名 Unix。
		identity.Addr, identity.NamedUnix = clientAddr, false
	}

	// 1. greeting：先发自己的（对齐 output_daemon_greeting），再读 client 的。
	fmt.Fprintf(bw, "@RSYNCD: %d.0 md5 md4\n", s.ourProto)
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("send greeting: %w", err)
	}
	line, err := readDaemonLine(br)
	if err != nil {
		return fmt.Errorf("read greeting: %w", err)
	}
	if !strings.HasPrefix(line, "@RSYNCD: ") {
		return fmt.Errorf("bad client greeting: %q", line)
	}
	remoteVer, remoteSub, _ := parseDaemonGreeting(line)
	proto := s.ourProto
	if remoteVer > 0 && remoteVer < proto {
		proto = remoteVer
	}
	if remoteSub != 0 && remoteVer == proto {
		proto-- // 对齐 exchange_protocols：sub 不同则降一级
	}
	debugf("[DSRV] client greeting %q -> proto=%d\n", line, proto)

	// 2. module 名。
	moduleName, err := readDaemonLine(br)
	if err != nil {
		return fmt.Errorf("read module: %w", err)
	}
	module := s.findModule(moduleName)
	if module == nil {
		// 空模块名：返回 module 列表（对齐 C daemon 行为）
		if moduleName == "" {
			for _, m := range s.cfg.Modules {
				fmt.Fprintf(bw, "%-17s\t\n", m.Name)
			}
			fmt.Fprint(bw, "@RSYNCD: EXIT\n")
			bw.Flush()
			return nil
		}
		fmt.Fprintf(bw, "@RSYNCD: UNKNOWN\n@RSYNCD: EXIT\n")
		bw.Flush()
		return fmt.Errorf("unknown module %q", moduleName)
	}

	// 3. hosts allow / hosts deny（在认证之前，对齐 clientserver.c:rsync_module）。
	//    upstream 在 list 关闭时用 "Unknown module" 掩盖存在性；gosync 无 list
	//    参数（恒为 listable），因此统一报 access denied。
	allowed, host := module.ACL.checkAccess(identity, nil)
	if !allowed {
		// 诊断文案对齐 upstream：占位名大写（匹配用的常量是小写）。
		if host == "" || host == undeterminedHostname {
			host = "UNDETERMINED"
		}
		fmt.Fprintf(bw, "@ERROR: access denied to %s from %s (%s)\n@RSYNCD: EXIT\n",
			module.Name, host, identity.Addr)
		bw.Flush()
		return fmt.Errorf("access denied to module %q from %s (%s)", module.Name, host, identity.Addr)
	}
	debugf("[DSRV] access allowed on module %s from %s (%s)\n", module.Name, host, identity.Addr)

	// 4. 认证（module 配置了 auth users 时）。
	if module.AuthUser != "" {
		if err := s.daemonAuth(br, bw, module); err != nil {
			return err
		}
	}

	// 5. OK，进入参数接收。
	fmt.Fprint(bw, "@RSYNCD: OK\n")
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("send ok: %w", err)
	}

	// 5. 参数：proto>=30 用 NUL 分隔，空参数结束。
	var args []string
	if proto >= 30 {
		for {
			s, err := readDaemonNulString(br)
			if err != nil {
				return fmt.Errorf("read args: %w", err)
			}
			if s == "" {
				break
			}
			args = append(args, s)
		}
	} else {
		for {
			line, err = readDaemonLine(br)
			if err != nil {
				return fmt.Errorf("read args: %w", err)
			}
			if line == "" {
				break
			}
			args = append(args, line)
		}
	}
	a, err := parseDaemonServerArgs(args)
	if err != nil {
		return err
	}
	debugf("[DSRV] raw args: %q\n", args)
	if a.module != module.Name {
		// C daemon 支持 module 内相对路径寻址（moduleX/sub），这里要求显式一致
		if m2 := s.findModule(a.module); m2 != nil {
			module = m2
		} else {
			return fmt.Errorf("args module %q != connected module %q", a.module, module.Name)
		}
	}
	debugf("[DSRV] args=%d clientPull=%v module=%s sub=%q delete=%v compress=%v info=%q\n",
		len(args), a.clientPull, module.Name, a.subPath, a.deleteMode, a.compress, a.clientInfo)

	// client 转发来的 --timeout：从此刻起对本端 socket 生效（对齐 C 端
	// io_timeout 为全局量，daemon 进程同样受它约束）。
	if a.timeout > 0 {
		ic.setTimeout(a.timeout)
		debugf("[DSRV] io timeout = %ds\n", a.timeout)
	}

	// module 内子路径（防穿越）
	root := module.Path
	if a.subPath != "" {
		clean := filepath.Clean(a.subPath)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			return fmt.Errorf("illegal daemon path %q", a.subPath)
		}
		root = filepath.Join(module.Path, clean)
	}

	// 6. setup_protocol 等价（裸流）：compat_flags varint（proto>=30 时
	//    server 无条件发送，compat.c:713 else-if 分支；'v' 位仅当 client_info
	//    带有 v。我们不设 CF_INC_RECURSE，迫使 client 关闭 inc_recurse flist）
	//    → negotiate strings（仅 'v'）→ checksum_seed int。
	//    之后才切 mux（main.c:1261）。
	compatFlags := int32(0)
	for _, c := range a.clientInfo {
		switch c {
		case 'C':
			compatFlags |= CF_CHKSUM_SEED_FIX
		case 'v':
			compatFlags |= CF_VARINT_FLIST_FLAGS
		}
	}
	if proto >= 30 {
		if _, err := bw.Write(EncodeVarint(compatFlags)); err != nil {
			return fmt.Errorf("send compat_flags: %w", err)
		}
	}
	if compatFlags&CF_VARINT_FLIST_FLAGS != 0 {
		// negotiated strings：写己方列表、读对方列表、取交集
		checksumList := "md5"
		compressList := ""
		if a.compress {
			if a.compressZstd {
				compressList = "zstd"
			} else {
				compressList = "zlib"
			}
		}
		checksum, compress, err := negotiateStrings(br, bw, checksumList, compressList)
		if err != nil {
			return fmt.Errorf("negotiate strings: %w", err)
		}
		_ = checksum
		_ = compress
	}
	seed := uint32(time.Now().Unix()) ^ uint32(os.Getpid())<<6
	var seedBuf [4]byte
	binary.LittleEndian.PutUint32(seedBuf[:], seed)
	if _, err := bw.Write(seedBuf[:]); err != nil {
		return fmt.Errorf("send checksum_seed: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("flush setup: %w", err)
	}
	debugf("[DSRV] setup done: proto=%d compat=0x%X seed=0x%08X\n", proto, compatFlags, seed)

	// 7. mux 阶段分流。
	var runErr error
	if a.clientPull {
		runErr = s.runPull(br, bw, a, module, root, proto, compatFlags, seed)
		// pull 收尾：本端是 server sender，C client 的 generator/receiver
		// 两个进程都在等 socket EOF 来结束（C server 发送完就 close）。
		// 这里半关闭写端并留一点时间让对端读完尾部数据后自行退出，
		// 避免直接全关闭触发 RST 丢掉最后几帧。
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = bw.Flush()
			_ = cw.CloseWrite()
			// 尾部 drain 用固定 3s 期限：先关掉 --timeout 包装层，
			// 否则它会在每次 Read 前重设 deadline，把 3s 覆盖成 timeout。
			ic.setTimeout(0)
			// 半关闭后等对端读完并主动关闭（读到 EOF），而不是定时强关：
			// client 在收到 FIN 前还在读尾部数据，过早 Close 会发 RST，
			// 表现为 "connection reset by peer" / code 12。
			if rd, ok := conn.(interface{ SetReadDeadline(time.Time) error }); ok {
				_ = rd.SetReadDeadline(time.Now().Add(3 * time.Second))
			}
			_, _ = io.Copy(io.Discard, br)
		}
	} else {
		runErr = s.runPush(br, bw, a, module, root, proto, compatFlags, seed)
	}
	return runErr
}

// daemonAuth 校验 AUTHREQD 响应：response = base64(md5(password || challenge))，
// 无 padding（authenticate.c:generate_hash + base64_encode pad=0）。
//
// 授权判定对齐 authenticate.c:auth_server：按顺序匹配 auth users 规则，
// 命中用户名或 @group 后才校验 secrets；@group 命中时用匹配到的组名查
// "@group:password" 条目。e72a464 的精确拼写 / 组枚举失败均导致硬拒绝，
// 不走后续 fallback 规则（见 authgroup.go）。
func (s *DaemonServer) daemonAuth(br *bufio.Reader, bw *bufio.Writer, module *DaemonModule) error {
	challengeBytes := make([]byte, 8)
	rand.Read(challengeBytes)
	challenge := fmt.Sprintf("%x", challengeBytes)
	fmt.Fprintf(bw, "@RSYNCD: AUTHREQD %s\n", challenge)
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("send authreqd: %w", err)
	}
	line, err := readDaemonLine(br)
	if err != nil {
		return fmt.Errorf("read auth response: %w", err)
	}
	fields := strings.Fields(line)
	if len(fields) != 2 {
		fmt.Fprintf(bw, "@ERROR: auth failed on module %s\n@RSYNCD: EXIT\n", module.Name)
		bw.Flush()
		return fmt.Errorf("bad auth line: %q", line)
	}
	user, resp := fields[0], fields[1]

	// 规则引擎：按顺序匹配，得到访问级别与命中的组名。
	lookup := module.userLookup
	if lookup == nil {
		lookup = osSystemUserLookup{}
	}
	match := matchAuthRules(user, module.AuthRules, lookup)

	// 拒绝：拼写不符 / 组枚举失败（e72a464）或命中 deny 规则。
	if match.HardError != "" || match.Deny {
		reason := match.HardError
		if reason == "" {
			reason = "denied by rule"
		}
		fmt.Fprintf(bw, "@ERROR: auth failed on module %s\n@RSYNCD: EXIT\n", module.Name)
		bw.Flush()
		return fmt.Errorf("auth failed for user %q: %s", user, reason)
	}
	// 没有任何规则命中。
	if !match.Matched {
		fmt.Fprintf(bw, "@ERROR: auth failed on module %s\n@RSYNCD: EXIT\n", module.Name)
		bw.Flush()
		return fmt.Errorf("auth failed for user %q: no matching rule", user)
	}

	// secrets 查找键：@group 命中用 "@"+group，否则用用户名。
	secretKey := user
	if match.Group != "" {
		secretKey = "@" + match.Group
	}
	secret := module.Secrets[secretKey]
	h := md5.New()
	io.WriteString(h, secret)
	io.WriteString(h, challenge)
	expect := base64.RawStdEncoding.EncodeToString(h.Sum(nil))
	if resp != expect {
		fmt.Fprintf(bw, "@ERROR: auth failed on module %s\n@RSYNCD: EXIT\n", module.Name)
		bw.Flush()
		return fmt.Errorf("auth failed for user %q (key %q): password mismatch", user, secretKey)
	}
	debugf("[DSRV] auth ok for user=%s (key=%s)\n", user, secretKey)
	return nil
}

// readDaemonNulString 读一段 NUL 结尾的字符串（proto>=30 参数流）。
func readDaemonNulString(br *bufio.Reader) (string, error) {
	s, err := br.ReadString(0)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(s, "\x00"), nil
}

// runPull 处理 client 拉取（本进程 = sender 角色）。
func (s *DaemonServer) runPull(br *bufio.Reader, bw *bufio.Writer, a *daemonArgs,
	module *DaemonModule, root string, proto int, compatFlags int32, seed uint32) error {

	// 线路字节计数器：--stats 的 total_read/total_written 需要真实值，
	// 否则 C client 的 handle_stats 读到 0 会打印 "sent 0 received 0"。
	// 包在 bufio 外层，mux 帧头也计入（与 C 的 stats 口径一致）。
	cw := &countingWriter{w: bw}
	cr := &countingReader{r: br}
	// NewSender 内部会包裹 MultiplexedReader(reader)；传计数 reader/writer
	// 保证 demux 读取也计入线路字节。
	sender := NewSender(cr, cw)
	sender.SetWireCounters(cw, cr)
	// 对端（client）发 MSG_ERROR_EXIT 时回一个空帧，完成双向退出确认，
	// 否则 C client 会一直等 server 的确认而无法退出（io.c:1666）。
	sender.mplex.SetErrorExitHandler(func() { writeDaemonErrorExit(cw) })
	sender.proto = proto
	sender.compatFlags = compatFlags
	sender.checksumSeed = seed
	sender.serverMode = true
	kind, err := checksumKindForName("md5")
	if err != nil {
		return err
	}
	sender.SetChecksumParams(kind, 16, compatFlags&CF_CHKSUM_SEED_FIX != 0)
	sender.SetPreserveUID(a.preserveUID)
	sender.SetPreserveGID(a.preserveGID)
	sender.SetLinkPolicy(LinkPolicy{
		CopyLinks:       a.copyLinks,
		CopyDirLinks:    a.copyDirLinks,
		CopyUnsafeLinks: a.copyUnsafeLinks,
	})
	// -L 下所有链接都被 deref，不再有 symlink 条目，无需 preserveLinks；
	// -k / --copy-unsafe-links 只解引用部分链接，其余仍是 symlink，必须保留。
	if !a.copyLinks {
		sender.SetPreserveLinks(a.preserveLinks)
	}
	sender.SetPreserveHardLinks(a.preserveHardLinks)
	sender.SetPreserveDevices(a.preserveDevs)
	// -X / -A：server sender 需在 flist entry 尾部写出 xattr/ACL 字段。
	// 缺失会让客户端把 xattr 字节当成下一个 entry，导致流错位
	// （实测 "xattr index 16399 out of range"）。
	sender.SetPreserveXattrs(a.preserveXattrs)
	sender.SetPreserveAcls(a.preserveAcls)
	sender.SetSizeFilter(a.sizeFilter)
	sender.SetArchive(true)
	if a.compress {
		if a.compressZstd {
			sender.SetCompressCodec("zstd")
		} else {
			sender.SetCompressCodec("zlib")
		}
		sender.SetCompressLevel(6)
	}

	debugf("[DSRV] pull: sending files from %s\n", root)
	return sender.SendFiles(root)
}

// runPush 处理 client 推送（本进程 = generator + receiver 角色）。
func (s *DaemonServer) runPush(br *bufio.Reader, bw *bufio.Writer, a *daemonArgs,
	module *DaemonModule, root string, proto int, compatFlags int32, seed uint32) error {

	// NewReceiver 内部会自行把 r 包成 MultiplexedReader；这里必须传裸
	// reader，否则会二次 demux：第一层解出的 MSG_DATA payload 会被第二层
	// 当成新帧头解析，flist 从第一个 entry 之后立刻错位并阻塞。
	recv := NewReceiver(br, bw, root)
	recv.mplex.SetErrorExitHandler(func() { writeDaemonErrorExit(bw) })
	recv.proto = proto
	recv.compatFlags = compatFlags
	recv.checksumSeed = seed
	recv.serverMode = true
	recv.SetSparse(a.sparse)
	kind, err := checksumKindForName("md5")
	if err != nil {
		return err
	}
	recv.SetChecksumParams(kind, 16, compatFlags&CF_CHKSUM_SEED_FIX != 0)
	recv.SetPreserveUIDGID(a.preserveUID, a.preserveGID)
	recv.SetPreservePerms(a.preservePerms || a.preserveUID || a.preserveGID)
	recv.SetPreserveLinks(a.preserveLinks)
	recv.SetPreserveHardLinks(a.preserveHardLinks)
	recv.SetPreserveDevices(a.preserveDevs)
	// -X / -A：server receiver（generator 角色）需在 flist 解析时读取
	// xattr/ACL 字段，并为缩写 xattr 发起二次请求、落地完整值。
	recv.SetPreserveXattrs(a.preserveXattrs, xattrAbbrevSumLen)
	recv.SetPreserveAcls(a.preserveAcls)
	recv.SetSafeLinks(a.safeLinks)
	recv.SetKeepDirLinks(a.keepDirLinks)
	a.destBasis.ModifyWindow = a.modifyWindow
	recv.SetDestBasis(a.destBasis)
	recv.SetModifyWindow(a.modifyWindow)
	// --max-size / --min-size：push 时 generator 在本端（receiver），
	// 由这里决定跳过哪些文件（对齐 C 端 server 侧 generator 的行为）。
	recv.SetSizeFilter(a.sizeFilter)
	recv.SetDelete(a.deleteMode)
	recv.SetDeleteTiming(a.deleteTiming)
	recv.SetDelayUpdates(a.delayUpdates)
	if a.compress {
		if a.compressZstd {
			recv.SetCompressCodec("zstd")
		} else {
			recv.SetCompressCodec("zlib")
		}
		recv.SetCompressLevel(6)
	}

	debugf("[DSRV] push: receiving files into %s\n", root)
	return recv.PullFromRemote()
}

// writeDaemonErrorExit 回一个空 MSG_ERROR_EXIT 帧（tag=93, len=0）。
// C 端 io.c:1666-1700 规定：收到 MSG_ERROR_EXIT 的一方要回一个空（或带
// exit code）的同类帧，然后自身 exit_cleanup；不回会让对端阻塞在退出流程。
func writeDaemonErrorExit(w io.Writer) {
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32((MPLEX_BASE+MSG_ERROR_EXIT)<<24))
	if _, err := w.Write(hdr[:]); err != nil {
		debugf("[DSRV] write MSG_ERROR_EXIT: %v\n", err)
		return
	}
	if f, ok := w.(interface{ Flush() error }); ok {
		if err := f.Flush(); err != nil {
			debugf("[DSRV] flush MSG_ERROR_EXIT: %v\n", err)
			return
		}
	}
	debugf("[DSRV] replied empty MSG_ERROR_EXIT\n")
}

// readDaemonFilterRules 读 client 发来的 filter 规则流（mux'd）：
// write_int(len) + rule bytes，write_int(0) 终止（exclude.c:1672）。
// 当前只消费不上线（Go daemon 不支持客户端过滤规则）。
func readDaemonFilterRules(r *MultiplexedReader) error {
	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			return err
		}
		n := binary.LittleEndian.Uint32(lenBuf[:])
		if n == 0 {
			return nil
		}
		if _, err := io.CopyN(io.Discard, r, int64(n)); err != nil {
			return err
		}
	}
}
