package rsync

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

// ServerSender 实现 server 端的 sender 角色
// 协议流程：
// 1. 接收 client 的 handshake (protocol)
// 2. 发送 protocol + compat_flags + checksum_seed 给 client
// 3. 接收 client 的 filter list
// 4. 发送 file list 给 client
// 5. 作为 generator 发送 NDX+iflags+sum_head
// 6. 发送 tokens
type ServerSender struct {
	reader       io.Reader
	writer       io.Writer
	mplex        *MultiplexedReader
	proto        int
	compatFlags  int32
	checksumSeed uint32
	srcDir       string
}

func NewServerSender(r io.Reader, w io.Writer, srcDir string) *ServerSender {
	return &ServerSender{
		reader:      r,
		writer:      w,
		mplex:       NewMultiplexedReader(r),
		proto:       30,
		compatFlags: CF_VARINT_FLIST_FLAGS,
		srcDir:      srcDir,
	}
}

func (s *ServerSender) Handshake() error {
	// Step 1: 发送 protocol 给 client
	protoBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(protoBuf, uint32(s.proto))
	if _, err := s.writer.Write(protoBuf); err != nil {
		return fmt.Errorf("send protocol: %w", err)
	}

	// Step 2: 接收 client 的 protocol
	if _, err := io.ReadFull(s.reader, protoBuf); err != nil {
		return fmt.Errorf("read client protocol: %w", err)
	}
	clientProto := binary.LittleEndian.Uint32(protoBuf)
	fmt.Fprintf(os.Stderr, "[SERVER_SND] client protocol=%d\n", clientProto)

	if int(clientProto) < s.proto {
		s.proto = int(clientProto)
	}

	// Step 3: 发送 compat_flags（varint）给 client
	// 只有 server 发送 compat_flags
	compatBuf := EncodeVarint(s.compatFlags)
	if _, err := s.writer.Write(compatBuf); err != nil {
		return fmt.Errorf("send compat_flags: %w", err)
	}

	// Step 4: 发送 checksum_seed（4 字节）给 client
	// 只有 server 发送 checksum_seed
	seedBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(seedBuf, s.checksumSeed)
	if _, err := s.writer.Write(seedBuf); err != nil {
		return fmt.Errorf("send checksum_seed: %w", err)
	}

	fmt.Fprintf(os.Stderr, "[SERVER_SND] handshake done: proto=%d compat=0x%X seed=0x%08X\n",
		s.proto, s.compatFlags, s.checksumSeed)

	return nil
}

func (s *ServerSender) Run() error {
	// 1. Handshake
	if err := s.Handshake(); err != nil {
		return err
	}

	// 2. 收集文件并发送 file list
	files, err := CollectFilesToSend(s.srcDir)
	if err != nil {
		return fmt.Errorf("collect files: %w", err)
	}

	fmt.Fprintf(os.Stderr, "[SERVER_SND] sending file list (%d files):\n", len(files))
	for i, f := range files {
		fmt.Fprintf(os.Stderr, "[SERVER_SND]   [%d] %s (%d bytes)\n", i, f.Name, len(f.Data))
	}

	// 使用现有的 sender 发送文件列表
	sender := NewSender(s.reader, s.writer)
	sender.proto = s.proto
	sender.compatFlags = s.compatFlags
	sender.checksumSeed = s.checksumSeed

	if err := sender.SendFileList(files); err != nil {
		return fmt.Errorf("send file list: %w", err)
	}

	// 3. 等待 client receiver 发送 NDX+iflags+sum_head
	// 在 server-client 模式下，client receiver 充当 generator，发送 NDX
	// server sender 接收 NDX，查找对应文件，发送 tokens
	fmt.Fprintf(os.Stderr, "[SERVER_SND] File list sent, entering NDX loop...\n")

	for {
		ndx, err := sender.ReadNdx()
		if err != nil {
			return fmt.Errorf("read ndx: %w", err)
		}

		fmt.Fprintf(os.Stderr, "[SERVER_SND] got NDX=%d\n", ndx)

		if ndx == NDX_DONE {
			break
		}

		if ndx < 0 || int(ndx) >= len(files) {
			return fmt.Errorf("invalid ndx: %d (max %d)", ndx, len(files)-1)
		}

		file := files[ndx]

		// 读取 iflags（protocol >= 29）
		var iflags uint16
		if s.proto >= 29 {
			iflags, err = sender.ReadIflags()
			if err != nil {
				return fmt.Errorf("read iflags for %s: %w", file.Name, err)
			}
		}

		// 读取 block metadata
		meta, err := sender.ReadBlockMetadata()
		if err != nil {
			return fmt.Errorf("read block metadata for %s: %w", file.Name, err)
		}

		// 转发 NDX+iflags+sum_head 给 receiver（在 SSH 模式下不需要转发）
		// 在 cgo 模式下，server sender 需要转发给 receiver
		// 这里我们是 server sender，直接处理，不需要转发
		fmt.Fprintf(os.Stderr, "[SERVER_SND]   iflags=0x%04X count=%d blength=%d\n",
			iflags, meta.Count, meta.BlockLength)

		// 发送 tokens
		if err := sender.SendTokens(meta, file.Data); err != nil {
			return fmt.Errorf("send tokens for %s: %w", file.Name, err)
		}

		fmt.Fprintf(os.Stderr, "[SERVER_SND]   sent tokens for %s (%d bytes)\n",
			file.Name, len(file.Data))
	}

	fmt.Fprintf(os.Stderr, "[SERVER_SND] All files sent successfully\n")
	return nil
}

// ServerReceiver 实现 server 端的 receiver 角色
// 协议流程：
// 1. 发送 protocol 给 client
// 2. 接收 client 的 protocol + compat_flags + checksum_seed
// 3. 接收 client 的 file list
// 4. 作为 generator 发送 NDX+iflags+sum_head
// 5. 接收 tokens
type ServerReceiver struct {
	reader       io.Reader
	writer       io.Writer
	mplex        *MultiplexedReader
	proto        int
	compatFlags  int32
	checksumSeed uint32
	destDir      string
}

func NewServerReceiver(r io.Reader, w io.Writer, destDir string) *ServerReceiver {
	return &ServerReceiver{
		reader:  r,
		writer:  w,
		mplex:   NewMultiplexedReader(r),
		proto:   30,
		destDir: destDir,
	}
}

func (s *ServerReceiver) Handshake() error {
	// Step 1: 发送 protocol 给 client
	protoBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(protoBuf, uint32(s.proto))
	if _, err := s.writer.Write(protoBuf); err != nil {
		return fmt.Errorf("send protocol: %w", err)
	}

	// Step 2: 接收 client 的 protocol
	if _, err := io.ReadFull(s.reader, protoBuf); err != nil {
		return fmt.Errorf("read client protocol: %w", err)
	}
	clientProto := binary.LittleEndian.Uint32(protoBuf)
	if int(clientProto) < s.proto {
		s.proto = int(clientProto)
	}

	// Step 3: 发送 compat_flags（varint）给 client
	// 只有 server 发送 compat_flags
	compatBuf := EncodeVarint(s.compatFlags)
	if _, err := s.writer.Write(compatBuf); err != nil {
		return fmt.Errorf("send compat_flags: %w", err)
	}

	// Step 4: 发送 checksum_seed（4 字节）给 client
	// 只有 server 发送 checksum_seed
	seedBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(seedBuf, s.checksumSeed)
	if _, err := s.writer.Write(seedBuf); err != nil {
		return fmt.Errorf("send checksum_seed: %w", err)
	}

	fmt.Fprintf(os.Stderr, "[SERVER_RECV] handshake done: proto=%d compat=0x%X seed=0x%08X\n",
		s.proto, s.compatFlags, s.checksumSeed)

	return nil
}

func (s *ServerReceiver) Run() error {
	// 1. Handshake
	if err := s.Handshake(); err != nil {
		return err
	}

	// 2. 接收 file list（从 client sender）
	receiver := NewReceiver(s.reader, s.writer, s.destDir)
	receiver.proto = s.proto
	receiver.compatFlags = s.compatFlags
	receiver.checksumSeed = s.checksumSeed

	// 3. 接收文件
	// 在 server receiver 模式下，server receiver 充当 generator，
	// 发送 NDX+iflags+sum_head 给 client sender，然后接收 tokens
	if err := receiver.ReceiveFiles(); err != nil {
		return fmt.Errorf("receive files: %w", err)
	}

	return nil
}