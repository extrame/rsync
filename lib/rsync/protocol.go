package rsync

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"time"

	"gitee.com/extrame/rsync/lib/checksum"
	"golang.org/x/crypto/ssh"
)

const (
	PROTOCOL_VERSION = 32
	BLOCK_SIZE      = 700
)

type SSHConfig struct {
	User     string
	Host     string
	Port     int
	KeyFile  string
	Password string
	Timeout  int

	// DisableAgent 禁用 ssh-agent 认证（默认 false）。
	// 设置为 true 时，不会尝试从 ssh-agent 获取密钥，避免硬件密钥
	//（如 YubiKey）签名超时导致连接失败。
	DisableAgent bool

	// AgentSignTimeout 是 ssh-agent 签名操作的超时时间（秒）。
	// 默认 60 秒。硬件密钥（如 YubiKey）需要用户输入 PIN 或触摸，
	// 5 秒默认超时太短。
	AgentSignTimeout int

	// DialRetries 是 SSH 拨号的重试次数（含首次）。
	// 默认 1（不重试）。
	DialRetries int

	// DialRetryDelay 是重试之间的等待时间（秒）。
	// 默认 2 秒。
	DialRetryDelay int
}

type Protocol struct {
	reader       *bufio.Reader
	writer       *bufio.Writer
	session      *ssh.Session
	client       *ssh.Client
	proto        int
	compatFlags  int32
	checksumSeed uint32
	archive      bool
	compress     bool
	deleteMode   bool
}

func NewProtocol() *Protocol {
	return &Protocol{proto: PROTOCOL_VERSION}
}

func (p *Protocol) SetArchive(v bool) { p.archive = v }
func (p *Protocol) SetCompress(v bool) { p.compress = v }
func (p *Protocol) SetDelete(v bool)   { p.deleteMode = v }
func (p *Protocol) Archive() bool      { return p.archive }
func (p *Protocol) Compress() bool     { return p.compress }
func (p *Protocol) Delete() bool       { return p.deleteMode }

func (p *Protocol) Connect(sshConfig *SSHConfig, remotePath string, sender bool) error {
	timeout := 30 * time.Second
	if sshConfig.Timeout > 0 {
		timeout = time.Duration(sshConfig.Timeout) * time.Second
	}

	agentSignTimeout := 60 * time.Second
	if sshConfig.AgentSignTimeout > 0 {
		agentSignTimeout = time.Duration(sshConfig.AgentSignTimeout) * time.Second
	}

	dialRetries := 1
	if sshConfig.DialRetries > 0 {
		dialRetries = sshConfig.DialRetries
	}
	dialRetryDelay := 2 * time.Second
	if sshConfig.DialRetryDelay > 0 {
		dialRetryDelay = time.Duration(sshConfig.DialRetryDelay) * time.Second
	}

	config := &ssh.ClientConfig{
		User:            sshConfig.User,
		Auth:            nil,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         timeout,
	}

	var authMethods []ssh.AuthMethod
	if sshConfig.Password != "" {
		authMethods = append(authMethods, ssh.Password(sshConfig.Password))
	}

	if sshConfig.KeyFile != "" {
		signer, err := loadKeyFile(sshConfig.KeyFile)
		if err == nil {
			authMethods = append(authMethods, ssh.PublicKeys(signer))
		}
	}

	// ssh-agent 认证：仅当未禁用时尝试，并给 agent Signer 包装更长的签名超时。
	// golang.org/x/crypto/ssh/agent 默认签名超时只有 5 秒，硬件密钥（YubiKey 等）
	// 需要用户输入 PIN/触摸时远远不够。
	if !sshConfig.DisableAgent {
		fmt.Fprintf(os.Stderr, "[DEBUG] trying ssh-agent...\n")
		if agentClient, err := getSSHAgent(); err == nil && agentClient != nil {
			signers, sErr := agentClient.Signers()
			if sErr == nil && len(signers) > 0 {
				fmt.Fprintf(os.Stderr, "[DEBUG] adding %d agent signers (sign timeout=%v)\n",
					len(signers), agentSignTimeout)
				wrapped := make([]ssh.Signer, 0, len(signers))
				for _, s := range signers {
					wrapped = append(wrapped, &agentSignerWithTimeout{
						signer:  s,
						timeout: agentSignTimeout,
					})
				}
				authMethods = append(authMethods, ssh.PublicKeys(wrapped...))
			} else if sErr != nil {
				fmt.Fprintf(os.Stderr, "[DEBUG] agent.Signers error: %v\n", sErr)
			}
		}
	}

	if len(authMethods) == 0 {
		usr, _ := user.Current()
		defaultKeys := []string{"id_rsa", "id_ed25519", "id_dsa"}
		for _, keyName := range defaultKeys {
			defaultKeyFile := filepath.Join(usr.HomeDir, ".ssh", keyName)
			if signer, err := loadKeyFile(defaultKeyFile); err == nil {
				authMethods = append(authMethods, ssh.PublicKeys(signer))
				break
			}
		}
	}

	if len(authMethods) == 0 {
		return fmt.Errorf("no authentication method available")
	}

	config.Auth = authMethods

	addr := fmt.Sprintf("%s:%d", sshConfig.Host, sshConfig.Port)
	fmt.Fprintf(os.Stderr, "[DEBUG] dialing %s (auth=%d, retries=%d)...\n",
		addr, len(authMethods), dialRetries)

	var (
		client *ssh.Client
		err    error
	)
	for attempt := 1; attempt <= dialRetries; attempt++ {
		client, err = ssh.Dial("tcp", addr, config)
		if err == nil {
			if attempt > 1 {
				fmt.Fprintf(os.Stderr, "[DEBUG] ssh dial succeeded on attempt %d\n", attempt)
			}
			break
		}
		fmt.Fprintf(os.Stderr, "[DEBUG] ssh dial attempt %d/%d failed: %v\n",
			attempt, dialRetries, err)
		if attempt < dialRetries {
			time.Sleep(dialRetryDelay)
		}
	}
	if err != nil {
		return fmt.Errorf("SSH dial failed after %d attempts: %w", dialRetries, err)
	}
	fmt.Fprintf(os.Stderr, "[DEBUG] ssh dial OK\n")
	p.client = client

	session, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	p.session = session

	var rsyncCmd string
	// 当远程路径为空时（如 user@host:），使用 . 作为默认路径（用户主目录）
	if remotePath == "" {
		remotePath = "."
	}
	if sender {
		// 本地是 sender，远程启动 receiver 模式
		// 选项需要与客户端匹配：-r (recursive), -a (archive), -z (compress), -v (verbose)
		// 注意：rsync --server 的选项必须与客户端完全匹配
		// 不用 -v 避免 server 发 MSG_INFO 干扰 mplex 解析
		opts := "-rt"
		if p.archive {
			opts += "a"
		}
		if p.compress {
			opts += "z"
		}
		// --delete 作为独立长参数传递（不是短选项字符）
		// 参考 options.c:2824-2846，仅 am_sender 时追加
		deleteArg := ""
		if p.deleteMode {
			deleteArg = " --delete"
		}
		rsyncCmd = fmt.Sprintf("rsync %s%s --server . %s", opts, deleteArg, remotePath)
	} else {
		// 本地是 receiver，远程启动 sender 模式
		opts := "-rt"
		if p.archive {
			opts += "a"
		}
		if p.compress {
			opts += "z"
		}
		rsyncCmd = fmt.Sprintf("rsync %s --server --sender . %s", opts, remotePath)
	}

	stdin, err := session.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}

	stdout, err := session.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}

	stderr, err := session.StderrPipe()
	if err != nil {
		return fmt.Errorf("stderr pipe: %w", err)
	}

	if err := session.Start(rsyncCmd); err != nil {
		return fmt.Errorf("start rsync: %w", err)
	}
	fmt.Fprintf(os.Stderr, "[HS_TRACE] rsyncCmd: %s\n", rsyncCmd)

	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stderr.Read(buf)
			if n > 0 {
				fmt.Fprintf(os.Stderr, "[rsync-stderr] %s", string(buf[:n]))
			}
			if err != nil {
				return
			}
		}
	}()

	p.reader = bufio.NewReader(stdout)
	p.writer = bufio.NewWriter(stdin)

	return p.handshake()
}

func loadKeyFile(keyFile string) (ssh.Signer, error) {
	file, err := os.Open(keyFile)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}

	buffer := make([]byte, info.Size())
	length, err := file.Read(buffer)
	if err != nil && err != io.EOF {
		return nil, err
	}

	return ssh.ParsePrivateKey(buffer[:length])
}

func (p *Protocol) handshake() error {
	proto := make([]byte, 4)
	binary.LittleEndian.PutUint32(proto, uint32(p.proto))

	if _, err := p.writer.Write(proto); err != nil {
		return err
	}

	if err := p.writer.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[HS_TRACE] sent proto=%d\n", p.proto)

	protoResp := make([]byte, 4)
	if _, err := io.ReadFull(p.reader, protoResp); err != nil {
		return fmt.Errorf("read protocol: %w", err)
	}

	remoteProto := binary.LittleEndian.Uint32(protoResp)
	fmt.Fprintf(os.Stderr, "[HS_TRACE] got remoteProto=%d (bytes %x)\n", remoteProto, protoResp)
	if remoteProto > uint32(p.proto) {
		return fmt.Errorf("remote protocol %d > local %d", remoteProto, p.proto)
	}
	p.proto = int(remoteProto)

	// 本地是 SSH client，远程 rsync --server 是 server。
	// rsync 协议中：server 发送 compat_flags + checksum_seed，client 读取。
	var err error
	p.compatFlags, err = ReadVarintRaw(p.reader)
	if err != nil {
		return fmt.Errorf("read compat_flags: %w", err)
	}

	fmt.Fprintf(os.Stderr, "[HS_TRACE] handshake: proto=%d compatFlags=0x%X\n", p.proto, p.compatFlags)

	seedBuf := make([]byte, 4)
	if _, err := io.ReadFull(p.reader, seedBuf); err != nil {
		return fmt.Errorf("read checksum_seed: %w", err)
	}
	p.checksumSeed = binary.LittleEndian.Uint32(seedBuf)
	fmt.Fprintf(os.Stderr, "[HS_TRACE] seed=0x%08X (%d)\n", p.checksumSeed, p.checksumSeed)

	return nil
}

func (p *Protocol) GetReader() io.Reader {
	return p.reader
}

func (p *Protocol) GetWriter() io.Writer {
	return p.writer
}

func (p *Protocol) Proto() int {
	return p.proto
}

func (p *Protocol) CompatFlags() int32 {
	return p.compatFlags
}

func (p *Protocol) ChecksumSeed() uint32 {
	return p.checksumSeed
}

func (p *Protocol) WriteMsg(tag byte, data []byte) error {
	if tag == 0 {
		return nil
	}

	if err := p.writer.WriteByte(tag); err != nil {
		return err
	}

	if len(data) > 0 {
		if _, err := p.writer.Write(data); err != nil {
			return err
		}
	}

	return p.writer.Flush()
}

func (p *Protocol) ReadMsg() (byte, []byte, error) {
	tag, err := p.reader.ReadByte()
	if err != nil {
		return 0, nil, err
	}

	var data []byte
	if tag != 0 {
		data, err = p.reader.ReadBytes(0)
		if err != nil && err != io.EOF {
			return tag, nil, err
		}
		if len(data) > 0 {
			data = data[:len(data)-1]
		}
	}

	return tag, data, nil
}

func (p *Protocol) Close() error {
	if p.writer != nil {
		p.writer.Flush()
	}
	if p.session != nil {
		p.session.Close()
	}
	if p.client != nil {
		p.client.Close()
	}
	return nil
}

type FileInfo struct {
	Name  string
	Path  string
	Mode  uint32
	Size  uint64
	Mtime uint32
	UID   uint32
	GID   uint32
}

func (p *Protocol) ReadFileList() ([]FileInfo, error) {
	var files []FileInfo

	for {
		tag, data, err := p.ReadMsg()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		if tag == 0 {
			break
		}

		if tag == 'f' {
			if fi := p.parseFileEntry(data); fi != nil {
				files = append(files, *fi)
			}
		}
	}

	return files, nil
}

func (p *Protocol) parseFileEntry(data []byte) *FileInfo {
	if len(data) < 4 {
		return nil
	}

	fi := &FileInfo{}
	offset := 0

	pathLen := int(data[offset])
	offset++

	if len(data) < offset+pathLen {
		return nil
	}
	fi.Name = string(data[offset : offset+pathLen])
	fi.Path = fi.Name
	offset += pathLen

	if len(data) < offset+4 {
		return nil
	}
	fi.Mode = binary.LittleEndian.Uint32(data[offset:])
	offset += 4

	if len(data) < offset+8 {
		return nil
	}
	fi.Size = binary.LittleEndian.Uint64(data[offset:])
	offset += 8

	if len(data) >= offset+4 {
		fi.Mtime = binary.LittleEndian.Uint32(data[offset:])
	}

	return fi
}

func (p *Protocol) SendFileList(files []FileInfo) error {
	for _, fi := range files {
		data := p.marshalFileEntry(fi)
		if _, err := p.writer.Write(data); err != nil {
			return err
		}
	}

	if err := p.writer.WriteByte(0); err != nil {
		return err
	}

	ioerror := make([]byte, 4)
	binary.LittleEndian.PutUint32(ioerror, 0)
	if _, err := p.writer.Write(ioerror); err != nil {
		return err
	}

	return p.writer.Flush()
}

func (p *Protocol) marshalFileEntry(fi FileInfo) []byte {
	var data []byte

	flag := byte(0x40)

	data = append(data, flag)

	nameLen := make([]byte, 4)
	binary.LittleEndian.PutUint32(nameLen, uint32(len(fi.Name)))
	data = append(data, nameLen...)

	data = append(data, []byte(fi.Name)...)

	if fi.Size <= 0x7FFFFFFF {
		size := make([]byte, 4)
		binary.LittleEndian.PutUint32(size, uint32(fi.Size))
		data = append(data, size...)
	} else {
		size := make([]byte, 4)
		binary.LittleEndian.PutUint32(size, 0xFFFFFFFF)
		data = append(data, size...)

		size64 := make([]byte, 8)
		binary.LittleEndian.PutUint64(size64, fi.Size)
		data = append(data, size64...)
	}

	mtime := make([]byte, 4)
	binary.LittleEndian.PutUint32(mtime, fi.Mtime)
	data = append(data, mtime...)

	mode := make([]byte, 4)
	binary.LittleEndian.PutUint32(mode, fi.Mode)
	data = append(data, mode...)

	return data
}

func (p *Protocol) RequestChecksums(offset, length int) (uint32, []byte, error) {
	data := make([]byte, 8)
	binary.LittleEndian.PutUint32(data[0:4], uint32(offset))
	binary.LittleEndian.PutUint32(data[4:8], uint32(length))

	if err := p.WriteMsg('c', data); err != nil {
		return 0, nil, err
	}

	tag, resp, err := p.ReadMsg()
	if err != nil {
		return 0, nil, err
	}

	if tag != 'C' || len(resp) < 4+checksum.MD4_DIGEST_LEN {
		return 0, nil, fmt.Errorf("invalid checksum response")
	}

	weak := binary.LittleEndian.Uint32(resp[0:4])
	strong := resp[4 : 4+checksum.MD4_DIGEST_LEN]

	return weak, strong, nil
}

func (p *Protocol) SendData(data []byte) error {
	return p.WriteMsg('d', data)
}

func (p *Protocol) ReadData() ([]byte, error) {
	tag, data, err := p.ReadMsg()
	if err != nil {
		return nil, err
	}
	if tag != 'd' {
		return nil, fmt.Errorf("expected 'd', got %c", tag)
	}
	return data, nil
}

// agentSignerWithTimeout 包装 ssh.Signer，给 Sign 调用添加超时。
// golang.org/x/crypto/ssh/agent 默认 Sign 超时只有 5 秒，
// 硬件密钥（如 YubiKey）需要用户输入 PIN 或触摸时远远不够。
type agentSignerWithTimeout struct {
	signer  ssh.Signer
	timeout time.Duration
}

func (s *agentSignerWithTimeout) PublicKey() ssh.PublicKey {
	return s.signer.PublicKey()
}

func (s *agentSignerWithTimeout) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	type signResult struct {
		sig *ssh.Signature
		err error
	}
	ch := make(chan signResult, 1)
	go func() {
		sig, err := s.signer.Sign(rand, data)
		ch <- signResult{sig, err}
	}()
	timer := time.NewTimer(s.timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.sig, res.err
	case <-timer.C:
		return nil, fmt.Errorf("ssh-agent sign timeout after %v", s.timeout)
	}
}
