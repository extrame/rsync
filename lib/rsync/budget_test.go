package rsync

import (
	"errors"
	"testing"
)

func TestTransferBudgetDisabled(t *testing.T) {
	b := NoTransferBudget()
	if b.Enabled() {
		t.Fatal("NoTransferBudget must be disabled")
	}
	// 未设置时一律准入，不扣减。
	for _, size := range []int64{0, 1, 1 << 40} {
		if !b.Admit("f", size) {
			t.Fatalf("disabled budget must admit size %d", size)
		}
	}
}

func TestTransferBudgetAdmit(t *testing.T) {
	// 4 字节预算：恰好装下 4，然后拒绝继续。
	b := NewTransferBudget(4)
	if !b.Admit("a", 3) {
		t.Fatal("3 <= 4 should be admitted")
	}
	if b.Remaining != 1 {
		t.Fatalf("remaining should be 1, got %d", b.Remaining)
	}
	// 2 > 1（剩余）→ 拒绝。
	if !b.Admit("exact", 1) {
		t.Fatal("exact fit 1 == remaining 1 should be admitted")
	}
	if b.Remaining != 0 {
		t.Fatalf("remaining should be 0, got %d", b.Remaining)
	}
	// 零剩余，非空文件被拒。
	if b.Admit("c", 1) {
		t.Fatal("1 > 0 should be refused")
	}
	if !b.Refused {
		t.Fatal("Refused flag must be set after refusal")
	}
	// 一旦拒绝，后续全部拒绝（once 语义）。
	if b.Admit("d", 0) {
		t.Fatal("after refusal even a zero file must be refused")
	}
}

func TestTransferBudgetZeroAdmitsEmpty(t *testing.T) {
	// 零预算可准入空文件，拒绝非空文件（对齐 rsync.1.md："A zero budget can
	// admit empty files"）。
	b := NewTransferBudget(0)
	if !b.Admit("empty", 0) {
		t.Fatal("zero budget must admit a zero-length file")
	}
	if b.Admit("full", 1) {
		t.Fatal("zero budget must refuse a non-empty file")
	}
}

func TestTransferBudgetNegativeSize(t *testing.T) {
	b := NewTransferBudget(100)
	if b.Admit("weird", -1) {
		t.Fatal("negative size must be refused (defensive branch)")
	}
	if !b.Refused {
		t.Fatal("negative size refusal must set Refused")
	}
}

func TestParseTransferBudget(t *testing.T) {
	b, err := ParseTransferBudget("")
	if err != nil || b.Enabled() {
		t.Fatalf("empty should be disabled, got %+v err=%v", b, err)
	}
	b, err = ParseTransferBudget("4")
	if err != nil || !b.Enabled() || b.Remaining != 4 {
		t.Fatalf("4 should be 4 bytes, got %+v err=%v", b, err)
	}
	// 单位后缀（与 --max-size 同一套 parseSizeArg）：1KiB=1024, 1KB=1000。
	b, err = ParseTransferBudget("1KiB")
	if err != nil || b.Remaining != 1024 {
		t.Fatalf("1KiB should be 1024, got %+v err=%v", b, err)
	}
	b, err = ParseTransferBudget("1KB")
	if err != nil || b.Remaining != 1000 {
		t.Fatalf("1KB should be 1000, got %+v err=%v", b, err)
	}
	// 非法值。
	if _, err = ParseTransferBudget("bogus"); err == nil {
		t.Fatal("bogus should be rejected")
	}
	// 负值（parseSizeArg 可能接受 -1 之类的 trailing 语义；负上限应拒绝）。
	if _, err = ParseTransferBudget("-5"); err == nil {
		t.Fatal("negative budget should be rejected")
	}
}

func TestIsBudgetRefused(t *testing.T) {
	if IsBudgetRefused(nil) {
		t.Fatal("nil is not budget-refused")
	}
	if IsBudgetRefused(errors.New("other")) {
		t.Fatal("unrelated error is not budget-refused")
	}
	if !IsBudgetRefused(ErrBudgetRefused) {
		t.Fatal("ErrBudgetRefused must be detected")
	}
	// %w 包装链也要能识别（main.go 退出码映射依赖）。
	wrapped := errors.Join(errors.New("ctx"), ErrBudgetRefused)
	_ = wrapped
	w := errWrap{ErrBudgetRefused}
	if !IsBudgetRefused(w) {
		t.Fatal("wrapped ErrBudgetRefused must be detected")
	}
}

type errWrap struct{ err error }

func (e errWrap) Error() string { return "wrapped: " + e.err.Error() }
func (e errWrap) Unwrap() error { return e.err }
