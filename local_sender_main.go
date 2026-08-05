// 本地 cgo 测试入口：作为 Go sender，通过 cgo bridge 与原生 rsync C server 通信。
// 用来回归测试 NDX/iflags/sum_head 协议握手与文件传输。
//
// 关键：本测试**直接复用** Sender.SendFiles() 高层入口（与生产主类库同一份代码），
// 不在调用方重新编排 NDX 循环、转发、压缩等协议步骤，避免测试与生产逻辑偏差。
//
// 运行：go build -o local_sender_test ./
//      /tmp/gosync_test 准备源文件
//      ./local_sender_test
package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"gitee.com/extrame/rsync/lib/rsync"
	"gitee.com/extrame/rsync/lib/rsync/cgo_rsync"
)

const (
	sourceDir = "/tmp/gosync_test"
	destDir    = "/tmp/test_recv"
)

func main() {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	errChan := make(chan error, 1)
	go func() {
		errChan <- run()
	}()

	select {
	case err := <-errChan:
		if err != nil {
			fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
			os.Exit(1)
		}
	case sig := <-sigChan:
		fmt.Fprintf(os.Stderr, "\nReceived signal %v, shutting down...\n", sig)
		os.Exit(0)
	}
}

func run() error {
	fmt.Println("[test] starting handshake...")

	// 准备目标目录（被 server 写入的位置）
	if err := os.RemoveAll(destDir); err != nil {
		return fmt.Errorf("clean destDir: %w", err)
	}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return fmt.Errorf("mkdir dest: %w", err)
	}

	// 启动 native rsync server（cgo bridge）— receiver 角色，因为 Go 是 sender
	srv := cgo_rsync.NewRsyncServer()
	if !cgo_rsync.IsNativeAvailable() {
		return fmt.Errorf("cgo native not available")
	}
	if err := srv.StartNative(destDir, false /* receiver */, 0); err != nil {
		return fmt.Errorf("start server: %w", err)
	}
	defer srv.Close()

	// 后台读 stderr（来自 C server）
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := srv.ReadErr(buf)
			if n > 0 {
				fmt.Fprint(os.Stderr, "[server] "+string(buf[:n]))
			}
			if err != nil {
				return
			}
		}
	}()

	// 创建 sender 并执行标准握手
	s := rsync.NewSender(srv, srv)
	if err := s.Handshake(); err != nil {
		return fmt.Errorf("handshake: %w", err)
	}
	fmt.Printf("[test] handshake done, proto=%d compatFlags=0x%X seed=%d\n",
		s.Protocol(), s.CompatFlags(), s.ChecksumSeed())

	// 完整复用 Sender.SendFiles() — 测试与生产走同一份代码路径
	// （包含 SendFilterRules、SendFileList、WaitCompression、NDX 循环、
	//   ForwardToReceiver、SendTokens、NDX_DONE、FinishCompression 等所有步骤）
	if err := s.SendFiles(sourceDir); err != nil {
		return fmt.Errorf("send files: %w", err)
	}

	// 等待 server 写入文件
	time.Sleep(300 * time.Millisecond)

	// 验证所有源文件已正确写入 dest
	return verifyFiles(sourceDir, destDir)
}

// verifyFiles 递归对比 source 和 dest 中所有普通文件内容
func verifyFiles(srcRoot, dstRoot string) error {
	return filepath.Walk(srcRoot, func(srcPath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil // 跳过符号链接等
		}
		relPath, err := filepath.Rel(srcRoot, srcPath)
		if err != nil {
			return err
		}
		dstPath := filepath.Join(dstRoot, relPath)

		srcData, err := os.ReadFile(srcPath)
		if err != nil {
			return fmt.Errorf("read source %s: %w", relPath, err)
		}
		dstData, err := os.ReadFile(dstPath)
		if err != nil {
			return fmt.Errorf("read dest %s: %w (expected file at %s)", relPath, err, dstPath)
		}
		if len(srcData) != len(dstData) {
			return fmt.Errorf("size mismatch %s: src=%d dst=%d", relPath, len(srcData), len(dstData))
		}
		if string(srcData) != string(dstData) {
			return fmt.Errorf("content mismatch %s", relPath)
		}
		fmt.Printf("[test] OK: %s (%d bytes)\n", relPath, len(srcData))
		return nil
	})
}
