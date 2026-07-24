// 测试入口：分阶段验证 SSH 模式。
//
// 用法：
//   cgo   — 用 cgo_rsync 启 native server 作为对端（不带 SSH）
//   ssh   — 走 SSH 连接到远端 rsync server
//   cgo-z — cgo + 压缩模式
//   ssh-z — ssh + 压缩模式
//
// 当前阶段只跑 cgo 与 ssh，分别带 -z/不带 -z，定位卡死点。
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gosync/gosync/lib/rsync"
	"github.com/gosync/gosync/lib/rsync/cgo_rsync"
)

func init() {
	// 调试：把 stderr 重定向到文件，方便 SSH 模式下查看
	if f, err := os.OpenFile("/tmp/gosync_ssh.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
		os.Stderr = f
	}
}

const (
	sourceDir = "/tmp/gosync_test"

	// SSH 模式参数
	remoteHost = "47.109.128.228"
	remotePort = 4322
	remoteUser = "root"
	remotePath = "/tmp/gosync_test_recv"

	// cgo 模式参数
	cgoDestDir = "/tmp/test_recv"
)

func main() {
	mode := flag.String("mode", "cgo", "cgo or ssh")
	compress := flag.Bool("z", false, "enable compression")
	deleteFlag := flag.Bool("delete", false, "enable --delete")
	flag.Parse()

	if err := run(*mode, *compress, *deleteFlag); err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
		os.Exit(1)
	}
}

func run(mode string, compress bool, deleteMode bool) error {
	fmt.Fprintf(os.Stderr, "[test] mode=%s compress=%v delete=%v\n", mode, compress, deleteMode)

	var (
		reader    io.Reader
		writer    io.Writer
		cleanup   func() error
		protocolP *rsync.Protocol
	)

	switch mode {
	case "cgo":
		if err := os.RemoveAll(cgoDestDir); err != nil {
			return err
		}
		if err := os.MkdirAll(cgoDestDir, 0755); err != nil {
			return err
		}
		srv := cgo_rsync.NewRsyncServer()
		if !cgo_rsync.IsNativeAvailable() {
			return fmt.Errorf("cgo native not available")
		}
		compressLevel := 0
		if compress {
			compressLevel = 6
		}
		if err := srv.StartNative(cgoDestDir, false /* receiver */, compressLevel); err != nil {
			return fmt.Errorf("start server: %w", err)
		}
		// 后台把 cgo server stderr 转发到我们 stderr
		go func() {
			buf := make([]byte, 4096)
			for {
				n, err := srv.ReadErr(buf)
				if n > 0 {
					fmt.Fprint(os.Stderr, "[cgo-stderr] "+string(buf[:n]))
				}
				if err != nil {
					return
				}
			}
		}()
		reader = srv
		writer = srv
		cleanup = srv.Close
	case "ssh":
		sshCfg := &rsync.SSHConfig{
			User: remoteUser,
			Host: remoteHost,
			Port: remotePort,
		}
		protocolP = rsync.NewProtocol()
		// 启用 archive 模式，验证 uid/gid 和 id list 功能
		protocolP.SetArchive(true)
		protocolP.SetCompress(compress)
		protocolP.SetDelete(deleteMode)
		if err := protocolP.Connect(sshCfg, remotePath, true); err != nil {
			return fmt.Errorf("protocol connect: %w", err)
		}
		reader = protocolP.GetReader()
		writer = protocolP.GetWriter()
		cleanup = protocolP.Close
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
	if cleanup != nil {
		defer cleanup()
	}

	// 创建 sender 并握手
	s := rsync.NewSender(reader, writer)
	if mode == "ssh" {
		// SSH 模式：protocolP.Connect 内部已握手，把协商结果传给 sender
		s.SetProto(protocolP.Proto())
		s.SetCompatFlags(protocolP.CompatFlags())
		s.SetChecksumSeed(protocolP.ChecksumSeed())
		// SSH 模式：使用与 server 端相同的 archive 设置
		s.SetArchive(protocolP.Archive())
		s.SetDelete(protocolP.Delete())
	} else {
		// cgo 模式：sender 自己 handshake
		if err := s.Handshake(); err != nil {
			return fmt.Errorf("handshake: %w", err)
		}
	}
	fmt.Fprintf(os.Stderr, "[test] handshake done, proto=%d compatFlags=0x%X seed=%d\n",
		s.Protocol(), s.CompatFlags(), s.ChecksumSeed())

	if compress {
		s.SetCompressLevel(6)
	}

	// 收集文件
	files, err := rsync.CollectFilesToSend(sourceDir)
	if err != nil {
		return fmt.Errorf("collect files: %w", err)
	}
	fmt.Fprintf(os.Stderr, "[test] collected %d files\n", len(files))

	fmt.Fprintln(os.Stderr, "[test] sending filter rules...")
	if err := s.SendFilterRules(); err != nil {
		return fmt.Errorf("send filter rules: %w", err)
	}

	fmt.Fprintf(os.Stderr, "[test] sending file list (%d files)...\n", len(files))
	if err := s.SendFileList(files); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}
	if err := s.Flush(); err != nil {
		return fmt.Errorf("flush file list: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[test] file list sent")

	if err := s.WaitCompression(); err != nil {
		return fmt.Errorf("wait compression: %w", err)
	}
	fmt.Fprintln(os.Stderr, "[test] compression done (or skipped)")

	s.EnableRawLog()
	// SSH 模式和 cgo 模式的 server 端架构相同：
	//   do_server_recv → do_recv → fork generator(parent) + receiver(child)
	//   - generator 通过 socket 写端向 sender 发 NDX+iflags+sum_head
	//   - receiver 通过 socket 读端读 sender 发来的 NDX+iflags+sum_head+token
	// 所以 Go sender 应统一走 cgoModeRun 流程：从 generator 读 NDX，转发给 receiver，发 token。
	return cgoModeRun(s, files, mode)
}

// cgoModeRun 从 server 端 generator 读 NDX+iflags+sum_head，转发给 receiver，再发 token。
// cgo 模式和 SSH 模式共用此流程。
func cgoModeRun(s *rsync.Sender, files []rsync.FileToSend, mode string) error {
	for {
		fmt.Fprintf(os.Stderr, "[test] waiting for NDX...\n")
		ndx, err := s.ReadNdx()
		if err != nil {
			return fmt.Errorf("read ndx: %w", err)
		}
		fmt.Fprintf(os.Stderr, "[test] got ndx=%d mplex_remaining=%d rawlog=%x\n",
			ndx, s.MplexBufRemaining(), s.GetRawLog())

		if ndx == rsync.NDX_DONE {
			fmt.Fprintln(os.Stderr, "[test] NDX_DONE")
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
		// NDX=0 对应 "." 目录条目（在 SendFileList 中自动添加）
		// NDX>0 对应 files[ndx-1]
		var fileData []byte
		var fileName string
		if ndx == 0 {
			fileName = "."
		} else {
			idx := int(ndx) - 1
			if idx >= len(files) {
				return fmt.Errorf("ndx %d out of range (max %d)", ndx, len(files))
			}
			fileData = files[idx].Data
			fileName = files[idx].Name
		}

		var iflags uint16
		if s.Protocol() >= 29 {
			iflags, err = s.ReadIflags()
			if err != nil {
				return fmt.Errorf("read iflags: %w", err)
			}
			fmt.Fprintf(os.Stderr, "[test] got iflags=0x%04X mplex_remaining=%d\n",
				iflags, s.MplexBufRemaining())
		}

		// 目录条目（iflags 不含 ITEM_TRANSFER）：
		// 只转发 NDX+iflags，不读 sum_head，不发 token
		// 参考 sender.c:292-311
		if iflags&rsync.ITEM_TRANSFER == 0 {
			if err := s.ForwardToReceiver(ndx, iflags, nil); err != nil {
				return fmt.Errorf("forward to receiver: %w", err)
			}
			if err := s.Flush(); err != nil {
				return fmt.Errorf("flush after forward: %w", err)
			}
			fmt.Fprintf(os.Stderr, "[test] skipped transfer for %s (iflags=0x%04X)\n",
				fileName, iflags)
			continue
		}

		meta, err := s.ReadBlockMetadata()
		if err != nil {
			return fmt.Errorf("read block metadata: %w", err)
		}
		fmt.Fprintf(os.Stderr, "[test] got meta: count=%d blength=%d s2length=%d remainder=%d\n",
			meta.Count, meta.BlockLength, meta.S2Length, meta.Remainder)

		if err := s.ForwardToReceiver(ndx, iflags, meta); err != nil {
			return fmt.Errorf("forward to receiver: %w", err)
		}
		if err := s.Flush(); err != nil {
			return fmt.Errorf("flush after forward: %w", err)
		}

		if err := s.SendTokens(meta, fileData); err != nil {
			return fmt.Errorf("send tokens: %w", err)
		}
		if err := s.Flush(); err != nil {
			return fmt.Errorf("flush: %w", err)
		}
		fmt.Fprintf(os.Stderr, "[test] sent tokens for %s (%d bytes)\n",
			fileName, len(fileData))
	}

	if err := s.FinishCompression(); err != nil {
		return fmt.Errorf("finish compression: %w", err)
	}

	// cgo 模式：检查文件被正确写入
	if mode == "cgo" {
		time.Sleep(300 * time.Millisecond)
		for _, f := range files {
			destFile := filepath.Join(cgoDestDir, f.Name)
			written, err := os.ReadFile(destFile)
			if err != nil {
				return fmt.Errorf("read dest %s: %w", destFile, err)
			}
			if string(written) != string(f.Data) {
				return fmt.Errorf("content mismatch for %s: wrote %d bytes, expected %d",
					f.Name, len(written), len(f.Data))
			}
			fmt.Fprintf(os.Stderr, "[test] OK %s (%d bytes)\n", f.Name, len(written))
		}
	}

	fmt.Fprintf(os.Stderr, "[test] SUCCESS: all files synced\n")
	return nil
}