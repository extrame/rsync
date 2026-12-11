package rsync

import "testing"

func TestParseSizeArg(t *testing.T) {
	cases := []struct {
		arg  string
		want int64
	}{
		{"0", 0},
		{"100", 100},
		{"1b", 1},
		{"1B", 1},
		{"1K", 1024},
		{"1k", 1024},
		{"2K", 2048},
		{"1M", 1024 * 1024},
		{"1G", 1024 * 1024 * 1024},
		{"1KB", 1000},
		{"1MB", 1000 * 1000},
		{"1KiB", 1024},
		{"1.5K", 1536},
		{"1K-1", 1023},
		{"1K+1", 1025},
		{"1M-1", 1024*1024 - 1},
	}
	for _, c := range cases {
		got, err := parseSizeArg(c.arg, 'b')
		if err != nil {
			t.Errorf("parseSizeArg(%q): %v", c.arg, err)
			continue
		}
		if got != c.want {
			t.Errorf("parseSizeArg(%q) = %d, want %d", c.arg, got, c.want)
		}
	}
}

func TestParseSizeArgInvalid(t *testing.T) {
	for _, arg := range []string{"", "abc", "1X", "1KBx", "-5", "1.2.3K"} {
		if _, err := parseSizeArg(arg, 'b'); err == nil {
			t.Errorf("parseSizeArg(%q) should fail", arg)
		}
	}
}

func TestSizeFilterAllows(t *testing.T) {
	f, err := BuildSizeFilter("2K", "1K")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		size int64
		want bool
	}{
		{512, false},  // under min
		{1024, true},  // == min
		{1536, true},  // in range
		{2048, true},  // == max
		{4096, false}, // over max
	}
	for _, c := range cases {
		if got := f.Allows(c.size); got != c.want {
			t.Errorf("Allows(%d) = %v, want %v", c.size, got, c.want)
		}
	}
}

func TestSizeFilterDisabled(t *testing.T) {
	f := SizeFilter{Max: -1, Min: -1}
	if f.Enabled() {
		t.Error("zero-value filter should be disabled")
	}
	if !f.Allows(0) || !f.Allows(1<<40) {
		t.Error("disabled filter should allow all sizes")
	}
	if _, err := BuildSizeFilter("garbage", ""); err == nil {
		t.Error("invalid --max-size should error")
	}
}

// TestNoSizeFilter 守住一个真实踩过的坑：SizeFilter 零值是 {0,0}，
// 语义为"只允许空长度文件"，不等于"未设置"。所有构造点必须用 NoSizeFilter()。
func TestNoSizeFilter(t *testing.T) {
	var zero SizeFilter
	if !zero.Enabled() {
		t.Fatal("zero-value SizeFilter must stay 'enabled' (max=0,min=0)")
	}
	if zero.Allows(5) {
		t.Fatal("zero-value SizeFilter should reject non-empty files")
	}

	f := NoSizeFilter()
	if f.Enabled() {
		t.Fatal("NoSizeFilter must be disabled")
	}
	if !f.Allows(5) {
		t.Fatal("NoSizeFilter must allow everything")
	}
}

// TestSenderDefaultSizeFilter 保证未调用 SetSizeFilter 的 Sender 不过滤任何文件。
func TestSenderDefaultSizeFilter(t *testing.T) {
	s := NewSender(nil, nil)
	if s.sizeFilter.Enabled() {
		t.Fatalf("new Sender must start with size filter disabled, got %+v", s.sizeFilter)
	}
	files := []FileToSend{
		{Name: "a.txt", Size: 10, Mode: 0100644},
		{Name: "empty.txt", Size: 0, Mode: 0100644},
	}
	if got := len(filterFilesBySize(files, s.sizeFilter)); got != 2 {
		t.Fatalf("filterFilesBySize dropped files: kept %d of 2", got)
	}
}

// TestParseDaemonArgsSizeFilterUnset 保证 daemon 参数流未带 --max-size/--min-size 时
// 过滤器处于未设置状态（曾因零值导致 daemon sender 只发目录、丢掉所有普通文件）。
func TestParseDaemonArgsSizeFilterUnset(t *testing.T) {
	a, err := parseDaemonServerArgs([]string{"--server", "--sender", "-r", ".", "m/"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if a.sizeFilter.Enabled() {
		t.Fatalf("unset size filter must be disabled, got %+v", a.sizeFilter)
	}
}
