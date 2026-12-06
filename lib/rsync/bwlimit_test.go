package rsync

import (
	"bytes"
	"testing"
	"time"
)

func TestParseBwLimit(t *testing.T) {
	cases := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"", 0, false},
		{"0", 0, false},
		{"100", 100 * 1024, false},
		{"512", 512 * 1024, false},
		{"100K", 100 * 1024, false},
		{"100k", 100 * 1024, false},
		{"1M", 1 << 20, false},
		{"1m", 1 << 20, false},
		{"2G", 2 << 30, false},
		{"2t", 2 << 40, false},
		{"abc", 0, true},
		{"-1", 0, true},
		{"M", 0, true},
		{"12x", 0, true},
	}
	for _, tc := range cases {
		got, err := parseBwLimit(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseBwLimit(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("parseBwLimit(%q) = %d want %d", tc.in, got, tc.want)
		}
	}
}

// A limiter built from an empty/invalid/zero spec is unlimited (nil).
func TestNewBandwidthLimiterUnlimited(t *testing.T) {
	for _, spec := range []string{"", "0", "bogus"} {
		if lim := newBandwidthLimiter(spec); lim != nil {
			t.Errorf("newBandwidthLimiter(%q) = %v want nil", spec, lim)
		}
	}
	lim := newBandwidthLimiter("100")
	if lim == nil {
		t.Fatal("expected limiter for valid spec")
	}
	if lim.rate != 100*1024 {
		t.Errorf("rate = %d want %d", lim.rate, 100*1024)
	}
	if lim.chunkSize != 128*100 {
		t.Errorf("chunkSize = %d want %d (rate/8 == KB/s*128)", lim.chunkSize, 128*100)
	}
	if lim.chunkSize < 512 {
		t.Errorf("chunkSize below upstream 512-byte minimum")
	}
}

// rateLimitedWriter splits oversized buffers into paced chunks, mirroring
// options.c:bwlimit_writemax.
func TestRateLimitedWriterChunking(t *testing.T) {
	var sink bytes.Buffer
	inner := &countingWriter{w: &sink} // counts but does not pace
	w := newRateLimitedWriter(inner, "100") // chunkSize = 12800
	if lw, ok := w.(*rateLimitedWriter); !ok {
		t.Fatalf("expected rateLimitedWriter, got %T", w)
	} else if lw.limiter.chunkSize != 12800 {
		t.Fatalf("chunkSize = %d want 12800", lw.limiter.chunkSize)
	}

	payload := make([]byte, 12800*3+7)
	n, err := w.Write(payload)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if n != len(payload) {
		t.Fatalf("written %d want %d", n, len(payload))
	}
	if inner.n != int64(len(payload)) {
		t.Errorf("inner counted %d want %d", inner.n, len(payload))
	}
}

// The limiter must actually sleep when the debt crosses the threshold.
// Uses a small rate with a shortened sleep threshold via direct field access.
func TestBandwidthLimiterSleeps(t *testing.T) {
	lim := newBandwidthLimiter("100") // 100 KB/s
	if lim == nil {
		t.Fatal("nil limiter")
	}
	lim.minSleep = time.Millisecond // make the test fast and deterministic

	start := time.Now()
	lim.consume(50 * 1024) // 50 KB at 100 KB/s -> ~0.5s of debt
	elapsed := time.Since(start)
	if elapsed < 400*time.Millisecond {
		t.Fatalf("limiter did not pace: elapsed=%v", elapsed)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("limiter overslept: elapsed=%v", elapsed)
	}
	if lim.debt > 0 {
		t.Errorf("debt should be repaid after sleep, got %d", lim.debt)
	}
}

// Writes below the sleep threshold must not block.
func TestBandwidthLimiterNoSleepBelowThreshold(t *testing.T) {
	lim := newBandwidthLimiter("10") // 10 KB/s
	lim.minSleep = 500 * time.Millisecond
	start := time.Now()
	lim.consume(1024) // ~100ms of debt, below the 500ms threshold
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("small writes should not sleep")
	}
	if lim.debt != 1024 {
		t.Errorf("debt = %d want 1024", lim.debt)
	}
}

// appendModeOf maps the CLI flags onto the protocol append mode.
func TestAppendModeOf(t *testing.T) {
	cases := []struct {
		in   RsyncOptions
		want int
	}{
		{RsyncOptions{}, 0},
		{RsyncOptions{Inplace: true}, 0},
		{RsyncOptions{Append: true}, 1},
		{RsyncOptions{Append: true, Inplace: true}, 1},
		{RsyncOptions{AppendVerify: true}, 2},
		{RsyncOptions{AppendVerify: true, Append: true}, 2},
	}
	for _, tc := range cases {
		o := tc.in
		if got := appendModeOf(&o); got != tc.want {
			t.Errorf("appendModeOf(%+v) = %d want %d", o, got, tc.want)
		}
	}
}

// End-to-end pacing through the countingWriter wrapper: data must pass
// through unchanged and counting must stay exact.
func TestCountingWriterPacedPassThrough(t *testing.T) {
	var buf bytes.Buffer
	cw := &countingWriter{w: newRateLimitedWriter(&buf, "1024")} // 1 MB/s
	p := []byte("hello pacing world")
	n, err := cw.Write(p)
	if err != nil || n != len(p) {
		t.Fatalf("write n=%d err=%v", n, err)
	}
	if cw.n != int64(len(p)) {
		t.Errorf("counted %d want %d", cw.n, len(p))
	}
	if !bytes.Equal(buf.Bytes(), p) {
		t.Error("payload corrupted through paced writer")
	}
}
