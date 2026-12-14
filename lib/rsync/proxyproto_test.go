package rsync

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/extrame/rsync/lib/syscompat"
)

// buildProxyV2 构造一段 v2 头：verCmd/fam 与 payload 由调用方给出。
func buildProxyV2(verCmd, fam byte, payload []byte) []byte {
	out := make([]byte, proxyV2HeaderSize)
	copy(out, proxyV2Sig)
	out[12] = verCmd
	out[13] = fam
	binary.BigEndian.PutUint16(out[14:16], uint16(len(payload)))
	return append(out, payload...)
}

// proxyV2Addr4 返回 TCPv4 的 12 字节地址块：src/dst 各 4 字节 + 端口各 2 字节。
func proxyV2Addr4(src, dst [4]byte, sport, dport uint16) []byte {
	out := make([]byte, 0, proxyAddrLenV4)
	out = append(out, src[:]...)
	out = append(out, dst[:]...)
	out = binary.BigEndian.AppendUint16(out, sport)
	return binary.BigEndian.AppendUint16(out, dport)
}

func TestReadProxyProtocolHeaderV1(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"tcp4", "PROXY TCP4 192.0.2.9 192.0.2.1 43210 873\r\n", "192.0.2.9", true},
		{"tcp6", "PROXY TCP6 2001:db8::9 2001:db8::1 43210 873\r\n", "2001:db8::9", true},
		{"unknown", "PROXY UNKNOWN\r\n", "", true},
		{"unknown-with-rest", "PROXY UNKNOWN ffff::1 ffff::2 1 2\r\n", "", true},
		{"no-crlf", "PROXY TCP4 192.0.2.9 192.0.2.1 43210 873\n", "", false},
		// 头只读到第一个 '\n'：其后的字节留在流里交给后续握手（C 端同样行为）。
		{"trailing-bytes-buffered", "PROXY TCP4 192.0.2.9 192.0.2.1 43210 873\r\nX", "192.0.2.9", true},
		{"cr-not-at-end", "PROXY TCP4 192.0.2.9 192.0.2.1\r 43210 873\r\n", "", false},
		{"zero-src-port", "PROXY TCP4 192.0.2.9 192.0.2.1 0 873\r\n", "", false},
		{"zero-dst-port", "PROXY TCP4 192.0.2.9 192.0.2.1 43210 0\r\n", "", false},
		{"bad-src-ip", "PROXY TCP4 192.0.2.999 192.0.2.1 43210 873\r\n", "", false},
		{"bad-dst-ip", "PROXY TCP4 192.0.2.9 not-an-ip 43210 873\r\n", "", false},
		{"missing-field", "PROXY TCP4 192.0.2.9 192.0.2.1 43210\r\n", "", false},
		{"bad-proto", "PROXY TCP9 192.0.2.9 192.0.2.1 43210 873\r\n", "", false},
		{"not-proxy", "GET / HTTP/1.1\r\n", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := readProxyProtocolHeader(strings.NewReader(tc.in))
			if ok != tc.ok || got != tc.want {
				t.Fatalf("got (%q,%v), want (%q,%v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// v1 行长上限：107 字节含 '\n'，超长必须拒绝而不是无限读。
func TestReadProxyProtocolHeaderV1TooLong(t *testing.T) {
	long := "PROXY TCP4 " + strings.Repeat("1", 200)
	if _, ok := readProxyProtocolHeader(strings.NewReader(long)); ok {
		t.Fatal("over-long v1 line must be rejected")
	}
}

func TestReadProxyProtocolHeaderV2(t *testing.T) {
	src4 := [4]byte{192, 0, 2, 9}
	dst4 := [4]byte{192, 0, 2, 1}
	tcp4 := buildProxyV2(0x21, proxyFamTCP4, proxyV2Addr4(src4, dst4, 43210, 873))

	src6 := net.ParseIP("2001:db8::9").To16()
	dst6 := net.ParseIP("2001:db8::1").To16()
	payload6 := append(append([]byte{}, src6...), dst6...)
	payload6 = binary.BigEndian.AppendUint16(payload6, 43210)
	payload6 = binary.BigEndian.AppendUint16(payload6, 873)
	tcp6 := buildProxyV2(0x21, proxyFamTCP6, payload6)

	tests := []struct {
		name string
		in   []byte
		want string
		ok   bool
	}{
		{"tcp4", tcp4, "192.0.2.9", true},
		{"tcp6", tcp6, "2001:db8::9", true},
		{"local", buildProxyV2(0x20, 0x00, nil), "", true},
		{"unsupported-family", buildProxyV2(0x21, 0x12, nil), "", true},
		{"bad-version", buildProxyV2(0x31, proxyFamTCP4, proxyV2Addr4(src4, dst4, 1, 2)), "", false},
		{"bad-cmd", buildProxyV2(0x22, proxyFamTCP4, proxyV2Addr4(src4, dst4, 1, 2)), "", false},
		{"short-tcp4-payload", buildProxyV2(0x21, proxyFamTCP4, proxyV2Addr4(src4, dst4, 1, 2)[:8]), "", false},
		{"payload-too-long", buildProxyV2(0x21, proxyFamTCP4, make([]byte, proxyV2MaxPayload+1)), "", false},
		{"truncated", tcp4[:proxyV2HeaderSize+4], "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := readProxyProtocolHeader(bytes.NewReader(tc.in))
			if ok != tc.ok || got != tc.want {
				t.Fatalf("got (%q,%v), want (%q,%v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// 长度字段是 16 位无符号：0xFFFF 不能因符号扩展变成负数绕过上界检查。
func TestReadProxyProtocolHeaderV2LengthOverflow(t *testing.T) {
	hdr := make([]byte, proxyV2HeaderSize)
	copy(hdr, proxyV2Sig)
	hdr[12] = 0x21
	hdr[13] = proxyFamTCP4
	binary.BigEndian.PutUint16(hdr[14:16], 0xFFFF)
	if _, ok := readProxyProtocolHeader(bytes.NewReader(hdr)); ok {
		t.Fatal("0xFFFF payload length must be rejected")
	}
}

func TestProxyPeerAllowed(t *testing.T) {
	inet := func(ip string) syscompat.SocketPeer {
		return syscompat.SocketPeer{Kind: syscompat.PeerKindInet, Addr: ip}
	}
	unixPath := syscompat.SocketPeer{Kind: syscompat.PeerKindUnixPath}

	tests := []struct {
		name string
		list string
		peer syscompat.SocketPeer
		want bool
	}{
		{"empty-list", "", inet("192.0.2.9"), false},
		{"exact", "192.0.2.9", inet("192.0.2.9"), true},
		{"exact-miss", "192.0.2.9", inet("192.0.2.10"), false},
		{"cidr", "192.0.2.0/24", inet("192.0.2.9"), true},
		{"cidr-miss", "192.0.2.0/24", inet("192.0.3.9"), false},
		{"netmask", "192.0.2.0/255.255.255.0", inet("192.0.2.9"), true},
		{"zero-bits", "10.0.0.0/0", inet("203.0.113.7"), true},
		{"bad-mask", "192.0.2.0/nope", inet("192.0.2.9"), false},
		{"family-mismatch", "::ffff:192.0.2.9", inet("192.0.2.9"), false},
		{"ipv6", "2001:db8::/32", inet("2001:db8::9"), true},
		{"multi-token", "10.0.0.1, 192.0.2.0/24", inet("192.0.2.9"), true},
		{"star", "*", inet("203.0.113.7"), true},
		{"undetermined-quirk", "undetermined", inet("203.0.113.7"), true},
		{"unix-token-inet", "unix:", inet("203.0.113.7"), false},
		{"unix-token-path", "unix:", unixPath, true},
		{"unix-star", "*", unixPath, true},
		{"unix-address-token", "192.0.2.9", unixPath, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := proxyPeerAllowed(tc.list, tc.peer); got != tc.want {
				t.Fatalf("proxyPeerAllowed(%q, %+v) = %v, want %v", tc.list, tc.peer, got, tc.want)
			}
		})
	}
}

func TestValidProxyIP(t *testing.T) {
	good := []string{"192.0.2.9", "0.0.0.0", "255.255.255.255", "2001:db8::9", "::1", "::ffff:192.0.2.9"}
	bad := []string{"", "192.0.2", "192.0.2.256", "192.0.2.9/24", "2001:db8::9%eth0", "1.2.3.4.5", "abc"}
	for _, s := range good {
		if !validProxyIP(s) {
			t.Errorf("validProxyIP(%q) = false, want true", s)
		}
	}
	for _, s := range bad {
		if validProxyIP(s) {
			t.Errorf("validProxyIP(%q) = true, want false", s)
		}
	}
}

// 端到端：TCP 直连对端受信任时，PROXY 头必须在 greeting 之前被消费掉，
// 之后的 @RSYNCD 握手照常进行；不受信任的对端则直接被断开。
func TestDaemonProxyProtocolEndToEnd(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/rsyncd.conf"
	if err := os.WriteFile(cfgPath, []byte("[m]\npath = "+dir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseDaemonConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ProxyProtocol = true
	cfg.ProxyProtocolHosts = "127.0.0.1"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := NewDaemonServer(cfg)
	go srv.Serve(ln)

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "PROXY TCP4 198.51.100.7 127.0.0.1 43210 873\r\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "@RSYNCD: 32.0 md5 md4\n"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read greeting after proxy header: %v", err)
	}
	if !strings.HasPrefix(string(buf[:n]), "@RSYNCD: ") {
		t.Fatalf("unexpected reply %q", string(buf[:n]))
	}

	// 未受信任的代理：换一个只信任别处的配置，应直接断开且不回 greeting。
	cfg2, err := ParseDaemonConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg2.ProxyProtocol = true
	cfg2.ProxyProtocolHosts = "192.0.2.1"
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	go NewDaemonServer(cfg2).Serve(ln2)

	conn2, err := net.Dial("tcp", ln2.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(conn2, "PROXY TCP4 198.51.100.7 127.0.0.1 43210 873\r\n"); err != nil {
		t.Fatal(err)
	}
	if n, err := conn2.Read(buf); err == nil {
		t.Fatalf("untrusted proxy peer must be rejected, got %q", string(buf[:n]))
	}
}
