// 本地 cgo 测试入口：作为 Go sender，通过 cgo bridge 与原生 rsync C server 通信。
// 用来回归测试 NDX/iflags/sum_head 协议握手与文件传输。
//
// 运行：go build -o local_sender_test ./
//      /tmp/gosync_test_dst 准备为空目录
//      ./local_sender_test
package main

import (
	"bytes"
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
	sourceFile = "/tmp/gosync_test/test.txt"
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

	// 启动 native rsync server（cgo bridge）
	srv := cgo_rsync.NewRsyncServer()
	if !cgo_rsync.IsNativeAvailable() {
		return fmt.Errorf("cgo native not available")
	}
	if err := srv.StartNative(destDir, false /* receiver */, 6); err != nil {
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

	// 收集文件
	data, err := os.ReadFile(sourceFile)
	if err != nil {
		return fmt.Errorf("read source: %w", err)
	}
	info, err := os.Stat(sourceFile)
	if err != nil {
		return fmt.Errorf("stat source: %w", err)
	}
	files := []rsync.FileToSend{
		{
			Name:    filepath.Base(sourceFile),
			Size:    info.Size(),
			Mode:    0x8000 | uint32(info.Mode().Perm()), // S_IFREG | unix perms
			ModTime: info.ModTime().Unix(),
			Data:    data,
		},
	}

	fmt.Println("[test] sending filter rules...")
	if err := s.SendFilterRules(); err != nil {
		return fmt.Errorf("send filter rules: %w", err)
	}
	fmt.Println("[test] filter rules sent")

	fmt.Printf("[test] sending file list (%d files)...\n", len(files))
	if err := s.SendFileList(files); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}
	if err := s.Flush(); err != nil {
		return fmt.Errorf("flush file list: %w", err)
	}
	fmt.Println("[test] file list sent")

	if err := s.WaitCompression(); err != nil {
		return fmt.Errorf("wait compression: %w", err)
	}
	fmt.Println("[test] compression done (or skipped)")

	// NDX 循环
	s.EnableRawLog()
	for {
		ndx, err := s.ReadNdx()
		if err != nil {
			return fmt.Errorf("read ndx: %w", err)
		}
		fmt.Printf("[test] got ndx=%d mplex_remaining=%d rawlog=%x\n", ndx, s.MplexBufRemaining(), s.GetRawLog())
		if ndx == rsync.NDX_DONE {
			fmt.Println("[test] NDX_DONE")
			// 转发 NDX_DONE 给 receiver
			// NDX_DONE 编码为单字节 0x00（不更新 prev 状态）
			if _, err := rsync.WriteMultiplexed(s.Writer(), []byte{0x00}); err != nil {
				return fmt.Errorf("forward NDX_DONE: %w", err)
			}
			if err := s.Flush(); err != nil {
				return fmt.Errorf("flush NDX_DONE: %w", err)
			}
			break
		}
		if ndx < 0 {
			return fmt.Errorf("unexpected ndx=%d", ndx)
		}
		if int(ndx) >= len(files) {
			return fmt.Errorf("ndx %d out of range (max %d)", ndx, len(files)-1)
		}

		// 关键：protocol >= 29 时 generator 在 NDX 后写 iflags
		var iflags uint16
		if s.Protocol() >= 29 {
			var err error
			iflags, err = s.ReadIflags()
			if err != nil {
				return fmt.Errorf("read iflags: %w", err)
			}
			fmt.Printf("[test] got iflags=0x%04X mplex_remaining=%d\n", iflags, s.MplexBufRemaining())
		}

		fmt.Printf("[test] about to read sum_head, mplex_remaining=%d\n", s.MplexBufRemaining())
		meta, err := s.ReadBlockMetadata()
		if err != nil {
			return fmt.Errorf("read block metadata: %w", err)
		}
		fmt.Printf("[test] got meta: count=%d blength=%d s2length=%d remainder=%d\n",
			meta.Count, meta.BlockLength, meta.S2Length, meta.Remainder)

		// 【关键】sender 必须转发 NDX+iflags+sum_head 给 receiver！
		// 参考 sender.c:442-443:
		//   write_ndx_and_attrs(f_out, ndx, iflags, ...);
		//   write_sum_head(f_xfer, s);
		// receiver 的 f_in=socket(stdin) 是 multiplexed 输入，
		// 所以这些数据必须用 multiplexed MSG_DATA 帧包装。
		if err := s.ForwardToReceiver(ndx, iflags, meta); err != nil {
			return fmt.Errorf("forward to receiver: %w", err)
		}
		fmt.Printf("[test] forwarded NDX+iflags+sum_head to receiver\n")
		if err := s.Flush(); err != nil {
			return fmt.Errorf("flush after forward: %w", err)
		}

		if err := s.SendTokens(meta, files[ndx].Data); err != nil {
			return fmt.Errorf("send tokens: %w", err)
		}
		if err := s.Flush(); err != nil {
			return fmt.Errorf("flush: %w", err)
		}
		fmt.Printf("[test] sent tokens for %s (%d bytes)\n", files[ndx].Name, len(files[ndx].Data))
	}

	if err := s.FinishCompression(); err != nil {
		return fmt.Errorf("finish compression: %w", err)
	}

	// 等待 server 写入文件
	time.Sleep(300 * time.Millisecond)
	destFile := filepath.Join(destDir, filepath.Base(sourceFile))
	written, err := os.ReadFile(destFile)
	if err != nil {
		return fmt.Errorf("read dest: %w (expected file at %s)", err, destFile)
	}
	if !bytes.Equal(written, data) {
		return fmt.Errorf("content mismatch: wrote %d bytes, expected %d", len(written), len(data))
	}
	fmt.Printf("[test] SUCCESS: %s written correctly (%d bytes)\n", destFile, len(written))
	return nil
}