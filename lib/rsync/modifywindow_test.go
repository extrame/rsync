package rsync

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSameTime(t *testing.T) {
	cases := []struct {
		a, b, w int64
		want    bool
	}{
		{100, 100, 0, true},
		{100, 101, 0, false},
		{100, 102, 2, true},
		{100, 103, 2, false},
		{103, 100, 3, true},
		{100, 103, 3, true},
		{100, 100, -1, true},
		{100, 101, -1, false},
	}
	for _, c := range cases {
		if got := sameTime(c.a, c.b, c.w); got != c.want {
			t.Errorf("sameTime(%d,%d,%d) = %v, want %v", c.a, c.b, c.w, got, c.want)
		}
	}
}

func TestTryBasisModifyWindow(t *testing.T) {
	root := t.TempDir()
	basis := filepath.Join(root, "basis")
	dst := filepath.Join(root, "dst")
	const mt = int64(1700000000)
	p := filepath.Join(basis, "a.txt")
	if err := os.MkdirAll(basis, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	ts := time.Unix(mt+2, 0) // basis 比源 mtime 晚 2 秒
	os.Chtimes(p, ts, ts)

	// 精确比较（window=0）：mtime 差 2 秒 → 不命中
	db0 := DestBasis{Entries: []DestBasisEntry{{Kind: DestBasisLink, Dir: basis}}}
	if handled, _ := db0.TryBasis(root, "a.txt", filepath.Join(dst, "a.txt"), 5, mt, "", false); handled {
		t.Error("window=0 should not match a 2s mtime difference")
	}

	// 容差 2 秒：命中
	db2 := DestBasis{Entries: []DestBasisEntry{{Kind: DestBasisLink, Dir: basis}}, ModifyWindow: 2}
	handled, err := db2.TryBasis(root, "a.txt", filepath.Join(dst, "a.txt"), 5, mt, "", false)
	if err != nil || !handled {
		t.Errorf("window=2: handled=%v err=%v", handled, err)
	}
}
