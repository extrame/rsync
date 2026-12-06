package rsync

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// BandwidthLimiter is a cumulative-average output throttle, a port of rsync's
// io.c:sleep_for_bwlimit. Bursts are allowed, but a "debt" is accrued so the
// long-term write rate stays at or below the configured bytes/second.
// The chunk size mirrors options.c:bwlimit_writemax (bwlimit KB/s * 128 bytes,
// min 512) so a single large buffer is split into pieces that can be paced.
type BandwidthLimiter struct {
	rate      int64 // bytes per second; <= 0 means unlimited
	chunkSize int   // max bytes handed to the underlying writer per Write
	minSleep  time.Duration

	mu    sync.Mutex
	debt  int64 // bytes that still owe sleep time
	prior time.Time
}

// newBandwidthLimiter parses an rsync --bwlimit value. An empty, invalid, or
// zero value returns nil (unlimited).
func newBandwidthLimiter(spec string) *BandwidthLimiter {
	rate, err := parseBwLimit(spec)
	if err != nil || rate <= 0 {
		return nil
	}
	chunk := int(rate / 8) // (bytes/s)/8 == (KB/s)*128
	if chunk < 512 {
		chunk = 512
	}
	if chunk > 1<<20 {
		chunk = 1 << 20
	}
	return &BandwidthLimiter{
		rate:      rate,
		chunkSize: chunk,
		minSleep:  100 * time.Millisecond, // upstream: sleep < 0.1s is skipped
	}
}

// parseBwLimit parses rsync's --bwlimit argument. The default unit is KB/s,
// matching rsync's parse_size_arg(..., 'K', ...). Optional K/M/G/T suffixes
// (case-insensitive) select larger units. A plain number is KB/s.
func parseBwLimit(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	mult := int64(1024) // KB/s -> bytes/s
	switch last := s[len(s)-1]; {
	case last == 'K' || last == 'k':
		mult, s = 1<<10, s[:len(s)-1]
	case last == 'M' || last == 'm':
		mult, s = 1<<20, s[:len(s)-1]
	case last == 'G' || last == 'g':
		mult, s = 1<<30, s[:len(s)-1]
	case last == 'T' || last == 't':
		mult, s = 1<<40, s[:len(s)-1]
	}
	if s == "" {
		return 0, fmt.Errorf("invalid --bwlimit value")
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid --bwlimit value %q", s)
	}
	return v * mult, nil
}

// consume records that n bytes were written and sleeps to repay any accrued
// debt. It mirrors io.c:sleep_for_bwlimit's time calculations.
func (b *BandwidthLimiter) consume(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n <= 0 {
		return
	}
	b.debt += int64(n)
	now := time.Now()
	if !b.prior.IsZero() {
		elapsed := now.Sub(b.prior)
		allowed := elapsed.Nanoseconds() * b.rate / int64(time.Second)
		b.debt -= allowed
		if b.debt < 0 {
			b.debt = 0
		}
	}

	sleep := time.Duration(b.debt) * time.Second / time.Duration(b.rate)
	if sleep < b.minSleep {
		b.prior = now
		return
	}
	time.Sleep(sleep)
	after := time.Now()
	elapsed := after.Sub(now)
	repaid := elapsed.Nanoseconds() * b.rate / int64(time.Second)
	b.debt = sleep.Nanoseconds()*b.rate/int64(time.Second) - repaid
	if b.debt < 0 {
		b.debt = 0
	}
	b.prior = after
}

// rateLimitedWriter paces writes through a BandwidthLimiter. It is inserted
// inside the wire countingWriter so protocol byte counts stay intact.
type rateLimitedWriter struct {
	w       io.Writer
	limiter *BandwidthLimiter
}

// newRateLimitedWriter wraps w with a limiter built from spec. Returns w
// unchanged when the limit is empty, invalid, or zero.
func newRateLimitedWriter(w io.Writer, spec string) io.Writer {
	lim := newBandwidthLimiter(spec)
	if lim == nil {
		return w
	}
	return &rateLimitedWriter{w: w, limiter: lim}
}

func (w *rateLimitedWriter) Write(p []byte) (int, error) {
	chunk := w.limiter.chunkSize
	written := 0
	for written < len(p) {
		end := written + chunk
		if end > len(p) {
			end = len(p)
		}
		n, err := w.w.Write(p[written:end])
		written += n
		if n > 0 {
			w.limiter.consume(n)
		}
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// Flush forwards to the underlying writer's Flush so the bufio.Writer sitting
// on the SSH channel still gets flushed (sender's flush assertions are
// interface-based).
func (w *rateLimitedWriter) Flush() error {
	if f, ok := w.w.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	return nil
}
