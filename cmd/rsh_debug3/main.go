package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

func main() {
	cmd := exec.Command("rsync", "--server", "--sender", ".", "/tmp/test_recv")
	cmd.Stderr = os.Stderr

	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "start err: %v\n", err)
		os.Exit(1)
	}

	// 阶段1: 写 protocol=30
	stdin.Write([]byte{30, 0, 0, 0})
	fmt.Println("[step1] wrote proto=30")

	// 阶段2: 读 server proto
	proto := make([]byte, 4)
	io.ReadFull(stdout, proto)
	fmt.Printf("[step2] read server proto: %d\n", int(uint32(proto[0])|uint32(proto[1])<<8|uint32(proto[2])<<16|uint32(proto[3])<<24))

	// 阶段3: 读 compat_flags（varint，1或更多字节）
	cfb := make([]byte, 1)
	io.ReadFull(stdout, cfb)
	ch := cfb[0]
	fmt.Printf("[step3] compat byte1: 0x%02X\n", ch)
	// 简单假设单字节（<0x80），但实际上可能不是
	if ch >= 0x80 {
		// 多字节 varint
		var b [5]byte
		b[0] = ch
		// 简化：再读几字节
		more := make([]byte, 4)
		n, _ := io.ReadFull(stdout, more)
		fmt.Printf("[step3] compat extra %d bytes: %x\n", n, more[:n])
	} else {
		fmt.Printf("[step3] compat = %d\n", ch)
	}

	// 阶段4: 读 checksum_seed（4 字节）
	seed := make([]byte, 4)
	io.ReadFull(stdout, seed)
	fmt.Printf("[step4] seed bytes: %x\n", seed)

	// 阶段5: 写 filter list（4 字节 0）
	stdin.Write([]byte{0, 0, 0, 0})
	fmt.Println("[step5] wrote filter list 0")

	// 阶段6: 写 file list 结束标记（varint 0）
	stdin.Write([]byte{0})
	fmt.Println("[step6] wrote file list end")

	// 阶段7: 读 server 发回的内容
	done := make(chan bool, 1)
	go func() {
		buf := make([]byte, 1024)
		n, _ := io.ReadFull(stdout, buf)
		fmt.Printf("[step7] server said %d bytes: %x\n", n, buf[:n])
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		fmt.Println("[step7] TIMEOUT waiting for server")
	}
	cmd.Process.Kill()
}