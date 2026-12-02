package rsync

import (
	"bytes"
	"testing"
)

// TestFileListReaderSymlinkTarget 通过完整 ReadFileList 验证符号链接目标字节
// 被正确读取，且链接后的普通文件 entry 不错位。
//
// 这是针对真实 bug 的回归测试：sendOneFileEntry 此前未按 S_IFLNK 写入
// varint30(len)+link target，导致对端（按 S_IFLNK 读取）把后续字节当链接
// 目标消费，file list 之后全部错位——-a push 含符号链接的目录会死锁。
func TestFileListReaderSymlinkTarget(t *testing.T) {
	var wire bytes.Buffer
	sender := NewSender(bytes.NewReader(nil), &wire)
	sender.SetArchive(true)
	sender.SetNumericIDs(true)

	entries := []FileToSend{
		{Name: "target.txt", Size: 15, Mode: 0100644, ModTime: 100},
		{Name: "link.txt", Size: 10, Mode: 0120777, ModTime: 100, IsSymlink: true, LinkTarget: "target.txt"},
		{Name: "sub/rel", Size: 13, Mode: 0120777, ModTime: 100, IsSymlink: true, LinkTarget: "../target.txt"},
		{Name: "after.txt", Size: 2, Mode: 0100644, ModTime: 100},
	}
	for _, e := range entries {
		if err := sender.sendOneFileEntry(e); err != nil {
			t.Fatalf("sendOneFileEntry(%s): %v", e.Name, err)
		}
	}
	// file list 终止标记：单字节 0 帧
	if _, err := WriteMultiplexed(&wire, []byte{0}); err != nil {
		t.Fatal(err)
	}

	r := NewFileListReader(NewMultiplexedReader(&wire), 0)
	// sender 以 -a 编码（含链接目标），reader 必须同步开启 preserveLinks。
	r.SetPreserveFlags(false, false, true, false, false)
	list, err := r.ReadFileList()
	if err != nil {
		t.Fatalf("ReadFileList: %v", err)
	}
	if len(list.Entries) != len(entries) {
		t.Fatalf("got %d entries, want %d", len(list.Entries), len(entries))
	}

	// ReadFileList 会按 f_name_cmp 排序（与生产一致），故按名字索引断言。
	byName := make(map[string]struct {
		isSymlink  bool
		linkTarget string
	})
	for _, e := range list.Entries {
		byName[e.Name] = struct {
			isSymlink  bool
			linkTarget string
		}{e.IsSymlink, e.LinkName}
	}
	want := map[string]struct {
		isSymlink  bool
		linkTarget string
	}{
		"target.txt": {false, ""},
		"link.txt":   {true, "target.txt"},
		"sub/rel":    {true, "../target.txt"},
		"after.txt":  {false, ""},
	}
	for name, w := range want {
		got, ok := byName[name]
		if !ok {
			t.Errorf("entry %q missing", name)
			continue
		}
		if got.isSymlink != w.isSymlink || got.linkTarget != w.linkTarget {
			t.Errorf("entry %q: got (symlink=%v, target=%q), want (symlink=%v, target=%q)",
				name, got.isSymlink, got.linkTarget, w.isSymlink, w.linkTarget)
		}
	}
}
