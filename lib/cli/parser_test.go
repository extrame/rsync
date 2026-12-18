package cli

import "testing"

func newParsed(t *testing.T, argv []string) (*Options, error) {
	t.Helper()
	p, err := NewParser(argv)
	if err != nil {
		return nil, err
	}
	return p.Parse()
}

// 传输模式冲突校验（对齐 options.c:2399-2440）。
func TestTransferModeConflicts(t *testing.T) {
	if _, err := newParsed(t, []string{"rsync", "--append", "--whole-file", "a", "b"}); err == nil {
		t.Fatal("--append + --whole-file must error")
	}
	if _, err := newParsed(t, []string{"rsync", "--append-verify", "--whole-file", "a", "b"}); err == nil {
		t.Fatal("--append-verify + --whole-file must error")
	}
	if _, err := newParsed(t, []string{"rsync", "--inplace", "--partial-dir=.p", "a", "b"}); err == nil {
		t.Fatal("--inplace + --partial-dir must error")
	}
	if _, err := newParsed(t, []string{"rsync", "--append", "--partial-dir=.p", "a", "b"}); err == nil {
		t.Fatal("--append + --partial-dir must error (append implies inplace)")
	}
}

func TestTransferModeImplications(t *testing.T) {
	o, err := newParsed(t, []string{"rsync", "--append", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.Append || !o.Inplace {
		t.Fatalf("--append must imply --inplace, got append=%v inplace=%v", o.Append, o.Inplace)
	}

	o, err = newParsed(t, []string{"rsync", "--append-verify", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.AppendVerify || !o.Append || !o.Inplace {
		t.Fatalf("--append-verify must imply --append + --inplace, got %+v", o)
	}

	o, err = newParsed(t, []string{"rsync", "--inplace", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.Inplace || o.Append {
		t.Fatalf("--inplace must not imply append, got inplace=%v append=%v", o.Inplace, o.Append)
	}
}

// TestLinkPolicyFlags 验证 link policy 家族短/长选项的绑定。
func TestLinkPolicyFlags(t *testing.T) {
	o, err := newParsed(t, []string{"rsync", "-L", "-k", "-K", "--safe-links", "--copy-unsafe-links", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.CopyLinks || !o.CopyDirLinks || !o.KeepDirLinks || !o.SafeLinks || !o.CopyUnsafeLinks {
		t.Fatalf("link policy flags not all set: %+v", o)
	}

	o, err = newParsed(t, []string{"rsync", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if o.CopyLinks || o.CopyDirLinks || o.KeepDirLinks || o.SafeLinks || o.CopyUnsafeLinks {
		t.Fatalf("link policy flags should default false: %+v", o)
	}
}

// Sparse 的短/长选项绑定与默认关闭（--sparse 对齐 aee8f3d）。
func TestSparseFlag(t *testing.T) {
	for _, argv := range [][]string{
		{"rsync", "-S", "a", "b"},
		{"rsync", "--sparse", "a", "b"},
	} {
		o, err := newParsed(t, argv)
		if err != nil {
			t.Fatal(err)
		}
		if !o.Sparse {
			t.Fatalf("%v: sparse not set", argv)
		}
	}
	o, err := newParsed(t, []string{"rsync", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Sparse {
		t.Fatal("sparse should default false")
	}
}
