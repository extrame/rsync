package rsync

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDeleteExtraneous 验证接收端 --delete 的核心算法：
// 删除本地存在但 file list 中没有的条目，保留在列表中的文件/目录/符号链接。
func TestDeleteExtraneous(t *testing.T) {
	root := t.TempDir()
	// 本地树：
	//   keep.txt          (在列表中)
	//   sub/              (在列表中)
	//   sub/keep2.txt     (在列表中)
	//   extra.txt         (多余 → 删)
	//   olddir/o.txt      (多余目录 → 删)
	//   badlink -> nowhere (多余符号链接 → 删)
	mustWrite(t, filepath.Join(root, "keep.txt"), "keep")
	mustMkdir(t, filepath.Join(root, "sub"))
	mustWrite(t, filepath.Join(root, "sub", "keep2.txt"), "keep2")
	mustWrite(t, filepath.Join(root, "extra.txt"), "extra")
	mustMkdir(t, filepath.Join(root, "olddir"))
	mustWrite(t, filepath.Join(root, "olddir", "o.txt"), "old")
	if err := os.Symlink("nowhere", filepath.Join(root, "badlink")); err != nil {
		t.Fatal(err)
	}

	// sender file list：只含 "." + keep.txt + sub/ + sub/keep2.txt
	entries := []FileEntry{
		{Name: "."},
		{Name: "keep.txt"},
		{Name: "sub", IsDir: true},
		{Name: "sub/keep2.txt"},
	}

	r := NewReceiver(nil, nil, root)
	if err := r.deleteExtraneous(entries); err != nil {
		t.Fatalf("deleteExtraneous: %v", err)
	}

	// 保留的应存在
	for _, p := range []string{"keep.txt", "sub", "sub/keep2.txt"} {
		if _, err := os.Lstat(filepath.Join(root, p)); err != nil {
			t.Errorf("expected %s to remain: %v", p, err)
		}
	}
	// 多余的应删除
	for _, p := range []string{"extra.txt", "olddir", "badlink"} {
		if _, err := os.Lstat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Errorf("expected %s to be deleted, got err=%v", p, err)
		}
	}

	// 统计：2 普通文件（extra.txt + olddir/o.txt，递归删除目录树时
	// 内部文件分别计数，符合 rsync delete_item DEL_RECURSE 语义）
	// + 1 目录 + 1 符号链接
	if r.deletedFiles != 2 || r.deletedDirs != 1 || r.deletedSymlinks != 1 {
		t.Errorf("stats: files=%d dirs=%d symlinks=%d, want 2/1/1",
			r.deletedFiles, r.deletedDirs, r.deletedSymlinks)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
}
