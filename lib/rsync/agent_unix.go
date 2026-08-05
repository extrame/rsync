//go:build !windows

package rsync

import (
	"net"
	"os"

	"golang.org/x/crypto/ssh/agent"
)

func getSSHAgent() (agent.Agent, error) {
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
