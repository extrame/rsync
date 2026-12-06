package rsync

import (
	"os"
	"path/filepath"
	"testing"
)

// CollectFilesToSend 对单文件源必须产出一个以 basename 命名的 entry。
// 旧实现无条件跳过 relPath=="."，导致 push 的 file list 为空（Files scanned: 0）。
func TestCollectFilesToSendSingleFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "report.txt")
	payload := []byte("single-file push payload")
	if err := os.WriteFile(src, payload, 0644); err != nil {
		t.Fatal(err)
	}

	files, err := CollectFilesToSend(src, nil, false, false)
	if err != nil {
		t.Fatalf("CollectFilesToSend: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("got %d files, want 1", len(files))
	}
	f := files[0]
	if f.Name != "report.txt" {
		t.Errorf("Name = %q, want %q", f.Name, "report.txt")
	}
	if f.Size != int64(len(payload)) {
		t.Errorf("Size = %d, want %d", f.Size, len(payload))
	}
	if string(f.Data) != string(payload) {
		t.Errorf("Data = %q, want %q", f.Data, payload)
	}
	if f.IsSymlink {
		t.Error("regular file reported as symlink")
	}
}

// 目录源行为不变：跳过顶层 "."，只收集内容条目，名字为相对路径。
func TestCollectFilesToSendDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("bb"), 0644); err != nil {
		t.Fatal(err)
	}

	files, err := CollectFilesToSend(dir, nil, false, false)
	if err != nil {
		t.Fatalf("CollectFilesToSend: %v", err)
	}
	names := make(map[string]bool, len(files))
	for _, f := range files {
		if f.Name == "." {
			t.Fatal("top-level dot entry must not be collected for a directory source")
		}
		names[f.Name] = true
	}
	if !names["a.txt"] || !names["sub/b.txt"] {
		t.Errorf("missing directory entries, got %v", names)
	}
}

// 符号链接源：Lstat 保留 symlink 语义，entry 名取 basename，跟随目标会误传目标内容。
func TestCollectFilesToSendSymlinkSource(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("target content"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	files, err := CollectFilesToSend(link, nil, false, false)
	if err != nil {
		t.Fatalf("CollectFilesToSend: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("got %d files, want 1", len(files))
	}
	f := files[0]
	if f.Name != "link.txt" {
		t.Errorf("Name = %q, want %q", f.Name, "link.txt")
	}
	if !f.IsSymlink {
		t.Fatal("symlink source must be reported as symlink")
	}
	if f.LinkTarget != target {
		t.Errorf("LinkTarget = %q, want %q", f.LinkTarget, target)
	}
	if len(f.Data) != 0 {
		t.Errorf("symlink entry must not carry target bytes, got %q", f.Data)
	}
}

// coordinator 侧同构收集器也需支持单文件源。
func TestCoordinatorCollectFilesToSendSingleFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "data.bin")
	if err := os.WriteFile(src, []byte("xyz"), 0600); err != nil {
		t.Fatal(err)
	}

	sc := &SyncCoordinator{}
	files, err := sc.collectFilesToSend(src)
	if err != nil {
		t.Fatalf("collectFilesToSend: %v", err)
	}
	if len(files) != 1 || files[0].Name != "data.bin" {
		t.Fatalf("got %+v, want one entry named data.bin", files)
	}
}
