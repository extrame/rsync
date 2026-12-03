package rsync

import (
	"strings"
	"testing"
	"time"
)

func TestCommaNum(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0"},
		{6, "6"},
		{999, "999"},
		{1000, "1,000"},
		{13631494, "13,631,494"},
		{1234567890, "1,234,567,890"},
		{-42, "-42"},
	}
	for _, c := range cases {
		if got := commaNum(c.in); got != c.want {
			t.Errorf("commaNum(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFileBreakdown(t *testing.T) {
	if got := fileBreakdown(3, 0, 0); got != "reg: 3" {
		t.Errorf("fileBreakdown = %q", got)
	}
	if got := fileBreakdown(1, 2, 3); got != "reg: 1, dir: 2, link: 3" {
		t.Errorf("fileBreakdown = %q", got)
	}
	if got := fileBreakdown(0, 0, 0); got != "" {
		t.Errorf("empty breakdown = %q", got)
	}
}

func TestStatsFormatPush(t *testing.T) {
	// push：KnowsCreated/KnowsDeleted 均为 false，created/deleted 行不出现
	ts := TransferStats{
		TotalFiles:          4,
		RegFiles:            3,
		DirFiles:            1,
		TransferredFiles:    3,
		TotalFileSize:       13631494,
		TransferredFileSize: 13631494,
		LiteralBytes:        13631494,
		FileListBytes:       1024,
		FileListGenTime:     1200 * time.Microsecond,
		FileListXferTime:    3 * time.Millisecond,
		BytesSent:           13649000,
		BytesReceived:       120,
		Duration:            2 * time.Second,
	}
	out := ts.Format()
	for _, want := range []string{
		"Number of files: 4 (reg: 3, dir: 1)",
		"Number of regular files transferred: 3",
		"Total file size: 13,631,494 bytes",
		"Literal data: 13,631,494 bytes",
		"Matched data: 0 bytes",
		"File list size: 1,024",
		"File list generation time: 0.001 seconds",
		"File list transfer time: 0.003 seconds",
		"Total bytes sent: 13,649,000",
		"Total bytes received: 120",
		"speedup is 1.00",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stats output missing %q\n---\n%s", want, out)
		}
	}
	if strings.Contains(out, "created files") || strings.Contains(out, "deleted files") {
		t.Errorf("push stats should not fabricate created/deleted lines:\n%s", out)
	}
}

func TestStatsFormatPull(t *testing.T) {
	// pull：created/deleted 可知；--delete 时出现 deleted 行
	ts := TransferStats{
		TotalFiles:          3,
		RegFiles:            1,
		DirFiles:            1,
		LinkFiles:           1,
		KnowsCreated:        true,
		CreatedFiles:        1,
		CreatedDirs:         1,
		CreatedLinks:        1,
		KnowsDeleted:        true,
		DeletedFiles:        2,
		DeletedDirs:         1,
		TransferredFiles:    1,
		TotalFileSize:       1000,
		TransferredFileSize: 400, // delta 传输：600 字节匹配
		LiteralBytes:        400,
		MatchedBytes:        600,
		BytesSent:           900,
		BytesReceived:       500,
		Duration:            1 * time.Second,
	}
	out := ts.Format()
	for _, want := range []string{
		"Number of files: 3 (reg: 1, dir: 1, link: 1)",
		"Number of created files: 3 (reg: 1, dir: 1, link: 1)",
		"Number of deleted files: 3 (reg: 2, dir: 1)",
		"Matched data: 600 bytes",
		"total size is 1,000  speedup is 0.71",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stats output missing %q\n---\n%s", want, out)
		}
	}
}

// TestCountingWriterFlushForward 包装器必须把 Flush 穿透到内层 bufio，
// 否则 sender/receiver 的 flush（已改为接口断言）会静默失效导致协议卡死。
func TestCountingWriterFlushForward(t *testing.T) {
	inner := &flushRecorder{}
	cw := &countingWriter{w: inner}
	if err := cw.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if inner.flushed != 1 {
		t.Fatalf("inner flush count = %d, want 1", inner.flushed)
	}
	// 非 Flush 能力的内层不应报错
	cw2 := &countingWriter{w: &strings.Builder{}}
	if err := cw2.Flush(); err != nil {
		t.Fatalf("flush on plain writer: %v", err)
	}
}

type flushRecorder struct {
	flushed int
}

func (f *flushRecorder) Write(p []byte) (int, error) { return len(p), nil }
func (f *flushRecorder) Flush() error                { f.flushed++; return nil }
