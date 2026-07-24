// SSH localhost 测试：系统 rsync 客户端 -> Go server
// 通过 --rsh 选项启动 Go server
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/gosync/gosync/lib/rsync"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "Usage: %s <mode> [args...]\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  mode: server-sender | server-receiver | client-test\n")
		os.Exit(1)
	}

	// 检测是否由 rsync 通过 --rsh 启动
	// rsync --rsh 启动的命令格式：
	//   <program> localhost rsync --server [--sender] . <path>
	// 检测 os.Args 中是否有 "rsync" 和 "--server"
	isRsyncServer := false
	isSender := false
	pathIdx := -1

	for i, arg := range os.Args {
		if arg == "rsync" && i+1 < len(os.Args) && os.Args[i+1] == "--server" {
			isRsyncServer = true
			for j := i + 2; j < len(os.Args); j++ {
				if os.Args[j] == "--sender" {
					isSender = true
				}
				if os.Args[j] == "." && j+1 < len(os.Args) {
					pathIdx = j + 1
					break
				}
			}
			break
		}
	}

	if isRsyncServer {
		var dir string
		if pathIdx >= 0 && pathIdx < len(os.Args) {
			dir = os.Args[pathIdx]
		}

		// 将 stderr 重定向到日志文件，避免干扰 rsync 协议
		logFile, err := os.OpenFile("/tmp/gosync_server.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err == nil {
			os.Stderr = logFile
		}

		if isSender {
			fmt.Fprintf(os.Stderr, "[RSYNC_SERVER] running as sender, dir=%s\n", dir)
			server := rsync.NewServerSender(os.Stdin, os.Stdout, dir)
			if err := server.Run(); err != nil {
				fmt.Fprintf(os.Stderr, "[RSYNC_SERVER] error: %v\n", err)
				os.Exit(1)
			}
		} else {
			fmt.Fprintf(os.Stderr, "[RSYNC_SERVER] running as receiver, dir=%s\n", dir)
			server := rsync.NewServerReceiver(os.Stdin, os.Stdout, dir)
			if err := server.Run(); err != nil {
				fmt.Fprintf(os.Stderr, "[RSYNC_SERVER] error: %v\n", err)
				os.Exit(1)
			}
		}
		return
	}

	mode := os.Args[1]

	switch mode {
	case "server-sender":
		runServerSender()
	case "server-receiver":
		runServerReceiver()
	case "client-test":
		runClientTest()
	default:
		fmt.Fprintf(os.Stderr, "Unknown mode: %s\n", mode)
		os.Exit(1)
	}
}

// runServerSender: Go 作为 server sender，等待客户端连接
// 通过 stdin/stdout 与客户端通信
func runServerSender() {
	fmt.Fprintf(os.Stderr, "[SERVER] Running as sender (server mode)\n")

	// 解析 rsync 命令行参数
	// rsync 会执行: <rsh> <host> "rsync --server --sender . <path>"
	// 我们需要从命令行参数中提取路径
	if len(os.Args) < 4 {
		fmt.Fprintf(os.Stderr, "[SERVER] Usage: %s server-sender . <path>\n", os.Args[0])
		os.Exit(1)
	}

	srcDir := os.Args[3]
	fmt.Fprintf(os.Stderr, "[SERVER] Source directory: %s\n", srcDir)

	// 启动 server sender
	server := rsync.NewServerSender(os.Stdin, os.Stdout, srcDir)
	if err := server.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "[SERVER] Error: %v\n", err)
		os.Exit(1)
	}
}

// runServerReceiver: Go 作为 server receiver，等待客户端连接
// 通过 stdin/stdout 与客户端通信
func runServerReceiver() {
	fmt.Fprintf(os.Stderr, "[SERVER] Running as receiver (server mode)\n")

	// 解析 rsync 命令行参数
	// rsync 会执行: <rsh> <host> "rsync --server . <path>"
	if len(os.Args) < 4 {
		fmt.Fprintf(os.Stderr, "[SERVER] Usage: %s server-receiver . <path>\n", os.Args[0])
		os.Exit(1)
	}

	destDir := os.Args[3]
	fmt.Fprintf(os.Stderr, "[SERVER] Destination directory: %s\n", destDir)

	// 启动 server receiver
	server := rsync.NewServerReceiver(os.Stdin, os.Stdout, destDir)
	if err := server.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "[SERVER] Error: %v\n", err)
		os.Exit(1)
	}
}

// runClientTest: 使用系统 rsync 通过 SSH localhost 连接 Go server
func runClientTest() {
	fmt.Fprintf(os.Stderr, "[CLIENT] Testing with system rsync client\n")

	// 创建测试目录
	testDir := "/tmp/gosync_ssh_test"
	srcDir := filepath.Join(testDir, "src")
	destDir := filepath.Join(testDir, "dest")

	os.RemoveAll(testDir)
	os.MkdirAll(srcDir, 0755)
	os.MkdirAll(destDir, 0755)

	// 创建测试文件
	os.WriteFile(filepath.Join(srcDir, "file1.txt"), []byte("test file 1\n"), 0644)
	os.WriteFile(filepath.Join(srcDir, "file2.txt"), []byte("test file 2\n"), 0644)

	// 测试场景 1：系统 rsync 作为 sender，Go 作为 receiver
	fmt.Fprintf(os.Stderr, "[CLIENT] Test 1: system rsync (sender) -> Go server (receiver)\n")

	// 使用 --rsh 启动我们的 Go server
	// rsync 会执行: <rsh-command> <host> "rsync --server . <dest>"
	// 我们让 rsh 命令直接启动 Go server receiver
	serverCmd := fmt.Sprintf("%s server-receiver", os.Args[0])

	cmd := exec.Command("rsync", "-avz",
		"--rsh="+serverCmd,
		srcDir+"/",
		"localhost:"+destDir)

	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "[CLIENT] Test 1 failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "[CLIENT] Test 1 succeeded!\n")

	// 测试场景 2：系统 rsync 作为 receiver，Go 作为 sender
	fmt.Fprintf(os.Stderr, "[CLIENT] Test 2: Go server (sender) -> system rsync (receiver)\n")

	os.RemoveAll(destDir)
	os.MkdirAll(destDir, 0755)

	serverCmd = fmt.Sprintf("%s server-sender", os.Args[0])

	cmd = exec.Command("rsync", "-avz",
		"--rsh="+serverCmd,
		"localhost:"+srcDir+"/",
		destDir)

	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "[CLIENT] Test 2 failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "[CLIENT] Test 2 succeeded!\n")
	fmt.Fprintf(os.Stderr, "[CLIENT] All tests passed!\n")
}