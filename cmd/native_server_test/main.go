// 测试场景 7-8：系统 rsync 客户端 -> Go server（通过 cgo bridge）
// 验证文件列表顺序由谁维护
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/gosync/gosync/lib/rsync/cgo_rsync"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintf(os.Stderr, "Usage: %s <server_mode> <src_dir> <dest_dir>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  server_mode: sender | receiver\n")
		os.Exit(1)
	}

	serverMode := os.Args[1]
	srcDir := os.Args[2]
	destDir := os.Args[3]

	isSender := serverMode == "sender"

	// 创建临时文件用于测试
	testDir := "/tmp/gosync_test_server"
	os.RemoveAll(testDir)
	os.MkdirAll(testDir, 0755)

	if isSender {
		// Server 作为 sender，需要有源文件
		// 创建测试文件
		os.MkdirAll(filepath.Join(testDir, "src"), 0755)
		os.WriteFile(filepath.Join(testDir, "src", "file1.txt"), []byte("test file 1\n"), 0644)
		os.WriteFile(filepath.Join(testDir, "src", "file2.txt"), []byte("test file 2\n"), 0644)
		os.MkdirAll(filepath.Join(testDir, "src", "test"), 0755)
		os.WriteFile(filepath.Join(testDir, "src", "test", "file3.txt"), []byte("test file 3\n"), 0644)

		// 启动 C rsync server（sender 模式）
		fmt.Fprintf(os.Stderr, "[TEST] Starting C rsync server (sender mode)...\n")
		server := cgo_rsync.NewRsyncServer()
		if err := server.StartNative(filepath.Join(testDir, "src"), true); err != nil {
			fmt.Fprintf(os.Stderr, "[TEST] Failed to start server: %v\n", err)
			os.Exit(1)
		}
		defer server.Close()

		// 使用系统 rsync 作为客户端连接
		fmt.Fprintf(os.Stderr, "[TEST] Starting system rsync client...\n")
		cmd := exec.Command("rsync", "-avz", "--port=873", "localhost::test", destDir)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr

		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "[TEST] rsync client failed: %v\n", err)
			os.Exit(1)
		}

		fmt.Fprintf(os.Stderr, "[TEST] Success!\n")
	} else {
		// Server 作为 receiver，客户端推送文件
		os.MkdirAll(destDir, 0755)

		// 启动 C rsync server（receiver 模式）
		fmt.Fprintf(os.Stderr, "[TEST] Starting C rsync server (receiver mode)...\n")
		server := cgo_rsync.NewRsyncServer()
		if err := server.StartNative(destDir, false); err != nil {
			fmt.Fprintf(os.Stderr, "[TEST] Failed to start server: %v\n", err)
			os.Exit(1)
		}
		defer server.Close()

		// 使用系统 rsync 作为客户端推送文件
		fmt.Fprintf(os.Stderr, "[TEST] Starting system rsync client...\n")
		cmd := exec.Command("rsync", "-avz", srcDir, "localhost::test")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr

		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "[TEST] rsync client failed: %v\n", err)
			os.Exit(1)
		}

		fmt.Fprintf(os.Stderr, "[TEST] Success!\n")
	}
}