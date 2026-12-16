package main

import (
	"strings"
	"testing"

	"github.com/extrame/rsync/lib/cli"
)

func streamOpts() *cli.Options {
	return &cli.Options{
		Source:        []string{"fifo"},
		Destination:   "out",
		StreamSource:  true,
		StreamSize:    "300000",
		StreamTimeout: 30,
	}
}

func expectStreamErr(t *testing.T, o *cli.Options, supported bool, contains string) {
	t.Helper()
	cfg, err := buildStreamSource(o, supported)
	if err == nil {
		t.Fatalf("expected error containing %q, got cfg=%+v", contains, cfg)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("error %q does not contain %q", err.Error(), contains)
	}
}

func TestBuildStreamSourceDisabled(t *testing.T) {
	o := streamOpts()
	o.StreamSource = false
	o.StreamSize = "" // 未启用且无孤儿选项 → 正常
	cfg, err := buildStreamSource(o, false)
	if err != nil || cfg.Enabled {
		t.Fatalf("disabled: cfg=%+v err=%v", cfg, err)
	}
	// 孤儿 --stream-size 必须报错
	o.StreamSize = "1KiB"
	expectStreamErr(t, o, false, "--stream-size and --stream-timeout require --stream-source")
}

func TestBuildStreamSourcePlatformGate(t *testing.T) {
	expectStreamErr(t, streamOpts(), false, "not supported on this platform")
}

func TestBuildStreamSourceValid(t *testing.T) {
	o := streamOpts()
	cfg, err := buildStreamSource(o, true)
	if err != nil || !cfg.Enabled || cfg.Size != 300000 {
		t.Fatalf("valid: cfg=%+v err=%v", cfg, err)
	}
}

func TestBuildStreamSourceSingleLocal(t *testing.T) {
	o := streamOpts()
	o.Source = []string{"fifo", "extra"}
	expectStreamErr(t, o, true, "one local source and one local destination")
	o = streamOpts()
	o.Source = []string{"host::mod/fifo"}
	expectStreamErr(t, o, true, "one local source and one local destination")
	o = streamOpts()
	o.Destination = "host:/dest"
	expectStreamErr(t, o, true, "one local source and one local destination")
}

func TestBuildStreamSourceMissingSize(t *testing.T) {
	o := streamOpts()
	o.StreamSize = ""
	expectStreamErr(t, o, true, "requires --stream-size")
}

func TestBuildStreamSourceTimeoutRange(t *testing.T) {
	o := streamOpts()
	o.StreamTimeout = 0
	expectStreamErr(t, o, true, "positive --stream-timeout")
	o = streamOpts()
	o.StreamTimeout = 2147484
	expectStreamErr(t, o, true, "positive --stream-timeout")
}

func TestBuildStreamSourceExclusive(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*cli.Options)
		msg  string
	}{
		{"budget", func(o *cli.Options) { o.FileTransferBudget = "1KiB" }, "--file-transfer-budget"},
		{"inplace", func(o *cli.Options) { o.Inplace = true }, "same-directory temporary file"},
		{"partial", func(o *cli.Options) { o.Partial = true }, "same-directory temporary file"},
		{"backup", func(o *cli.Options) { o.Backup = true }, "same-directory temporary file"},
		{"delete", func(o *cli.Options) { o.Delete = true }, "deletions"},
		{"remove-ignore-existing", func(o *cli.Options) { o.IgnoreExisting = true }, "deletions"},
		{"dry-run", func(o *cli.Options) { o.DryRun = true }, "transfer selection"},
		{"checksum", func(o *cli.Options) { o.Checksum = true }, "transfer selection"},
		{"size-only-ish", func(o *cli.Options) { o.MaxSize = "1KiB" }, "transfer selection"},
		{"files-from", func(o *cli.Options) { o.FilesFrom = "list" }, "transfer selection"},
		{"xattrs", func(o *cli.Options) { o.Xattrs = true }, "alternate paths"},
		{"link-dest", func(o *cli.Options) { o.LinkDest = []string{"/base"} }, "alternate paths"},
		{"timeout", func(o *cli.Options) { o.Timeout = 5 }, "alternate paths"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := streamOpts()
			tc.mod(o)
			expectStreamErr(t, o, true, tc.msg)
		})
	}
}
