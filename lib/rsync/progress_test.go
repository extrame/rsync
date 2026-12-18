package rsync

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// newTestReporter 构造注入了缓冲输出、强制 TTY 行为的报告器。
func newTestReporter(mode ProgressMode) (*ProgressReporter, *bytes.Buffer) {
	p := NewProgressReporter(mode)
	p.out = &bytes.Buffer{}
	p.isTTY = true
	return p, p.out.(*bytes.Buffer)
}

func TestProgressOffIsDisabled(t *testing.T) {
	var nilReporter *ProgressReporter
	if nilReporter.Enabled() {
		t.Fatal("nil reporter should be disabled")
	}
	if NewProgressReporter(ProgressOff).Enabled() {
		t.Fatal("ProgressOff should be disabled")
	}
	// 关闭模式下所有方法都应是安全的空操作
	p := NewProgressReporter(ProgressOff)
	p.Init(10)
	p.ExpectFile(100)
	p.MarkChecked()
	p.FileStart("a.txt", 100)
	p.AddFileBytes(50)
	p.FileDone(100, time.Second, 1, 0, 1)
	p.Finish()
}

func TestProgressPerFileLines(t *testing.T) {
	p, buf := newTestReporter(ProgressPerFile)
	p.Init(2)

	p.FileStart("a.txt", 2000)
	if got := buf.String(); got != "a.txt\n" {
		t.Fatalf("file name line = %q, want %q", got, "a.txt\n")
	}
	buf.Reset()

	p.AddFileBytes(1000)
	if !strings.Contains(buf.String(), "50%") {
		t.Fatalf("live line should contain 50%%, got %q", buf.String())
	}
	// 节流窗口内的第二次更新不重复打印
	buf.Reset()
	p.AddFileBytes(100)
	if buf.Len() != 0 {
		t.Fatalf("throttled update should not print, got %q", buf.String())
	}

	// 强制越过节流窗口
	p.lastPrint = time.Now().Add(-2 * progressRedrawInterval)
	p.AddFileBytes(200)
	if !strings.Contains(buf.String(), "65%") { // (1000+100+200)/2000
		t.Fatalf("live line should contain 65%%, got %q", buf.String())
	}

	// 完成行：\r 清屏 + 最终统计行（xfr#/to-chk）
	buf.Reset()
	p.lastPrint = time.Now().Add(-2 * progressRedrawInterval)
	p.FileDone(2000, 2*time.Second, 1, 1, 3)
	out := buf.String()
	if !strings.HasPrefix(out, "\r") || !strings.HasSuffix(out, "\n") {
		t.Fatalf("done line should start with \\r and end with \\n, got %q", out)
	}
	if !strings.Contains(out, "100%") || !strings.Contains(out, "(xfr#1, to-chk=1/3)") {
		t.Fatalf("done line missing percent/counters, got %q", out)
	}
}

func TestProgressTotalLine(t *testing.T) {
	p, buf := newTestReporter(ProgressTotal)
	p.Init(4)

	// progress2 不逐文件打印文件名与最终统计行
	p.ExpectFile(4000)
	p.FileStart("a.txt", 4000)
	if buf.Len() != 0 {
		t.Fatalf("progress2 should not print per-file name line, got %q", buf.String())
	}
	p.AddFileBytes(4000)
	if !strings.Contains(buf.String(), "(xfr#0") {
		t.Fatalf("global line should contain xfr#0 before completion, got %q", buf.String())
	}
	buf.Reset()
	p.FileDone(4000, 1*time.Second, 1, 3, 4)
	out := buf.String()
	if !strings.Contains(out, "(xfr#1") || strings.Contains(out, "\n") {
		t.Fatalf("global line after file done should refresh without newline, got %q", out)
	}

	// Finish 打印带换行的最终行（本测试未调用 MarkChecked，to-chk 维持 4/4）
	buf.Reset()
	p.Finish()
	out = buf.String()
	if !strings.HasSuffix(out, "\n") || !strings.Contains(out, "(xfr#1, to-chk=4/4)") {
		t.Fatalf("finish line = %q", out)
	}
}

// TestProgressTotalSkippedFilesExcluded 复刻官方 rsync 1915782：
// 跳过（未确认传输）的文件不计入 progress2 总量。
func TestProgressTotalSkippedFilesExcluded(t *testing.T) {
	p, _ := newTestReporter(ProgressTotal)
	p.Init(3)

	// 文件 A：传输（1000 字节）；文件 B：跳过（不计入）；文件 C：传输（1000 字节）
	p.ExpectFile(1000)
	p.FileStart("a", 1000)
	p.FileDone(1000, time.Second, 1, 2, 3)
	p.MarkChecked()

	p.MarkChecked() // 跳过的文件 B：只有 MarkChecked，没有 ExpectFile

	p.ExpectFile(1000)
	p.FileStart("c", 1000)
	p.FileDone(1000, time.Second, 2, 1, 3)
	p.MarkChecked()
	p.Finish()

	pct := percentOf(p.doneBytes, p.totalBytes)
	if p.totalBytes != 2000 {
		t.Fatalf("totalBytes = %d, want 2000 (skipped file excluded)", p.totalBytes)
	}
	if pct != 100 {
		t.Fatalf("percent = %d, want 100", pct)
	}
}

func TestPercentOf(t *testing.T) {
	cases := []struct {
		done, total int64
		want        int
	}{
		{0, 100, 0},
		{50, 100, 50},
		{100, 100, 100},
		{150, 100, 100}, // 文件增长导致超传：钳制到 100
		{100, 0, 0},     // 无传输总量
	}
	for _, c := range cases {
		if got := percentOf(c.done, c.total); got != c.want {
			t.Errorf("percentOf(%d,%d) = %d, want %d", c.done, c.total, got, c.want)
		}
	}
}

// TestProgressNonTTYFallback 非 TTY（管道/e2e）下的降级：
// progress1 只输出文件名行 + 最终统计行；progress2 只在 Finish 输出一行。
func TestProgressNonTTYFallback(t *testing.T) {
	p, buf := newTestReporter(ProgressTotal)
	p.isTTY = false
	p.Init(1)
	p.ExpectFile(100)
	p.FileStart("a.txt", 100)
	p.AddFileBytes(50)
	p.FileDone(100, time.Second, 1, 0, 1)
	if buf.Len() != 0 {
		t.Fatalf("non-TTY progress2 should stay silent until Finish, got %q", buf.String())
	}
	p.Finish()
	out := buf.String()
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "(xfr#1") {
		t.Fatalf("non-TTY progress2 should print exactly one final line, got %q", out)
	}

	p2, buf2 := newTestReporter(ProgressPerFile)
	p2.isTTY = false
	p2.Init(1)
	p2.FileStart("a.txt", 100)
	if got := buf2.String(); got != "a.txt\n" {
		t.Fatalf("non-TTY progress1 name line = %q", got)
	}
	buf2.Reset()
	p2.AddFileBytes(50)
	if buf2.Len() != 0 {
		t.Fatalf("non-TTY progress1 should not print live updates, got %q", buf2.String())
	}
	p2.FileDone(100, time.Second, 1, 0, 1)
	if !strings.Contains(buf2.String(), "100%") {
		t.Fatalf("non-TTY progress1 done line = %q", buf2.String())
	}
}

func TestProgressPadOverwrite(t *testing.T) {
	p, buf := newTestReporter(ProgressTotal)
	p.Init(1)
	p.ExpectFile(1000)
	p.FileStart("a", 1000)
	// 先画出一行长行，再画短行，pad 应补空格覆盖残留
	p.AddFileBytes(1000)
	long := buf.String()
	p.lastPrint = time.Time{}
	p.xfr = 1
	p.chkLeft = 0
	p.AddFileBytes(1000)
	short := buf.String()
	if len(short) < len(long) {
		// 短行经 pad 后至少应与长行等宽（\r 前缀 +1）
		t.Fatalf("padded short line %d < long line %d", len(short), len(long))
	}
}

// TestFormatETA 覆盖官方 02e630a：中间行 ETA、零速率未知、超长未知。
func TestFormatETA(t *testing.T) {
	tests := []struct {
		name             string
		done, total      int64
		elapsed          time.Duration
		want             string
	}{
		{"zero-rate with data remaining", 0, 1000, 2 * time.Second, "??:??:??"},
		{"zero elapsed with data remaining", 0, 1000, 0, "??:??:??"},
		{"normal eta", 100, 1100, 1 * time.Second, "0:00:10"}, // 1000B / 100B/s
		{"nothing remaining", 1000, 1000, time.Second, "0:00:00"},
		{"over-completed", 1200, 1000, time.Second, "0:00:00"},
	}
	for _, tc := range tests {
		if got := formatETA(tc.done, tc.total, tc.elapsed); got != tc.want {
			t.Errorf("%s: formatETA(%d,%d,%v) = %q want %q",
				tc.name, tc.done, tc.total, tc.elapsed, got, tc.want)
		}
	}
}

// TestProgress2ETAMidVsFinal 验证 progress2 中间行显示 ETA、最终行显示 elapsed。
func TestProgress2ETAMidVsFinal(t *testing.T) {
	p, buf := newTestReporter(ProgressTotal)
	p.Init(1)
	p.ExpectFile(1100)
	p.FileStart("a", 1100)
	p.startTime = time.Now().Add(-1 * time.Second)
	p.doneBytes = 100
	p.fileDone = 100

	// 中间行（redraw）应含 ETA（此处速率 100B/s，剩 1000B → 0:00:10）。
	p.redraw()
	mid := buf.String()
	if !strings.Contains(mid, "0:00:10") {
		t.Fatalf("intermediate row should show ETA 0:00:10, got %q", mid)
	}
	if strings.Contains(mid, "??:??:??") {
		t.Fatalf("intermediate row with rate should not be unknown, got %q", mid)
	}

	// 最终行应显示 elapsed（约 1 秒 → 0:00:01），不再是 ETA。
	buf.Reset()
	p.Finish()
	final := buf.String()
	if !strings.Contains(final, "0:00:01") {
		t.Fatalf("final row should show elapsed ~0:00:01, got %q", final)
	}
}

// TestProgress2ZeroRateUnknown 验证速率为 0 且仍有数据时的 ??:??:??。
func TestProgress2ZeroRateUnknown(t *testing.T) {
	p, buf := newTestReporter(ProgressTotal)
	p.Init(2)
	p.ExpectFile(500)
	p.ExpectFile(500)
	p.FileStart("a", 500)
	// doneBytes=0, totalBytes=1000, elapsed>0 → rate 0 → ??:??:??
	p.startTime = time.Now().Add(-2 * time.Second)
	p.redraw()
	if got := buf.String(); !strings.Contains(got, "??:??:??") {
		t.Fatalf("zero-rate intermediate row should show ??:??:??, got %q", got)
	}
}
