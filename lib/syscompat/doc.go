// Package syscompat 是 gosync 的系统适配层。
//
// 设计原则（对齐"系统特殊特性尽量往系统适配层集中，并抽象"）：
//
//   - 所有依赖平台 syscall / OS 特性的实现（POSIX uid/gid、lchown、
//     setuid 位 chmod、终端检测、SSH agent 的 Unix socket / Windows
//     named pipe 差异）只允许出现在本包内，用 //go:build 按平台拆分；
//   - 业务层（lib/rsync、lib/ssh 等）只依赖本包导出的平台无关抽象函数，
//     不出现 syscall、平台常量或 //go:build 分支；
//   - Windows 下缺失的能力以 no-op / false / -1 降级，保持接口签名不变，
//     使调用方无需平台分支。
//
// 当前抽象面：
//
//	IsTerminal(f)                     终端检测（实时进度依赖 \r 刷新，非 TTY 降级）
//	StatOwner(info)                   从 FileInfo 提取数字 uid/gid
//	ChownPath(path, uid, gid, symlink) chown/lchown（Windows no-op）
//	ChmodPath(path, mode)             含 setuid/setgid/sticky 的 chmod
//	Euid()                            当前进程有效 uid（Windows 返回 -1）
//	SSHAgent()                        本机 ssh-agent 客户端
package syscompat
