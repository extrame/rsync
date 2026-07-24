// 反向测试：Go 作为 receiver，C rsync 作为 sender
// 用于验证 Go receiver 实现的正确性
// 用法：
//   不带参数  — 非压缩模式
//   -z        — 压缩模式（level 6）
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gosync/gosync/lib/rsync"
	"github.com/gosync/gosync/lib/rsync/cgo_rsync"
)

const (
	sourceDir = "/tmp/gosync_test"
	destDir   = "/tmp/gosync_reverse_recv"
)

func main() {
	compress := flag.Bool("z", false, "enable compression")
	flag.Parse()

	compressLevel := 0
	if *compress {
		compressLevel = 6
	}

	// 准备源目录
	if err := os.RemoveAll(destDir); err != nil {
		fmt.Fprintf(os.Stderr, "remove dest dir: %v\n", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "create dest dir: %v\n", err)
		os.Exit(1)
	}

	// 启动 C rsync server（sender 模式）
	if !cgo_rsync.IsNativeAvailable() {
		fmt.Fprintf(os.Stderr, "cgo native not available\n")
		os.Exit(1)
	}

	srv := cgo_rsync.NewRsyncServer()
	if err := srv.StartNative(sourceDir, true /* sender */, compressLevel); err != nil {
		fmt.Fprintf(os.Stderr, "start native sender: %v\n", err)
		os.Exit(1)
	}
	defer srv.Close()

	// 后台转发 stderr
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := srv.ReadErr(buf)
			if n > 0 {
				fmt.Fprint(os.Stderr, "[C-sender] "+string(buf[:n]))
			}
			if err != nil {
				return
			}
		}
	}()

	// Go receiver
	recv := rsync.NewReceiver(srv, srv, destDir)
	if compressLevel > 0 {
		recv.SetCompressLevel(compressLevel)
	}
	if err := recv.Handshake(); err != nil {
		fmt.Fprintf(os.Stderr, "handshake: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[test] handshake done, proto=%d compress=%v\n", recv.Proto(), compressLevel > 0)

	// 发送 filter rules（receiver 发送给 sender）
	if err := recv.SendFilterRules(); err != nil {
		fmt.Fprintf(os.Stderr, "send filter rules: %v\n", err)
		os.Exit(1)
	}

	// 接收文件
	if err := recv.ReceiveFiles(); err != nil {
		fmt.Fprintf(os.Stderr, "receive files: %v\n", err)
		os.Exit(1)
	}

	// 验证文件
	files, err := os.ReadDir(sourceDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read source dir: %v\n", err)
		os.Exit(1)
	}

	for _, f := range files {
		if f.IsDir() {
			continue
		}
		srcFile := filepath.Join(sourceDir, f.Name())
		dstFile := filepath.Join(destDir, f.Name())

		srcData, err := os.ReadFile(srcFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read source %s: %v\n", f.Name(), err)
			os.Exit(1)
		}

		dstData, err := os.ReadFile(dstFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read dest %s: %v\n", f.Name(), err)
			os.Exit(1)
		}

		if string(srcData) != string(dstData) {
			fmt.Fprintf(os.Stderr, "MISMATCH: %s\n  source: %q\n  dest:   %q\n", f.Name(), srcData, dstData)
			os.Exit(1)
		}

		fmt.Printf("[test] OK: %s (%d bytes)\n", f.Name(), len(srcData))
	}

	fmt.Println("[test] SUCCESS: all files received and verified")
}