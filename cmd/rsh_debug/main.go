// 快速调试脚本：使用 Go 直接和系统 rsync server 对接
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/gosync/gosync/lib/rsync"
)

func main() {
	srcDir := "/tmp/gosync_test"
	_ = srcDir
	dstPath := "/tmp/gosync_rsh_recv"
	os.RemoveAll(dstPath)
	os.MkdirAll(dstPath, 0755)

	cmd := exec.Command("rsync", "--server", "--sender", ".", dstPath)
	cmd.Stderr = os.Stderr

	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "start err: %v\n", err)
		os.Exit(1)
	}

	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		s := rsync.NewSender(stdout, stdin)
		fmt.Fprintln(os.Stderr, "[step] handshake begin")
		err := s.Handshake()
		fmt.Fprintf(os.Stderr, "[step] handshake err=%v proto=%d compat=0x%X seed=0x%X\n",
			err, s.Protocol(), s.CompatFlags(), s.ChecksumSeed())
		if err != nil {
			done <- result{0, err}
			return
		}
		_ = io.Discard
		done <- result{1, nil}
	}()

	select {
	case r := <-done:
		fmt.Printf("done: %v\n", r)
	case <-time.After(5 * time.Second):
		fmt.Println("TIMEOUT after 5s")
		cmd.Process.Kill()
	}
}