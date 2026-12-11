package rsync

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

// mplexFrame 构造一个 multiplexed 帧：[4B tag][payload]，tagType 为 msgcode。
func mplexFrame(tagType int, payload string) []byte {
	tag := uint32(len(payload)&0xFFFFFF) | uint32((MPLEX_BASE+tagType)<<24)
	hdr := make([]byte, 4)
	binary.LittleEndian.PutUint32(hdr, tag)
	return append(hdr, []byte(payload)...)
}

func TestMultiplexedReaderCollectsServerErrors(t *testing.T) {
	// 数据流里混入：INFO（不算错）、ERROR_XFER、ERROR、WARNING、普通 DATA。
	stream := bytes.Join([][]byte{
		mplexFrame(MSG_INFO, "sending incremental file list"),
		mplexFrame(MSG_ERROR_XFER, "mkstemp \".a.txt\" failed: Permission denied (13)\n"),
		mplexFrame(MSG_DATA, "hello-data"),
		mplexFrame(MSG_ERROR, "failed to set times: Operation not permitted (1)"),
		mplexFrame(MSG_WARNING, "some warning\n"),
	}, nil)

	m := NewMultiplexedReader(bytes.NewReader(stream))
	buf := make([]byte, 64)
	var got strings.Builder
	for {
		n, err := m.Read(buf)
		got.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if got.String() != "hello-data" {
		t.Errorf("DATA payload = %q, want %q", got.String(), "hello-data")
	}

	errs := m.ServerErrors()
	if !m.HasServerError() {
		t.Fatal("HasServerError() = false, want true")
	}
	// MSG_WARNING 只回显、不计入失败（对齐 C rsync FWARNING 不影响退出码）。
	// 故这里只有 ERROR_XFER + ERROR 两条。
	if len(errs) != 2 {
		t.Fatalf("ServerErrors() has %d entries, want 2: %q", len(errs), errs)
	}
	want := []string{
		"mkstemp \".a.txt\" failed: Permission denied (13)",
		"failed to set times: Operation not permitted (1)",
	}
	for i := range want {
		if errs[i] != want[i] {
			t.Errorf("ServerErrors()[%d] = %q, want %q", i, errs[i], want[i])
		}
	}
}

func TestMultiplexedReaderWarningIsNotServerError(t *testing.T) {
	// 回归：C 端 "--link-dest arg does not exist" 走 FWARNING(MSG_WARNING)。
	// 它应被回显但不计入失败，否则无害告警会让 gosync 误判 RC=1
	// （原生 rsync 此时 RC=0）。
	stream := bytes.Join([][]byte{
		mplexFrame(MSG_WARNING, "--link-dest arg does not exist: basL\n"),
		mplexFrame(MSG_DATA, "data"),
	}, nil)

	m := NewMultiplexedReader(bytes.NewReader(stream))
	buf := make([]byte, 32)
	for {
		_, err := m.Read(buf)
		if err != nil {
			break
		}
	}
	if m.HasServerError() {
		t.Errorf("HasServerError() = true for WARNING only, want false: %q", m.ServerErrors())
	}
}

func TestMultiplexedReaderNoServerErrorsOnInfoOnly(t *testing.T) {
	stream := bytes.Join([][]byte{
		mplexFrame(MSG_INFO, "sending incremental file list"),
		mplexFrame(MSG_LOG, "log line"),
		mplexFrame(MSG_DATA, "data"),
	}, nil)

	m := NewMultiplexedReader(bytes.NewReader(stream))
	buf := make([]byte, 32)
	for {
		_, err := m.Read(buf)
		if err != nil {
			break
		}
	}
	if m.HasServerError() {
		t.Errorf("HasServerError() = true for INFO/LOG only, want false: %q", m.ServerErrors())
	}
}
