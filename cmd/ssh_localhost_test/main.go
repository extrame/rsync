// SSH localhost 测试：Go sender 作为 client，通过 SSH localhost 连接到系统 rsync server
// 验证文件能否成功推送到系统 rsync server
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/gosync/gosync/lib/rsync"
)

const (
	sourceDir = "/tmp/gosync_test"
	// SSH 模式参数
	sshUser  = "liuming"
	sshHost  = "localhost"
	sshPort  = 22
	sshPath  = "/tmp/gosync_test_ssh_recv"

	// rsync 远程路径模式参数
	rshModePath = "/tmp/gosync_test_rsh_recv"
)

func main() {
	mode := flag.String("mode", "ssh", "ssh or rsh")
	flag.Parse()

	if err := run(*mode); err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
		os.Exit(1)
	}
}

func run(mode string) error {
	fmt.Printf("[test] mode=%s\n", mode)

	switch mode {
	case "rsh":
		return runRSHMode()
	case "ssh":
		return runSSHMode()
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
}

// runRSHMode: 使用 --rsh 直接启动系统 rsync server
// 这是最简单的测试，不依赖 SSH 服务
func runRSHMode() error {
	// 清理目标目录
	if err := os.RemoveAll(rshModePath); err != nil {
		return err
	}
	if err := os.MkdirAll(rshModePath, 0755); err != nil {
		return err
	}

	// 使用 Go sender 通过 stdin/stdout 与系统 rsync 通信
	// rsync --server 期望参数: rsync --server --sender . <path>
	cmd := exec.Command("rsync", "--server", "--sender", ".", rshModePath)
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start rsync: %w", err)
	}

	// 创建 Go sender
	s := rsync.NewSender(stdout, stdin)

	fmt.Println("[test] starting handshake...")
	if err := s.Handshake(); err != nil {
		cmd.Process.Kill()
		return fmt.Errorf("handshake: %w", err)
	}
	fmt.Printf("[test] handshake done, proto=%d compatFlags=0x%X seed=%d\n",
		s.Protocol(), s.CompatFlags(), s.ChecksumSeed())

	// 收集文件
	files, err := rsync.CollectFilesToSend(sourceDir)
	if err != nil {
		cmd.Process.Kill()
		return fmt.Errorf("collect files: %w", err)
	}
	fmt.Printf("[test] collected %d files\n", len(files))

	fmt.Println("[test] sending filter rules...")
	if err := s.SendFilterRules(); err != nil {
		cmd.Process.Kill()
		return fmt.Errorf("send filter rules: %w", err)
	}

	fmt.Printf("[test] sending file list (%d files)...\n", len(files))
	if err := s.SendFileList(files); err != nil {
		cmd.Process.Kill()
		return fmt.Errorf("send file list: %w", err)
	}
	if err := s.Flush(); err != nil {
		cmd.Process.Kill()
		return fmt.Errorf("flush file list: %w", err)
	}
	fmt.Println("[test] file list sent")

	// 等待 NDX 并发送 tokens
	for {
		fmt.Fprintf(os.Stderr, "[test] waiting for NDX...\n")
		ndx, err := s.ReadNdx()
		if err != nil {
			cmd.Process.Kill()
			return fmt.Errorf("read ndx: %w", err)
		}
		fmt.Printf("[test] got ndx=%d\n", ndx)

		if ndx == rsync.NDX_DONE {
			fmt.Println("[test] NDX_DONE")
			break
		}
		if ndx < 0 {
			cmd.Process.Kill()
			return fmt.Errorf("unexpected ndx=%d", ndx)
		}
		if int(ndx) >= len(files) {
			cmd.Process.Kill()
			return fmt.Errorf("ndx %d out of range (max %d)", ndx, len(files)-1)
		}

		if s.Protocol() >= 29 {
			_, err = s.ReadIflags()
			if err != nil {
				cmd.Process.Kill()
				return fmt.Errorf("read iflags: %w", err)
			}
		}

		meta, err := s.ReadBlockMetadata()
		if err != nil {
			cmd.Process.Kill()
			return fmt.Errorf("read block metadata: %w", err)
		}
		fmt.Printf("[test] got meta: count=%d blength=%d\n", meta.Count, meta.BlockLength)

		if err := s.SendTokens(meta, files[ndx].Data); err != nil {
			cmd.Process.Kill()
			return fmt.Errorf("send tokens: %w", err)
		}
		if err := s.Flush(); err != nil {
			cmd.Process.Kill()
			return fmt.Errorf("flush: %w", err)
		}
		fmt.Printf("[test] sent tokens for %s (%d bytes)\n",
			files[ndx].Name, len(files[ndx].Data))
	}

	if err := cmd.Wait(); err != nil {
		fmt.Fprintf(os.Stderr, "[test] rsync exit: %v\n", err)
	}

	// 验证文件
	for _, f := range files {
		destFile := filepath.Join(rshModePath, f.Name)
		written, err := os.ReadFile(destFile)
		if err != nil {
			return fmt.Errorf("read dest %s: %w", destFile, err)
		}
		if string(written) != string(f.Data) {
			return fmt.Errorf("content mismatch for %s: wrote %q, expected %q",
				f.Name, written, f.Data)
		}
		fmt.Printf("[test] OK %s (%d bytes)\n", f.Name, len(written))
	}

	fmt.Printf("[test] SUCCESS: all files synced via rsh mode\n")
	return nil
}

// runSSHMode: 通过 SSH 连接到本机
func runSSHMode() error {
	// 清理目标目录
	if err := os.RemoveAll(sshPath); err != nil {
		return err
	}
	if err := os.MkdirAll(sshPath, 0755); err != nil {
		return err
	}

	sshCfg := &rsync.SSHConfig{
		User: sshUser,
		Host: sshHost,
		Port: sshPort,
	}
	protocolP := rsync.NewProtocol()
	protocolP.SetArchive(true)
	if err := protocolP.Connect(sshCfg, sshPath, true); err != nil {
		return fmt.Errorf("protocol connect: %w", err)
	}
	defer protocolP.Close()

	reader := protocolP.GetReader()
	writer := protocolP.GetWriter()

	// 创建 sender 并握手（SSH 模式：protocolP.Connect 内部已握手）
	s := rsync.NewSender(reader, writer)
	s.SetProto(protocolP.Proto())
	s.SetCompatFlags(protocolP.CompatFlags())
	s.SetChecksumSeed(protocolP.ChecksumSeed())

	fmt.Printf("[test] handshake done, proto=%d compatFlags=0x%X seed=%d\n",
		s.Protocol(), s.CompatFlags(), s.ChecksumSeed())

	// 收集文件
	files, err := rsync.CollectFilesToSend(sourceDir)
	if err != nil {
		return fmt.Errorf("collect files: %w", err)
	}
	fmt.Printf("[test] collected %d files\n", len(files))

	fmt.Println("[test] sending filter rules...")
	if err := s.SendFilterRules(); err != nil {
		return fmt.Errorf("send filter rules: %w", err)
	}

	fmt.Printf("[test] sending file list (%d files)...\n", len(files))
	if err := s.SendFileList(files); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}
	if err := s.Flush(); err != nil {
		return fmt.Errorf("flush file list: %w", err)
	}
	fmt.Println("[test] file list sent")

	// 等待 NDX 并发送 tokens
	for {
		fmt.Fprintf(os.Stderr, "[test] waiting for NDX...\n")
		ndx, err := s.ReadNdx()
		if err != nil {
			return fmt.Errorf("read ndx: %w", err)
		}
		fmt.Printf("[test] got ndx=%d\n", ndx)

		if ndx == rsync.NDX_DONE {
			fmt.Println("[test] NDX_DONE")
			break
		}
		if ndx < 0 {
			return fmt.Errorf("unexpected ndx=%d", ndx)
		}
		if int(ndx) >= len(files) {
			return fmt.Errorf("ndx %d out of range (max %d)", ndx, len(files)-1)
		}

		if s.Protocol() >= 29 {
			_, err = s.ReadIflags()
			if err != nil {
				return fmt.Errorf("read iflags: %w", err)
			}
		}

		meta, err := s.ReadBlockMetadata()
		if err != nil {
			return fmt.Errorf("read block metadata: %w", err)
		}
		fmt.Printf("[test] got meta: count=%d blength=%d\n", meta.Count, meta.BlockLength)

		if err := s.SendTokens(meta, files[ndx].Data); err != nil {
			return fmt.Errorf("send tokens: %w", err)
		}
		if err := s.Flush(); err != nil {
			return fmt.Errorf("flush: %w", err)
		}
		fmt.Printf("[test] sent tokens for %s (%d bytes)\n",
			files[ndx].Name, len(files[ndx].Data))
	}

	// 验证文件
	for _, f := range files {
		destFile := filepath.Join(sshPath, f.Name)
		written, err := os.ReadFile(destFile)
		if err != nil {
			return fmt.Errorf("read dest %s: %w", destFile, err)
		}
		if string(written) != string(f.Data) {
			return fmt.Errorf("content mismatch for %s: wrote %q, expected %q",
				f.Name, written, f.Data)
		}
		fmt.Printf("[test] OK %s (%d bytes)\n", f.Name, len(written))
	}

	fmt.Printf("[test] SUCCESS: all files synced via ssh mode\n")
	return nil
}