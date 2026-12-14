package rsync

// daemon auth users 规则引擎（对齐 upstream authenticate.c:auth_server）。
//
// auth users 是一串以逗号/空白分隔的授权规则，按顺序匹配，命中第一条即停。
// 规则有两种形态：
//   - 用户名（可含 rsync 通配符）：用 filter.WildMatch(rule, user) 匹配客户端用户名；
//   - @组名（可含通配符）：当用户名是真实系统账号、且属于匹配的组时命中。
//
// 每条规则可带选项后缀 :deny / :ro / :rw（大小写不敏感），覆盖 module 的
// 默认访问级别。命中的组名会作为 check_secret 的查找键（secrets file 里
// 形如 "@group:password" 的条目）。
//
// e72a464（2026-12-11，"match group rules only for exactly username spelling"）
// 修复了组规则匹配的三个安全缺口，本文件忠实移植：
//  1. 用 system.LookupUser(line) 按拼写解析账号；若解析到的规范名与 line
//     拼写不同（如 macOS 大小写折叠、共享 UID 的别名），拒绝登录而不继续
//     fallback 到后续规则——防止别名绕过 @group:deny / @group:ro；
//  2. 对真实账号，若组枚举失败，拒绝登录而不 fallback；
//  3. 未解析的账号视作"无组"，仍可继续匹配后续规则。
// 这三点确保 "joe:deny @guest:deny admin:rw @rsync:ro susan joe sam" 这类
// 配置里，别名无法通过大小写变体跳过 deny/ro 落到后面的宽松规则。

import (
	"fmt"
	"os/user"
	"strings"

	"github.com/extrame/rsync/lib/filter"
)

// AuthRuleAccess 是规则命中的访问级别。
type AuthRuleAccess byte

const (
	authAccessDefault AuthRuleAccess = 0 // 未指定，沿用 module 默认
	authAccessDeny    AuthRuleAccess = 'd'
	authAccessRO      AuthRuleAccess = 'r'
	authAccessRW      AuthRuleAccess = 'w'
)

// AuthRule 是一条 auth users 规则。
type AuthRule struct {
	Pattern string         // ':' 之前的规则体：用户名或 @组名（可含通配符）
	Access  AuthRuleAccess // ':' 之后的选项
}

// parseAuthRules 把 auth users 配置串拆成有序规则列表。
// 分词语义对齐 upstream conf_strtok(util1.c)：若整个值以 ',' 开头，
// 则只按 ',' 切分（允许单个规则名含空格，如 "group with space"），
// 否则按空格和逗号切分。
func parseAuthRules(spec string) []AuthRule {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil
	}
	var toks []string
	if strings.HasPrefix(spec, ",") {
		// commas-only 模式：只按逗号切，逐段 trim 首尾空白。
		for _, part := range strings.Split(spec, ",") {
			if t := strings.TrimSpace(part); t != "" {
				toks = append(toks, t)
			}
		}
	} else {
		toks = strings.FieldsFunc(spec, func(r rune) bool {
			return r == ' ' || r == ',' || r == '\t' || r == '\r' || r == '\n'
		})
	}

	rules := make([]AuthRule, 0, len(toks))
	for _, tok := range toks {
		r := AuthRule{Pattern: tok}
		if idx := strings.IndexByte(tok, ':'); idx >= 0 {
			r.Pattern = tok[:idx]
			opts := tok[idx+1:]
			r.Access = parseAuthAccess(opts)
		}
		if r.Pattern != "" {
			rules = append(rules, r)
		}
	}
	return rules
}

// parseAuthAccess 解析规则选项（对齐 authenticate.c:auth_server 的 opt_ch 逻辑）：
// d/deny → deny；r/ro → read-only；w/rw → read-write；其余 → default。
func parseAuthAccess(opts string) AuthRuleAccess {
	if opts == "" {
		return authAccessDefault
	}
	// C 端用 isUpper() 判断并把大写首字符折叠成小写，等价取小写首字符。
	c := opts[0]
	if c >= 'A' && c <= 'Z' {
		c += 'a' - 'A'
	}
	switch c {
	case 'd':
		return authAccessDeny
	case 'r':
		// ro / RO：第二个字符折叠后为 'o' 才是 read-only；rw 走下面的 'w'。
		if len(opts) >= 2 {
			c2 := opts[1]
			if c2 >= 'A' && c2 <= 'Z' {
				c2 += 'a' - 'A'
			}
			if c2 == 'o' {
				return authAccessRO
			}
			if c2 == 'w' {
				return authAccessRW
			}
		}
		return authAccessDefault
	case 'w':
		return authAccessRW
	default:
		return authAccessDefault
	}
}

// SystemUserLookup 抽象系统账号查询，便于测试注入（避免测试依赖运行机真实账号）。
// 语义对应 authenticate.c 的 getpwnam + getgrouplist：
//   - 返回 (canonical, groups, true, nil) 表示账号存在，canonical 是系统里的规范拼写；
//   - 返回 (_, _, false, nil) 表示账号不存在（对应 getpwnam 返回 NULL）；
//   - 返回 (canonical, _, true, err) 表示账号存在但组枚举失败。
type SystemUserLookup interface {
	Lookup(name string) (canonical string, groups []string, found bool, err error)
}

// osSystemUserLookup 用 Go 标准库 os/user 实现系统账号查询。
type osSystemUserLookup struct{}

func (osSystemUserLookup) Lookup(name string) (string, []string, bool, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return "", nil, false, nil // 账号不存在 → 无组
	}
	canonical := u.Username
	gids, gerr := u.GroupIds()
	if gerr != nil {
		return canonical, nil, true, gerr // 组枚举失败
	}
	groups := make([]string, 0, len(gids))
	for _, gid := range gids {
		g, ge := user.LookupGroupId(gid)
		if ge != nil {
			continue // gid 无对应组名，跳过（对齐 gid_to_group 返回 nil）
		}
		groups = append(groups, g.Name)
	}
	return canonical, groups, true, nil
}

// AuthMatch 是一次 auth users 规则匹配的结论。
type AuthMatch struct {
	Matched   bool           // 是否有规则命中（false = "no matching rule"）
	Access    AuthRuleAccess // 命中规则的访问级别
	Group     string         // 命中的组名（用于 secrets 的 @group 查找），无名则空
	Deny      bool           // 命中 deny 规则
	HardError string         // e72a464 的硬拒绝原因（拼写不符/组枚举失败），非空即拒绝且不 fallback
}

// matchAuthRules 按顺序匹配 auth users 规则。
//
// user 是客户端提供的用户名；rules 是有序规则；lookup 为系统账号查询。
// 组信息惰性解析一次（对齐 auth_uid_groups_cnt 缓存）：第一次遇到 @ 规则时
// 解析，之后所有 @ 规则复用同一份组列表。
func matchAuthRules(user string, rules []AuthRule, lookup SystemUserLookup) AuthMatch {
	groupsLoaded := false
	var groups []string // 惰性解析一次，供所有 @ 规则复用
	groupMatch := -1
	match := AuthMatch{}

	for _, r := range rules {
		if !strings.HasPrefix(r.Pattern, "@") {
			// 用户名规则：wildmatch(tok, line)
			if filter.WildMatch(r.Pattern, user) {
				match.Matched = true
				match.Access = r.Access
				if r.Access == authAccessDeny {
					match.Deny = true
				}
				return match
			}
			continue
		}

		// @group 规则：惰性解析一次系统账号的组。
		groupPat := r.Pattern[1:]
		if !groupsLoaded {
			groupsLoaded = true
			canonical, gs, found, lookupErr := lookup.Lookup(user)
			if lookupErr != nil {
				// e72a464 (2)：真实账号组枚举失败 → 拒绝，不 fallback。
				match.HardError = fmt.Sprintf("group lookup failed for %q", user)
				return match
			}
			if found && canonical != "" && canonical != user {
				// e72a464 (1)：拼写不符（大小写折叠/共享 UID 别名）→ 拒绝，不 fallback。
				match.HardError = fmt.Sprintf("username differs from system account name: %q vs %q", user, canonical)
				return match
			}
			if found {
				groups = gs
			} // 未解析账号 → groups 保持 nil（无组），继续后续规则
		}
		for i, g := range groups {
			if g != "" && filter.WildMatch(groupPat, g) {
				groupMatch = i
				break
			}
		}
		if groupMatch >= 0 {
			match.Matched = true
			match.Access = r.Access
			match.Group = groups[groupMatch]
			if r.Access == authAccessDeny {
				match.Deny = true
			}
			return match
		}
	}
	return match
}
