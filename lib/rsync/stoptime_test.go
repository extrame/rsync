package rsync

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func TestParseStopAfter(t *testing.T) {
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		arg     string
		wantErr bool
		wantSec int64 // 相对 now 的秒数，0 表示不检查
	}{
		{"60", false, 3600},
		{"1", false, 60},
		{"1440", false, 86400},
		{"0", true, 0},
		{"-5", true, 0},
		{"2h", true, 0},                 // 尾部文本（46c031c）
		{"1.5", true, 0},                // 小数
		{"60x", true, 0},                // 尾部文本
		{"", true, 0},                   // 空
		{"  60", true, 0},               // 前导空格
		{"153722867280930", false, 0},   // 接近但不超 MaxInt64/60，只验证不报错
		{"307445734561825861", true, 0}, // 溢出（测试套件用例）
	}
	for _, c := range cases {
		got, err := parseStopAfter(c.arg, now)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseStopAfter(%q) expected error, got %v", c.arg, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseStopAfter(%q) unexpected error: %v", c.arg, err)
			continue
		}
		if c.wantSec != 0 && got.Unix() != now.Unix()+c.wantSec {
			t.Errorf("parseStopAfter(%q) = %v, want now+%ds", c.arg, got, c.wantSec)
		}
	}
}

func TestParseTimeFormats(t *testing.T) {
	// 固定"现在"为 2026-12-14 08:00:00 UTC。
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		arg  string
		want time.Time
	}{
		// 纯时间：今天，若已过则明天。
		{"10:30", time.Date(2026, 12, 14, 10, 30, 0, 0, time.UTC)},
		{"06:00", time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)}, // 今天已过→明天
		{"T10:30", time.Date(2026, 12, 14, 10, 30, 0, 0, time.UTC)},
		{":30", time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)}, // 当前小时已过(:30 > :00 → 今天 08:30 未过，应该今天)
	}
	// 修正 :30 期望：now=08:00，08:30 在未来，应为今天。
	cases[3].want = time.Date(2026, 12, 14, 8, 30, 0, 0, time.UTC)

	// 日期形态。
	cases = append(cases,
		struct {
			arg  string
			want time.Time
		}{"2030-01-02T03:04", time.Date(2030, 1, 2, 3, 4, 0, 0, time.UTC)},
		struct {
			arg  string
			want time.Time
		}{"2030-01-02", time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)},
		struct {
			arg  string
			want time.Time
		}{"12-25T09:00", time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)}, // 缺省年
		struct {
			arg  string
			want time.Time
		}{"26-12-25T09:00", time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)}, // 两位年
	)

	for _, c := range cases {
		got, err := parseTime(c.arg, now)
		if err != nil {
			t.Errorf("parseTime(%q) unexpected error: %v", c.arg, err)
			continue
		}
		if !got.Equal(c.want) {
			t.Errorf("parseTime(%q) = %v, want %v", c.arg, got, c.want)
		}
	}
}

func TestParseTimeOverflow(t *testing.T) {
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	// 70a6dff 的四个溢出/畸形值都必须被拒。
	for _, arg := range []string{
		"20270101000000",
		"2147483648-01-01T00:00",
		"4294969333-01-01T00:00",
		"2037-01-01T4294967296:00",
	} {
		if _, err := parseTime(arg, now); err == nil {
			t.Errorf("parseTime(%q) should reject (overflow), but succeeded", arg)
		}
	}
	// 畸形格式。
	for _, arg := range []string{"", "abc", "10:60", "25:00", "10:30:xx", "2026-13-01", "2026-01-32"} {
		if _, err := parseTime(arg, now); err == nil {
			t.Errorf("parseTime(%q) should reject (malformed), but succeeded", arg)
		}
	}
}

func TestBuildStopTime(t *testing.T) {
	// --stop-after 正常 + 互斥 + 过去时间拒绝。
	if _, err := BuildStopTime("", "60"); err != nil {
		t.Errorf("BuildStopTime stop-after=60 failed: %v", err)
	}
	if _, err := BuildStopTime("2030-01-01T00:00", "60"); err == nil {
		t.Error("both stop-at and stop-after should be rejected")
	}
	past := time.Now().Add(-time.Hour).Format("2006-01-02T15:04")
	if _, err := BuildStopTime(past, ""); err == nil {
		t.Error("past --stop-at should be rejected")
	}
	future := time.Now().Add(24 * time.Hour).Format("2006-01-02T15:04")
	if _, err := BuildStopTime(future, ""); err != nil {
		t.Errorf("future --stop-at failed: %v", err)
	}
	// 未设置。
	s, err := BuildStopTime("", "")
	if err != nil || s.Enabled() || s.Reached() {
		t.Errorf("empty BuildStopTime should be disabled: s=%+v err=%v", s, err)
	}
}

func TestStopTimeReached(t *testing.T) {
	past := StopTime{deadline: time.Now().Add(-time.Second), set: true}
	if !past.Reached() {
		t.Error("past deadline should be reached")
	}
	future := StopTime{deadline: time.Now().Add(time.Hour), set: true}
	if future.Reached() {
		t.Error("future deadline should not be reached")
	}
}

// 验证到点后协议读流返回 ErrStopLimit（对齐 C 端 perform_io 读循环到点
// 即 exit_cleanup(RERR_TIMEOUT)），且错误可被 IsStopLimit 识别。
func TestStopDeadlineReaderFiresAtDeadline(t *testing.T) {
	src := strings.NewReader("abcdefghij")
	// 已过截止时间：首次 Read 就应返回 ErrStopLimit，不消费底层数据。
	r := newStopDeadlineReader(src, StopTime{deadline: time.Now().Add(-time.Second), set: true})
	buf := make([]byte, 4)
	if _, err := r.Read(buf); !IsStopLimit(err) {
		t.Fatalf("expected ErrStopLimit at reached deadline, got %v", err)
	}
	if !IsStopLimit(fmt.Errorf("wrapped: %w", ErrStopLimit)) {
		t.Error("IsStopLimit should unwrap wrapped errors")
	}
	if IsStopLimit(nil) || IsStopLimit(fmt.Errorf("other")) {
		t.Error("IsStopLimit should reject nil/unrelated errors")
	}

	// 未到点 / 未设置：透明透传数据。
	for _, st := range []StopTime{
		{deadline: time.Now().Add(time.Hour), set: true},
		NoStopTime(),
	} {
		r2 := newStopDeadlineReader(strings.NewReader("xy"), st)
		b := make([]byte, 2)
		if _, err := io.ReadFull(r2, b); err != nil || string(b) != "xy" {
			t.Errorf("reader should pass through with st=%+v: got %q err=%v", st, b, err)
		}
	}
}
