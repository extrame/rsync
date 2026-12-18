package filter

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseMergeRules(t *testing.T) {
	tests := []struct {
		in          string
		mergeFile   bool
		perDir      bool
		excludeSelf bool
		noInherit   bool
		wordSplit   bool
		noPrefixes  bool
		include     bool
		name        string
	}{
		{": .rsync-filter", true, true, false, false, false, false, false, ".rsync-filter"},
		{":e .rsync-filter", true, true, true, false, false, false, false, ".rsync-filter"},
		{":n .rsync-filter", true, true, false, true, false, false, false, ".rsync-filter"},
		{":w .gitignore", true, true, false, false, true, false, false, ".gitignore"},
		{":- .gitignore", true, true, false, false, false, true, false, ".gitignore"},
		{":+ .gitignore", true, true, false, false, false, true, true, ".gitignore"},
		{". global.rules", true, false, false, false, false, false, false, "global.rules"},
		{"dir-merge .rsync-filter", true, true, false, false, false, false, false, ".rsync-filter"},
		{"merge .rsync-filter", true, false, false, false, false, false, false, ".rsync-filter"},
	}
	for _, tc := range tests {
		r, pat, err := ParseRule(tc.in, ParseFull)
		if err != nil {
			t.Errorf("ParseRule(%q): %v", tc.in, err)
			continue
		}
		if r.MergeFile != tc.mergeFile || r.PerDir != tc.perDir ||
			r.ExcludeSelf != tc.excludeSelf || r.NoInherit != tc.noInherit ||
			r.WordSplit != tc.wordSplit || r.NoPrefixesMerge != tc.noPrefixes ||
			r.Include != tc.include {
			t.Errorf("ParseRule(%q) flags = %+v, want e=%v n=%v w=%v np=%v inc=%v",
				tc.in, r, tc.excludeSelf, tc.noInherit, tc.wordSplit, tc.noPrefixes, tc.include)
		}
		// For merge rules the pattern is the merge name.
		rs := NewRuleSet()
		if err := rs.AddRule(tc.in, ParseFull); err != nil {
			t.Errorf("AddRule(%q): %v", tc.in, err)
			continue
		}
		if got := rs.Rules()[0].MergeName; got != tc.name {
			t.Errorf("AddRule(%q) MergeName = %q want %q (raw pat %q)", tc.in, got, tc.name, pat)
		}
	}
}

func TestMergeInvalidModifiers(t *testing.T) {
	for _, in := range []string{"-e foo", "-n foo", "-w foo", "+e foo"} {
		if _, _, err := ParseRule(in, ParseFull); err == nil {
			t.Errorf("ParseRule(%q) should reject merge-only modifier", in)
		}
	}
}

// writeMergeTree builds:
//
//	root/{keep.txt,drop.tmp,note.log,.rsync-filter="- *.tmp"}
//	root/sub/{keep.txt,drop.tmp,note.log,.rsync-filter="+ *.tmp"}
//	root/sub/deep/{keep.txt,drop.tmp,note.log}
func writeMergeTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mkdir := func(rel string) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mkfiles := func(dir string) {
		for _, n := range []string{"keep.txt", "drop.tmp", "note.log"} {
			if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	mkfiles(root)
	mkfiles(mkdir("sub"))
	mkfiles(mkdir("sub/deep"))
	if err := os.WriteFile(filepath.Join(root, ".rsync-filter"), []byte("- *.tmp\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", ".rsync-filter"), []byte("+ *.tmp\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestDirMergeStackSemantics(t *testing.T) {
	root := writeMergeTree(t)

	rs := NewRuleSet()
	if err := rs.AddRule(": .rsync-filter", ParseFull); err != nil {
		t.Fatal(err)
	}
	ms, err := NewMergeStack(rs)
	if err != nil {
		t.Fatal(err)
	}
	if !ms.HasPerDir() {
		t.Fatal("expected per-dir merge active")
	}

	check := func(rel string, want int) {
		t.Helper()
		if got := ms.Check(rel, false, true); got != want {
			t.Errorf("Check(%q) = %d want %d", rel, got, want)
		}
	}

	// Root layer loaded: root's "- *.tmp" inherited everywhere.
	if err := ms.PushDir(root, ""); err != nil {
		t.Fatal(err)
	}
	check("drop.tmp", -1)
	check("keep.txt", 0)

	// Enter sub: its "+ *.tmp" overrides parent for this subtree.
	if err := ms.PushDir(filepath.Join(root, "sub"), "sub"); err != nil {
		t.Fatal(err)
	}
	check("sub/drop.tmp", 1) // child rule wins
	check("sub/keep.txt", 0)
	ms.PopDir()
	check("drop.tmp", -1) // back to root: still excluded
}

func TestDirMergeNoInherit(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "sub"), 0755)
	for _, d := range []string{root, filepath.Join(root, "sub")} {
		os.WriteFile(filepath.Join(d, "drop.tmp"), []byte("x"), 0644)
	}
	// ':n' on the merge rule => its rules apply only in the loading directory.
	os.WriteFile(filepath.Join(root, ".rsync-filter"), []byte("- *.tmp\n"), 0644)

	rs := NewRuleSet()
	if err := rs.AddRule(":n .rsync-filter", ParseFull); err != nil {
		t.Fatal(err)
	}
	ms, err := NewMergeStack(rs)
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.PushDir(root, ""); err != nil {
		t.Fatal(err)
	}
	if got := ms.Check("drop.tmp", false, true); got != -1 {
		t.Errorf("root drop.tmp = %d want -1", got)
	}
	if err := ms.PushDir(filepath.Join(root, "sub"), "sub"); err != nil {
		t.Fatal(err)
	}
	if got := ms.Check("sub/drop.tmp", false, true); got != 0 {
		t.Errorf("sub/drop.tmp = %d want 0 (no-inherit)", got)
	}
}

func TestDirMergeExcludeSelf(t *testing.T) {
	root := writeMergeTree(t)
	rs := NewRuleSet()
	if err := rs.AddRule(":e .rsync-filter", ParseFull); err != nil {
		t.Fatal(err)
	}
	ms, err := NewMergeStack(rs)
	if err != nil {
		t.Fatal(err)
	}
	ms.PushDir(root, "")
	if got := ms.Check(".rsync-filter", false, true); got != -1 {
		t.Errorf("merge file itself = %d want -1", got)
	}
}

func TestMergeWireStrings(t *testing.T) {
	rs := NewRuleSet()
	for _, in := range []string{": .rsync-filter", ":e .rsync-filter", ":n .gitignore"} {
		if err := rs.AddRule(in, ParseFull); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{": .rsync-filter", ":e .rsync-filter", ":n .gitignore"}
	got := rs.WireStrings(true, false)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("WireStrings = %q want %q", got, want)
	}
}
