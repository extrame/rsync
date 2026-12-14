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

// acceptPeer 在 ln 上接受一条连接并返回对端描述，测试侧负责拨号。
func acceptPeer(t *testing.T, ln net.Listener) <-chan SocketPeer {
	t.Helper()
	ch := make(chan SocketPeer, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			ch <- SocketPeer{}
			return
		}
		defer conn.Close()
		ch <- DescribePeer(conn)
	}()
	return ch
}

func TestDescribePeerTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := acceptPeer(t, ln)

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	peer := <-ch
	// 双栈监听下对端可能是 ::ffff:127.0.0.1，DescribePeer 必须还原成点分形式。
	if peer.Kind != PeerKindInet || peer.Addr != "127.0.0.1" {
		t.Fatalf("got %+v, want inet/127.0.0.1", peer)
	}
}

func TestDescribePeerUnixPath(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "rsyncd.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := acceptPeer(t, ln)

	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	peer := <-ch
	if peer.Kind != PeerKindUnixPath || peer.Addr != "" {
		t.Fatalf("got %+v, want unix-path with empty addr", peer)
	}
}

// 抽象命名空间只有 Linux 有；这类对端一律归为不可验证。
func TestDescribePeerUnixAbstract(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("abstract unix sockets only exist on linux")
	}
	name := "@gosync-peer-test-" + strconv.Itoa(os.Getpid())
	ln, err := net.Listen("unix", name)
	if err != nil {
		t.Skipf("cannot bind abstract socket: %v", err)
	}
	defer ln.Close()
	ch := acceptPeer(t, ln)

	conn, err := net.Dial("unix", name)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	peer := <-ch
	if peer.Kind != PeerKindUnixAbstract || peer.Addr != "" {
		t.Fatalf("got %+v, want unix-abstract with empty addr", peer)
	}
}
