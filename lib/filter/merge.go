package filter

// Per-directory merge files ("dir-merge", "-f ': FILE'",
// "--filter=dir-merge,FILE"). This ports exclude.c's per-dir merge machinery
// (push_local_filters / pop_local_filters / parse_filter_file) into gosync's
// recursive file collection.
//
// Semantics (verified against native rsync 3.4.3):
//   - A ':' rule names a merge file that is re-read in every visited directory.
//   - Rules loaded in a child directory are checked BEFORE parent rules, so a
//     child's rule wins over a parent's ("first match wins").
//   - Plain rules inherit into all deeper directories (basename match), just
//     like a top-level --exclude.
//   - 'n' (no-inherit) on the merge rule: rules loaded from that merge file do
//     NOT propagate into deeper directories.
//   - 'e' (exclude-self): the merge file itself is excluded from the transfer.
//   - 'w' (word-split): each whitespace-delimited token of a line is a rule.
//   - '-'/'+' (no-prefixes): lines are plain include/exclude patterns.
//   - A '.' (merge, non-per-dir) rule is expanded ONCE at parse time against
//     the transfer root, not per directory.
//
// Only patterns with a leading '/' are anchored to the merge file's directory
// (exclude.c XFLG_ANCHORED2ABS); plain basename patterns keep their normal
// match-everywhere semantics.

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// loadedRule is a rule read from a merge file plus whether it inherits into
// child directories (false for the 'n' no-inherit modifier).
type loadedRule struct {
	rule    *Rule
	inherit bool
}

// mergeLayer is one directory's worth of loaded merge rules.
type mergeLayer struct {
	relDir string
	rules  []loadedRule
}

// MergeStack owns the active rule stack while walking a directory tree.
// It wraps a base RuleSet (CLI --exclude/--include/--filter non-merge rules)
// plus any dir-merge rules discovered in the base set.
type MergeStack struct {
	base      *RuleSet
	mergeTpls []*Rule  // per-dir (':') merge templates, in declaration order
	selfExcl  []*Rule  // synthesized exclude rules for 'e' merge files
	layers    []mergeLayer // index 0 = transfer root, last = deepest
}

// NewMergeStack builds a stack from a parsed CLI RuleSet. Non-per-dir merge
// ('.') rules are expanded eagerly against the transfer root; per-dir (':')
// rules are registered as templates to be re-read on each directory visit.
func NewMergeStack(base *RuleSet) (*MergeStack, error) {
	ms := &MergeStack{base: base}
	if base == nil {
		return ms, nil
	}
	rootLayer := mergeLayer{relDir: ""}
	for _, r := range base.Rules() {
		if !r.MergeFile {
			continue
		}
		if r.PerDir {
			ms.mergeTpls = append(ms.mergeTpls, r)
			if r.ExcludeSelf {
				selfRule := &Rule{}
				normalizePattern(selfRule, filepath.Base(r.MergeName))
				ms.selfExcl = append(ms.selfExcl, selfRule)
			}
		} else {
			// '.' merge: expand once against the transfer root.
			rules, err := loadMergeFile(r, "", "")
			if err != nil {
				return nil, err
			}
			for _, lr := range rules {
				rootLayer.rules = append(rootLayer.rules, loadedRule{rule: lr, inherit: true})
			}
		}
	}
	ms.layers = append(ms.layers, rootLayer)
	return ms, nil
}

// HasPerDir reports whether any per-directory merge rule is active.
func (ms *MergeStack) HasPerDir() bool { return ms != nil && len(ms.mergeTpls) > 0 }

// HasRules reports whether there is anything to check at all.
func (ms *MergeStack) HasRules() bool {
	if ms == nil {
		return false
	}
	return ms.base != nil && len(ms.base.Rules()) > 0
}

// PushDir loads all per-dir merge files for a directory being entered.
// absDir is the on-disk path; relDir is its transfer-relative path ("" root).
func (ms *MergeStack) PushDir(absDir, relDir string) error {
	layer := mergeLayer{relDir: relDir}
	for _, tpl := range ms.mergeTpls {
		name := tpl.MergeName
		if name == "" {
			name = ".cvsignore"
		}
		var full string
		if filepath.IsAbs(name) {
			full = name
		} else {
			full = filepath.Join(absDir, name)
		}
		rules, err := loadMergeFile(tpl, full, relDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue // missing merge file is not an error, matches upstream
			}
			return fmt.Errorf("read merge file %s: %w", full, err)
		}
		inherit := !tpl.NoInherit
		for _, r := range rules {
			layer.rules = append(layer.rules, loadedRule{rule: r, inherit: inherit})
		}
	}
	ms.layers = append(ms.layers, layer)
	return nil
}

// PopDir removes the deepest layer.
func (ms *MergeStack) PopDir() {
	if len(ms.layers) > 1 {
		ms.layers = ms.layers[:len(ms.layers)-1]
	}
}

// Check evaluates the active rules against a path. It mirrors RuleSet.Check
// but walks the merge stack from deepest to shallowest so child rules win.
// Returns 1 (include), -1 (exclude), or 0 (no rule matched).
func (ms *MergeStack) Check(path string, isDir, sender bool) int {
	if ms == nil {
		return 0
	}
	// Self-exclusion of 'e' merge files wins first, at any depth.
	for _, r := range ms.selfExcl {
		if r.sideApplicable(sender) && ruleMatches(r, path, isDir) {
			return -1
		}
	}

	deepest := len(ms.layers) - 1
	// Walk layers deepest-first: a child's rule overrides a parent's.
	for i := deepest; i >= 0; i-- {
		layer := &ms.layers[i]
		for _, lr := range layer.rules {
			// Non-inheriting rules only apply in the layer that loaded them.
			if !lr.inherit && i != deepest {
				continue
			}
			r := lr.rule
			if !r.sideApplicable(sender) {
				continue
			}
			ar := anchoredRule(r, layer.relDir)
			if ruleMatches(ar, path, isDir) {
				if ar.Include {
					return 1
				}
				return -1
			}
		}
	}

	// Finally the base (CLI) rules, in declaration order.
	if ms.base != nil {
		return ms.base.Check(path, isDir, sender)
	}
	return 0
}

// anchoredRule anchors a leading-'/' pattern from a per-dir merge file to the
// directory that contains it. Plain patterns are returned unchanged (they
// match by basename/suffix everywhere, matching upstream's inheritance).
func anchoredRule(r *Rule, relDir string) *Rule {
	if relDir == "" || r.AbsPath || !strings.HasPrefix(r.Pattern, "/") {
		return r
	}
	cp := *r
	// "/foo" in directory "sub" becomes an absolute "/sub/foo" pattern.
	cp.Pattern = relDir + r.Pattern
	cp.AbsPath = true
	cp.SlashCnt = strings.Count(cp.Pattern, "/")
	return &cp
}

// loadMergeFile reads a merge file and parses its rules using tpl as the
// template (side flags, word-split, no-prefixes, no-inherit).
func loadMergeFile(tpl *Rule, full, relDir string) ([]*Rule, error) {
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	parseMode := ParseFull
	if tpl.NoPrefixesMerge {
		if tpl.Include {
			parseMode = ParseOldInclude
		} else {
			parseMode = ParseOldExclude
		}
	}

	var out []*Rule
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var tokens []string
		if tpl.WordSplit || tpl.CVSIgnore {
			tokens = strings.Fields(line)
		} else {
			tokens = []string{line}
		}
		for _, tok := range tokens {
			if tok == "" {
				continue
			}
			r, pat, err := ParseRule(tok, parseMode)
			if err != nil {
				return nil, fmt.Errorf("invalid rule in %s: %w", full, err)
			}
			if r.ClearList {
				out = nil // '!' clears accumulated rules in this merge file
				continue
			}
			// Inherit side flags and perishable from the template.
			if tpl.SenderSide {
				r.SenderSide = true
			}
			if tpl.ReceiverSide {
				r.ReceiverSide = true
			}
			if tpl.Perishable {
				r.Perishable = true
			}
			normalizePattern(r, pat)
			out = append(out, r)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
