// 测试：验证文件列表顺序由谁维护
// 场景：Go sender/receiver 作为 server，通过 stdin/stdout 与系统 rsync 通信
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gosync/gosync/lib/rsync"
	"github.com/gosync/gosync/lib/rsync/cgo_rsync"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintf(os.Stderr, "Usage: %s <test_mode> <src_dir> [dest_dir]\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  test_mode: sender_client | receiver_client | sender_server | receiver_server\n")
		os.Exit(1)
	}

	testMode := os.Args[1]
	srcDir := os.Args[2]
	var destDir string
	if len(os.Args) > 3 {
		destDir = os.Args[3]
	}

	switch testMode {
	case "sender_client":
		// Go sender 作为 client，C receiver 作为 server
		testGoSenderClient(srcDir, destDir)
	case "receiver_client":
		// Go receiver 作为 client，C sender 作为 server
		testGoReceiverClient(srcDir, destDir)
	case "sender_server":
		// Go sender 作为 server，C receiver 作为 client
		testGoSenderServer(srcDir)
	case "receiver_server":
		// Go receiver 作为 server，C sender 作为 client
		testGoReceiverServer(srcDir, destDir)
	default:
		fmt.Fprintf(os.Stderr, "Unknown test mode: %s\n", testMode)
		os.Exit(1)
	}
}

// testGoSenderClient: Go sender (client) -> C receiver (server)
// 场景 1: Go sender 发送文件列表，C receiver 接收
// 验证：文件列表顺序由 sender 维护，receiver 必须按照 sender 的顺序处理
func testGoSenderClient(srcDir, destDir string) {
	fmt.Fprintf(os.Stderr, "[TEST] === Go sender (client) -> C receiver (server) ===\n")

	// 启动 C rsync server (receiver 模式)
	server := cgo_rsync.NewRsyncServer()
	if err := server.StartNative(destDir, false); err != nil {
		fmt.Fprintf(os.Stderr, "[TEST] Failed to start C server: %v\n", err)
		os.Exit(1)
	}
	defer server.Close()

	// Go sender 通过 server 的 stdin/stdout 通信
	// 创建 pipe 连接
	pr1, pw1, _ := os.Pipe() // Go -> C
	pr2, pw2, _ := os.Pipe() // C -> Go

	// 服务器端已经在 cgo_rsync 中启动，通过 stdin/stdout 通信
	// 我们需要使用 Go sender 连接到这个 server

	// 创建 Go sender
	sender := rsync.NewSender(pr2, pw1)
	sender.EnableRawLog()

	// 执行 handshake
	if err := sender.Handshake(); err != nil {
		fmt.Fprintf(os.Stderr, "[TEST] Sender handshake failed: %v\n", err)
		os.Exit(1)
	}

	// 发送文件列表
	files, err := rsync.CollectFilesToSend(srcDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[TEST] Collect files failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "[TEST] Sending file list (%d files):\n", len(files))
	for i, f := range files {
		fmt.Fprintf(os.Stderr, "[TEST]   [%d] %s\n", i, f.Name)
	}

	if err := sender.SendFileList(files); err != nil {
		fmt.Fprintf(os.Stderr, "[TEST] Send file list failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "[TEST] File list sent successfully\n")
}

// testGoReceiverClient: Go receiver (client) -> C sender (server)
// 场景 2: C sender 发送文件列表，Go receiver 接收
// 验证：文件列表顺序由 sender 维护，receiver 必须按照 sender 的顺序处理
func testGoReceiverClient(srcDir, destDir string) {
	fmt.Fprintf(os.Stderr, "[TEST] === Go receiver (client) -> C sender (server) ===\n")

	// 启动 C rsync server (sender 模式)
	server := cgo_rsync.NewRsyncServer()
	if err := server.StartNative(srcDir, true); err != nil {
		fmt.Fprintf(os.Stderr, "[TEST] Failed to start C server: %v\n", err)
		os.Exit(1)
	}
	defer server.Close()

	// Go receiver 通过 server 的 stdin/stdout 通信
	// 这需要直接使用 server 的 Read/Write 方法

	// 创建 Go receiver
	receiver := rsync.NewReceiver(nil, nil, destDir)
	// 使用 pipe 连接

	fmt.Fprintf(os.Stderr, "[TEST] This test requires pipe redirection - not yet implemented\n")
}

// testGoSenderServer: Go sender (server) -> C receiver (client)
// 场景 7: 系统 rsync 作为 client (receiver)，Go sender 作为 server
// 验证：文件列表顺序由 sender 维护
func testGoSenderServer(srcDir string) {
	fmt.Fprintf(os.Stderr, "[TEST] === Go sender (server) -> C receiver (client) ===\n")

	// 创建测试数据
	testDir := "/tmp/gosync_sender_server_test"
	os.RemoveAll(testDir)
	os.MkdirAll(testDir, 0755)

	// 创建测试文件
	os.WriteFile(filepath.Join(testDir, "file1.txt"), []byte("test file 1\n"), 0644)
	os.WriteFile(filepath.Join(testDir, "file2.txt"), []byte("test file 2\n"), 0644)
	os.MkdirAll(filepath.Join(testDir, "test"), 0755)
	os.WriteFile(filepath.Join(testDir, "test", "file3.txt"), []byte("test file 3\n"), 0644)

	// Go sender 作为 server，通过 stdin/stdout 通信
	// 这需要实现 Go sender 的 server 模式

	fmt.Fprintf(os.Stderr, "[TEST] This test requires Go sender server implementation - not yet implemented\n")
}

// testGoReceiverServer: Go receiver (server) -> C sender (client)
// 场景 8: 系统 rsync 作为 client (sender)，Go receiver 作为 server
// 验证：文件列表顺序由 sender 维护
func testGoReceiverServer(srcDir, destDir string) {
	fmt.Fprintf(os.Stderr, "[TEST] === Go receiver (server) -> C sender (client) ===\n")

	// Go receiver 作为 server，通过 stdin/stdout 通信
	// 这需要实现 Go receiver 的 server 模式

	fmt.Fprintf(os.Stderr, "[TEST] This test requires Go receiver server implementation - not yet implemented\n")
}

// waitForServer 等待服务器启动
func waitForServer(timeout time.Duration) error {
	time.Sleep(timeout)
	return nil
}