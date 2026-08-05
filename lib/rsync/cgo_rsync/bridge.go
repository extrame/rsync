// Package cgo_rsync 提供了Go和C rsync之间的桥接
package cgo_rsync

/*
#cgo CFLAGS: -I/Users/liuming/workspace/Other/rsync
#cgo LDFLAGS: -L/Users/liuming/workspace/Other/rsync -lrsync -liconv -L/opt/homebrew/opt/openssl@3/lib -lcrypto -lz

#include <stdio.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <signal.h>
#include <fcntl.h>

// 外部rsync C库函数
extern void start_server(int f_in, int f_out, int argc, char *argv[]);
extern int child_main(int argc, char *argv[]);
extern int am_server;
extern int am_sender;
extern int recurse;
extern int allow_inc_recurse;
extern int inc_recurse;
extern int need_messages_from_generator;
extern int relative_paths;
extern void set_allow_inc_recurse(void);
extern char *shell_cmd;
extern int do_compression;
extern int do_compression_level;

// 全局变量存储pipes
static int to_child[2];
static int from_child[2];
static int err_pipe[2];
static int child_pid = -1;
static int dump_fd = -1;
static int native_available = 1;

// 暴露给Go层的native库检查函数
int rsync_is_native_available(void) {
    return native_available;
}

void rsync_set_native_available(int v) {
    native_available = v;
}

// 在 fork 后的子进程里重置所有信号处理器为 SIG_DFL 并清空信号掩码。
// 这是必须的：cgo 进程的 Go runtime 注册了一堆信号处理器，fork 后
// 子进程继承了这些处理器但 Go runtime 自身状态不一致，一旦收到任何
// 信号（例如 SIGUSR2/SIGCHLD/SIGPIPE），就会抛
// "signal_recv: inconsistent state" 导致进程崩溃。
static void reset_all_signals_for_child(void) {
    for (int sig = 1; sig < 32; sig++) {
        signal(sig, SIG_DFL);
    }
    sigset_t set;
    sigemptyset(&set);
    sigprocmask(SIG_SETMASK, &set, NULL);
}

// 启动rsync --server子进程
int rsync_server_start(const char *path, int is_sender) {
    fprintf(stderr, "[C] starting rsync --server for path: %s, is_sender=%d\n", path, is_sender);
    if (pipe(to_child) < 0) { perror("[C] pipe to_child failed"); return -1; }
    if (pipe(from_child) < 0) { perror("[C] pipe from_child failed"); return -1; }
    if (pipe(err_pipe) < 0) { perror("[C] pipe err_pipe failed"); return -1; }

    child_pid = fork();
    if (child_pid < 0) { perror("[C] fork failed"); return -1; }

    if (child_pid == 0) {
        // child: 在任何其他代码前重置信号处理器（避免 Go runtime 干扰）
        reset_all_signals_for_child();
        // child: rsync --server
        close(to_child[1]);
        close(from_child[0]);
        close(err_pipe[0]);
        dup2(to_child[0], 0);
        dup2(from_child[1], 1);
        dup2(err_pipe[1], 2);
        close(to_child[0]);
        close(from_child[1]);
        close(err_pipe[1]);
        if (is_sender) {
            fprintf(stderr, "[C] child exec: rsync --server --sender . %s\n", path);
            execlp("rsync", "rsync", "--server", "--sender", ".", path, NULL);
        } else {
            fprintf(stderr, "[C] child exec: rsync --server . %s\n", path);
            execlp("rsync", "rsync", "--server", ".", path, NULL);
        }
        perror("[C] execlp failed");
        exit(1);
    }

    // parent
    fprintf(stderr, "[C] child pid=%d\n", (int)child_pid);
    close(to_child[0]);
    close(from_child[1]);
    close(err_pipe[1]);
    return 0;
}

// 直接调用rsync C库start_server函数，在子进程中运行
// compress_level: 0=不压缩, 1-9=压缩级别
int rsync_server_start_native(const char *path, int is_sender, int compress_level) {
    if (!native_available) {
        fprintf(stderr, "[C] native rsync library not available\n");
        return -1;
    }
    fprintf(stderr, "[C] starting rsync native server for path: %s, is_sender=%d\n", path, is_sender);
    if (pipe(to_child) < 0) { perror("[C] pipe to_child failed"); return -1; }
    if (pipe(from_child) < 0) { perror("[C] pipe from_child failed"); return -1; }
    if (pipe(err_pipe) < 0) { perror("[C] pipe err_pipe failed"); return -1; }

    child_pid = fork();
    if (child_pid < 0) { perror("[C] fork failed"); return -1; }

    if (child_pid == 0) {
            // child: 在任何其他代码前重置信号处理器（避免 Go runtime 干扰）
            reset_all_signals_for_child();
            // child: directly call rsync C library start_server
            close(to_child[1]);
            close(from_child[0]);
            close(err_pipe[0]);
            dup2(to_child[0], 0);
            dup2(from_child[1], 1);
            dup2(err_pipe[1], 2);
            close(to_child[0]);
            close(from_child[1]);
            close(err_pipe[1]);
            fprintf(stderr, "[C] child calling start_server\n");
            // 关闭非阻塞模式以便read_int能正常阻塞读取
            // start_server会调用set_nonblocking，但可能影响read
            int flags = fcntl(0, F_GETFL, 0);
            fcntl(0, F_SETFL, flags & ~O_NONBLOCK);
            flags = fcntl(1, F_GETFL, 0);
            fcntl(1, F_SETFL, flags & ~O_NONBLOCK);
            // child_main 不会解析 options，必须手动设置 am_server/am_sender，
            // 否则 setup_protocol 里的 check_sub_protocol 也不会被调用
            //
            // 设置 server 角色
            am_server = 1;
            am_sender = is_sender;  // 根据参数设置 sender/receiver 角色
            recurse = 1;
            relative_paths = 0;  // 必须设为0，否则 do_server_sender 不会 change_dir
            // 关键：set_allow_inc_recurse() 在 compat.c:179-180 会检查：
            // else if (am_server && strchr(client_info, 'i') == NULL)
            //     allow_inc_recurse = 0;
            // compat.c:166: client_info = shell_cmd ? shell_cmd : ""
            // 'i' 表示支持 incremental recursion。Go sender 当前未实现 inc_recurse
            // 所需的 NDX 协调，所以我们使用一个不含 'i' 的 shell_cmd 来禁用 inc_recurse，
            // 让 server 走简单分支（一次发送完整 flist，等待 tokens 即可）。
            shell_cmd = "";  // 不含 'i'，allow_inc_recurse=0，避免 NDX 协调复杂性
            // 启用压缩（对应命令行 -z 选项）
            if (compress_level > 0) {
                do_compression = 1;
                do_compression_level = compress_level;
            }
            // TRACE: verify values
            fprintf(stderr, "[C] BRIDGE: am_server=%d am_sender=%d recurse=%d shell_cmd=%s\n",
                    am_server, am_sender, recurse, shell_cmd);
            fflush(stderr);
            // do_server_sender 的参数：
            // argv[0] = 源目录路径（会 chdir 到这里）
            // argv[1...] = 要发送的文件列表
            char *argv[] = {(char *)path, ".", NULL};
            int argc = 2;
            fprintf(stderr, "[C] calling child_main...\n");
            int ret = child_main(argc, argv);
            fprintf(stderr, "[C] child_main returned %d\n", ret);
            fflush(stderr);
            _exit(0);
        }

    // parent
    fprintf(stderr, "[C] native child pid=%d\n", (int)child_pid);
    close(to_child[0]);
    close(from_child[1]);
    close(err_pipe[1]);
    return 0;
}

// 发送数据到rsync
int rsync_server_write(const char *data, int len) {
    int n = write(to_child[1], data, len);
    return n;
}

// 从rsync读取数据
int rsync_server_read(char *buf, int len) {
    int n = read(from_child[0], buf, len);
    return n;
}

// 从rsync stderr读取
int rsync_server_read_err(char *buf, int len) {
    int n = read(err_pipe[0], buf, len);
    return n;
}

// 关闭rsync子进程
int rsync_server_close() {
    if (child_pid > 0) {
        kill(child_pid, SIGTERM);
        int status;
        waitpid(child_pid, &status, 0);
        fprintf(stderr, "[C] child exited with code %d\n", WEXITSTATUS(status));
        child_pid = -1;
    }
    return 0;
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

func cBool(b bool) C.int {
	if b {
		return 1
	}
	return 0
}

type RsyncServer struct {
	started bool
	native  bool
}

// NewRsyncServer 创建rsync server实例
func NewRsyncServer() *RsyncServer {
	return &RsyncServer{}
}

// Start 启动本地rsync --server（通过子进程调用外部rsync）
// sender=true 表示 server 作为 sender，sender=false 表示 server 作为 receiver
func (s *RsyncServer) Start(path string, sender bool) error {
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))
	if ret := C.rsync_server_start(cPath, cBool(sender)); ret != 0 {
		return fmt.Errorf("failed to start rsync server: %d", ret)
	}
	s.started = true
	s.native = false
	return nil
}

// StartNative 启动本地rsync server（直接调用C库start_server）
// sender=true 表示 server 作为 sender，sender=false 表示 server 作为 receiver
// compressLevel: 0=不压缩, 1-9=压缩级别
func (s *RsyncServer) StartNative(path string, sender bool, compressLevel int) error {
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))
	if ret := C.rsync_server_start_native(cPath, cBool(sender), C.int(compressLevel)); ret != 0 {
		return fmt.Errorf("native rsync server not available")
	}
	s.started = true
	s.native = true
	return nil
}

// Write 向rsync server写入数据
func (s *RsyncServer) Write(data []byte) (int, error) {
	if !s.started {
		return 0, fmt.Errorf("rsync server not started")
	}
	if len(data) == 0 {
		return 0, nil
	}
	n := C.rsync_server_write((*C.char)(unsafe.Pointer(&data[0])), C.int(len(data)))
	return int(n), nil
}

// Read 从rsync server读取数据
func (s *RsyncServer) Read(buf []byte) (int, error) {
	if !s.started {
		return 0, fmt.Errorf("rsync server not started")
	}
	if len(buf) == 0 {
		return 0, nil
	}
	n := C.rsync_server_read((*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf)))
	if n == 0 {
		return 0, fmt.Errorf("EOF")
	}
	return int(n), nil
}

// ReadErr 从rsync server stderr读取
func (s *RsyncServer) ReadErr(buf []byte) (int, error) {
	if !s.started {
		return 0, fmt.Errorf("rsync server not started")
	}
	if len(buf) == 0 {
		return 0, nil
	}
	n := C.rsync_server_read_err((*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf)))
	return int(n), nil
}

// Close 关闭rsync server
func (s *RsyncServer) Close() error {
	if !s.started {
		return nil
	}
	C.rsync_server_close()
	s.started = false
	return nil
}

// IsNativeAvailable 检查cgo native库是否可用
func IsNativeAvailable() bool {
	return C.rsync_is_native_available() != 0
}

// EnableNative 启用cgo native库
func EnableNative() {
	C.rsync_set_native_available(1)
}
