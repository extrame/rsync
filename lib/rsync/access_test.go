package rsync

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// fixedResolve 让反向主机名确定化，避免测试依赖真实 DNS。
func fixedResolve(host string) resolveHost {
	return func(string) string { return host }
}

// fixedGetHost 提供给 accessMatch 的零参 host 取值函数。
func fixedGetHost(host string) func() string {
	return func() string { return host }
}

func TestMatchAddress(t *testing.T) {
	tests := []struct {
		name string
		addr string
		tok  string
		want bool
	}{
		{"exact-v4", "192.0.2.9", "192.0.2.9", true},
		{"exact-v4-mismatch", "192.0.2.9", "192.0.2.10", false},
		{"cidr24-in", "192.0.2.9", "192.0.2.0/24", true},
		{"cidr24-out", "192.0.3.9", "192.0.2.0/24", false},
		{"cidr0", "203.0.113.7", "10.0.0.0/0", true},
		{"netmask-in", "192.0.2.9", "192.0.2.0/255.255.255.0", true},
		{"netmask-out", "192.0.3.9", "192.0.2.0/255.255.255.0", false},
		{"netmask-odd", "192.0.2.9", "192.0.2.8/255.255.255.252", true},
		{"netmask-odd-out", "192.0.2.9", "192.0.2.12/255.255.255.252", false},
		{"family-mismatch", "192.0.2.9", "2001:db8::/32", false},
		{"v6-exact", "2001:db8::9", "2001:db8::9", true},
		{"v6-cidr", "2001:db8::9", "2001:db8::/32", true},
		{"v6-cidr-out", "2001:db9::9", "2001:db8::/32", false},
		{"v4mapped-token-not-v4", "192.0.2.9", "::ffff:192.0.2.9", false},
		{"bad-mask", "192.0.2.9", "192.0.2.0/99", false},
		{"malformed-mask", "192.0.2.9", "192.0.2.0/not-a-mask", false},
		{"hostname-token", "192.0.2.9", "example.com", false},
		{"empty-addr", "", "192.0.2.0/24", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchAddress(tc.addr, tc.tok); got != tc.want {
				t.Fatalf("matchAddress(%q, %q) = %v, want %v", tc.addr, tc.tok, got, tc.want)
			}
		})
	}
}

func TestAccessMatchUnixToken(t *testing.T) {
	getHost := fixedGetHost("host.example.com")
	// 模块 ACL：只有命名 Unix 直连才匹配 unix:。
	if ok, _ := accessMatch("unix:", AccessIdentity{Addr: "unix:", NamedUnix: true}, getHost, false, false); !ok {
		t.Fatal("named unix should match unix: rule")
	}
	if ok, _ := accessMatch("unix:", AccessIdentity{Addr: "192.0.2.9"}, getHost, false, false); ok {
		t.Fatal("TCP peer must not match unix: rule")
	}
	// 大小写不敏感（C 端 strlower + iwildmatch）。
	if ok, _ := accessMatch("UNIX:", AccessIdentity{Addr: "unix:", NamedUnix: true}, getHost, false, false); !ok {
		t.Fatal("unix: rule should be case-insensitive")
	}
	// 通配主机名也大小写不敏感。
	if ok, _ := accessMatch("*.EXAMPLE.COM", AccessIdentity{Addr: "192.0.2.9"}, getHost, false, false); !ok {
		t.Fatal("hostname wildcard should be case-insensitive")
	}
}

func TestCheckAccessAllowDeny(t *testing.T) {
	id := AccessIdentity{Addr: "192.0.2.9"}
	resolve := fixedResolve("client.example.com")

	tests := []struct {
		name string
		acl  hostACLConfig
		want bool
	}{
		{"no-rules", hostACLConfig{}, true},
		{"allow-hit", hostACLConfig{allow: "192.0.2.0/24", allowSet: true}, true},
		{"allow-miss", hostACLConfig{allow: "198.51.100.0/24", allowSet: true}, false},
		{"deny-hit", hostACLConfig{deny: "192.0.2.9", denySet: true}, false},
		{"deny-miss", hostACLConfig{deny: "198.51.100.9", denySet: true}, true},
		// allow 优先于 deny：allow 命中后 deny 不再生效。
		{"allow-wins", hostACLConfig{allow: "192.0.2.9", allowSet: true, deny: "*", denySet: true}, true},
		// allow 未命中但配了 deny：落到 deny；deny 也未命中则放行。
		{"allow-miss-deny-miss", hostACLConfig{allow: "198.51.100.9", allowSet: true, deny: "192.0.2.10", denySet: true}, true},
		{"allow-miss-deny-hit", hostACLConfig{allow: "198.51.100.9", allowSet: true, deny: "192.0.2.9", denySet: true}, false},
		{"wildcard-deny", hostACLConfig{deny: "*", denySet: true}, false},
		// 主机名通配需要 reverse lookup 打开才能拿到待比较的 host。
		{"wildcard-host-allow", hostACLConfig{allow: "*.example.com", allowSet: true, reverseLookup: true, reverseSet: true}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := tc.acl.checkAccess(id, resolve)
			if got != tc.want {
				t.Fatalf("checkAccess = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCheckAccessForwardDNSFailClosed(t *testing.T) {
	// 注入可控的正向解析：.invalid token 解析失败（模拟 NXDOMAIN）。
	orig := netLookupHost
	netLookupHost = func(string) ([]string, error) { return nil, &net.DNSError{Err: "no such host"} }
	defer func() { netLookupHost = orig }()

	id := AccessIdentity{Addr: "192.0.2.9"}
	resolve := fixedResolve(unknownHostname)

	// deny 列表里有一个无法解析的主机名：C 端 fail-closed（返回 deny）。
	deny := hostACLConfig{deny: "no-such-host.invalid", denySet: true, forwardLookup: true, reverseLookup: true, reverseSet: true}
	if ok, _ := deny.checkAccess(id, resolve); ok {
		t.Fatal("unresolvable deny token must fail closed")
	}
	// allow 列表同样 token 仍视为不匹配（非 fail-open，而是不匹配后拒绝）。
	allow := hostACLConfig{allow: "no-such-host.invalid", allowSet: true, forwardLookup: true, reverseLookup: true, reverseSet: true}
	if ok, _ := allow.checkAccess(id, resolve); ok {
		t.Fatal("unresolvable allow token must not grant access")
	}
	// 关闭 forward lookup 后，主机名 token 不再触发解析，deny 列表不命中。
	noForward := hostACLConfig{deny: "no-such-host.invalid", denySet: true, forwardLookup: false, reverseLookup: true, reverseSet: true}
	if ok, _ := noForward.checkAccess(id, resolve); !ok {
		t.Fatal("with forward lookup off, unresolvable deny token must not match")
	}
}

func TestCheckAccessReverseLookupOff(t *testing.T) {
	// 反向解析关闭：占位名 UNDETERMINED 参与通配匹配。
	acl := hostACLConfig{allow: "*", allowSet: true, reverseLookup: false, reverseSet: true}
	ok, host := acl.checkAccess(AccessIdentity{Addr: "192.0.2.9"}, func(string) string {
		t.Fatal("resolver must not be called when reverse lookup is off")
		return ""
	})
	if !ok {
		t.Fatal("wildcard should match even with reverse lookup off")
	}
	if host != undeterminedHostname {
		t.Fatalf("host = %q, want %q", host, undeterminedHostname)
	}
}

func TestParseDaemonConfigACL(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "rsyncd.conf")
	// 真实 rsyncd.conf：全局项写在首个 [module] 之前。
	body := "hosts deny = 10.0.0.0/8\nreverse lookup = no\n\n[pub]\npath = " + dir + "\nhosts allow = 192.0.2.9\nforward lookup = no\n\n[priv]\npath = " + dir + "\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseDaemonConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Modules) != 2 {
		t.Fatalf("got %d modules, want 2", len(cfg.Modules))
	}
	pub := cfg.Modules[0]
	if !pub.ACL.allowSet || pub.ACL.allow != "192.0.2.9" {
		t.Fatalf("pub allow = %q, set=%v", pub.ACL.allow, pub.ACL.allowSet)
	}
	if !pub.ACL.allowSet && pub.ACL.deny != "10.0.0.0/8" {
		t.Fatal("pub should not inherit global deny once it has its own allow")
	}
	if pub.ACL.deny != "10.0.0.0/8" {
		t.Fatalf("pub deny = %q, want inherited global deny", pub.ACL.deny)
	}
	if pub.ACL.reverseLookup {
		t.Fatal("pub should inherit reverse lookup = no")
	}
	if pub.ACL.forwardLookup {
		t.Fatal("pub forward lookup should be explicitly no")
	}
	priv := cfg.Modules[1]
	if priv.ACL.allow != "" || priv.ACL.deny != "10.0.0.0/8" {
		t.Fatalf("priv ACL allow=%q deny=%q", priv.ACL.allow, priv.ACL.deny)
	}
	if priv.ACL.reverseLookup {
		t.Fatal("priv should inherit reverse lookup = no")
	}
	if !priv.ACL.forwardLookup {
		t.Fatal("priv should default forward lookup = yes")
	}
}
