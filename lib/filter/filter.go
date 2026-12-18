// Package filter implements the rsync filter-rule engine, aligned with
// upstream exclude.c (rsync 3.x).
//
// Supported rule prefixes (full syntax):
//
//   - exclude          (both sides)          exclude   (long form)
//   - include          (both sides)          include   (long form)
//     H  hide             (sender side only)    hide      (long form)
//     S  show             (sender side only)    show      (long form)
//     P  protect          (receiver side only)  protect   (long form)
//     R  risk             (receiver side only)  risk      (long form)
//     !  clear the rule list                    clear     (long form)
//
// Per-rule modifiers:
//
//	/  match on absolute path (anchored at the transfer root)
//	!  negate the rule (fires when the pattern does NOT match)
//	r  receiver side
//	s  sender side
//	p  perishable
//	C  CVS-ignore expansion (word-split default CVS ignore list)
//
// Merge files (". "/": " / "--filter=merge/dir-merge") load their rules from
// a file; dir-merge (':') re-reads the named file in every visited directory
// with child rules taking precedence and optional inheritance control ('n'),
// self-exclusion ('e') and word splitting ('w'). See merge.go.
//
// Matching semantics follow exclude.c:rule_matches and lib/wildmatch.c:
//   - a pattern without '/' and without "**" matches the basename only;
//   - a pattern with '/' matches the path (last slash_cnt+1 elements for a
//     plain infix pattern, every-suffix for "**" patterns, from the start
//     for anchored patterns);
//   - a trailing '/' restricts the rule to directories;
//   - "*" never crosses '/', "**" does, trailing "***" also matches the
//     directory itself;
//   - the first matching rule wins.
package filter

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Side applicability flags (FILTRULE_SENDER_SIDE / FILTRULE_RECEIVER_SIDE).
const (
	// SideSender: rule applies when building the sender file list.
	SideSender = 1 << iota
	// SideReceiver: rule applies when protecting files from deletion.
	SideReceiver
)

// Rule is one parsed filter rule (exclude.c:filter_rule).
type Rule struct {
	Include      bool // '+' (or 'S'/'R') — include instead of exclude
	Directory    bool // pattern ended with '/'
	SenderSide   bool // 'H'/'S' or 's' modifier
	ReceiverSide bool // 'P'/'R' or 'r' modifier
	Negate       bool // '!' modifier
	AbsPath      bool // '/' modifier
	Perishable   bool // 'p' modifier
	CVSIgnore    bool // 'C' modifier (word-split default list)
	ClearList    bool // '!' rule

	Wild        bool // pattern has '*'/'['/'?'
	Wild2       bool // pattern has '**'
	Wild2Prefix bool // pattern starts with "**"
	Wild3Suffix bool // pattern ends with "***"

	SlashCnt int    // number of '/' in the pattern
	Pattern  string // normalized pattern (no trailing '/')

	// Merge-file fields (exclude.c FILTRULE_MERGE_FILE family).
	MergeFile   bool   // '.' / 'merge' or ':' / 'dir-merge': rules come from a file
	PerDir      bool   // ':' / 'dir-merge': re-read per directory
	ExcludeSelf bool   // 'e' modifier: exclude the merge file itself
	NoInherit   bool   // 'n' modifier: don't inherit rules into child dirs
	WordSplit   bool   // 'w' modifier: word-split the merge file (CVS-style)
	NoPrefixesMerge bool // '-'/'+' modifier: merge file lines are plain patterns
	MergeName       string // merge file name/path (already cleaned)
}

// RuleSet is an ordered list of filter rules; the first matching rule wins.
type RuleSet struct {
	rules []*Rule
}

// NewRuleSet returns an empty rule set.
func NewRuleSet() *RuleSet { return &RuleSet{} }

// Len returns the number of active rules.
func (rs *RuleSet) Len() int { return len(rs.rules) }

// Rules exposes the rule list (read-only use).
func (rs *RuleSet) Rules() []*Rule { return rs.rules }

// AddRule parses one rule string and appends it. A '!' rule clears the
// list accumulated so far (exclude.c CLEAR_LIST).
func (rs *RuleSet) AddRule(ruleStr string, mode ParseMode) error {
	rule, pattern, err := ParseRule(ruleStr, mode)
	if err != nil {
		return err
	}
	rs.applyParsed(rule, pattern)
	return nil
}

// AddRuleWithFlags is like AddRule but the caller supplies the rule flags
// directly (used for programmatically-built rules such as the CVS list).
func (rs *RuleSet) addParsed(rule *Rule, pattern string) {
	rs.applyParsed(rule, pattern)
}

func (rs *RuleSet) applyParsed(rule *Rule, pattern string) {
	if rule.ClearList {
		// '!' clears the list (FILTRULE_CLEAR_LIST). Upstream keeps the
		// rule entry itself only for merge lists; for plain rules the
		// accumulated list is wiped.
		rs.rules = nil
		return
	}
	if rule.MergeFile {
		// For a merge rule the pattern is the merge file's name/path. Keep
		// it as MergeName; it is not an ordinary match pattern, so it is
		// stored separately and excluded from wire pattern emission below.
		rule.MergeName = cleanMergeName(pattern)
		if rule.MergeName == "" {
			rule.MergeName = ".cvsignore"
		}
		rule.Pattern = rule.MergeName
		rule.SlashCnt = strings.Count(rule.Pattern, "/")
		rs.rules = append(rs.rules, rule)
		return
	}
	normalizePattern(rule, pattern)
	rs.rules = append(rs.rules, rule)
}

// cleanMergeName cleans a merge file path: collapses "./" and trims a single
// trailing slash, matching clean_fname(CFN_COLLAPSE_DOT_DOT_DIRS) closely
// enough for the merge names gosync accepts.
func cleanMergeName(p string) string {
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	return p
}

// normalizePattern applies exclude.c:add_rule normalization: trailing '/'
// → Directory, wild-flag detection, slash count.
func normalizePattern(rule *Rule, pattern string) {
	pat := pattern
	if len(pat) > 1 && strings.HasSuffix(pat, "/") {
		pat = pat[:len(pat)-1]
		rule.Directory = true
	}
	rule.SlashCnt = strings.Count(pat, "/")
	rule.Pattern = pat

	if strings.ContainsAny(pat, "*[?") {
		rule.Wild = true
		if idx := strings.Index(pat, "**"); idx >= 0 {
			rule.Wild2 = true
			if idx == 0 {
				rule.Wild2Prefix = true
			}
			if len(pat) >= 3 && pat[len(pat)-3:] == "***" {
				rule.Wild3Suffix = true
			}
		}
	}
}

// ParseMode selects the prefix-parsing dialect (exclude.c xflags).
type ParseMode int

const (
	// ParseFull is the --filter dialect: full rule names/chars + modifiers.
	ParseFull ParseMode = iota
	// ParseOldExclude is the --exclude/--exclude-from dialect: optional
	// "- "/"+" prefixes, default exclude.
	ParseOldExclude
	// ParseOldInclude is the --include/--include-from dialect: optional
	// "- "/"+" prefixes, default include.
	ParseOldInclude
)

// ParseRule parses one rule string into (rule, pattern). It implements
// exclude.c:parse_rule_tok for the prefixes gosync supports.
func ParseRule(ruleStr string, mode ParseMode) (*Rule, string, error) {
	rule := &Rule{}
	s := ruleStr

	// Old-prefixes mode (--exclude/--include/--exclude-from/--include-from):
	// only optional "- " / "+ " / "!" prefixes are allowed and the default
	// include/exclude comes from the mode.
	if mode != ParseFull {
		switch {
		case strings.HasPrefix(s, "- "):
			rule.Include = false
			s = s[2:]
		case strings.HasPrefix(s, "+ "):
			rule.Include = true
			s = s[2:]
		case s == "!":
			return &Rule{ClearList: true}, "", nil
		default:
			rule.Include = mode == ParseOldInclude
		}
		return rule, s, nil
	}

	// Full prefix parsing (exclude.c): long names or single-char rule.
	var ch byte
	prefixSide := false
	switch {
	case s == "!":
		ch = '!'
	case strings.HasPrefix(s, "clear"):
		if rest, ok := ruleKeyword(s, "clear"); ok {
			ch, s = '!', rest
		} else {
			ch, s = s[0], s[1:]
		}
	case strings.HasPrefix(s, "exclude"):
		if rest, ok := ruleKeyword(s, "exclude"); ok {
			ch, s = '-', rest
		} else {
			ch, s = s[0], s[1:]
		}
	case strings.HasPrefix(s, "include"):
		if rest, ok := ruleKeyword(s, "include"); ok {
			ch, s = '+', rest
		} else {
			ch, s = s[0], s[1:]
		}
	case strings.HasPrefix(s, "hide"):
		if rest, ok := ruleKeyword(s, "hide"); ok {
			ch, s = 'H', rest
		} else {
			ch, s = s[0], s[1:]
		}
	case strings.HasPrefix(s, "show"):
		if rest, ok := ruleKeyword(s, "show"); ok {
			ch, s = 'S', rest
		} else {
			ch, s = s[0], s[1:]
		}
	case strings.HasPrefix(s, "protect"):
		if rest, ok := ruleKeyword(s, "protect"); ok {
			ch, s = 'P', rest
		} else {
			ch, s = s[0], s[1:]
		}
	case strings.HasPrefix(s, "risk"):
		if rest, ok := ruleKeyword(s, "risk"); ok {
			ch, s = 'R', rest
		} else {
			ch, s = s[0], s[1:]
		}
	case strings.HasPrefix(s, "dir-merge"):
		if rest, ok := ruleKeyword(s, "dir-merge"); ok {
			ch, s = ':', rest
		} else {
			ch, s = s[0], s[1:]
		}
	case strings.HasPrefix(s, "merge"):
		if rest, ok := ruleKeyword(s, "merge"); ok {
			ch, s = '.', rest
		} else {
			ch, s = s[0], s[1:]
		}
	default:
		ch = s[0]
		s = s[1:]
	}

	switch ch {
	case '+':
		rule.Include = true
	case '-':
	case ':':
		rule.MergeFile = true
		rule.PerDir = true
	case '.':
		rule.MergeFile = true
	case 'H':
		rule.SenderSide = true
		prefixSide = true
	case 'S':
		rule.Include = true
		rule.SenderSide = true
		prefixSide = true
	case 'R':
		rule.Include = true
		rule.ReceiverSide = true
		prefixSide = true
	case 'P':
		rule.ReceiverSide = true
		prefixSide = true
	case '!':
		rule.ClearList = true
		return rule, "", nil
	default:
		return nil, "", fmt.Errorf("unknown filter rule: `%s'", ruleStr)
	}

	// Modifiers loop (runs until a space or end of string).
	for len(s) > 0 && s[0] != ' ' && s[0] != '_' {
		switch s[0] {
		case '/':
			rule.AbsPath = true
		case '!':
			rule.Negate = true
		case 'r':
			if prefixSide {
				return nil, "", fmt.Errorf("invalid modifier 'r' in filter rule: %s", ruleStr)
			}
			rule.ReceiverSide = true
		case 's':
			if prefixSide {
				return nil, "", fmt.Errorf("invalid modifier 's' in filter rule: %s", ruleStr)
			}
			rule.SenderSide = true
		case 'p':
			rule.Perishable = true
		case 'C':
			if rule.NoPrefixes() || prefixSide {
				return nil, "", fmt.Errorf("invalid modifier 'C' in filter rule: %s", ruleStr)
			}
			rule.CVSIgnore = true
		case '-':
			// no-prefixes merge file: lines are plain exclude patterns.
			if !rule.MergeFile || rule.NoPrefixesMerge {
				return nil, "", fmt.Errorf("invalid modifier '-' in filter rule: %s", ruleStr)
			}
			rule.NoPrefixesMerge = true
		case '+':
			// no-prefixes merge file: lines are plain include patterns.
			if !rule.MergeFile || rule.NoPrefixesMerge {
				return nil, "", fmt.Errorf("invalid modifier '+' in filter rule: %s", ruleStr)
			}
			rule.NoPrefixesMerge = true
			rule.Include = true
		case 'e':
			if !rule.MergeFile {
				return nil, "", fmt.Errorf("invalid modifier 'e' in filter rule: %s", ruleStr)
			}
			rule.ExcludeSelf = true
		case 'n':
			if !rule.MergeFile {
				return nil, "", fmt.Errorf("invalid modifier 'n' in filter rule: %s", ruleStr)
			}
			rule.NoInherit = true
		case 'w':
			if !rule.MergeFile {
				return nil, "", fmt.Errorf("invalid modifier 'w' in filter rule: %s", ruleStr)
			}
			rule.WordSplit = true
		case 'x':
			// xattr filter flag: gosync applies -X as a whole, so accept and
			// ignore it for wire compatibility (exclude.c FILTRULE_XATTR).
		default:
			return nil, "", fmt.Errorf("invalid modifier '%c' in filter rule: %s", s[0], ruleStr)
		}
		s = s[1:]
	}
	// Skip the single separating space.
	if len(s) > 0 && (s[0] == ' ' || s[0] == '_') {
		s = s[1:]
	}
	if s == "" && !rule.CVSIgnore {
		return nil, "", fmt.Errorf("unexpected end of filter rule: %s", ruleStr)
	}
	return rule, s, nil
}

// ruleKeyword matches a long rule name: it must be followed by whitespace,
// '_' or end of string (exclude.c:rule_strcmp).
func ruleKeyword(s, name string) (string, bool) {
	if !strings.HasPrefix(s, name) {
		return "", false
	}
	rest := s[len(name):]
	if rest == "" || rest[0] == ' ' || rest[0] == '_' {
		return rest, true
	}
	return "", false
}

// NoPrefixes reports whether the rule is a no-prefixes merge rule (CVS-style
// file whose lines are plain include/exclude patterns).
func (r *Rule) NoPrefixes() bool { return r.NoPrefixesMerge }

// sideApplicable reports whether the rule applies to the given side
// (exclude.c elide semantics): a rule with an explicit side flag applies
// to that side only; a plain rule applies to both.
func (r *Rule) sideApplicable(sender bool) bool {
	switch {
	case r.SenderSide && r.ReceiverSide:
		return true
	case r.SenderSide:
		return sender
	case r.ReceiverSide:
		return !sender
	default:
		return true
	}
}

// Check evaluates the rule list against a path (exclude.c:check_filter).
//
//   - path is relative to the transfer root without a leading '/';
//   - isDir tells whether the entry is a directory;
//   - sender selects which side's rules apply.
//
// Returns 1 (include), -1 (exclude), or 0 (no rule matched).
func (rs *RuleSet) Check(path string, isDir bool, sender bool) int {
	for _, r := range rs.rules {
		if !r.sideApplicable(sender) {
			continue
		}
		if r.MergeFile {
			// Merge templates are expanded by MergeStack, not matched here.
			continue
		}
		if r.CVSIgnore {
			// The 'C' rule carries the CVS default list as a nested set;
			// it is expanded at add time, so a parsed 'C' rule here is a
			// no-op container.
			continue
		}
		if ruleMatches(r, path, isDir) {
			if r.Include {
				return 1
			}
			return -1
		}
	}
	return 0
}

// ruleMatches ports exclude.c:rule_matches for CLI-style rules.
func ruleMatches(r *Rule, fname string, isDir bool) bool {
	retMatch := !r.Negate

	name := strings.TrimPrefix(fname, "/")
	if name == "" {
		return false
	}
	pattern := r.Pattern

	// Pattern without any '/' and without "**": match the basename only.
	if r.SlashCnt == 0 && !r.Wild2 {
		if idx := strings.LastIndexByte(name, '/'); idx >= 0 {
			name = name[idx+1:]
		}
	}
	// A trailing "/***" also matches the directory itself.
	if isDir && r.Wild3Suffix {
		name += "/"
	} else if !isDir && r.Directory {
		return !retMatch
	}

	anchored := strings.HasPrefix(pattern, "/")
	if anchored {
		pattern = pattern[1:]
	}
	if r.AbsPath {
		// The '/' modifier anchors at the transfer root.
		anchored = true
	}

	var where int // 0 = from start, >0 = last N elements, -1 = any suffix
	switch {
	case !anchored && r.SlashCnt > 0 && !r.Wild2:
		// Non-anchored infix pattern: match the last slash_cnt+1 elements.
		where = r.SlashCnt + 1
	case !anchored && !r.Wild2Prefix && r.Wild2:
		// "**" inside the pattern: try after every slash.
		where = -1
	default:
		where = 0
	}

	if r.Wild {
		return wildmatchWhere(pattern, name, where) == retMatch
	}

	// Literal compare (litmatch_array / strcmp branches).
	switch {
	case where > 0:
		suffix, ok := trailingElements(name, where)
		if !ok {
			return !retMatch
		}
		return (suffix == pattern) == retMatch
	case where == -1:
		// Literal with "**" — try every suffix after '/'.
		for {
			if suffixAfterSlash(name) == pattern {
				return retMatch
			}
			trimmed := false
			name, trimmed = cutAfterSlash(name)
			if !trimmed {
				break
			}
		}
		return !retMatch
	default:
		if anchored {
			return (name == pattern) == retMatch
		}
		// Non-anchored literal: suffix match at a slash boundary.
		if len(pattern) <= len(name) &&
			name[len(name)-len(pattern):] == pattern &&
			(len(name) == len(pattern) || name[len(name)-len(pattern)-1] == '/') {
			return retMatch
		}
		return !retMatch
	}
}

// trailingElements returns the suffix of path containing exactly n
// slash-separated elements (exclude.c:trailing_N_elements).
func trailingElements(path string, n int) (string, bool) {
	if n <= 0 {
		return "", false
	}
	count := 0
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			count++
			if count == n {
				return path[i+1:], true
			}
		}
	}
	if count+1 == n {
		return path, true
	}
	return "", false
}

// suffixAfterSlash strips everything up to and including the last '/'.
func suffixAfterSlash(path string) string {
	if idx := strings.LastIndexByte(path, '/'); idx >= 0 {
		return path[idx+1:]
	}
	return path
}

// cutAfterSlash strips the first element; returns the remainder and whether
// a '/' was found.
func cutAfterSlash(path string) (string, bool) {
	idx := strings.IndexByte(path, '/')
	if idx < 0 {
		return path, false
	}
	return path[idx+1:], true
}

// AddExclude appends a plain exclude rule ("-" + pattern).
func (rs *RuleSet) AddExclude(pattern string) {
	r := &Rule{}
	normalizePattern(r, pattern)
	rs.rules = append(rs.rules, r)
}

// AddInclude appends a plain include rule ("+" + pattern).
func (rs *RuleSet) AddInclude(pattern string) {
	r := &Rule{Include: true}
	normalizePattern(r, pattern)
	rs.rules = append(rs.rules, r)
}

// AddCVSIgnore expands the standard CVS ignore list (exclude.c:get_cvs_excludes,
// DEFAULT_CVSIGNORE) into exclude rules with word splitting.
func (rs *RuleSet) AddCVSIgnore() {
	list := "RCS SCCS CVS CVS.adm RCSLOG cvslog.* tags TAGS .make.state " +
		".nse_depinfo *~ #* .#* ,* _$* *$ *.old *.bak *.BAK *.orig *.rej " +
		".del-* *.a *.olb *.o *.obj *.so *.exe *.Z *.elc *.ln core " +
		".svn/ .git/ .hg/ .bzr/"
	for _, word := range strings.Fields(list) {
		r := &Rule{}
		normalizePattern(r, word)
		rs.rules = append(rs.rules, r)
	}
}

// WirePrefix returns the prefix that upstream get_rule_prefix() emits for
// this rule (protocol >= 29), e.g. "- ", "+s ", "-r ", ":n ". It mirrors
// exclude.c:get_rule_prefix so merge rules can be forwarded to the peer.
func (r *Rule) WirePrefix() string {
	var b strings.Builder
	if r.PerDir {
		b.WriteByte(':')
	} else if r.Include {
		b.WriteByte('+')
	} else {
		b.WriteByte('-')
	}
	if r.AbsPath {
		b.WriteByte('/')
	}
	if r.Negate {
		b.WriteByte('!')
	}
	if r.CVSIgnore {
		b.WriteByte('C')
	} else {
		if r.NoInherit {
			b.WriteByte('n')
		}
		if r.WordSplit {
			b.WriteByte('w')
		}
		if r.NoPrefixesMerge {
			if r.Include {
				b.WriteByte('+')
			} else {
				b.WriteByte('-')
			}
		}
	}
	if r.ExcludeSelf {
		b.WriteByte('e')
	}
	if r.SenderSide {
		b.WriteByte('s')
	}
	if r.ReceiverSide {
		b.WriteByte('r')
	}
	if r.Perishable {
		b.WriteByte('p')
	}
	b.WriteByte(' ') // protocol >= 29 always appends a space
	return b.String()
}

// WireStrings encodes the rule list in upstream send_rules() format:
// one "prefix+pattern[/]" string per rule, with no terminator. The caller
// writes each string as write_int(len) + bytes, then write_int(0).
//
// amSender and deleteExcluded implement exclude.c:send_rules elision:
//
//   - sender-side rules (H/S, 's') are local-only on the sender and are
//     elided from the sender list; on the receiver they are remote-only and
//     elided from the receiver list;
//   - receiver-side rules (P/R, 'r') are the mirror image;
//   - with --delete-excluded, plain rules become sender-side (parse_rule_tok)
//     and are elided from the sender's wire list.
func (rs *RuleSet) WireStrings(amSender, deleteExcluded bool) []string {
	out := make([]string, 0, len(rs.rules))
	for _, r := range rs.rules {
		if r.CVSIgnore {
			// The CVS ignore list is expanded client-side; the container
			// rule itself is not sent.
			continue
		}
		elide := 0 // 1 = local only (skip), 2 = remote only (send)
		if r.SenderSide && !r.ReceiverSide {
			if amSender {
				elide = 1
			} else {
				elide = 2
			}
		} else if r.ReceiverSide && !r.SenderSide {
			if amSender {
				elide = 2
			} else {
				elide = 1
			}
		} else if deleteExcluded && !r.SenderSide && !r.ReceiverSide && !r.MergeFile {
			// Plain rules become sender-side under --delete-excluded.
			// Per-dir merge rules are exempt (exclude.c:send_rules).
			if amSender {
				elide = 1
			} else {
				elide = 2
			}
		}
		if elide == 1 {
			continue
		}
		s := r.WirePrefix() + r.Pattern
		if r.Directory {
			s += "/"
		}
		out = append(out, s)
	}
	return out
}
