package rsync

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/extrame/rsync/lib/checksum"
	"github.com/extrame/rsync/lib/syscompat"
	"golang.org/x/crypto/ssh"
)

const (
	PROTOCOL_VERSION = 32
	BLOCK_SIZE       = 700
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
	client       *ssh.Client
	chan_        ssh.Channel // exec 通道（支持 CloseWrite 半关闭与 exit-status）
	daemonConn   net.Conn    // daemon 模式的裸 TCP 连接（非 nil 表示走 rsync://）
	exitCode     int         // 远端 rsync 进程退出码；-1 表示未知
	proto        int
	compatFlags  int32
	checksumSeed uint32

	// 协商结果（compat_flags 含 CF_VARINT_FLIST_FLAGS 时有效）
	negotiated      bool
	xferFlagsVarint bool
	checksumName    string       // 协商出的校验和名（"xxh128"/"md5" 等）
	checksumKind    ChecksumKind // 对应算法枚举
	xferSumLen      int32        // 文件级 file sum 的线上长度（16/8）
	compressName    string       // 协商出的压缩算法（"" 表示未启用压缩）

	// 显式 choice（--checksum-choice / --compress-choice）：经 argv 传给
	// server，双方跳过该域的线上协商
	checksumChoiceOpt string
	compressChoiceOpt string
	archive           bool
	compress          bool
	deleteMode        bool
	backup            bool
	backupDir         string
	suffix            string
	preservePerms     bool
	preserveUID       bool
	preserveGID       bool
	preserveLinks     bool
	copyLinksOpt      bool // -L/--copy-links：push 时作为 server option 'L' 转发
	// link policy 家族（server_options 转发规则对齐 options.c:2640-2660）：
	//   push（本地 sender）：'K' 发 receiver；--copy-unsafe-links/--safe-links 长参数
	//   pull（远端 sender）：'L'/'k' 发 sender；长参数同上
	copyDirLinksOpt    bool // -k/--copy-dirlinks
	keepDirLinksOpt    bool // -K/--keep-dirlinks
	safeLinksOpt       bool // --safe-links
	copyUnsafeLinksOpt bool // --copy-unsafe-links
	preserveHardLinks  bool
	// destBasisOpt 是 push 时转发给远端 receiver 的增量备份基准目录
	// （--link-dest / --copy-dest / --compare-dest）。
	destBasisOpt DestBasis
	// sizeFilterOpt --max-size / --min-size：双向作为 server option 转发
	// （options.c:2831-2834），远端 generator 据此跳过过大/过小文件。
	sizeFilterOpt SizeFilter
	// modifyWindowOpt --modify-window：push 时转发给远端 receiver/generator。
	modifyWindowOpt int64
	// delete 时机家族与 --delay-updates（push 时转发给远端 receiver）。
	deleteTimingOpt DeleteTiming
	delayUpdatesOpt bool
	// timeoutOpt --timeout：I/O 空闲超时（秒），0 = 未设置。
	// 客户侧本地强制（--timeout 的实质作用），同时作为 server option 转发
	// （options.c:2792），让远端 C rsync 也启用同一阈值。
	timeoutOpt int
	// stopTime --stop-at / --stop-after：绝对截止时间（纯 client 侧，
	// 不转发 server）。Connect 时包装 reader，读循环检查到点返回 ErrStopLimit。
	stopTime StopTime
	// idleGuard 是 ssh 通道上的空闲看门狗；daemon 走 idleConn，不需要它。
	idleGuard      *sshIdleGuard
	preserveDevs   bool // -D：设备 + 特殊文件（上游 'D' 不区分两者）
	preserveXattrs bool // -X：扩展属性（远端须在 flist entry 尾部收发 xattr 字段）
	preserveAcls   bool // -A：ACL（远端须在 flist entry 尾部收发 ACL 字段）
	// --bwlimit：原样转发给远端 rsync（options.c:server_options 把 client
	// 的 bwlimit 作为 server option 转发，两端各限自己的写方向）。
	bwlimitOpt string
	// --inplace / --append（appendMode: 0=off, 1=append, 2=append-verify）。
	// 转发规则对齐 options.c:2950：append 时只发 --append（server 自己置
	// inplace），append-verify 先发 --append-verify，否则 --inplace。
	inplaceOpt    bool
	appendModeOpt int
	// --sparse：上游 server_options（options.c:3318）在 sparse_files 时把
	// 'S' 加入短选项簇转发给远端 receiver，使其落盘时稀疏写。
	sparseOpt bool
}

// SetSparse 设置转发给远端 rsync 的 --sparse（须在 Connect 前调用）。
func (p *Protocol) SetSparse(v bool) { p.sparseOpt = v }

// SetBwLimit 设置转发给远端 rsync --server 的 --bwlimit 值（原样字符串，
// 远端自行解析；须在 Connect 前调用）。
func (p *Protocol) SetBwLimit(v string) { p.bwlimitOpt = v }

// SetCopyLinks 设置 -L/--copy-links（须在 Connect 前调用）。
func (p *Protocol) SetCopyLinks(v bool) { p.copyLinksOpt = v }

// SetLinkPolicy 设置 link policy 家族的其余选项（须在 Connect 前调用）。
func (p *Protocol) SetLinkPolicy(pol LinkPolicy) {
	p.copyLinksOpt = pol.CopyLinks
	p.copyDirLinksOpt = pol.CopyDirLinks
	p.copyUnsafeLinksOpt = pol.CopyUnsafeLinks
}

// SetKeepDirLinks 设置 -K/--keep-dirlinks（须在 Connect 前调用）。
func (p *Protocol) SetKeepDirLinks(v bool) { p.keepDirLinksOpt = v }

// SetDestBasis 设置增量备份基准（--link-dest/--copy-dest/--compare-dest），
// push 时作为 server option 转发给远端 receiver（须在 Connect 前调用）。
func (p *Protocol) SetDestBasis(b DestBasis) { p.destBasisOpt = b }

// SetSizeFilter 设置 --max-size / --min-size，双向转发给远端 generator。
func (p *Protocol) SetSizeFilter(f SizeFilter) { p.sizeFilterOpt = f }

// SetModifyWindow 设置 --modify-window（mtime 容差），push 时转发给远端 receiver。
func (p *Protocol) SetModifyWindow(v int64) { p.modifyWindowOpt = v }

// SetDeleteTiming 设置 delete 时机家族，push 时转发给远端 receiver。
func (p *Protocol) SetDeleteTiming(t DeleteTiming) { p.deleteTimingOpt = t }

// SetDelayUpdates 设置 --delay-updates，push 时转发给远端 receiver。
func (p *Protocol) SetDelayUpdates(v bool) { p.delayUpdatesOpt = v }

// SetTimeout 设置 --timeout（秒，<=0 表示不启用）：
// 本地对传输连接做 I/O 空闲超时，并作为 server option 转发给远端 rsync。
func (p *Protocol) SetTimeout(secs int) { p.timeoutOpt = secs }

// SetStopTime 设置 --stop-at / --stop-after 的绝对截止时间（纯 client 侧）。
// 须在 Connect 前调用；Connect 时包装协议 reader 以在读循环检查到点。
func (p *Protocol) SetStopTime(s StopTime) { p.stopTime = s }

// timeoutArg 生成转发给远端的 --timeout 参数（对齐 options.c:2792）。
func (p *Protocol) timeoutArg() string {
	if p.timeoutOpt <= 0 {
		return ""
	}
	return fmt.Sprintf(" --timeout=%d", p.timeoutOpt)
}

// deleteTimingArgs 生成 delete 时机 + delay-updates 的 server option 参数。
func (p *Protocol) deleteTimingArgs() string {
	s := ""
	switch p.deleteTimingOpt {
	case DeleteTimingBefore:
		s += " --delete-before"
	case DeleteTimingDuring:
		s += " --delete-during"
	case DeleteTimingDelay:
		s += " --delete-delay"
	case DeleteTimingAfter:
		s += " --delete-after"
	}
	if p.delayUpdatesOpt {
		s += " --delay-updates"
	}
	return s
}

// modifyWindowArg 生成转发给远端的 --modify-window 参数（对齐 options.c:2872：
// 负数用 -@N，非负数用 --modify-window=N）。0（未设置）不转发。
func (p *Protocol) modifyWindowArg() string {
	v := p.modifyWindowOpt
	if v == 0 {
		return ""
	}
	if v < 0 {
		return fmt.Sprintf(" -@%d", v)
	}
	return fmt.Sprintf(" --modify-window=%d", v)
}

// destBasisArgs 生成 push 时转发给远端 receiver 的基准目录长参数。
func (p *Protocol) destBasisArgs() string {
	s := ""
	add := func(flag, dir string) {
		s += " --" + flag + "=" + shellQuote(dir)
	}
	for _, e := range p.destBasisOpt.Entries {
		switch e.Kind {
		case DestBasisLink:
			add("link-dest", e.Dir)
		case DestBasisCopy:
			add("copy-dest", e.Dir)
		case DestBasisCompare:
			add("compare-dest", e.Dir)
		}
	}
	return s
}

// SetSafeLinks 设置 --safe-links（须在 Connect 前调用）。
func (p *Protocol) SetSafeLinks(v bool) { p.safeLinksOpt = v }

// linkPolicyLongArgs 生成本次传输的 link policy 长参数（--copy-unsafe-links /
// --safe-links）。这两个选项与原版一致，无论 push/pull 都转发给对端：
// --copy-unsafe-links 需要 sender 侧生效，--safe-links 需要 receiver 侧生效。
func (p *Protocol) linkPolicyLongArgs() string {
	s := ""
	if p.copyUnsafeLinksOpt {
		s += " --copy-unsafe-links"
	}
	if p.safeLinksOpt {
		s += " --safe-links"
	}
	return s
}

// SetTransferMode 设置转发给远端 rsync 的 --inplace / --append 模式
// （须在 Connect 前调用）。
func (p *Protocol) SetTransferMode(inplace bool, appendMode int) {
	p.inplaceOpt = inplace
	p.appendModeOpt = appendMode
}

// transferModeArgs 按上游 server_options 的转发规则生成本次传输模式参数。
func (p *Protocol) transferModeArgs() string {
	if p.appendModeOpt > 1 {
		return " --append-verify"
	}
	if p.appendModeOpt > 0 {
		return " --append"
	}
	if p.inplaceOpt {
		return " --inplace"
	}
	return ""
}

func NewProtocol() *Protocol {
	return &Protocol{proto: PROTOCOL_VERSION}
}

func (p *Protocol) SetArchive(v bool)  { p.archive = v }
func (p *Protocol) SetCompress(v bool) { p.compress = v }
func (p *Protocol) SetDelete(v bool)   { p.deleteMode = v }
func (p *Protocol) SetBackup(enabled bool, dir, suffix string) {
	p.backup = enabled
	p.backupDir = dir
	p.suffix = suffix
}

// SetPreserveLinks 设置 -l（符号链接）选项。pull 时远端 sender 据此
// 在 file entry 内写链接目标，必须与本地 FileListReader 的 preserveLinks 一致。
func (p *Protocol) SetPreserveLinks(v bool) { p.preserveLinks = v }

// SetPreserveHardLinks 设置 -H（硬链接）选项。双方必须一致：远端据此在
// flist 中发送 XMIT_HLINKED 条目（pull）/执行硬链接落盘（push）。
func (p *Protocol) SetPreserveHardLinks(v bool) { p.preserveHardLinks = v }

// SetPreserveDevices 设置 -D（设备 + 特殊文件）选项。上游 server_options
// 只发 'D' 一个字母（preserve_specials 在此被忽略），gosync 同样两者绑定。
func (p *Protocol) SetPreserveDevices(v bool) { p.preserveDevs = v }

// SetPreserveXattrs 设置 -X（扩展属性）。双方必须一致，否则 flist entry
// 尾部的 xattr 字段会造成流错位。
func (p *Protocol) SetPreserveXattrs(v bool) { p.preserveXattrs = v }

// SetPreserveAcls 设置 -A（ACL）。
func (p *Protocol) SetPreserveAcls(v bool) { p.preserveAcls = v }

// shellQuote 用单引号包裹参数供远端 shell 解析，防止 ~ 被展开、
// 空格被拆词。内部的单引号按 POSIX 惯例转义为 '\”。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
func (p *Protocol) SetPreserveMetadata(perms, uid, gid bool) {
	p.preservePerms = perms
	p.preserveUID = uid
	p.preserveGID = gid
}
func (p *Protocol) Archive() bool  { return p.archive }
func (p *Protocol) Compress() bool { return p.compress }
func (p *Protocol) Delete() bool   { return p.deleteMode }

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
		debugf("[DEBUG] trying ssh-agent...\n")
		if agentClient, err := syscompat.SSHAgent(); err == nil && agentClient != nil {
			signers, sErr := agentClient.Signers()
			if sErr == nil && len(signers) > 0 {
				debugf("[DEBUG] adding %d agent signers (sign timeout=%v)\n",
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
				debugf("[DEBUG] agent.Signers error: %v\n", sErr)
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
	debugf("[DEBUG] dialing %s (auth=%d, retries=%d)...\n",
		addr, len(authMethods), dialRetries)

	var (
		client *ssh.Client
		err    error
	)
	for attempt := 1; attempt <= dialRetries; attempt++ {
		client, err = ssh.Dial("tcp", addr, config)
		if err == nil {
			if attempt > 1 {
				debugf("[DEBUG] ssh dial succeeded on attempt %d\n", attempt)
			}
			break
		}
		debugf("[DEBUG] ssh dial attempt %d/%d failed: %v\n",
			attempt, dialRetries, err)
		if attempt < dialRetries {
			time.Sleep(dialRetryDelay)
		}
	}
	if err != nil {
		return fmt.Errorf("SSH dial failed after %d attempts: %w", dialRetries, err)
	}
	debugf("[DEBUG] ssh dial OK\n")
	p.client = client

	// 构建远端 rsync --server 命令
	// 当远程路径为空时（如 user@host:），使用 . 作为默认路径（用户主目录）
	if remotePath == "" {
		remotePath = "."
	}
	var rsyncCmd string
	if sender {
		// 本地是 sender，远程启动 receiver 模式
		// 选项需要与客户端匹配：-r (recursive), -a (archive), -z (compress), -v (verbose)
		// 不用 -v 避免 server 发 MSG_INFO 干扰 mplex 解析
		opts := "-rt"
		if p.archive {
			opts += "a"
		} else if p.preserveLinks {
			// 非 -a 的 -l：远端 receiver 必须知道 flist 携带 symlink_name，
			// 否则链接条目之后的所有 entry 解析错位。
			opts += "l"
		}
		// -L/--copy-links：本地 sender 已 dereference symlink，远端 receiver
		// 需同样以 -L 运行（server_options 在 receiver 侧转发 'L'）。
		if p.copyLinksOpt {
			opts += "L"
		}
		// -K/--keep-dirlinks：receiver 侧语义（options.c:2641，am_sender 时
		// 把 'K' 转发给远端 receiver），push 时远端正是 receiver。
		if p.keepDirLinksOpt {
			opts += "K"
		}
		// -p/-o/-g：远端 receiver 据此决定是否 chmod/chown 落盘。
		// 必须与本地选项一致，否则远端只收数据不落盘元数据。
		if p.preservePerms {
			opts += "p"
		}
		if p.preserveUID {
			opts += "o"
		}
		if p.preserveGID {
			opts += "g"
		}
		if p.compress {
			opts += "z"
		}
		// -S/--sparse：options.c:3318 在 sparse_files 时把 'S' 加入短选项簇
		// 无条件转发给远端；push 时远端 receiver 据此稀疏落盘。
		if p.sparseOpt {
			opts += "S"
		}
		// -H：远端 receiver 据此对 XMIT_HLINKED 条目执行硬链接落盘
		if p.preserveHardLinks {
			opts += "H"
		}
		// -D：远端 receiver 据此 mknod/mkfifo 落盘设备/特殊文件
		if p.preserveDevs {
			opts += "D"
		}
		// -X：远端 receiver 据此在 flist entry 尾部读取 xattr 字段
		if p.preserveXattrs {
			opts += "X"
		}
		if p.preserveAcls {
			opts += "A"
		}
		// --delete 作为独立长参数传递（不是短选项字符）
		// 参考 options.c:2824-2846，仅 am_sender 时追加
		deleteArg := ""
		if p.deleteMode && p.deleteTimingOpt == DeleteTimingDefault {
			// 对齐 options.c:2835-2843：指定了 timing 时只发 timing 参数，
			// 否则发 --delete。
			deleteArg = " --delete"
		}
		// --backup 由远端 C receiver 执行：把将被覆盖/删除的旧文件备份。
		backupArg := ""
		if p.backup {
			backupArg = " --backup"
			if p.backupDir != "" {
				backupArg += " --backup-dir=" + shellQuote(p.backupDir)
			}
			if p.suffix != "" {
				backupArg += " --suffix=" + shellQuote(p.suffix)
			}
		}
		// -e.Cv：server 能力声明（client_info 解析依据，compat.c:set_allow_procs）——
		// 'C' = CF_CHKSUM_SEED_FIX（md5 seed 前置），'v' = negotiated strings +
		// varint flist flags。显式 choice 经长参数转发，server 按需跳过协商。
		eFlag := "-e.Cv"
		choiceArg := ""
		if p.checksumChoiceOpt != "" {
			choiceArg += " --checksum-choice=" + shellQuote(p.checksumChoiceOpt)
		}
		if p.compressChoiceOpt != "" {
			choiceArg += " --compress-choice=" + shellQuote(p.compressChoiceOpt)
		}
		// --inplace/--append 转发（options.c:2950）：远端 generator 依据
		// append 模式决定只发 sum_head 不发块和（generator.c:786）。
		modeArg := p.transferModeArgs()
		// --bwlimit：server option 转发（options.c:2798-2800），远端对它
		// 自己的 socket 输出限速；client 侧由 rateLimitedWriter 限速。
		bwArg := ""
		if p.bwlimitOpt != "" && p.bwlimitOpt != "0" {
			bwArg = " --bwlimit=" + shellQuote(p.bwlimitOpt)
		}
		// 两个关键点（均为真实 rsync 3.2.7 对接踩坑）：
		// 1. eFlag 与 opts 之间必须有空格：否则 "-e.Cv" + "-rtz" 拼成
		//    "-e.Cv-rtz"，远端把 "-rtz" 整体当作 -e 参数吞掉 → 丢 -r/-z。
		// 2. "--server" 必须放在选项之前：rsync 的 server_options() 生成格式是
		//    "rsync --server <opts> . <path>"。若把 --server 放到末尾，远端走
		//    旧式参数解析分支，-z 不会置位 do_compression → 服务端不发送
		//    compress 协商列表，而客户端发了并等待读取 → 握手死锁。
		// link policy 长参数（options.c:2898-2902 无条件转发）+ 增量备份基准。
		linkArg := p.linkPolicyLongArgs() + p.destBasisArgs() + p.sizeFilterOpt.sizeFilterArgs() + p.modifyWindowArg() + p.deleteTimingArgs() + p.timeoutArg()
		rsyncCmd = fmt.Sprintf("rsync --server %s %s%s%s%s%s%s . %s", eFlag, opts, deleteArg, backupArg+choiceArg, modeArg, bwArg, linkArg, remotePath)
	} else {
		// 本地是 receiver，远程启动 sender 模式
		opts := "-rt"
		if p.archive {
			opts += "a"
		} else if p.preserveLinks {
			// -a 已隐含 -l；单独 -l 时必须显式加，否则 sender 不写链接目标，
			// 而本地 FileListReader 会在 preserveLinks 时读取，导致流错位死锁。
			opts += "l"
		}
		// -L/--copy-links：远端 sender 据此 dereference symlink（flist 直接
		// 发出目标条目）。真实 rsync pull -L 的 server 命令参数簇含 'L'。
		// -L 隐含不保留链接，故此时不加 'l'（即使 preserveLinks 为真）。
		if p.copyLinksOpt {
			opts += "L"
		}
		// -k/--copy-dirlinks：sender 侧语义（options.c:2657，非 am_sender
		// 即本地是 receiver 时，把 'k' 转发给远端 sender）。
		if p.copyDirLinksOpt {
			opts += "k"
		}
		// -o/-g：远端 sender 据此发送 uid/gid 字段与 id lists，
		// 本地 receiver 才能拿到数字 id 落盘 chown。-p 对 sender 无副作用，
		// 但保持命令与用户选项一致。
		if p.preservePerms {
			opts += "p"
		}
		if p.preserveUID {
			opts += "o"
		}
		if p.preserveGID {
			opts += "g"
		}
		if p.compress {
			opts += "z"
		}
		// -S/--sparse：对齐 C server_options（options.c:3318）无条件转发的
		// 'S'；pull 时远端是 sender，稀疏写只在本地 receiver 生效，转发
		// 'S' 对 sender 无副作用，但保持命令与 upstream 一致。
		if p.sparseOpt {
			opts += "S"
		}
		// -H：远端 sender 据此在 flist 中发送 XMIT_HLINKED 条目
		if p.preserveHardLinks {
			opts += "H"
		}
		// -D：远端 sender 据此在 flist 中发送设备/特殊文件条目
		if p.preserveDevs {
			opts += "D"
		}
		// -X：远端 sender 据此在 flist entry 尾部写入 xattr 字段
		if p.preserveXattrs {
			opts += "X"
		}
		if p.preserveAcls {
			opts += "A"
		}
		choiceArg := ""
		if p.checksumChoiceOpt != "" {
			choiceArg += " --checksum-choice=" + shellQuote(p.checksumChoiceOpt)
		}
		if p.compressChoiceOpt != "" {
			choiceArg += " --compress-choice=" + shellQuote(p.compressChoiceOpt)
		}
		// --inplace/--append 转发：pull 时远端 sender 依据 append 模式只发
		// 目标长度之后的尾部字面数据（sender.c:89 receive_sums append 分支）。
		modeArg := p.transferModeArgs()
		// --bwlimit：pull 时远端是数据发送方，server option 转发让它限速
		// 自己的输出；client 侧写入仅为 NDX 控制字节。
		bwArg := ""
		if p.bwlimitOpt != "" && p.bwlimitOpt != "0" {
			bwArg = " --bwlimit=" + shellQuote(p.bwlimitOpt)
		}
		// --server --sender 必须在选项之前（见 push 路径注释）：放在末尾会让
		// 远端走旧式参数解析，-z 不置位 do_compression，默认压缩协商死锁。
		// link policy 长参数（options.c:2898-2902 无条件转发）。
		linkArg := p.linkPolicyLongArgs() + p.sizeFilterOpt.sizeFilterArgs() + p.modifyWindowArg() + p.timeoutArg()
		rsyncCmd = fmt.Sprintf("rsync --server --sender -e.Cv %s%s%s%s%s . %s", opts, choiceArg, modeArg, bwArg, linkArg, remotePath)
	}
	debugf("[HS_TRACE] rsyncCmd: %s\n", rsyncCmd)

	// 手动打开 session 通道（而非 client.NewSession()）：
	// 1. 需要 ssh.Channel 的 CloseWrite() 半关闭——sender 发送完数据后关闭
	//    写方向，server 端 rsync 读到 stdin EOF 立即收尾退出，否则只能靠
	//    超时结束（NewSession() 不暴露底层 Channel）。
	// 2. 需要解析 exit-status request，把远端 rsync 退出码带回客户端。
	sessCh, chReqs, err := client.OpenChannel("session", nil)
	if err != nil {
		return fmt.Errorf("open session channel: %w", err)
	}
	p.chan_ = sessCh
	p.exitCode = -1

	// 消费通道上的带外 request（exit-status / exit-signal 等）
	go func() {
		for req := range chReqs {
			switch req.Type {
			case "exit-status":
				if len(req.Payload) >= 4 {
					p.exitCode = int(binary.LittleEndian.Uint32(req.Payload))
				}
				req.Reply(false, nil)
			case "exit-signal":
				fmt.Fprintf(os.Stderr, "[rsync] remote process killed: %s\n", string(req.Payload))
				req.Reply(false, nil)
			default:
				if req.WantReply {
					req.Reply(false, nil)
				}
			}
		}
	}()

	// 消费远端 stderr（SSH extended data 流）。rsync 的错误信息
	// （如 "connection unexpectedly closed"）写到 fd 2，不参与
	// multiplex 协议；不消费会导致服务端错误不可见，且 stderr
	// 窗口耗尽可能反过来阻塞服务端进程。
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := sessCh.Stderr().Read(buf)
			if n > 0 {
				fmt.Fprintf(os.Stderr, "[rsync-stderr] %s\n", strings.TrimSpace(string(buf[:n])))
			}
			if err != nil {
				return
			}
		}
	}()

	// exec 启动远端 rsync --server
	// payload 必须是 RFC 4254 的 length-prefixed string 格式
	//（与 x/crypto/ssh Session.Start 一致），裸字节会导致 sshd 解析
	// 失败并直接断开连接（表现为 SendRequest 返回 EOF）。
	type execMsg struct{ Command string }
	ok, err := sessCh.SendRequest("exec", true, ssh.Marshal(execMsg{Command: rsyncCmd}))
	if err != nil {
		return fmt.Errorf("exec request: %w", err)
	}
	if !ok {
		return fmt.Errorf("exec request rejected by remote: %s", rsyncCmd)
	}

	// --timeout：ssh.Channel 不支持 deadline，改用看门狗 + 关连接模拟
	// （C 端在 ssh 传输时同样把 io_timeout 套在管道上，见 io.c:check_timeout）。
	var chanIn io.Reader = sessCh
	var chanOut io.Writer = sessCh
	if p.timeoutOpt > 0 {
		guard := newSSHIdleGuard(p.timeoutOpt, func() error {
			// 关闭整条 SSH 连接，使阻塞中的通道读写立即返回错误。
			return client.Close()
		})
		p.idleGuard = guard
		chanIn = &activityReader{r: sessCh, g: guard}
		chanOut = &activityWriter{w: sessCh, g: guard}
	}

	// --stop-at/--stop-after：在协议读流上包一层截止时间检查（对齐 C 端
	// io.c:943 的 perform_io 读循环检查）。纯 client 侧，不转发 server。
	chanIn = newStopDeadlineReader(chanIn, p.stopTime)
	p.reader = bufio.NewReader(chanIn)  // 通道数据 = 远端 stdout
	p.writer = bufio.NewWriter(chanOut) // 写通道 = 远端 stdin

	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := sessCh.Stderr().Read(buf)
			if n > 0 {
				fmt.Fprintf(os.Stderr, "[rsync-stderr] %s", string(buf[:n]))
			}
			if err != nil {
				return
			}
		}
	}()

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
	debugf("[HS_TRACE] sent proto=%d\n", p.proto)

	protoResp := make([]byte, 4)
	if _, err := io.ReadFull(p.reader, protoResp); err != nil {
		return fmt.Errorf("read protocol: %w", err)
	}

	remoteProto := binary.LittleEndian.Uint32(protoResp)
	debugf("[HS_TRACE] got remoteProto=%d (bytes %x)\n", remoteProto, protoResp)
	if remoteProto > uint32(p.proto) {
		return fmt.Errorf("remote protocol %d > local %d", remoteProto, p.proto)
	}
	p.proto = int(remoteProto)

	return p.handshakeAfterProto()
}

// handshakeAfterProto 完成 compat_flags / negotiated strings / checksum_seed 交换。
// daemon 模式直接调它：版本已在 @RSYNCD greeting 阶段定案
// （compat.c:setup_protocol 中 remote_protocol != 0 时跳过版本 int 交换），
// 服务端紧接着就发 compat_flags varint。
func (p *Protocol) handshakeAfterProto() error {
	// rsync 协议中：server 发送 compat_flags + checksum_seed，client 读取。
	var err error
	p.compatFlags, err = ReadVarintRaw(p.reader)
	if err != nil {
		return fmt.Errorf("read compat_flags: %w", err)
	}

	debugf("[HS_TRACE] handshake: proto=%d compatFlags=0x%X\n", p.proto, p.compatFlags)

	// 'v' 能力被 server 接受时，回传的 compat_flags 带 CF_VARINT_FLIST_FLAGS，
	// 此时 server 期望紧接其后的 negotiated strings 交换
	// （compat.c:negotiate_the_strings，位于 checksum_seed 交换之前）。
	p.xferFlagsVarint = p.compatFlags&CF_VARINT_FLIST_FLAGS != 0
	p.negotiated = p.xferFlagsVarint
	p.checksumKind = ChecksumMD5
	p.xferSumLen = 16
	if p.negotiated {
		checksumList := joinChoices(checksumChoices)
		if p.checksumChoiceOpt != "" {
			checksumList = "" // 显式 choice：跳过该域线上协商
		}
		compressList := ""
		if p.compress && p.compressChoiceOpt == "" {
			compressList = joinChoices(compressChoices)
		}
		checksum, compress, err := negotiateStrings(p.reader, p.writer, checksumList, compressList)
		if err != nil {
			return fmt.Errorf("negotiate strings: %w", err)
		}
		if err := p.writer.Flush(); err != nil {
			return fmt.Errorf("flush negotiation: %w", err)
		}
		p.compressName = compress
		if checksum != "" {
			p.checksumName = checksum
			kind, err := checksumKindForName(checksum)
			if err != nil {
				return fmt.Errorf("negotiated checksum: %w", err)
			}
			p.checksumKind = kind
			p.xferSumLen = xferSumLenForType(kind)
		} else if p.checksumChoiceOpt != "" {
			// 显式 choice：该域跳过线上协商，双方经 argv 各自解析。
			// 客户端必须本地设置算法，否则 checksumKind 停在 md5 而与
			// server 不一致（块校验和错乱）。
			kind, err := checksumKindForName(p.checksumChoiceOpt)
			if err != nil {
				return fmt.Errorf("checksum choice: %w", err)
			}
			p.checksumKind = kind
			p.checksumName = p.checksumChoiceOpt
			p.xferSumLen = xferSumLenForType(kind)
		}
		if p.compressChoiceOpt != "" {
			p.compressName = mapCompressChoice(p.compressChoiceOpt)
		}
		debugf("[HS_TRACE] negotiated: checksum=%s (len=%d) compress=%q\n",
			p.checksumName, p.xferSumLen, p.compressName)
	} else if p.checksumChoiceOpt != "" {
		// 对端不支持协商：显式 choice 直接本地解析（argv 已转发）
		kind, err := checksumKindForName(p.checksumChoiceOpt)
		if err != nil {
			return fmt.Errorf("checksum choice: %w", err)
		}
		p.checksumKind = kind
		p.checksumName = p.checksumChoiceOpt
		p.xferSumLen = xferSumLenForType(kind)
		p.compressName = mapCompressChoice(p.compressChoiceOpt)
	}

	seedBuf := make([]byte, 4)
	if _, err := io.ReadFull(p.reader, seedBuf); err != nil {
		return fmt.Errorf("read checksum_seed: %w", err)
	}
	p.checksumSeed = binary.LittleEndian.Uint32(seedBuf)
	debugf("[HS_TRACE] seed=0x%08X (%d)\n", p.checksumSeed, p.checksumSeed)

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

// mapCompressChoice 显式压缩 choice 的本地映射（未实现的名字报错）。
func mapCompressChoice(name string) string {
	switch name {
	case "zstd", "lz4", "zlib", "zlibx":
		return name
	default:
		return ""
	}
}

// SetChecksumChoice 设置显式校验和选择（须在 Connect 前调用）。
func (p *Protocol) SetChecksumChoice(name string) { p.checksumChoiceOpt = name }

// SetCompressChoice 设置显式压缩选择（须在 Connect 前调用）。
func (p *Protocol) SetCompressChoice(name string) { p.compressChoiceOpt = name }

// Negotiated 返回是否完成 negotiated strings 交换。
func (p *Protocol) Negotiated() bool { return p.negotiated }

// ChecksumKind 返回协商后的校验和算法。
func (p *Protocol) ChecksumKind() ChecksumKind { return p.checksumKind }

// XferSumLen 返回文件级 file sum 线上长度（16 或 8）。
func (p *Protocol) XferSumLen() int32 { return p.xferSumLen }

// CompressName 返回协商后的压缩算法（"" = 未启用压缩；
// "zlib"/"zlibx" 走 deflate 路径，"zstd"/"lz4" 走对应实现）。
func (p *Protocol) CompressName() string { return p.compressName }

// XferFlagsVarint 返回 file list 的 XMIT flags 是否为 varint 编码。
func (p *Protocol) XferFlagsVarint() bool { return p.xferFlagsVarint }

// ProperSeedOrder 返回 md5 块校验和的 seed 顺序
// （compat_flags & CF_CHKSUM_SEED_FIX，请求 'C' 能力后为 true）。
func (p *Protocol) ProperSeedOrder() bool { return p.compatFlags&CF_CHKSUM_SEED_FIX != 0 }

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
	if p.idleGuard != nil {
		p.idleGuard.Stop()
	}
	if p.writer != nil {
		p.writer.Flush()
	}
	if p.chan_ != nil {
		p.chan_.Close()
	}
	if p.daemonConn != nil {
		p.daemonConn.Close()
	}
	if p.client != nil {
		p.client.Close()
	}
	return nil
}

// ExitCode 返回远端 rsync 进程的退出码（-1 表示未知，如通道未正常关闭）
func (p *Protocol) ExitCode() int { return p.exitCode }

// CloseWrite 关闭 SSH 通道的写方向（半关闭），等价于 OpenSSH 的
// shutdown-write。sender 发送完所有数据后调用，server 端 rsync 读到
// stdin EOF 会立即收尾退出并关闭 stdout，避免客户端 drain 阶段空等超时。
func (p *Protocol) CloseWrite() error {
	if p.writer != nil {
		if err := p.writer.Flush(); err != nil {
			return err
		}
	}
	if p.chan_ != nil {
		return p.chan_.CloseWrite()
	}
	if p.daemonConn != nil {
		if tc, ok := p.daemonConn.(*net.TCPConn); ok {
			return tc.CloseWrite()
		}
		return p.daemonConn.Close()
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
	return s.signWithTimeout(func() (*ssh.Signature, error) {
		return s.signer.Sign(rand, data)
	}, s.timeout)
}

// SignWithAlgorithm 透传底层 signer 的 SignWithAlgorithm 能力（x/crypto/ssh
// AlgorithmSigner 接口）。关键：x/crypto/ssh 客户端对 RSA key 认证时会检查
// signer 是否实现该接口；未实现时退回 ssh-rsa（SHA1）签名，会被
// OpenSSH >= 8.8（默认禁用 ssh-rsa）的服务器拒绝。包装器必须保留该接口，
// 否则 agent 里的 RSA key 无法登录。
func (s *agentSignerWithTimeout) SignWithAlgorithm(rand io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	inner, ok := s.signer.(ssh.AlgorithmSigner)
	if !ok {
		// 底层 signer 不支持按算法签名，退回普通 Sign
		return s.Sign(rand, data)
	}
	return s.signWithTimeout(func() (*ssh.Signature, error) {
		return inner.SignWithAlgorithm(rand, data, algorithm)
	}, s.timeout)
}

// signWithTimeout 在超时窗口内执行一次签名操作（SSH 超时单位为秒）。
func (s *agentSignerWithTimeout) signWithTimeout(fn func() (*ssh.Signature, error), timeout time.Duration) (*ssh.Signature, error) {
	type signResult struct {
		sig *ssh.Signature
		err error
	}
	ch := make(chan signResult, 1)
	go func() {
		sig, err := fn()
		ch <- signResult{sig, err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.sig, res.err
	case <-timer.C:
		return nil, fmt.Errorf("ssh-agent sign timeout after %v", timeout)
	}
}
