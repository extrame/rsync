package rsync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectFilesCopyLinksDereference(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "target.txt"), []byte("hello target\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.txt", filepath.Join(src, "link.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	// 断链：copyLinks 时应保留为 symlink（原版遇断链跳过 dereference）
	if err := os.Symlink("missing.txt", filepath.Join(src, "broken")); err != nil {
		t.Fatal(err)
	}

	// copyLinks=false：link.txt 是 symlink，带 LinkTarget。
	plain, err := collectFilesToSendPolicy(src, nil, false, false, LinkPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	var plainLink *FileToSend
	for i := range plain {
		if plain[i].Name == "link.txt" {
			plainLink = &plain[i]
		}
	}
	if plainLink == nil || !plainLink.IsSymlink || plainLink.LinkTarget != "target.txt" {
		t.Fatalf("copyLinks=false: link.txt not a symlink: %+v", plainLink)
	}

	// copyLinks=true：link.txt 变成普通文件，内容=目标内容。
	deref, err := collectFilesToSendPolicy(src, nil, false, false, LinkPolicy{CopyLinks: true})
	if err != nil {
		t.Fatal(err)
	}
	var derefLink, derefBroken *FileToSend
	for i := range deref {
		if deref[i].Name == "link.txt" {
			derefLink = &deref[i]
		}
		if deref[i].Name == "broken" {
			derefBroken = &deref[i]
		}
	}
	if derefLink == nil {
		t.Fatal("copyLinks=true: link.txt missing")
	}
	if derefLink.IsSymlink {
		t.Errorf("copyLinks=true: link.txt still a symlink, want regular file")
	}
	if got := string(derefLink.Data); got != "hello target\n" {
		t.Errorf("copyLinks=true: link.txt data = %q, want target content", got)
	}
	// 断链仍保留为 symlink。
	if derefBroken == nil || !derefBroken.IsSymlink {
		t.Errorf("copyLinks=true: broken link should stay symlink: %+v", derefBroken)
	}
}
