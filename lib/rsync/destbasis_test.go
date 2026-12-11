package rsync

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/extrame/rsync/lib/syscompat"
)

// mkBasisFile 在 dir/rel 建一个指定内容+固定 mtime 的普通文件。
func mkBasisFile(t *testing.T, dir, rel, content string, mtime int64) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	ts := time.Unix(mtime, 0)
	if err := os.Chtimes(p, ts, ts); err != nil {
		t.Fatal(err)
	}
	return p
}

// sameFile 判断两个路径是否指向同一 inode（硬链接）。
func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	fa, err := os.Stat(a)
	if err != nil {
		t.Fatalf("stat %s: %v", a, err)
	}
	fb, err := os.Stat(b)
	if err != nil {
		t.Fatalf("stat %s: %v", b, err)
	}
	return os.SameFile(fa, fb)
}

func fileNlink(t *testing.T, p string) uint64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	return syscompat.StatNlink(fi)
}

func TestTryBasisLink(t *testing.T) {
	root := t.TempDir()
	basis := filepath.Join(root, "basis")
	dst := filepath.Join(root, "dst")
	const mt = int64(1700000000)
	src := mkBasisFile(t, basis, "sub/a.txt", "hello", mt)
	_ = src

	db := DestBasis{Entries: []DestBasisEntry{{Kind: DestBasisLink, Dir: "basis"}}}
	handled, err := db.TryBasis(root, "sub/a.txt", filepath.Join(dst, "sub/a.txt"), 5, mt, "", false)
	if err != nil || !handled {
		t.Fatalf("TryBasis link: handled=%v err=%v", handled, err)
	}
	got := filepath.Join(dst, "sub/a.txt")
	if !sameFile(t, got, filepath.Join(basis, "sub/a.txt")) {
		t.Error("link-dest did not create a hardlink to basis")
	}
	if nlink := fileNlink(t, got); nlink < 2 {
		t.Errorf("link-dest nlink = %d, want >= 2", nlink)
	}
}

func TestTryBasisCopy(t *testing.T) {
	root := t.TempDir()
	basis := filepath.Join(root, "basis")
	dst := filepath.Join(root, "dst")
	const mt = int64(1700000000)
	bp := mkBasisFile(t, basis, "a.txt", "hello", mt)

	db := DestBasis{Entries: []DestBasisEntry{{Kind: DestBasisCopy, Dir: basis}}}
	dstFile := filepath.Join(dst, "a.txt")
	handled, err := db.TryBasis(root, "a.txt", dstFile, 5, mt, "", false)
	if err != nil || !handled {
		t.Fatalf("TryBasis copy: handled=%v err=%v", handled, err)
	}
	data, err := os.ReadFile(dstFile)
	if err != nil || string(data) != "hello" {
		t.Errorf("copy-dest content = %q err=%v", data, err)
	}
	if sameFile(t, dstFile, bp) {
		t.Error("copy-dest must NOT be a hardlink")
	}
	if fi, _ := os.Stat(dstFile); fi.ModTime().Unix() != mt {
		t.Errorf("copy-dest mtime = %d, want %d", fi.ModTime().Unix(), mt)
	}
}

func TestTryBasisCompare(t *testing.T) {
	root := t.TempDir()
	basis := filepath.Join(root, "basis")
	dst := filepath.Join(root, "dst")
	const mt = int64(1700000000)
	mkBasisFile(t, basis, "a.txt", "hello", mt)

	db := DestBasis{Entries: []DestBasisEntry{{Kind: DestBasisCompare, Dir: basis}}}
	dstFile := filepath.Join(dst, "a.txt")
	handled, err := db.TryBasis(root, "a.txt", dstFile, 5, mt, "", false)
	if err != nil || !handled {
		t.Fatalf("TryBasis compare: handled=%v err=%v", handled, err)
	}
	if _, err := os.Lstat(dstFile); !os.IsNotExist(err) {
		t.Errorf("compare-dest must leave dst absent, stat err=%v", err)
	}
}

func TestTryBasisQuickCheckMismatch(t *testing.T) {
	root := t.TempDir()
	basis := filepath.Join(root, "basis")
	dst := filepath.Join(root, "dst")
	const mt = int64(1700000000)
	mkBasisFile(t, basis, "a.txt", "hello", mt)

	db := DestBasis{Entries: []DestBasisEntry{{Kind: DestBasisLink, Dir: basis}}}
	dstFile := filepath.Join(dst, "a.txt")

	// size mismatch
	if handled, _ := db.TryBasis(root, "a.txt", dstFile, 999, mt, "", false); handled {
		t.Error("size mismatch must not be handled")
	}
	// mtime mismatch
	if handled, _ := db.TryBasis(root, "a.txt", dstFile, 5, mt+1, "", false); handled {
		t.Error("mtime mismatch must not be handled")
	}
	if _, err := os.Lstat(dstFile); !os.IsNotExist(err) {
		t.Errorf("mismatches must not create dst, stat err=%v", err)
	}
}

func TestTryBasisChecksum(t *testing.T) {
	root := t.TempDir()
	basis := filepath.Join(root, "basis")
	dst := filepath.Join(root, "dst")
	const mt = int64(1700000000)
	mkBasisFile(t, basis, "a.txt", "hello", mt)
	// source with same size but different content + different mtime
	src := mkBasisFile(t, filepath.Join(root, "src"), "a.txt", "world", mt+100)

	db := DestBasis{Entries: []DestBasisEntry{{Kind: DestBasisLink, Dir: basis}}}
	dstFile := filepath.Join(dst, "a.txt")
	// with checksum, content governs (mtime size ignored) → no match
	if handled, _ := db.TryBasis(root, "a.txt", dstFile, 5, mt+100, src, true); handled {
		t.Error("checksum mismatch must not be handled")
	}
	// identical content → match
	src2 := mkBasisFile(t, filepath.Join(root, "src2"), "a.txt", "hello", mt+100)
	if handled, err := db.TryBasis(root, "a.txt", dstFile, 5, mt+100, src2, true); err != nil || !handled {
		t.Errorf("checksum match: handled=%v err=%v", handled, err)
	}
}
