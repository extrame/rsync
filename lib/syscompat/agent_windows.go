//go:build windows

package syscompat

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Windows 平台的 ssh-agent 客户端：OpenSSH for Windows 把 agent 暴露在
// 固定的 named pipe（\\.\pipe\openssh-ssh-agent）上。此前 lib/rsync 与
// lib/ssh 各有一份重复实现，现收敛到本适配层。

const sshAgentPipe = `\\.\pipe\openssh-ssh-agent`

var errAgentUnsupported = errors.New("operation not supported")

// agentOpTimeout 每次命名管道操作的超时；pipe 打开可能阻塞，必须有兜底。
const agentOpTimeout = 5 * time.Second

// winAgent 通过 named pipe 与 Windows OpenSSH agent 通信。
// 每次 List/Sign 都重新打开 pipe（pipe 服务端一次连接处理一个请求）。
type winAgent struct{}

func (w *winAgent) newList() ([]*agent.Key, error) {
	type result struct {
		keys []*agent.Key
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		f, err := os.OpenFile(sshAgentPipe, os.O_RDWR, 0)
		if err != nil {
			ch <- result{nil, err}
			return
		}
		defer f.Close()
		keys, err := agent.NewClient(f).List()
		ch <- result{keys, err}
	}()
	select {
	case res := <-ch:
		return res.keys, res.err
	case <-time.After(agentOpTimeout):
		return nil, fmt.Errorf("ssh-agent list timeout after %v", agentOpTimeout)
	}
}

func (w *winAgent) List() ([]*agent.Key, error) {
	return w.newList()
}

func (w *winAgent) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	type result struct {
		sig *ssh.Signature
		err error
	}
	ch := make(chan result, 1)
	go func() {
		f, err := os.OpenFile(sshAgentPipe, os.O_RDWR, 0)
		if err != nil {
			ch <- result{nil, err}
			return
		}
		defer f.Close()
		sig, err := agent.NewClient(f).Sign(key, data)
		ch <- result{sig, err}
	}()
	select {
	case res := <-ch:
		return res.sig, res.err
	case <-time.After(agentOpTimeout):
		return nil, fmt.Errorf("ssh-agent sign timeout after %v", agentOpTimeout)
	}
}

func (w *winAgent) Signers() ([]ssh.Signer, error) {
	keys, err := w.newList()
	if err != nil {
		return nil, err
	}
	signers := make([]ssh.Signer, len(keys))
	for i, k := range keys {
		signers[i] = &winSigner{key: k, agent: w}
	}
	return signers, nil
}

func (w *winAgent) Add(key agent.AddedKey) error   { return errAgentUnsupported }
func (w *winAgent) Remove(key ssh.PublicKey) error { return errAgentUnsupported }
func (w *winAgent) RemoveAll() error               { return errAgentUnsupported }
func (w *winAgent) Lock(passphrase []byte) error   { return errAgentUnsupported }
func (w *winAgent) Unlock(passphrase []byte) error { return errAgentUnsupported }

type winSigner struct {
	key   *agent.Key
	agent *winAgent
}

func (s *winSigner) PublicKey() ssh.PublicKey {
	if pk, err := ssh.ParsePublicKey(s.key.Marshal()); err == nil {
		return pk
	}
	return nil
}

func (s *winSigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	pk, err := ssh.ParsePublicKey(s.key.Marshal())
	if err != nil {
		return nil, err
	}
	return s.agent.Sign(pk, data)
}

// SSHAgent 连接 Windows OpenSSH named pipe agent。
// agent 不可用或无密钥时返回 (nil, nil)——调用方按"无 agent"处理。
func SSHAgent() (agent.Agent, error) {
	a := &winAgent{}
	keys, err := a.newList()
	if err != nil {
		debugLog("ssh-agent not available: %v\n", err)
		return nil, nil
	}
	if len(keys) == 0 {
		debugLog("ssh-agent has no keys\n")
		return nil, nil
	}
	debugLog("ssh-agent found %d keys\n", len(keys))
	return a, nil
}
