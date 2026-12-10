package rsync

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// findEntry 在 file list 中按名字查找条目。
func findEntry(files []FileToSend, name string) *FileToSend {
	for i := range files {
		if files[i].Name == name {
			return &files[i]
		}
	}
	return nil
}

// TestUnsafeSymlink 覆盖 util1.c:unsafe_symlink 的关键分支：
// 绝对路径、中间 /../、结尾 /..、以及以链接所在目录深度为余量的越界判断。
func TestUnsafeSymlink(t *testing.T) {
	cases := []struct {
		dest, src string
		unsafe    bool
		why       string
	}{
		{"/etc/passwd", "sub/link", true, "绝对路径一律不安全"},
		{"", "sub/link", true, "空目标不安全"},
		{"a/../b", "sub/link", true, "中间出现 /../"},
		{"..", "sub/link", false, "单个 .. 从 sub 回到根，未越界"},
		{"../..", "sub/link", true, "两层 .. 从 sub 越界"},
		{"target.txt", "sub/link", false, "同目录相对目标安全"},
		{"../sibling", "sub/link", false, "回一层再进，仍在树内"},
		{"../../x", "sub/deep/link", false, "深处链接回两层仍在树内"},
		{"../../../x", "sub/deep/link", true, "越出传输根"},
		{"dir/file", "a/b/link", false, "普通相对路径"},
	}
	for _, c := range cases {
		if got := unsafeSymlink(c.dest, c.src); got != c.unsafe {
			t.Errorf("unsafeSymlink(%q, %q) = %v, want %v (%s)",
				c.dest, c.src, got, c.unsafe, c.why)
		}
	}
}

// TestCollectCopyLinksDir 验证 -L 对符号链接目录的递归解引用：
// 链接目录应变成普通目录条目，其内容以“链接名/子项”出现在 file list 中。
func TestCollectCopyLinksDir(t *testing.T) {
	src := t.TempDir()
	real := filepath.Join(src, "realdir")
	if err := os.MkdirAll(filepath.Join(real, "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "a.txt"), []byte("A"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "nested", "b.txt"), []byte("B"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("realdir", filepath.Join(src, "dirlink")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	// 未开启：dirlink 作为符号链接条目，且不递归其内容。
	plain, err := collectFilesToSendPolicy(src, nil, false, false, LinkPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	pl := findEntry(plain, "dirlink")
	if pl == nil || !pl.IsSymlink {
		t.Fatalf("no policy: dirlink should stay a symlink: %+v", pl)
	}
	if findEntry(plain, "dirlink/a.txt") != nil {
		t.Errorf("no policy: should not recurse into dirlink")
	}

	// -L：dirlink 变成目录条目并递归内容。
	deref, err := collectFilesToSendPolicy(src, nil, false, false, LinkPolicy{CopyLinks: true})
	if err != nil {
		t.Fatal(err)
	}
	dl := findEntry(deref, "dirlink")
	if dl == nil {
		t.Fatal("-L: dirlink entry missing")
	}
	if dl.IsSymlink {
		t.Errorf("-L: dirlink still a symlink, want directory")
	}
	if dl.Mode&0170000 != 0040000 {
		t.Errorf("-L: dirlink mode = 0%o, want S_IFDIR", dl.Mode&0170000)
	}
	for _, name := range []string{"dirlink/a.txt", "dirlink/nested", "dirlink/nested/b.txt"} {
		e := findEntry(deref, name)
		if e == nil {
			t.Errorf("-L: missing recurse entry %q", name)
			continue
		}
		if e.IsSymlink {
			t.Errorf("-L: %q should be a real entry", name)
		}
	}
	if e := findEntry(deref, "dirlink/a.txt"); e != nil && string(e.Data) != "A" {
		t.Errorf("-L: dirlink/a.txt data = %q, want A", string(e.Data))
	}
}

// TestCollectCopyDirLinks 验证 -k：仅目录链接被 deref，文件链接仍作为链接。
func TestCollectCopyDirLinks(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "realdir"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "realdir", "a.txt"), []byte("A"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "target.txt"), []byte("T"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("realdir", filepath.Join(src, "dirlink")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink("target.txt", filepath.Join(src, "filelink")); err != nil {
		t.Fatal(err)
	}

	files, err := collectFilesToSendPolicy(src, nil, false, false, LinkPolicy{CopyDirLinks: true})
	if err != nil {
		t.Fatal(err)
	}
	if dl := findEntry(files, "dirlink"); dl == nil || dl.IsSymlink {
		t.Errorf("-k: dirlink should be dereferenced to a dir: %+v", dl)
	}
	if findEntry(files, "dirlink/a.txt") == nil {
		t.Errorf("-k: dirlink contents not recursed")
	}
	if fl := findEntry(files, "filelink"); fl == nil || !fl.IsSymlink {
		t.Errorf("-k: filelink should stay a symlink (only dirlinks deref): %+v", fl)
	}
}

// TestCollectCopyUnsafeLinks 验证 --copy-unsafe-links：
// 指向树外的链接被 deref，指向树内的链接保持为链接。
func TestCollectCopyUnsafeLinks(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	outside := filepath.Join(root, "outside.txt")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("OUT"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "inside.txt"), []byte("IN"), 0644); err != nil {
		t.Fatal(err)
	}
	// 不安全：../outside.txt 从传输根 src 越出（链接位于传输根，深度 0，
	// 一层 .. 即越界），且实际指向存在的文件。
	if err := os.Symlink("../outside.txt", filepath.Join(src, "badlink")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	// 安全：同目录相对链接。
	if err := os.Symlink("inside.txt", filepath.Join(src, "goodlink")); err != nil {
		t.Fatal(err)
	}

	files, err := collectFilesToSendPolicy(src, nil, false, false, LinkPolicy{CopyUnsafeLinks: true})
	if err != nil {
		t.Fatal(err)
	}
	bad := findEntry(files, "badlink")
	if bad == nil {
		t.Fatal("badlink missing")
	}
	if bad.IsSymlink {
		t.Errorf("--copy-unsafe-links: badlink should be dereferenced")
	}
	if string(bad.Data) != "OUT" {
		t.Errorf("--copy-unsafe-links: badlink data = %q, want OUT", string(bad.Data))
	}
	good := findEntry(files, "goodlink")
	if good == nil || !good.IsSymlink {
		t.Errorf("--copy-unsafe-links: goodlink should stay a symlink: %+v", good)
	}
}

// TestCollectDirlinkCycle 验证目录链接成环时不会无限递归。
func TestCollectDirlinkCycle(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "d", "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	// d/sub/loop -> d（指回祖先）
	if err := os.Symlink(filepath.Join(src, "d"), filepath.Join(src, "d", "sub", "loop")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	// 只验证不 panic / 不死循环；-L 会解引用链接目录。
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = collectFilesToSendPolicy(src, nil, false, false, LinkPolicy{CopyLinks: true})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("collectFilesToSendPolicy hung on dirlink cycle")
	}
}

// TestReceiverSymlinkAllowed 验证 --safe-links 的接收端过滤判断。
func TestReceiverSymlinkAllowed(t *testing.T) {
	// 未启用：恒允许。
	r := &Receiver{}
	if !r.symlinkAllowed("/etc/passwd", "link") {
		t.Error("safeLinks=false should allow everything")
	}
	// 启用：越界链接被拒，树内链接放行。
	r.SetSafeLinks(true)
	if r.symlinkAllowed("/etc/passwd", "link") {
		t.Error("absolute target should be rejected")
	}
	if r.symlinkAllowed("../../escape", "sub/link") {
		t.Error("escaping target should be rejected")
	}
	if !r.symlinkAllowed("sibling.txt", "sub/link") {
		t.Error("in-tree relative target should be allowed")
	}
	if !r.symlinkAllowed("../peer", "sub/link") {
		t.Error("../peer from sub stays in tree, should be allowed")
	}
}
