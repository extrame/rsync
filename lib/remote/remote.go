package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/extrame/rsync/lib/flist"
	gossh "github.com/extrame/rsync/lib/ssh"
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
	conn   *gossh.Connection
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

	// IPv6 字面量用 [addr]:port，不能用第一个 ':' 切分。
	if strings.HasPrefix(host, "[") {
		if end := strings.IndexByte(host, ']'); end >= 0 {
			config.Host = host[1:end]
			if end+1 < len(host) && host[end+1] == ':' {
				portStr := host[end+2:]
				var port int
				if _, err := fmt.Sscanf(portStr, "%d", &port); err == nil {
					config.Port = port
				}
			}
		} else {
			config.Host = host
		}
	} else if idx := strings.Index(host, ":"); idx != -1 {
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
	usr, err := os.UserHomeDir()
	if err != nil {
		debugf("[SSHCFG] UserHomeDir failed: %v — 使用默认端口 %d\n", err, c.Port)
		return
	}

	sshConfigPath := filepath.Join(usr, ".ssh", "config")
	if _, err := os.Stat(sshConfigPath); os.IsNotExist(err) {
		debugf("[SSHCFG] %s 不存在 — 使用默认端口 %d\n", sshConfigPath, c.Port)
		return
	}

	data, err := os.ReadFile(sshConfigPath)
	if err != nil {
		// 关键：此前此处静默 return，config 读取失败（权限/沙箱/HOME 不同）
		// 时无任何提示就回退默认 22，导致"时有时无"的端口错配难以排查。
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
	config := &gossh.SSHConfig{
		User:     c.User,
		Host:     c.Host,
		Port:     c.Port,
		KeyFile:  c.KeyFile,
		Password: c.Password,
		Timeout:  c.Timeout,
	}

	conn, err := config.Connect()
	if err != nil {
		return nil, err
	}

	return &Connection{
		conn:   conn,
		config: c,
	}, nil
}

func (c *Connection) Close() error {
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

func (c *Connection) Execute(cmd string) (string, error) {
	if c.conn == nil {
		return "", fmt.Errorf("not connected")
	}
	return c.conn.Execute(cmd)
}

func (c *Connection) UploadFile(localPath, remotePath string) error {
	if c.conn == nil {
		return fmt.Errorf("not connected")
	}
	return c.conn.UploadFile(localPath, remotePath)
}

func (c *Connection) UploadFileWithMtime(localPath, remotePath string, mtime int64) error {
	if c.conn == nil {
		return fmt.Errorf("not connected")
	}
	return c.conn.UploadFileWithMtime(localPath, remotePath, mtime)
}

func (c *Connection) DownloadFile(remotePath, localPath string) error {
	if c.conn == nil {
		return fmt.Errorf("not connected")
	}
	return c.conn.DownloadFile(remotePath, localPath)
}

type RemoteFileList struct {
	conn *Connection
}

func NewRemoteFileList(config *SSHConfig) *RemoteFileList {
	return &RemoteFileList{}
}

func (rfl *RemoteFileList) Connect(config *SSHConfig) error {
	conn, err := config.Connect()
	if err != nil {
		return err
	}
	rfl.conn = conn
	return nil
}

func (rfl *RemoteFileList) Close() error {
	if rfl.conn != nil {
		return rfl.conn.Close()
	}
	return nil
}

func (rfl *RemoteFileList) ListDirectory(path string) (*flist.FileList, error) {
	cmd := fmt.Sprintf("find %s -type f -printf '%%s %%T@ %%p\\n'", path)

	output, err := rfl.conn.Execute(cmd)
	if err != nil {
		return nil, fmt.Errorf("failed to list remote directory: %w", err)
	}

	fl := flist.New()

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		parts := strings.SplitN(line, " ", 3)
		if len(parts) < 3 {
			continue
		}

		var size int64
		fmt.Sscanf(parts[0], "%d", &size)

		var mtime float64
		fmt.Sscanf(parts[1], "%f", &mtime)

		filePath := parts[2]
		modTime := time.Unix(int64(mtime), 0)

		entry := &flist.FileEntry{
			Name:  filePath,
			Path:  filePath,
			Size:  size,
			Mtime: modTime,
		}

		fl.Add(entry)
	}

	return fl, nil
}

func (rfl *RemoteFileList) GetFileChecksum(path string) ([]byte, error) {
	cmd := fmt.Sprintf("md5sum %s | cut -d' ' -f1", path)

	output, err := rfl.conn.Execute(cmd)
	if err != nil {
		return nil, fmt.Errorf("failed to get file checksum: %w", err)
	}

	hashStr := strings.TrimSpace(string(output))
	hash := []byte(hashStr)

	return hash, nil
}

func (rfl *RemoteFileList) DownloadFile(remotePath, localPath string) error {
	return rfl.conn.DownloadFile(remotePath, localPath)
}

func (rfl *RemoteFileList) UploadFile(localPath, remotePath string) error {
	return rfl.conn.UploadFile(localPath, remotePath)
}

type RemoteSync struct {
	localConfig  *SSHConfig
	remoteConfig *SSHConfig
	conn         *Connection
}

func NewRemoteSync() *RemoteSync {
	return &RemoteSync{}
}

func (rs *RemoteSync) SetLocal(localPath string) {
	rs.localConfig = &SSHConfig{}
	rs.localConfig.Host = "localhost"
}

func (rs *RemoteSync) SetRemote(host string) {
	rs.remoteConfig = NewSSHConfig(host)
}

func (rs *RemoteSync) Connect() error {
	conn, err := rs.remoteConfig.Connect()
	if err != nil {
		return err
	}
	rs.conn = conn
	return nil
}

func (rs *RemoteSync) Close() error {
	if rs.conn != nil {
		return rs.conn.Close()
	}
	return nil
}

func ParseHostString(hostStr string) (user, host, port string, err error) {
	port = "22"

	if strings.Contains(hostStr, "@") {
		parts := strings.SplitN(hostStr, "@", 2)
		user = parts[0]
		hostStr = parts[1]
	}

	// [IPv6]:port；也兼容不带端口的 [IPv6]。
	if strings.HasPrefix(hostStr, "[") {
		if end := strings.IndexByte(hostStr, ']'); end >= 0 {
			host = hostStr[1:end]
			if end+1 < len(hostStr) && hostStr[end+1] == ':' {
				port = hostStr[end+2:]
			}
		} else {
			host = hostStr
		}
	} else if idx := strings.LastIndexByte(hostStr, ':'); idx >= 0 {
		host = hostStr[:idx]
		port = hostStr[idx+1:]
	} else {
		host = hostStr
	}

	return user, host, port, nil
}

func IsRemotePath(path string) bool {
	return strings.Contains(path, ":") &&
		!strings.HasPrefix(path, "./") &&
		!strings.HasPrefix(path, "/")
}

func ParseRemotePath(path string) (host, remotePath string) {
	idx := strings.IndexByte(path, ':')
	// IPv6 字面量 [::1] 内部的 ':' 不是 host/path 分隔符：跳过 [...] 再找。
	if open := strings.IndexByte(path, '['); open >= 0 && (idx < 0 || open < idx) {
		if close := strings.IndexByte(path[open:], ']'); close >= 0 {
			after := open + close + 1
			if idx < after {
				idx = strings.IndexByte(path[after:], ':')
				if idx >= 0 {
					idx += after
				}
			}
		}
	}
	if idx != -1 {
		host = path[:idx]
		remotePath = path[idx+1:]
		return host, remotePath
	}
	return "", path
}

func BuildRemotePath(host, path string) string {
	return fmt.Sprintf("%s:%s", host, path)
}

func (c *SSHConfig) BuildSSHArgs() []string {
	var args []string
	if c.Port != 0 && c.Port != 22 {
		args = append(args, "-p", fmt.Sprintf("%d", c.Port))
	}
	if c.KeyFile != "" {
		args = append(args, "-i", c.KeyFile)
	}
	if c.User != "" {
		args = append(args, "-l", c.User)
	}
	return args
}
