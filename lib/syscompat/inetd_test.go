//go:build unix

package syscompat

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

// injectStdinSocket 把 conn 的 fd 设为 stdinFile 供 InetdConn 探测，
// 返回还原函数。注意 conn 必须保持打开直到还原后。
func injectStdinSocket(t *testing.T, conn net.Conn) {
	t.Helper()
	file, err := conn.(interface{ File() (*os.File, error) }).File()
	if err != nil {
		t.Fatal(err)
	}
	orig := stdinFile
	stdinFile = func() *os.File { return file }
	t.Cleanup(func() {
		stdinFile = orig
		file.Close()
	})
}

func acceptConn(t *testing.T, ln net.Listener) <-chan net.Conn {
	t.Helper()
	ch := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- nil
			return
		}
		ch <- c
	}()
	return ch
}

func TestInetdConnTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := acceptConn(t, ln)
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-ch
	if server == nil {
		t.Fatal("accept failed")
	}
	defer server.Close()
	injectStdinSocket(t, server)

	conn, ok := InetdConn()
	if !ok {
		t.Fatal("TCP socket on stdin should be detected as inetd")
	}
	defer conn.Close()
	if conn.RemoteAddr() == nil {
		t.Fatal("inetd conn must have a remote address")
	}
	// 复用同一套 DescribePeer：TCP 应识别为 inet。
	if p := DescribePeer(conn); p.Kind != PeerKindInet {
		t.Fatalf("DescribePeer on inetd TCP = %+v, want inet", p)
	}
}

func TestInetdConnUnixPath(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "rsyncd.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := acceptConn(t, ln)
	client, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-ch
	if server == nil {
		t.Fatal("accept failed")
	}
	defer server.Close()
	injectStdinSocket(t, server)

	conn, ok := InetdConn()
	if !ok {
		t.Fatal("named Unix socket on stdin should be detected as inetd")
	}
	defer conn.Close()
	// 命名 Unix 必须被 DescribePeer 识别为 unix-path，这样 unix: ACL 才生效。
	if p := DescribePeer(conn); p.Kind != PeerKindUnixPath {
		t.Fatalf("DescribePeer on inetd unix-path = %+v, want unix-path", p)
	}
}

func TestInetdConnAbstractUnix(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("abstract unix sockets only exist on linux")
	}
	name := "@gosync-inetd-test-" + strconv.Itoa(os.Getpid())
	ln, err := net.Listen("unix", name)
	if err != nil {
		t.Skipf("cannot bind abstract socket: %v", err)
	}
	defer ln.Close()
	ch := acceptConn(t, ln)
	client, err := net.Dial("unix", name)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-ch
	if server == nil {
		t.Fatal("accept failed")
	}
	defer server.Close()
	injectStdinSocket(t, server)

	conn, ok := InetdConn()
	if !ok {
		t.Fatal("abstract Unix socket on stdin should be detected as inetd")
	}
	defer conn.Close()
	if p := DescribePeer(conn); p.Kind != PeerKindUnixAbstract {
		t.Fatalf("DescribePeer on inetd abstract = %+v, want unix-abstract", p)
	}
}

func TestInetdConnPipeRejected(t *testing.T) {
	// 管道不是 socket，InetdConn 必须拒绝（走正常 TCP listen）。
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	orig := stdinFile
	stdinFile = func() *os.File { return r }
	defer func() { stdinFile = orig }()

	if conn, ok := InetdConn(); ok {
		conn.Close()
		t.Fatal("pipe on stdin must not be detected as inetd")
	}
}
