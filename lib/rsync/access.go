package rsync

// rsync daemon 模块级 hosts allow / hosts deny 规则引擎。
//
// 对齐 upstream access.c（含 cc4eed0 的 unix: 规则与 adfb1e8f 的
// UNIX_ACCESS_MODULE / UNIX_ACCESS_PROXY 三态）：
//
//   - access_match：token 以 " ,\t" 分词，整个列表先 strlower，再用
//     iwildmatch 比较主机名——因此本实现把列表与主机名都转小写后调用
//     filter.WildMatch（该函数本身大小写敏感，等价于 C 的 wildmatch）。
//   - unix: 只在"命名 Unix 传输直连"时匹配；代理转发的客户端与 TCP
//     都不匹配（upstream 在读到 PROXY 头后把 named_unix 强制置 False）。
//   - match_address：字面 IP / CIDR 位数 / 点分掩码，家族必须一致；
//     /0 直接匹配同家族所有地址（C 的 bits == 0 分支）。
//   - match_hostname：反向名做 wildmatch；正向解析失败时 deny 列表
//     fail-closed（CVE-2026-43617 后续修复），allow 列表仍视为不匹配。
//   - allow 命中即放行；allow 未命中且没有 deny 则拒绝；deny 命中
//     即拒绝；两者都不命中则放行。
//
// 反向主机名来自 clientname.c:client_name()：getnameinfo 得到名字后必须
// 前向解析回同一 IP，否则退回 UNKNOWN；反向解析被关闭时用 UNDETERMINED。

import (
	"bytes"
	"net"
	"strconv"
	"strings"

	"github.com/extrame/rsync/lib/filter"
)

// undeterminedHostname 在 proxyproto.go 定义（关闭 lookup 时的占位名，
// 小写以配合大小写敏感的 WildMatch）；unknownHostname 对应 clientname.c
// 的 default_name：反向解析失败或未通过前向确认。
const unknownHostname = "UNKNOWN"

// netLookupHost 是正向解析入口，抽成变量以便测试注入可控结果（fail-closed
// 用例不能依赖真实 DNS）。生产路径即 net.LookupHost。
var netLookupHost = net.LookupHost

// hostACLConfig 是 hosts allow / hosts deny 与两个 lookup 开关的原始配置。
// 模块级未显式设置的项从全局继承（rsyncd.conf 的全局区即模块默认值）。
type hostACLConfig struct {
	allow, deny                  string
	allowSet, denySet            bool
	reverseLookup, forwardLookup bool
	reverseSet, forwardSet       bool
}

func defaultHostACLConfig() hostACLConfig {
	return hostACLConfig{reverseLookup: true, forwardLookup: true}
}

// inherit 用 parent（全局值）填补本模块未显式设置的项。parent 自身应当
// 已经是以 defaultHostACLConfig() 为起点解析出的完整值。
func (c hostACLConfig) inherit(parent hostACLConfig) hostACLConfig {
	if !c.allowSet {
		c.allow = parent.allow
	}
	if !c.denySet {
		c.deny = parent.deny
	}
	if !c.reverseSet {
		c.reverseLookup = parent.reverseLookup
	}
	if !c.forwardSet {
		c.forwardLookup = parent.forwardLookup
	}
	return c
}

// AccessIdentity 描述一次 daemon 会话对端的传输与地址身份。
type AccessIdentity struct {
	Addr      string // 数字 IP；命名 Unix 直连为 "unix:"
	NamedUnix bool   // 直连即命名 Unix socket（未经过 PROXY 头）
}

// resolveHost 允许测试注入反向解析；nil 时用 lookupClientName。
type resolveHost func(addr string) string

// checkAccess 判断本次会话能否访问模块，返回 (allowed, host)。
// host 用于拒绝诊断；若过程中没有触发反向解析则返回空串，由调用方补占位名。
func (c hostACLConfig) checkAccess(id AccessIdentity, resolve resolveHost) (bool, string) {
	host := ""
	resolved := false
	getHost := func() string {
		if !resolved {
			resolved = true
			if !c.reverseLookup {
				host = undeterminedHostname
			} else if resolve != nil {
				host = resolve(id.Addr)
			} else {
				host = lookupClientName(id.Addr)
			}
		}
		return host
	}

	if c.allow != "" {
		if matched, h := accessMatch(c.allow, id, getHost, false, c.forwardLookup); matched {
			return true, h
		}
		if c.deny == "" {
			return false, getHost()
		}
	}
	if c.deny != "" {
		if matched, h := accessMatch(c.deny, id, getHost, true, c.forwardLookup); matched {
			return false, h
		}
	}
	return true, getHost()
}

// accessMatch 对齐 access.c:access_match。unix: 在模块 ACL 中只在
// 命名 Unix 直连时匹配；其余 token 依次尝试主机名与地址匹配。
func accessMatch(list string, id AccessIdentity, getHost func() string, deny, forward bool) (bool, string) {
	lower := strings.ToLower(list)
	for _, tok := range strings.FieldsFunc(lower, func(r rune) bool {
		return r == ' ' || r == ',' || r == '\t'
	}) {
		if tok == "unix:" {
			if id.NamedUnix {
				return true, ""
			}
			continue
		}
		h, matched := matchHostToken(tok, id.Addr, getHost(), deny, forward)
		if matched {
			return true, h
		}
		if matchAddress(id.Addr, tok) {
			return true, ""
		}
	}
	return false, ""
}

// matchHostToken 对齐 access.c:match_hostname。tok 已由调用方转小写。
// 返回 (可能被前向匹配改写的 host, 是否匹配)。
func matchHostToken(tok, addr, host string, deny, forward bool) (string, bool) {
	if host == "" {
		return host, false
	}
	if strings.HasPrefix(tok, "@") && len(tok) > 1 {
		// @netgroup：Go 无 innetgr 等价接口；C 端查不到时返回 false。
		return host, false
	}

	lowerHost := strings.ToLower(host)
	if filter.WildMatch(tok, lowerHost) {
		return host, true
	}
	if !forward {
		return host, false
	}
	// C：地址 token 与含通配/冒号的 token 不参与正向解析。
	if isAddressToken(tok) || strings.ContainsAny(tok, ":/*?[") {
		return host, false
	}
	resolved, err := netLookupHost(tok)
	if err != nil {
		return host, deny // deny 列表 fail-closed
	}
	family, peerBytes := parseLiteral(addr)
	if family == 0 {
		return host, false
	}
	for _, cand := range resolved {
		f, b := parseLiteral(cand)
		if f == family && len(b) == len(peerBytes) && bytes.Equal(b, peerBytes) {
			// C：反向名未定时用配置里的主机名替代，供诊断与日志使用。
			if host == undeterminedHostname {
				return tok, true
			}
			return host, true
		}
	}
	return host, false
}

// matchAddress 对齐 access.c:match_address，支持字面 IP、/位数与点分掩码。
func matchAddress(addr, tok string) bool {
	if addr == "" || tok == "" {
		return false
	}
	hostPart, maskPart, hasMask := strings.Cut(tok, "/")
	if hostPart == "" {
		return false
	}
	if !isAddressToken(hostPart) && !strings.Contains(hostPart, ":") {
		return false
	}
	peerFamily, peerBytes := parseLiteral(addr)
	tokFamily, tokBytes := parseLiteral(hostPart)
	if peerFamily == 0 || tokFamily == 0 || peerFamily != tokFamily {
		return false
	}

	mask := make([]byte, len(peerBytes))
	if hasMask {
		if mFamily, mBytes := parseLiteral(maskPart); mFamily != 0 {
			if mFamily != peerFamily || len(mBytes) != len(mask) {
				return false
			}
			copy(mask, mBytes)
		} else {
			n, err := strconv.Atoi(maskPart)
			if err != nil || n < 0 || n > len(mask)*8 {
				return false
			}
			if n == 0 {
				return true // C：bits == 0 直接匹配同家族所有地址
			}
			fillMask(mask, n)
		}
	} else {
		// C：无掩码时 bits = 128，make_mask 把整个 mask 置 0xff，
		// 即精确比较；不是全 0 的"通配所有"。
		for i := range mask {
			mask[i] = 0xff
		}
	}
	for i := range peerBytes {
		if (peerBytes[i]^tokBytes[i])&mask[i] != 0 {
			return false
		}
	}
	return true
}

// isAddressToken 对齐 C 的 tok[strspn(tok, ".0123456789")] 判定：
// token 只由数字和点组成即为地址（IPv6 含冒号另行放行）。
func isAddressToken(tok string) bool {
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if (r < '0' || r > '9') && r != '.' {
			return false
		}
	}
	return true
}

// parseLiteral 按字面形式解析 IP：含冒号按 IPv6（16 字节），否则 IPv4
// （4 字节）。这与 C 端 getaddrinfo(AI_NUMERICHOST) 的 ai_family 判定一致，
// 因此 "::ffff:1.2.3.4" 属于 IPv6，不会和纯 IPv4 对端匹配。
func parseLiteral(s string) (int, []byte) {
	ip := net.ParseIP(s)
	if ip == nil {
		return 0, nil
	}
	if strings.Contains(s, ":") {
		return 6, ip.To16()
	}
	return 4, ip.To4()
}

// fillMask 对齐 access.c:make_mask，按位数填充前缀掩码。
func fillMask(mask []byte, bits int) {
	for i := range mask {
		left := bits - i*8
		switch {
		case left >= 8:
			mask[i] = 0xff
		case left <= 0:
			mask[i] = 0
		default:
			mask[i] = byte(0xff << (8 - left))
		}
	}
}

// lookupClientName 对齐 clientname.c:client_name() + check_name()：
// 反向解析后必须能前向解析回同一 IP，否则返回 UNKNOWN。
func lookupClientName(addr string) string {
	if addr == "" || addr == "0.0.0.0" || addr == "unix:" {
		return unknownHostname
	}
	family, peerBytes := parseLiteral(addr)
	if family == 0 {
		return unknownHostname
	}
	names, err := net.LookupAddr(addr)
	if err != nil || len(names) == 0 {
		return unknownHostname
	}
	name := strings.TrimSuffix(names[0], ".")
	forward, err := net.LookupHost(name)
	if err != nil {
		return unknownHostname
	}
	for _, cand := range forward {
		f, b := parseLiteral(cand)
		if f == family && len(b) == len(peerBytes) && bytes.Equal(b, peerBytes) {
			return strings.ToLower(name)
		}
	}
	return unknownHostname
}
