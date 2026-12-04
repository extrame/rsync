package filter

import "testing"

func TestParseRule(t *testing.T) {
	cases := []struct {
		in       string
		mode     ParseMode
		inc      bool
		dir      bool
		sender   bool
		receiver bool
		clear    bool
		pattern  string
	}{
		{"*.log", ParseOldExclude, false, false, false, false, false, "*.log"},
		{"- *.log", ParseOldExclude, false, false, false, false, false, "*.log"},
		{"+ keep.txt", ParseOldExclude, true, false, false, false, false, "keep.txt"},
		{"keep.txt", ParseOldInclude, true, false, false, false, false, "keep.txt"},
		{"- x", ParseOldInclude, false, false, false, false, false, "x"},
		{"!", ParseOldExclude, false, false, false, false, true, ""},
		{"- *.tmp", ParseFull, false, false, false, false, false, "*.tmp"},
		{"+ /a/b", ParseFull, true, false, false, false, false, "/a/b"},
		{"H .git", ParseFull, false, false, true, false, false, ".git"},
		{"S /src", ParseFull, true, false, true, false, false, "/src"},
		{"P *.bak", ParseFull, false, false, false, true, false, "*.bak"},
		{"R keep", ParseFull, true, false, false, true, false, "keep"},
		{"exclude *.o", ParseFull, false, false, false, false, false, "*.o"},
		{"include foo", ParseFull, true, false, false, false, false, "foo"},
		{"hide *.swp", ParseFull, false, false, true, false, false, "*.swp"},
		{"show secret", ParseFull, true, false, true, false, false, "secret"},
		{"protect tmp/", ParseFull, false, false, false, true, false, "tmp/"},
		{"risk keep", ParseFull, true, false, false, true, false, "keep"},
		{"clear", ParseFull, false, false, false, false, true, ""},
		{"+s /src", ParseFull, true, false, true, false, false, "/src"},
		{"-r *.o", ParseFull, false, false, false, true, false, "*.o"},
		{"-! *.log", ParseFull, false, false, false, false, false, "*.log"},
		{"-/ *.log", ParseFull, false, false, false, false, false, "*.log"},
	}
	for _, tc := range cases {
		got, pat, err := ParseRule(tc.in, tc.mode)
		if err != nil {
			t.Errorf("ParseRule(%q) error: %v", tc.in, err)
			continue
		}
		if pat != tc.pattern {
			t.Errorf("ParseRule(%q) pattern=%q want %q", tc.in, pat, tc.pattern)
		}
		if got.Include != tc.inc || got.Directory != tc.dir ||
			got.SenderSide != tc.sender || got.ReceiverSide != tc.receiver ||
			got.ClearList != tc.clear {
			t.Errorf("ParseRule(%q) = %+v want inc=%v dir=%v s=%v r=%v clear=%v",
				tc.in, got, tc.inc, tc.dir, tc.sender, tc.receiver, tc.clear)
		}
	}
}

func TestCheckSemantics(t *testing.T) {
	// exclude list: "*.log" (basename), "/a/b" (anchored), "dir/" (dir),
	// "src/**/gen" (** across slashes), "sub/*.tmp" (infix slash).
	rs := NewRuleSet()
	for _, p := range []string{"*.log", "/a/b", "dir/", "src/**/gen", "sub/*.tmp"} {
		rs.AddRule(p, ParseOldExclude)
	}
	cases := []struct {
		path  string
		isDir bool
		want  int
	}{
		{"foo.log", false, -1},
		{"a/b/foo.log", false, -1}, // basename match
		{"foo.txt", false, 0},
		{"a/b", false, -1}, // anchored "/a/b"
		{"x/a/b", false, 0},
		{"dir", true, -1},
		{"dir", false, 0},          // dir-only rule
		{"src/x/gen", false, -1},   // ** across slash
		{"src/x/y/gen", false, -1}, // ** across slash
		{"sub/a.tmp", false, -1},   // infix slash
		{"a/sub/b.tmp", false, -1}, // last 2 elements
		{"sub/deep/a.tmp", false, 0},
	}
	for _, tc := range cases {
		if got := rs.Check(tc.path, tc.isDir, true); got != tc.want {
			t.Errorf("Check(%q, dir=%v) = %d want %d", tc.path, tc.isDir, got, tc.want)
		}
	}
}

func TestIncludeExcludeOrder(t *testing.T) {
	// Classic rsync idiom: re-include one subtree first, then exclude all.
	rs := NewRuleSet()
	rs.AddRule("+ keep/", ParseFull)
	rs.AddRule("+ keep/**", ParseFull)
	rs.AddRule("*", ParseOldExclude)
	if got := rs.Check("other.txt", false, true); got != -1 {
		t.Errorf("other.txt = %d want -1", got)
	}
	if got := rs.Check("keep", true, true); got != 1 {
		t.Errorf("keep/ = %d want 1", got)
	}
	if got := rs.Check("keep/a.txt", false, true); got != 1 {
		t.Errorf("keep/a.txt = %d want 1", got)
	}
}

func TestClearList(t *testing.T) {
	rs := NewRuleSet()
	rs.AddRule("*.o", ParseOldExclude)
	rs.AddRule("!", ParseOldExclude)
	if got := rs.Check("a.o", false, true); got != 0 {
		t.Errorf("after clear a.o = %d want 0", got)
	}
}

func TestSideApplicability(t *testing.T) {
	rs := NewRuleSet()
	rs.AddRule("H *.swp", ParseFull) // sender-only exclude
	rs.AddRule("P keep", ParseFull)  // receiver-only exclude
	if got := rs.Check("a.swp", false, true); got != -1 {
		t.Errorf("sender a.swp = %d want -1", got)
	}
	if got := rs.Check("a.swp", false, false); got != 0 {
		t.Errorf("receiver a.swp = %d want 0", got)
	}
	if got := rs.Check("keep", false, false); got != -1 {
		t.Errorf("receiver keep = %d want -1", got)
	}
	if got := rs.Check("keep", false, true); got != 0 {
		t.Errorf("sender keep = %d want 0", got)
	}
}

func TestWildmatch(t *testing.T) {
	cases := []struct {
		pat, text string
		want      bool
	}{
		{"*.log", "a.log", true},
		{"*.log", "a/b.log", false}, // '*' never crosses '/'
		{"a*b", "axxb", true},
		{"a*b", "a/x/b", false}, // '*' never crosses '/'
		{"a/**/b", "a/x/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"a?b", "axb", true},
		{"a?b", "a/b", false},
		{"[a-c]x", "bx", true},
		{"[!a-c]x", "dx", true},
		{"[!a-c]x", "bx", false},
		{"[[:digit:]].txt", "1.txt", true},
		{"[[:digit:]].txt", "a.txt", false},
		{"foo*", "foobar", true},
		{"foo*", "foo/bar", false},
		{"foo**", "foo/bar", true},
	}
	for _, tc := range cases {
		if got := wildmatchWhere(tc.pat, tc.text, 0); got != tc.want {
			t.Errorf("wildmatchWhere(%q,%q) = %v want %v", tc.pat, tc.text, got, tc.want)
		}
	}
}

func TestCVSIgnore(t *testing.T) {
	rs := NewRuleSet()
	rs.AddCVSIgnore()
	for _, p := range []string{"CVS", "a.o", "a.bak", "file~", "#tmp", ".del-x"} {
		if got := rs.Check(p, false, true); got != -1 {
			t.Errorf("CVS ignore %q = %d want -1", p, got)
		}
	}
	for _, p := range []string{".git", ".svn"} {
		if got := rs.Check(p, true, true); got != -1 {
			t.Errorf("CVS ignore dir %q = %d want -1", p, got)
		}
	}
}
