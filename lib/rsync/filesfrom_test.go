package rsync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanFilesFromName(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"a.txt", "a.txt", true},
		{"./a.txt", "a.txt", true},
		{"sub/b.txt", "sub/b.txt", true},
		{"sub//b.txt", "sub/b.txt", true},
		{"", "", false},
		{"   ", "", false},
		{"# comment", "", false},
		{"; comment", "", false},
		{"../escape.txt", "", false},
		{"a/../b", "", false},
		{".", "", false},
	}
	for _, c := range cases {
		got, ok := cleanFilesFromName(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("cleanFilesFromName(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestReadFilesFrom(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "list.txt")
	content := "# comment\n\na.txt\n./sub/b.txt\n; another\nc/../d.txt\n"
	if err := os.WriteFile(list, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := readFilesFrom(list, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a.txt", "sub/b.txt"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d]=%q want %q", i, got[i], want[i])
		}
	}
}

func TestReadFilesFrom0(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "list0.txt")
	if err := os.WriteFile(list, []byte("a.txt\x00sub/b.txt\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := readFilesFrom(list, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a.txt", "sub/b.txt"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFilesFromFilter(t *testing.T) {
	set := filesFromFilter([]string{"a/b/c.txt"})
	for _, name := range []string{"a", "a/b", "a/b/c.txt"} {
		if !set[name] {
			t.Errorf("expected %q in files-from set", name)
		}
	}
	if set["a/b/other.txt"] {
		t.Error("unexpected entry in files-from set")
	}
}
