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

	// Go sender 写 4 字节 protocol=30
	stdin.Write([]byte{30, 0, 0, 0})

	done := make(chan bool, 1)
	go func() {
		protoBuf := make([]byte, 4)
		io.ReadFull(stdout, protoBuf)
		fmt.Printf("server proto bytes: %x\n", protoBuf)

		next8 := make([]byte, 8)
		n, _ := io.ReadFull(stdout, next8)
		fmt.Printf("next %d bytes: %x\n", n, next8[:n])
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		fmt.Println("TIMEOUT")
	}
	cmd.Process.Kill()
	stdin.Close()
}