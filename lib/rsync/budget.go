package rsync

// --file-transfer-budget：本地拷贝中"被准入传输的常规文件完整长度"上限。
// 移植自 upstream generator.c:admit_file（commit 305e73b）。
//
// 语义要点（对齐 rsync.1.md 与 testsuite/tests/transfer/file-transfer-budget*.py）：
//   - 只计常规文件的逻辑长度（F_LENGTH / entry.Size），不是 socket 流量、
//     写入字节或未命中的 delta 数据；未改变的文件不计，已准入文件的重试不重复计费。
//   - 恰好装下即准入；零预算可准入空文件（0 <= 0）。
//   - 第一个装不下的文件：不修改它，打印拒绝信息，此后不再调度任何新文件；
//     已准入的文件继续完成，最终以退出码 23（RERR_PARTIAL）结束。
//   - 仅适用于本地拷贝；dry-run 同样计入预算（对 proposed transfers 生效）。
//
// 零值陷阱：Remaining==0 是合法的"零预算"，不能用 0 表示"未设置"。
// 因此显式用 Set 字段区分；未设置请用 NoTransferBudget()。

import (
	"errors"
	"fmt"
	"os"
)

// TransferBudget 是一次本地传输的预算状态。
type TransferBudget struct {
	Remaining int64 // 剩余可准入字节数；>=0
	Set       bool  // 是否设置了 --file-transfer-budget
	Refused   bool  // 是否已经因预算拒绝过文件（导出供统计/测试）
}

// NoTransferBudget 返回"未设置预算"的值。
func NoTransferBudget() TransferBudget { return TransferBudget{Remaining: -1, Set: false} }

// ParseTransferBudget 解析 --file-transfer-budget 的参数字符串。
// 大小语法复用 gosync 已有的 parseSizeArg（对齐 C 端 options.c:parse_size_arg，
// defSuffix='b'，与 --max-size 同一套后缀规则）。空串表示未设置。
func ParseTransferBudget(arg string) (TransferBudget, error) {
	if arg == "" {
		return NoTransferBudget(), nil
	}
	n, err := parseSizeArg(arg, 'b')
	if err != nil {
		return NoTransferBudget(), fmt.Errorf("invalid --file-transfer-budget value %q: %w", arg, err)
	}
	if n < 0 {
		return NoTransferBudget(), fmt.Errorf("invalid --file-transfer-budget value %q: negative size", arg)
	}
	return NewTransferBudget(n), nil
}

// Enabled 返回是否启用了预算。
func (b TransferBudget) Enabled() bool { return b.Set }

// NewTransferBudget 用解析后的字节数构造启用的预算。
func NewTransferBudget(bytes int64) TransferBudget {
	return TransferBudget{Remaining: bytes, Set: true}
}

// Admit 判定一个常规文件是否可被预算准入。
// size < 0 视为不可准入（对齐 C 端 length < 0 的防御分支）。
// 返回 true 表示准入（并在启用时扣减预算）；返回 false 表示拒绝，
// 调用方应跳过该文件且不再调度后续文件。
//
// once 语义：一旦拒绝过（Refused=true），后续所有 Admit 都直接返回 false，
// 对齐 C 端 "no further files will be scheduled"（flag=FLAG_MISSING_DIR / skip）。
func (b *TransferBudget) Admit(name string, size int64) bool {
	if !b.Set {
		return true
	}
	if b.Refused {
		return false
	}
	if size < 0 || size > b.Remaining {
		fmt.Fprintf(os.Stderr, "file transfer budget cannot admit %s; no further files will be scheduled\n", name)
		b.Refused = true
		return false
	}
	b.Remaining -= size
	return true
}

// ErrBudgetRefused 表示有文件因预算被拒绝；main.go 将其映射为退出码 23。
var ErrBudgetRefused = errors.New("file transfer budget reached")

// IsBudgetRefused 判断错误链里是否包含 ErrBudgetRefused（支持 %w 包装）。
func IsBudgetRefused(err error) bool { return errors.Is(err, ErrBudgetRefused) }
