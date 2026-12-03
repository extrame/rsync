package ssh

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/extrame/rsync/lib/syscompat"
)

// debugf 仅在 GOSYNC_DEBUG 非空时输出调试信息到 stderr。
var debugf = func(format string, args ...interface{}) {
	if os.Getenv("GOSYNC_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, format, args...)
	}
}

type SSHConfig struct {
	User     string
	Host     string
	Port     int
	KeyFile  string
	Password string
	Timeout  int
}

type Connection struct {
	client *ssh.Client
	config *SSHConfig
}

func NewSSHConfig(host string) *SSHConfig {
	config := &SSHConfig{
		Port:    22,
		Timeout: 30,
	}

	parts := strings.Split(host, "@")
	if len(parts) == 2 {
		config.User = parts[0]
		host = parts[1]
	}

	if idx := strings.Index(host, ":"); idx != -1 {
		config.Host = host[:idx]
		portStr := host[idx+1:]
		var port int
		if _, err := fmt.Sscanf(portStr, "%d", &port); err == nil {
			config.Port = port
		}
	} else {
		config.Host = host
	}

	config.loadSSHConfig()
	if config.Port == 0 {
		config.Port = 22
	}
	if config.Timeout == 0 {
		config.Timeout = 30
	}

	return config
}

func (c *SSHConfig) loadSSHConfig() {
	usr, err := user.Current()
	if err != nil {
		debugf("[SSHCFG] user.Current failed: %v — 使用默认端口 %d\n", err, c.Port)
		return
	}

	sshConfigPath := filepath.Join(usr.HomeDir, ".ssh", "config")
	if _, err := os.Stat(sshConfigPath); os.IsNotExist(err) {
		debugf("[SSHCFG] %s 不存在 — 使用默认端口 %d\n", sshConfigPath, c.Port)
		return
	}

	data, err := os.ReadFile(sshConfigPath)
	if err != nil {
		// 读取失败（权限/沙箱/HOME 不同）此前被静默吞掉并回退默认 22，
		// 造成端口"时有时无"。现在显式记录原因，且调用方可用 --port 覆盖。
		debugf("[SSHCFG] 读取 %s 失败: %v — 使用默认端口 %d（可用 --port 显式指定）\n",
			sshConfigPath, err, c.Port)
		return
	}
	debugf("[SSHCFG] 已读取 %s (%d 字节)\n", sshConfigPath, len(data))

	currentHost := c.Host
	isInHost := false
	var hostAlias string

	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)

		if strings.HasPrefix(line, "Host ") {
			hostAlias = strings.TrimSpace(strings.TrimPrefix(line, "Host "))
			isInHost = currentHost == hostAlias
			continue
		}

		if !isInHost {
			continue
		}

		if strings.HasPrefix(line, "HostName ") {
			if c.Host == currentHost {
				c.Host = strings.TrimSpace(strings.TrimPrefix(line, "HostName "))
			}
		} else if strings.HasPrefix(line, "Port ") && c.Port == 22 {
			portStr := strings.TrimSpace(strings.TrimPrefix(line, "Port "))
			var port int
			if _, err := fmt.Sscanf(portStr, "%d", &port); err == nil {
				c.Port = port
			}
		} else if strings.HasPrefix(line, "User ") && c.User == "" {
			c.User = strings.TrimSpace(strings.TrimPrefix(line, "User "))
		} else if strings.HasPrefix(line, "IdentityFile ") && c.KeyFile == "" {
			keyFile := os.ExpandEnv(strings.TrimSpace(strings.TrimPrefix(line, "IdentityFile ")))
			if _, err := os.Stat(keyFile); err == nil {
				c.KeyFile = keyFile
			}
		}
	}
}

func (c *SSHConfig) Connect() (*Connection, error) {
	var authMethods []ssh.AuthMethod

	if c.Password != "" {
		authMethods = append(authMethods, ssh.Password(c.Password))
	}

	if c.KeyFile != "" {
		signer, err := loadKeyFile(c.KeyFile)
		if err == nil {
			authMethods = append(authMethods, ssh.PublicKeys(signer))
		}
	}

	if agentClient, err := syscompat.SSHAgent(); err == nil && agentClient != nil {
		signers, sErr := agentClient.Signers()
		if sErr == nil && len(signers) > 0 {
			authMethods = append(authMethods, ssh.PublicKeys(signers...))
		}
	}

	if len(authMethods) == 0 {
		usr, _ := user.Current()
		defaultKeys := []string{"id_rsa", "id_ed25519", "id_dsa", "id_ecdsa"}
		for _, keyName := range defaultKeys {
			defaultKeyFile := filepath.Join(usr.HomeDir, ".ssh", keyName)
			if _, err := os.Stat(defaultKeyFile); err == nil {
				if signer, err := loadKeyFile(defaultKeyFile); err == nil {
					authMethods = append(authMethods, ssh.PublicKeys(signer))
					break
				}
			}
		}
	}

	if len(authMethods) == 0 {
		return nil, fmt.Errorf("no authentication method available")
	}

	timeout := 30 * time.Second
	if c.Timeout > 0 {
		timeout = time.Duration(c.Timeout) * time.Second
	}

	config := &ssh.ClientConfig{
		User:            c.User,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         timeout,
	}

	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	client, err := ssh.Dial("tcp", addr, config)
	if err != nil {
		return nil, fmt.Errorf("SSH dial failed: %w", err)
	}

	return &Connection{
		client: client,
		config: c,
	}, nil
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

	signer, err := ssh.ParsePrivateKey(buffer[:length])
	if err != nil {
		return nil, err
	}

	return signer, nil
}

func (c *Connection) Close() error {
	if c.client != nil {
		return c.client.Close()
	}
	return nil
}

func (c *Connection) Session() (*ssh.Session, error) {
	return c.client.NewSession()
}

func (c *Connection) Execute(cmd string) (string, error) {
	session, err := c.Session()
	if err != nil {
		return "", err
	}
	defer session.Close()

	output, err := session.CombinedOutput(cmd)
	if err != nil {
		return "", err
	}

	return string(output), nil
}

func (c *Connection) UploadFile(localPath, remotePath string) error {
	session, err := c.Session()
	if err != nil {
		return err
	}
	defer session.Close()

	writer, err := session.StdinPipe()
	if err != nil {
		return err
	}

	cmd := fmt.Sprintf("cat > %s", remotePath)
	if err := session.Start(cmd); err != nil {
		return err
	}

	file, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer file.Close()

	if _, err := io.Copy(writer, file); err != nil {
		return err
	}

	writer.Close()
	return session.Wait()
}

func (c *Connection) UploadFileWithMtime(localPath, remotePath string, mtime int64) error {
	session, err := c.Session()
	if err != nil {
		return err
	}
	defer session.Close()

	writer, err := session.StdinPipe()
	if err != nil {
		return err
	}

	cmd := fmt.Sprintf("cat > %s", remotePath)
	if err := session.Start(cmd); err != nil {
		return err
	}

	file, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer file.Close()

	if _, err := io.Copy(writer, file); err != nil {
		return err
	}

	writer.Close()
	if err := session.Wait(); err != nil {
		return err
	}

	touchSession, err := c.Session()
	if err != nil {
		return nil
	}
	defer touchSession.Close()

	touchCmd := fmt.Sprintf("touch -d @%d %s", mtime, remotePath)
	return touchSession.Run(touchCmd)
}

func (c *Connection) DownloadFile(remotePath, localPath string) error {
	session, err := c.Session()
	if err != nil {
		return err
	}
	defer session.Close()

	cmd := fmt.Sprintf("cat %s", remotePath)
	output, err := session.Output(cmd)
	if err != nil {
		return err
	}

	return os.WriteFile(localPath, output, 0644)
}

func init() {
	signal.Ignore(syscall.SIGINT)
}
