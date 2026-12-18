package rsync

// rsync daemon 客户端模式（rsync://host:port/module/path）。
//
// 与 SSH 模式的唯一差异在"传输建立"阶段：daemon 走裸 TCP + @RSYNCD 握手
// （clientserver.c:start_inband_exchange / exchange_protocols），握手结束后
// socket 上跑的仍是同一套 multiplexed rsync 协议，因此 p.handshake() 及
// 其后的 file list / NDX / delta 逻辑完全复用。
//
// 协议要点（对拍真实 rsync 3.2.7 / 3.4.3，见 clientserver.c:exchange_protocols）：
//   - 双方各发一行 greeting："@RSYNCD: <proto>.<sub> <digest列表>"；
//     proto>=30 的对端若 greeting 缺 .<sub> 会直接拒绝
//     （@ERROR: your client omitted the subprotocol value）
//   - 客户端发 module 名 + "\n"
//   - 服务端回 "@RSYNCD: OK\n"（或 "@RSYNCD: AUTHREQD <challenge>\n" 要认证）
//   - 客户端发 server 参数：proto>=30 用 NUL 分隔，否则换行分隔；
//     参数序列为 --server / -e.Cv(proto>=30) / 选项 / "." / module/path / 空结束
//   - 之后即 multiplexed 协议流（见 io.c:io_start_multiplex_in）

import (
	"bufio"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DaemonDefaultPort = 873
	// 本地协议版本常量由 cmd/rsync/main.go 的 protocolVersion 提供；
	// 这里只作为 daemon greeting 的上限，最终版本在 greeting 阶段与对端取 min。
	daemonGreetingVersion = 32
)

// DaemonTarget 是解析后的 rsync daemon 目标。
type DaemonTarget struct {
	Host     string
	Port     int    // 0 表示默认 873
	User     string // 认证用户（可空）
	Module   string
	Path     string // module 内的子路径（可空）
	Password string // 认证口令（RSYNC_PASSWORD 或 --password-file）
}

// ParseDaemonTarget 识别两种 daemon URL 写法：
//
//	rsync://[user@]host[:port]/module[/path]
//	[user@]host::module[/path]
//
// 非 daemon 写法返回 (nil, false)。
func ParseDaemonTarget(s string) (*DaemonTarget, bool) {
	if strings.HasPrefix(s, "rsync://") {
		rest := strings.TrimPrefix(s, "rsync://")
		// 拆出 user@host:port
		at := strings.Index(rest, "@")
		user := ""
		if at >= 0 {
			user = rest[:at]
			rest = rest[at+1:]
		}
		// host[:port]/module/path
		slash := strings.IndexByte(rest, '/')
		authority, tail := rest, ""
		if slash >= 0 {
			authority, tail = rest[:slash], rest[slash+1:]
		}
		host, port := splitHostPort(authority)
		parts := strings.SplitN(tail, "/", 2)
		module := parts[0]
		subPath := ""
		if len(parts) == 2 {
			subPath = parts[1]
		}
		if module == "" {
			return nil, false
		}
		return &DaemonTarget{Host: host, Port: port, User: user, Module: module, Path: subPath}, true
	}

	// host::module[/path]
	if idx := daemonDoubleColon(s); idx >= 0 {
		authority := s[:idx]
		tail := s[idx+2:]
		at := strings.Index(authority, "@")
		user := ""
		if at >= 0 {
			user = authority[:at]
			authority = authority[at+1:]
		}
		host, port := splitHostPort(authority)
		parts := strings.SplitN(tail, "/", 2)
		module := parts[0]
		subPath := ""
		if len(parts) == 2 {
			subPath = parts[1]
		}
		if module == "" {
			return nil, false
		}
		return &DaemonTarget{Host: host, Port: port, User: user, Module: module, Path: subPath}, true
	}
	return nil, false
}

// daemonDoubleColon 找 host::module 的分隔符 "::"。
// 若 host 是 IPv6 字面量 [::1]，其中的 "::" 不能当分隔符——跳过整个 [...] 再找。
func daemonDoubleColon(s string) int {
	from := 0
	if at := strings.IndexByte(s, '@'); at >= 0 {
		from = at + 1 // 越过 user@ 再找 IPv6 字面量
	}
	if from < len(s) && s[from] == '[' {
		if end := strings.IndexByte(s[from:], ']'); end >= 0 {
			from += end + 1
		}
	}
	idx := strings.Index(s[from:], "::")
	if idx < 0 {
		return -1
	}
	return from + idx
}

// splitHostPort 拆 host[:port]，兼容 IPv6 [::1]:port。
func splitHostPort(authority string) (string, int) {
	if strings.HasPrefix(authority, "[") {
		if end := strings.IndexByte(authority, ']'); end >= 0 {
			host := authority[1:end]
			port := 0
			if end+1 < len(authority) && authority[end+1] == ':' {
				if p, err := strconv.Atoi(authority[end+2:]); err == nil {
					port = p
				}
			}
			return host, port
		}
	}
	if idx := strings.LastIndexByte(authority, ':'); idx >= 0 {
		host := authority[:idx]
		if p, err := strconv.Atoi(authority[idx+1:]); err == nil {
			return host, p
		}
	}
	return authority, 0
}

// daemonRemotePath 返回传给 server 参数的 "module/path" 形式。
func (t *DaemonTarget) daemonRemotePath() string {
	if t.Path == "" {
		return t.Module + "/"
	}
	if strings.HasSuffix(t.Module, "/") {
		return t.Module + t.Path
	}
	return t.Module + "/" + t.Path
}

// Dial Daemon 建立 TCP 连接并完成 @RSYNCD 握手 + 参数传输，
// 之后调用 p.handshake() 进入标准 rsync 协议。
func (p *Protocol) ConnectDaemon(t *DaemonTarget, sender bool) error {
	if t == nil {
		return fmt.Errorf("nil daemon target")
	}
	port := t.Port
	if port == 0 {
		port = DaemonDefaultPort
	}
	addr := net.JoinHostPort(t.Host, strconv.Itoa(port))
	debugf("[DAEMON] dialing %s (module=%s path=%s sender=%v)\n",
		addr, t.Module, t.Path, sender)

	conn, err := net.DialTimeout("tcp", addr, 15*time.Second)
	if err != nil {
		return fmt.Errorf("daemon dial %s: %w", addr, err)
	}
	p.daemonConn = conn
	p.exitCode = 0 // daemon 模式无 SSH exit-status；以协议状态为准

	// --timeout：给整条 TCP 连接套上 I/O 空闲超时（对齐 C 端把 io_timeout
	// 作为全局量，从握手阶段就生效）。握手用裸行读写（multiplex 尚未开始），
	// 用 bufio.Reader/Writer 缓存；包装层对上层透明。
	// 注意 p.daemonConn 仍保存原始 conn，CloseWrite 的半关闭需要真实 *net.TCPConn。
	var rw io.ReadWriter = conn
	if p.timeoutOpt > 0 {
		rw = newIdleConn(conn, p.timeoutOpt)
	}
	// --stop-at/--stop-after：包装读流，在读循环检查截止时间（对齐 C 端
	// io.c:943 的 perform_io 检查）。纯 client 侧，不转发 server。
	rwReader := newStopDeadlineReader(rw, p.stopTime)
	br := bufio.NewReader(rwReader)
	bw := bufio.NewWriter(rw)

	// 1. greeting：客户端先写自己的版本（带子协议号 + daemon auth digest 列表，
	//    对齐 compat.c:output_daemon_greeting），再读服务端版本。
	//    digest 列表只声明我们支持的 md5/md4；服务端据此协商 AUTHREQD 摘要。
	fmt.Fprintf(bw, "@RSYNCD: %d.0 md5 md4\n", daemonGreetingVersion)
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("daemon greeting: %w", err)
	}
	line, err := readDaemonLine(br)
	if err != nil {
		return fmt.Errorf("read daemon greeting: %w", err)
	}
	remoteVer, _, ok := parseDaemonGreeting(line)
	if !ok {
		return fmt.Errorf("unexpected daemon greeting: %q", line)
	}
	debugf("[DAEMON] remote greeting %q (version=%d)\n", line, remoteVer)

	// daemon 协商版本取双方最小值；@RSYNCD 阶段已定案，后续不再交换版本 int
	//（compat.c:setup_protocol 仅在 remote_protocol==0 时做 int 交换）。
	proto := daemonGreetingVersion
	if remoteVer > 0 && remoteVer < proto {
		proto = remoteVer
	}
	p.proto = proto

	// 2. 发 module 名。
	fmt.Fprintf(bw, "%s\n", t.Module)
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("daemon module: %w", err)
	}

	// 3. 读服务端响应：OK / AUTHREQD / @ERROR / MOTD。
	for {
		line, err = readDaemonLine(br)
		if err != nil {
			return fmt.Errorf("read daemon auth line: %w", err)
		}
		switch {
		case line == "@RSYNCD: OK":
			goto ok
		case strings.HasPrefix(line, "@RSYNCD: AUTHREQD "):
			challenge := strings.TrimSpace(strings.TrimPrefix(line, "@RSYNCD: AUTHREQD "))
			if err := daemonAuth(bw, t, challenge); err != nil {
				return err
			}
			continue
		case strings.HasPrefix(line, "@ERROR"):
			return fmt.Errorf("daemon: %s", line)
		case line == "@RSYNCD: EXIT":
			return fmt.Errorf("daemon EXIT during handshake")
		default:
			// MOTD / module 列表行，打印后继续。
			fmt.Fprintf(os.Stderr, "[rsync-daemon] %s\n", line)
		}
	}
ok:

	// 4. 发 server 参数（--server ... . module/path），proto>=30 用 NUL 分隔。
	args := p.daemonServerArgs(t, sender, proto)
	if proto >= 30 {
		for _, a := range args {
			if _, err := bw.WriteString(a); err != nil {
				return fmt.Errorf("daemon args: %w", err)
			}
			bw.WriteByte(0)
		}
		bw.WriteByte(0) // 结束标记
	} else {
		for _, a := range args {
			fmt.Fprintf(bw, "%s\n", a)
		}
		fmt.Fprint(bw, "\n") // 空行结束
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("flush daemon args: %w", err)
	}
	debugf("[DAEMON] sent %d args (proto=%d nul=%v): %q\n", len(args), proto, proto >= 30, args)

	// 5. 之后 socket 进入 multiplexed 协议流：版本已在 greeting 定案，
	//    直接从 compat_flags / negotiated strings / checksum_seed 接续。
	p.reader = br
	p.writer = bw
	return p.handshakeAfterProto()
}

// readDaemonLine 读一行并去掉 \r\n。
func readDaemonLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// parseDaemonGreeting 解析 "@RSYNCD: 31.0" / "@RSYNCD: 29" 形式，
// 返回主版本号、子版本号与是否合法。
func parseDaemonGreeting(line string) (int, int, bool) {
	if !strings.HasPrefix(line, "@RSYNCD: ") {
		return 0, 0, false
	}
	ver := strings.TrimSpace(strings.TrimPrefix(line, "@RSYNCD: "))
	// 可能带 digest 列表："31.0 md5 md4 sha1"，只取第一段。
	ver = strings.Fields(ver)[0]
	parts := strings.SplitN(ver, ".", 2)
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	sub := 0
	if len(parts) == 2 {
		sub, _ = strconv.Atoi(parts[1])
	}
	return major, sub, true
}

// daemonServerArgs 生成 daemon 模式的 server 参数序列（对齐 options.c:server_options）。
// proto>=30 时用 "-e.Cv" 声明能力、参数以 NUL 分隔；否则省略 -e 且换行分隔。
// 每个短选项单独成项（与真实 rsync 抓包一致），长参数原样带值。
func (p *Protocol) daemonServerArgs(t *DaemonTarget, sender bool, proto int) []string {
	args := []string{"--server"}
	if !sender {
		args = append(args, "--sender")
	}
	if proto >= 30 {
		args = append(args, "-e.Cv")
	}

	// 公共短选项（-a 已在 coordinator 展开为逐项，这里按协议字段拼）。
	if p.preserveUID {
		args = append(args, "-o")
	}
	if p.preserveGID {
		args = append(args, "-g")
	}
	if p.preservePerms {
		args = append(args, "-p")
	}
	// -L/--copy-links：symlink dereference 成目标。
	// push（本地 sender）：远端 receiver 需 -L；pull（远端 sender）：
	// --sender 进程需 -L。两种情形都要转发，且 -L 与 -l 互斥。
	// -L 时所有链接都被 deref，不再需要 -l；否则只要 preserveLinks（-l/-a）
	// 就必须让对端知道 flist 携带 symlink_name 字段。push 传给远端 receiver、
	// pull 传给远端 sender，两个方向都不能少，否则链接条目会与后续条目错位。
	if p.copyLinksOpt {
		args = append(args, "-L")
	} else if p.preserveLinks {
		args = append(args, "-l")
	}
	// -K（receiver 侧）在 push 时转发给远端 receiver；-k（sender 侧）在
	// pull 时转发给远端 sender。对齐 options.c:2641/2657 的 am_sender 分支。
	if sender && p.keepDirLinksOpt {
		args = append(args, "-K")
	}
	if !sender && p.copyDirLinksOpt {
		args = append(args, "-k")
	}
	// --copy-unsafe-links / --safe-links 为长参数，双向无条件转发。
	if p.copyUnsafeLinksOpt {
		args = append(args, "--copy-unsafe-links")
	}
	if p.safeLinksOpt {
		args = append(args, "--safe-links")
	}
	// 增量备份基准（receiver 侧）：push 时远端是 receiver，需要转发。
	if sender {
		for _, e := range p.destBasisOpt.Entries {
			switch e.Kind {
			case DestBasisLink:
				args = append(args, "--link-dest="+e.Dir)
			case DestBasisCopy:
				args = append(args, "--copy-dest="+e.Dir)
			case DestBasisCompare:
				args = append(args, "--compare-dest="+e.Dir)
			}
		}
	}
	// --max-size / --min-size：双向 server option（options.c:2831-2834）。
	if p.sizeFilterOpt.Max >= 0 {
		args = append(args, fmt.Sprintf("--max-size=%d", p.sizeFilterOpt.Max))
	}
	if p.sizeFilterOpt.Min >= 0 {
		args = append(args, fmt.Sprintf("--min-size=%d", p.sizeFilterOpt.Min))
	}
	// --modify-window（mtime 容差）。push 时远端是 receiver/generator。
	if p.modifyWindowOpt != 0 {
		if p.modifyWindowOpt < 0 {
			args = append(args, fmt.Sprintf("-@%d", p.modifyWindowOpt))
		} else {
			args = append(args, fmt.Sprintf("--modify-window=%d", p.modifyWindowOpt))
		}
	}
	if p.preserveHardLinks {
		args = append(args, "-H")
	}
	if p.preserveDevs {
		args = append(args, "-D")
	}
	if p.preserveXattrs {
		args = append(args, "-X")
	}
	if p.preserveAcls {
		args = append(args, "-A")
	}
	args = append(args, "-r", "-t")
	if p.compress {
		args = append(args, "-z")
	}

	// 长参数（显式算法选择 / bwlimit / mode / delete / backup）。
	if p.checksumChoiceOpt != "" {
		args = append(args, "--checksum-choice="+p.checksumChoiceOpt)
	}
	if p.compressChoiceOpt != "" {
		args = append(args, "--compress-choice="+p.compressChoiceOpt)
	}
	if sender {
		// 对齐 options.c:2835-2843：指定 timing 时只发 timing 参数（隐含 delete），
		// 否则由 --delete 单独启用。
		if p.deleteMode && p.deleteTimingOpt == DeleteTimingDefault {
			args = append(args, "--delete")
		}
		switch p.deleteTimingOpt {
		case DeleteTimingBefore:
			args = append(args, "--delete-before")
		case DeleteTimingDuring:
			args = append(args, "--delete-during")
		case DeleteTimingDelay:
			args = append(args, "--delete-delay")
		case DeleteTimingAfter:
			args = append(args, "--delete-after")
		}
		// --delay-updates（options.c:2890，sender 转发）。
		if p.delayUpdatesOpt {
			args = append(args, "--delay-updates")
		}
	}
	if p.backup {
		args = append(args, "--backup")
		if p.backupDir != "" {
			args = append(args, "--backup-dir="+p.backupDir)
		}
		if p.suffix != "" {
			args = append(args, "--suffix="+p.suffix)
		}
	}
	if p.bwlimitOpt != "" && p.bwlimitOpt != "0" {
		args = append(args, "--bwlimit="+p.bwlimitOpt)
	}
	// --timeout（options.c:2792）：让 daemon 侧也启用同一空闲超时。
	if p.timeoutOpt > 0 {
		args = append(args, fmt.Sprintf("--timeout=%d", p.timeoutOpt))
	}
	if p.appendModeOpt > 1 {
		args = append(args, "--append-verify")
	} else if p.appendModeOpt > 0 {
		args = append(args, "--append")
	} else if p.inplaceOpt {
		args = append(args, "--inplace")
	}
	// --sparse：对齐 server_options（options.c:3318）转发，让 daemon 侧
	// receiver 落盘时稀疏写（push）；pull 时 daemon 是 sender 无副作用。
	if p.sparseOpt {
		args = append(args, "--sparse")
	}

	// 参数序列：... . <module/path>
	args = append(args, ".", t.daemonRemotePath())
	return args
}

// daemonAuth 处理 AUTHREQD：response = base64(md5(password || challenge))，
// 对应 authenticate.c:generate_hash（md5 为 proto>=31 的默认 daemon auth digest）。
func daemonAuth(w *bufio.Writer, t *DaemonTarget, challenge string) error {
	if t.Password == "" {
		// 与 C 端一致：无口令时用空串参与 hash（服务端多半会拒绝）。
		t.Password = os.Getenv("RSYNC_PASSWORD")
	}
	user := t.User
	if user == "" {
		user = "nobody"
	}
	h := md5.New()
	io.WriteString(h, t.Password)
	io.WriteString(h, challenge)
	// 对齐 authenticate.c:base64_encode(..., pad=0)：不带 '=' padding。
	response := base64.RawStdEncoding.EncodeToString(h.Sum(nil))
	fmt.Fprintf(w, "%s %s\n", user, response)
	if err := w.Flush(); err != nil {
		return fmt.Errorf("daemon auth: %w", err)
	}
	debugf("[DAEMON] sent auth response for user=%s\n", user)
	return nil
}

// CloseWrite 半关闭写方向，通知 daemon server 数据发完。
func (p *Protocol) CloseWriteDaemon() error {
	if p.daemonConn == nil {
		return nil
	}
	// TCP 只能关闭整个连接；用 CloseWrite 半关闭（net.TCPConn）。
	if tc, ok := p.daemonConn.(*net.TCPConn); ok {
		return tc.CloseWrite()
	}
	return p.daemonConn.Close()
}

func (p *Protocol) isDaemon() bool { return p.daemonConn != nil }
