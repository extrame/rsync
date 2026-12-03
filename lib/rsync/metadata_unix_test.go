//go:build !windows

package rsync

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/extrame/rsync/lib/syscompat"
)

// chown 需要 root。在 root 环境下验证数字 uid/gid 确实落盘；非 root 下
// applyFileMetadata 会降级处理（chown 失败只记 debug、不返回错误）。
func TestApplyFileMetadataChown(t *testing.T) {
	if syscompat.Euid() != 0 {
		t.Skip("chown requires root")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}

	r := NewReceiver(nil, nil, dir)
	r.SetPreserveUIDGID(true, true)
	// 用 nobody（65534，主流 Unix 均存在）验证落盘。
	const nobody = 65534
	r.applyFileMetadata(path, 0100644, nobody, nobody, false)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("Stat_t unavailable: %T", info.Sys())
	}
	if st.Uid != nobody || st.Gid != nobody {
		t.Fatalf("uid/gid = %d/%d, want %d/%d", st.Uid, st.Gid, nobody, nobody)
	}
}

// 符号链接的 chown 必须用 lchown（改链接自身，不跟随到目标）。
func TestApplyFileMetadataLchownSymlink(t *testing.T) {
	if syscompat.Euid() != 0 {
		t.Skip("lchown requires root")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	r := NewReceiver(nil, nil, dir)
	r.SetPreserveUIDGID(true, true)
	const nobody = 65534
	r.applyFileMetadata(link, 0120777, nobody, nobody, true)

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("Stat_t unavailable: %T", info.Sys())
	}
	if st.Uid != nobody || st.Gid != nobody {
		t.Fatalf("symlink uid/gid = %d/%d, want %d/%d", st.Uid, st.Gid, nobody, nobody)
	}
	// 目标文件的属主保持不变
	tinfo, _ := os.Stat(target)
	tst := tinfo.Sys().(*syscall.Stat_t)
	if tst.Uid == nobody || tst.Gid == nobody {
		t.Fatalf("symlink target ownership changed by lchown")
	}
}
