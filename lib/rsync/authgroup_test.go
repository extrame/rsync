package rsync

import (
	"errors"
	"fmt"
	"testing"
)

// mockLookup 是可注入的系统账号查询，用于精确控制拼写 / 组枚举场景。
type mockLookup struct {
	canonical string
	groups    []string
	found     bool
	err       error
	calls     int
}

func (m *mockLookup) Lookup(name string) (string, []string, bool, error) {
	m.calls++
	return m.canonical, m.groups, m.found, m.err
}

func TestParseAuthRules(t *testing.T) {
	tests := []struct {
		name string
		spec string
		want []AuthRule
	}{
		{"empty", "", nil},
		{"single", "joe", []AuthRule{{"joe", authAccessDefault}}},
		{"space-and-comma", "joe:deny @guest:deny admin:rw @rsync:ro susan joe sam", []AuthRule{
			{"joe", authAccessDeny}, {"@guest", authAccessDeny}, {"admin", authAccessRW},
			{"@rsync", authAccessRO}, {"susan", authAccessDefault},
			{"joe", authAccessDefault}, {"sam", authAccessDefault},
		}},
		{"leading-comma-keeps-space", ",group with space:ro, alice", []AuthRule{
			{"group with space", authAccessRO}, {"alice", authAccessDefault},
		}},
		{"uppercase-opts", "bob:D @grp:RO carol:RW", []AuthRule{
			{"bob", authAccessDeny}, {"@grp", authAccessRO}, {"carol", authAccessRW},
		}},
		{"unknown-opt-ignored", "dave:bogus", []AuthRule{{"dave", authAccessDefault}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseAuthRules(tt.spec)
			if fmt.Sprintf("%v", got) != fmt.Sprintf("%v", tt.want) {
				t.Fatalf("parseAuthRules(%q) = %+v, want %+v", tt.spec, got, tt.want)
			}
		})
	}
}

func TestParseAuthAccess(t *testing.T) {
	cases := map[string]AuthRuleAccess{
		"": authAccessDefault, "deny": authAccessDeny, "D": authAccessDeny,
		"ro": authAccessRO, "RO": authAccessRO, "r": authAccessDefault,
		"rw": authAccessRW, "RW": authAccessRW, "w": authAccessRW,
		"bogus": authAccessDefault, "rX": authAccessDefault,
	}
	for opt, want := range cases {
		if got := parseAuthAccess(opt); got != want {
			t.Errorf("parseAuthAccess(%q) = %q, want %q", opt, got, want)
		}
	}
}

func TestMatchAuthRulesUsername(t *testing.T) {
	lookup := &mockLookup{found: false}

	// 精确用户名命中（第一个 joe:deny）。
	rules := parseAuthRules("joe:deny @guest:deny admin:rw @rsync:ro susan joe sam")
	m := matchAuthRules("joe", rules, lookup)
	if !m.Matched || !m.Deny {
		t.Fatalf("joe should hit joe:deny, got %+v", m)
	}
	if lookup.calls != 0 {
		t.Fatalf("pure username match must not query system, got %d calls", lookup.calls)
	}

	// 通配符用户名命中。
	rules2 := parseAuthRules("dev* admin")
	m = matchAuthRules("dev01", rules2, lookup)
	if !m.Matched || m.Deny {
		t.Fatalf("dev01 should match dev*, got %+v", m)
	}

	// 无规则命中。
	rules3 := parseAuthRules("joe admin")
	m = matchAuthRules("mallory", rules3, lookup)
	if m.Matched {
		t.Fatalf("mallory should not match, got %+v", m)
	}
}

func TestMatchAuthRulesGroup(t *testing.T) {
	rules := parseAuthRules("joe:deny @guest:deny admin:rw @rsync:ro susan")

	// 真实账号命中 @rsync:ro。
	lk := &mockLookup{canonical: "alice", groups: []string{"staff", "rsync"}, found: true}
	m := matchAuthRules("alice", rules, lk)
	if !m.Matched || m.Access != authAccessRO || m.Group != "rsync" || m.Deny {
		t.Fatalf("alice should hit @rsync:ro, got %+v", m)
	}
	if lk.calls != 1 {
		t.Fatalf("group lookup must be lazy-once, got %d calls", lk.calls)
	}

	// @guest:deny 命中。
	lk2 := &mockLookup{canonical: "bob", groups: []string{"guest"}, found: true}
	m = matchAuthRules("bob", rules, lk2)
	if !m.Matched || !m.Deny {
		t.Fatalf("bob should hit @guest:deny, got %+v", m)
	}

	// 已解析但不属于任何规则组 → no match（继续所有规则后落空）。
	lk3 := &mockLookup{canonical: "carol", groups: []string{"staff"}, found: true}
	m = matchAuthRules("carol", rules, lk3)
	if m.Matched {
		t.Fatalf("carol in staff only should not match, got %+v", m)
	}
}

func TestMatchAuthRulesE72a464(t *testing.T) {
	// 规则里 @group 在前，后面有宽松 fallback "*:rw" 或无 deny 的组。
	// e72a464 前：别名/大小写变体可跳过 @group:deny 落到 fallback；
	// e72a464 后：硬拒绝，不 fallback。
	rules := parseAuthRules("@staff:deny *:rw")

	t.Run("spelling-mismatch-is-hard-reject", func(t *testing.T) {
		// 客户端拼写 LIUMING，系统规范名 liuming（macOS 大小写折叠/共享 UID 别名）。
		lk := &mockLookup{canonical: "liuming", groups: []string{"staff"}, found: true}
		m := matchAuthRules("LIUMING", rules, lk)
		if m.HardError == "" {
			t.Fatalf("spelling mismatch must hard-reject, got %+v", m)
		}
		if m.Matched {
			t.Fatalf("hard reject must not match fallback rule, got %+v", m)
		}
	})

	t.Run("group-enum-failure-is-hard-reject", func(t *testing.T) {
		lk := &mockLookup{canonical: "victim", found: true, err: errors.New("getgrouplist failed")}
		m := matchAuthRules("victim", rules, lk)
		if m.HardError == "" {
			t.Fatalf("group enum failure must hard-reject, got %+v", m)
		}
		if m.Matched || m.Deny || m.Access == authAccessRW {
			t.Fatalf("must not fall through to *:rw, got %+v", m)
		}
	})

	t.Run("unresolved-user-falls-through", func(t *testing.T) {
		// 未解析账号：视作无组，@staff 不匹配，继续落到 *:rw。
		lk := &mockLookup{found: false}
		m := matchAuthRules("virtual-user", rules, lk)
		if m.HardError != "" {
			t.Fatalf("unresolved user must not hard-reject, got %+v", m)
		}
		if !m.Matched || m.Access != authAccessRW {
			t.Fatalf("unresolved user should fall through to *:rw, got %+v", m)
		}
	})

	t.Run("canonical-in-group-still-denied", func(t *testing.T) {
		// 规范拼写且在 staff：正常命中 @staff:deny。
		lk := &mockLookup{canonical: "alice", groups: []string{"staff"}, found: true}
		m := matchAuthRules("alice", rules, lk)
		if !m.Deny || m.HardError != "" {
			t.Fatalf("canonical staff user should be denied by rule, got %+v", m)
		}
	})
}
