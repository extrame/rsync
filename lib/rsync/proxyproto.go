package rsync

// PROXY protocol 支持（对齐 upstream clientname.c:read_proxy_protocol_header
// 与 access.c:allow_proxy_protocol_peer / clientserver.c:proxy_peer_allowed）。
//
// rsync daemon 放在 HAProxy / nginx / TLS 代理后面时，真实客户端地址由代理
// 在连接开头写一段 PROXY 头转发过来。这段头是**未经认证的对端输入**，
// 因此启用条件很严格：
//
//  1. 只有 "proxy protocol = true" 时才读头；
//  2. 读头之前先用 "proxy protocol hosts" 校验直连对端是不是受信任的代理；
//  3. 对端身份必须可验证：TCP 按地址匹配；文件系统命名的 Unix 流只认
//     "unix:" 与 "*"；抽象 Unix 流与未命名流一律拒绝（无法证明来源）；
//  4. 头的解析全程有界（v1 行长 ≤107、v2 payload ≤92），v2 长度字段按
//     无符号解释，杜绝负数长度绕过检查（upstream 5da17c57 的修复）。
//
// 与 upstream 的一处刻意差异：不支持的 v2 协议族（如 UDP）和 CMD_LOCAL
// 仍然接受连接，但忽略转发地址，按直连对端处理——与 C 端 return 1 且
// ipaddr_buf 保持不变的行为一致。

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/extrame/rsync/lib/filter"
	"github.com/extrame/rsync/lib/syscompat"
)

const (
	proxyV2SigSize    = 12 // signature 长度，也是 v1 缓冲区的前缀长度
	proxyV2HeaderSize = 16 // signature(12) + ver_cmd(1) + fam(1) + len(2)
	proxyV2BufSize    = 108
	proxyV2MaxPayload = proxyV2BufSize - proxyV2HeaderSize // 92
	proxyV1MaxLine    = proxyV2BufSize - 1                 // 107，含 '\n'

	// daemonHandshakeTimeout 是握手阶段（含 PROXY 头）单阶段的最长时间，
	// 对齐 upstream clientserver.c 的 DAEMON_HANDSHAKE_TIMEOUT。
	daemonHandshakeTimeout = 60

	proxyCmdLocal = 0x00
	proxyCmdProxy = 0x01

	proxyFamTCP4 = 0x11
	proxyFamTCP6 = 0x21

	proxyAddrLenV4 = 12 // src(4)+dst(4)+sport(2)+dport(2)
	proxyAddrLenV6 = 36 // src(16)+dst(16)+sport(2)+dport(2)
)

// proxyV2Sig 是 v2 头的固定 12 字节签名：\r\n\r\n\x00\r\nQUIT\n。
var proxyV2Sig = []byte{0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A}

// readProxyProtocolHeader 读取并校验一段 PROXY 头（v1 或 v2）。
//
// 返回 (forwarded, true) 表示头合法：forwarded 是被转发的客户端数字 IP，
// 空串表示头里没有可用地址（v1 UNKNOWN / v2 LOCAL / 不支持的协议族），
// 调用方应继续按直连对端处理。返回 (_, false) 表示头非法，必须断开连接。
//
// 读取语义对齐 C 端：先读 12 字节，命中 v2 签名走 v2，否则退回 v1 行解析；
// 两个分支都不会读到超过 108 字节。
func readProxyProtocolHeader(r io.Reader) (string, bool) {
	var buf [proxyV2BufSize]byte

	if _, err := io.ReadFull(r, buf[:proxyV2SigSize]); err != nil {
		return "", false
	}

	if bytes.Equal(buf[:proxyV2SigSize], proxyV2Sig) {
		return readProxyV2(r, &buf)
	}

	if !bytes.Equal(buf[:5], []byte("PROXY")) {
		return "", false
	}
	return readProxyV1(r, &buf)
}

// readProxyV2 解析 v2 二进制头。buf 前 12 字节已读入。
func readProxyV2(r io.Reader, buf *[proxyV2BufSize]byte) (string, bool) {
	if _, err := io.ReadFull(r, buf[proxyV2SigSize:proxyV2HeaderSize]); err != nil {
		return "", false
	}
	verCmd := buf[12]
	fam := buf[13]
	// len 字段是 16 位**无符号**大端：upstream 曾把它声明成 signed char，
	// 0x8000 之类会变成负数并绕过上界检查，这里直接按无符号读取（5da17c57）。
	size := int(binary.BigEndian.Uint16(buf[14:16]))

	if verCmd>>4 != 2 {
		return "", false
	}
	if size > proxyV2MaxPayload {
		return "", false
	}
	if _, err := io.ReadFull(r, buf[proxyV2HeaderSize:proxyV2HeaderSize+size]); err != nil {
		return "", false
	}

	switch verCmd & 0x0F {
	case proxyCmdProxy:
		switch fam {
		case proxyFamTCP4:
			if size != proxyAddrLenV4 {
				return "", false
			}
			ip := net.IP(buf[proxyV2HeaderSize : proxyV2HeaderSize+4]).String()
			if !validProxyIP(ip) {
				return "", false
			}
			return ip, true
		case proxyFamTCP6:
			if size != proxyAddrLenV6 {
				return "", false
			}
			ip := net.IP(buf[proxyV2HeaderSize : proxyV2HeaderSize+16]).String()
			if !validProxyIP(ip) {
				return "", false
			}
			return ip, true
		default:
			// 不支持的协议族（UDP/Unix 等）：忽略转发数据，按直连处理。
			return "", true
		}
	case proxyCmdLocal:
		// 代理自身的健康检查连接：没有客户端身份，按直连处理。
		return "", true
	default:
		return "", false
	}
}

// readProxyV1 解析 v1 文本头（"PROXY TCP4 <src> <dst> <sport> <dport>\r\n"）。
// buf 前 12 字节已读入，缺失部分按字节续读，行长上限 107（含 '\n'）。
func readProxyV1(r io.Reader, buf *[proxyV2BufSize]byte) (string, bool) {
	n := proxyV2SigSize
	if bytes.IndexByte(buf[:n], '\n') < 0 {
		for {
			if _, err := io.ReadFull(r, buf[n:n+1]); err != nil {
				return "", false
			}
			n++
			if buf[n-1] == '\n' {
				break
			}
			if n >= proxyV1MaxLine {
				return "", false
			}
		}
	}

	// C 端在 strchr 语义下按 NUL 截断，这里同样处理（对端可能塞入 NUL）。
	line := buf[:n]
	if i := bytes.IndexByte(line, 0); i >= 0 {
		line = line[:i]
	}
	// 行必须以 "\r\n" 结束且后面没有任何字节。C 端用 strchr 找**第一个**
	// '\r'，再要求 endc[1]=='\n' 且 endc[2]=='\0'，这里等价地要求第一个
	// '\r' 正好落在行尾。
	if i := bytes.IndexByte(line, '\r'); i < 0 || i != len(line)-2 || line[i+1] != '\n' {
		return "", false
	}
	body := string(line[:len(line)-2])

	// "PROXY" + 一个空白 + 协议族
	if len(body) < 6 || !isProxySpace(body[5]) {
		return "", false
	}
	rest := body[6:]
	switch {
	case strings.HasPrefix(rest, "TCP4"):
		rest = rest[4:]
	case strings.HasPrefix(rest, "TCP6"):
		rest = rest[4:]
	case strings.HasPrefix(rest, "UNKNOWN"):
		return "", true
	default:
		return "", false
	}
	if rest == "" || !isProxySpace(rest[0]) {
		return "", false
	}
	rest = rest[1:]

	parts := strings.Split(rest, " ")
	if len(parts) != 4 {
		return "", false
	}
	if !validProxyIP(parts[0]) || !validProxyIP(parts[1]) {
		return "", false
	}
	sport, err := strconv.Atoi(parts[2])
	if err != nil || sport == 0 {
		return "", false
	}
	dport, err := strconv.Atoi(parts[3])
	if err != nil || dport == 0 {
		return "", false
	}
	return parts[0], true
}

func isProxySpace(b byte) bool { return b == ' ' || b == '\t' }

// validProxyIP 校验一个**纯地址**字面量（不含端口/掩码/scope）。
// 对齐 upstream clientname.c:valid_ipaddr(s, allow_scope=False)：
//   - 带 ':' 走 IPv6 分支，scope（'%'）不允许；
//   - 否则走 IPv4 分支：四段十进制、每段 1-3 位、0-255，末尾不能有多余字符。
func validProxyIP(s string) bool {
	if s == "" || strings.ContainsAny(s, "%/") {
		return false
	}
	if strings.ContainsRune(s, ':') {
		if net.ParseIP(s) == nil {
			return false
		}
		return true
	}
	groups := strings.Split(s, ".")
	if len(groups) != 4 {
		return false
	}
	for _, g := range groups {
		if len(g) == 0 || len(g) > 3 {
			return false
		}
		for i := 0; i < len(g); i++ {
			if g[i] < '0' || g[i] > '9' {
				return false
			}
		}
		if v, err := strconv.Atoi(g); err != nil || v > 255 {
			return false
		}
	}
	return true
}

// undeterminedHostname 对应 upstream 的 undetermined_hostname 常量。
// proxy protocol 信任检查关闭了正向 DNS（allow_forward_dns = 0），
// 所以主机名令牌只可能匹配到这个占位名——这是 C 端的既有语义。
const undeterminedHostname = "undetermined"

// proxyPeerAllowed 判断直连对端是否有资格提供 PROXY 头。
//
// 对齐 access.c:allow_proxy_protocol_peer + access_match(unix_access=PROXY)：
//   - 列表为空 → 一律不信任（fail-closed）；
//   - 令牌 "unix:" 只匹配文件系统命名的 Unix 对端；
//   - Unix 对端只认字面 "*"，其余令牌一概不匹配（没有 IP 可比）；
//   - TCP 对端按 "主机名令牌（占位名）/ 地址 / CIDR / 掩码" 匹配。
func proxyPeerAllowed(list string, peer syscompat.SocketPeer) bool {
	if list == "" {
		return false
	}
	unixPath := peer.Kind == syscompat.PeerKindUnixPath

	for _, tok := range strings.FieldsFunc(strings.ToLower(list), func(r rune) bool {
		return r == ' ' || r == ',' || r == '\t'
	}) {
		switch {
		case tok == "unix:":
			if unixPath {
				return true
			}
		case unixPath:
			if tok == "*" {
				return true
			}
		default:
			if filter.WildMatch(tok, undeterminedHostname) || matchProxyAddress(peer.Addr, tok) {
				return true
			}
		}
	}
	return false
}

// matchProxyAddress 按 "地址[/位数|/掩码]" 形式匹配对端地址。
// 对齐 upstream access.c:match_address：
//   - 令牌不像地址（含非数字字符又没有 ':'）时静默不匹配，交给主机名分支；
//   - 双方地址族必须一致；
//   - 无掩码 → 全位匹配；掩码可写位数（0 表示匹配全部）或点分/IPv6 掩码。
func matchProxyAddress(addr, tok string) bool {
	if addr == "" {
		return false
	}
	hostPart := tok
	maskPart := ""
	hasMask := false
	if i := strings.IndexByte(tok, '/'); i >= 0 {
		hostPart, maskPart, hasMask = tok[:i], tok[i+1:], true
	}

	if strings.IndexFunc(hostPart, func(r rune) bool {
		return r != '.' && (r < '0' || r > '9')
	}) >= 0 && !strings.ContainsRune(hostPart, ':') {
		// 看起来是主机名而不是地址。
		return false
	}

	peerIP := net.ParseIP(addr)
	tokIP := net.ParseIP(hostPart)
	if peerIP == nil || tokIP == nil {
		return false
	}

	// 地址族按**文本形态**判定（有 ':' 即 IPv6），与 C 端用 getaddrinfo
	// 取 ai_family 再比较的效果一致：点分地址写成 "::ffff:1.2.3.4" 属 IPv6 族，
	// 不会与 IPv4 对端匹配。
	peerV6 := strings.ContainsRune(addr, ':')
	tokV6 := strings.ContainsRune(hostPart, ':')
	if peerV6 != tokV6 {
		return false
	}

	var peerBytes, tokBytes []byte
	addrBits := 128
	if peerV6 {
		peerBytes, tokBytes = peerIP.To16(), tokIP.To16()
	} else {
		peerBytes, tokBytes = peerIP.To4(), tokIP.To4()
		addrBits = 32
	}
	if peerBytes == nil || tokBytes == nil {
		return false
	}

	if !hasMask {
		return bytes.Equal(peerBytes, tokBytes)
	}

	var mask net.IPMask
	if strings.ContainsAny(maskPart, ".:") {
		m := net.ParseIP(maskPart)
		if m == nil || strings.ContainsRune(maskPart, ':') != peerV6 {
			return false // 掩码与地址族不一致（C 端 inet_pton 失败后按位数解析也失败）
		}
		if peerV6 {
			mask = net.IPMask(m.To16())
		} else {
			mask = net.IPMask(m.To4())
		}
		if mask == nil {
			return false
		}
	} else {
		bits, err := strconv.Atoi(maskPart)
		if err != nil {
			return false // 掩码格式错误
		}
		if bits == 0 {
			return true // upstream：0 位掩码匹配所有地址
		}
		if bits < 0 || bits > addrBits {
			return false
		}
		mask = net.CIDRMask(bits, addrBits)
	}

	return bytes.Equal(net.IP(peerBytes).Mask(mask), net.IP(tokBytes).Mask(mask))
}

// ProxyProtocolWarning 返回 proxy protocol 配置的启动告警（无告警返回空串）。
// upstream 在启动时对 "proxy protocol = true" 但未配 hosts 的情况告警：
// 此时所有连接都会被当成本受信任代理而拒绝（fail-closed）。
func (cfg *DaemonServerConfig) ProxyProtocolWarning() string {
	if cfg.ProxyProtocol && cfg.ProxyProtocolHosts == "" {
		return `"proxy protocol = true" but "proxy protocol hosts" is unset: ` +
			`all connections will be rejected as untrusted proxy peers.  ` +
			`Set "proxy protocol hosts" to your trusted proxy's address.`
	}
	return ""
}
