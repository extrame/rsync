//go:build !windows

package syscompat

import (
	"net"
	"os"

	"golang.org/x/crypto/ssh/agent"
)

// SSHAgent 连接本机 ssh-agent（Unix socket，由 SSH_AUTH_SOCK 指定）。
// 未设置环境变量或连接失败时返回 (nil, nil)——调用方按"无 agent"处理。
func SSHAgent() (agent.Agent, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, nil
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return nil, err
	}
	return agent.NewClient(conn), nil
}
