package rsync

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/extrame/rsync/lib/syscompat"
)

// 实时进度输出（对齐原版 rsync progress.c / log.c）。
//
// 两种模式：
//   - --progress（progress1）：每个文件传输中实时刷新单文件行（\r 覆盖），
//     完成时打印最终统计行（xfr#/to-chk）。文件名行在传输开始时打印。
//   - --info=progress2：全局单行全量进度，跨所有文件累计字节、
//     百分比、速率与 (xfr#, to-chk)，结束时打印一次最终行。
//
// 吸收官方 rsync 1915782（progress: exclude skipped files from
// progress2 totals）：只有 generator 确认传输（ITEM_TRANSFER）的文件
// 才计入总字节，跳过的文件不进入分母。
//
// 吸收官方 rsync 02e630a（progress: unknown ETA at zero rate）：progress2
// 中间行的第 4 列显示 ETA（剩余字节 / 当前速率）；速率为 0 且仍有数据待传
// 时显示 ??:??:??。只有最终行（Finish）显示 elapsed。
//
// 线程安全说明：reporter 只在单 goroutine 的传输循环中调用，无需加锁。
// 输出_stdout = 协议流时（server 角色）绝不注入 reporter——注入是
// client 侧 opt-in 的（见 SetProgressReporter），server.go 侧不设置。

type ProgressMode int

const (
	ProgressOff ProgressMode = iota
	ProgressPerFile
	ProgressTotal
)

// progressRedrawInterval 限制实时行刷新频率，避免小文件高频刷屏。
const progressRedrawInterval = 100 * time.Millisecond

type ProgressReporter struct {
	mode ProgressMode

	// out/isTTY 独立成字段以便测试注入。
	out   io.Writer
	isTTY bool

	startTime time.Time
	inited    bool

	// progress2 全量计数
	totalBytes int64 // 参与传输的文件大小合计（跳过的不计入，官方 1915782）
	doneBytes  int64
	xfr        int
	chkLeft    int
	chkTotal   int

	// 单文件计数（progress1）
	fileDone  int64
	fileSize  int64
	fileStart time.Time

	lastWidth int
	lastPrint time.Time
}

func NewProgressReporter(mode ProgressMode) *ProgressReporter {
	return &ProgressReporter{
		mode:  mode,
		out:   os.Stdout,
		isTTY: syscompat.IsTerminal(os.Stdout),
	}
}

// Enabled 报告器是否启用。nil 接收者返回 false，调用方无需判空。
func (p *ProgressReporter) Enabled() bool {
	return p != nil && p.mode != ProgressOff
}

// Init 在文件列表规模已知后调用；chkTotal 对齐 to-chk=N/M 的分母。
func (p *ProgressReporter) Init(chkTotal int) {
	if !p.Enabled() {
		return
	}
	p.chkTotal = chkTotal
	p.chkLeft = chkTotal
	p.startTime = time.Now()
	p.inited = true
}

// ExpectFile 在传输被确认（ITEM_TRANSFER）后把文件大小计入总量。
// 跳过的文件不调用此方法——对应官方 1915782 的 totals 语义。
func (p *ProgressReporter) ExpectFile(size int64) {
	if !p.Enabled() {
		return
	}
	p.totalBytes += size
}

// MarkChecked 在 generator 每检查完一个条目（传输或跳过）后调用，
// 驱动 progress2 行的 to-chk 递减。
func (p *ProgressReporter) MarkChecked() {
	if !p.Enabled() {
		return
	}
	if p.chkLeft > 0 {
		p.chkLeft--
	}
}

// FileStart 单文件传输开始。progress1 模式下先打印文件名行。
func (p *ProgressReporter) FileStart(name string, size int64) {
	if !p.Enabled() {
		return
	}
	p.fileSize = size
	p.fileDone = 0
	p.fileStart = time.Now()
	if p.mode == ProgressPerFile {
		fmt.Fprintf(p.out, "%s\n", name)
	}
}

// AddFileBytes 每收/发一段文件数据调用（literal 与 match 块都算）。
// 压缩 pull 路径解压后字节数无法逐块统计，由 FileDone 对账补齐。
func (p *ProgressReporter) AddFileBytes(n int64) {
	if !p.Enabled() || n <= 0 {
		return
	}
	p.fileDone += n
	p.doneBytes += n
	p.maybeRedraw()
}

// FileDone 单文件传输完成。
// toChk/total 语义与既有 formatTransferLine 一致；最终行对账：
// doneBytes 以 size 为准（压缩 pull 路径 AddFileBytes 未逐块累加）。
func (p *ProgressReporter) FileDone(size int64, elapsed time.Duration, xfrNum, toChk, total int) {
	if !p.Enabled() {
		return
	}
	p.xfr++
	p.doneBytes += size - p.fileDone
	p.fileDone = 0

	switch p.mode {
	case ProgressPerFile:
		line := formatTransferLine(size, elapsed, xfrNum, toChk, total)
		if p.isTTY {
			// \r 清掉实时行残留，再落最终行（line 自带 \n）
			fmt.Fprintf(p.out, "\r%s", line)
			p.lastWidth = 0
		} else {
			fmt.Fprint(p.out, line)
		}
	case ProgressTotal:
		// 全量模式不逐文件打印，立即刷新一次全局行
		p.lastPrint = time.Time{}
		p.redraw()
	}
}

// Finish 全部传输结束。progress2 模式打印最终全局行（带换行）。
func (p *ProgressReporter) Finish() {
	if !p.Enabled() || p.mode != ProgressTotal || !p.inited {
		return
	}
	line := p.globalLine(true) // 最终行显示 elapsed（02e630a）
	if p.isTTY {
		fmt.Fprintf(p.out, "\r%s\n", p.pad(line))
	} else {
		fmt.Fprintf(p.out, "%s\n", line)
	}
	p.lastWidth = 0
}

func (p *ProgressReporter) maybeRedraw() {
	if !p.isTTY {
		return
	}
	now := time.Now()
	if now.Sub(p.lastPrint) < progressRedrawInterval {
		return
	}
	p.lastPrint = now
	p.redraw()
}

func (p *ProgressReporter) redraw() {
	if !p.isTTY {
		return
	}
	var line string
	switch p.mode {
	case ProgressPerFile:
		line = p.perFileLiveLine()
	case ProgressTotal:
		line = p.globalLine(false) // 中间行显示 ETA（02e630a）
	}
	fmt.Fprintf(p.out, "\r%s", p.pad(line))
}

// perFileLiveLine 生成 progress1 单文件实时行（对齐 progress.c）：
//
//	1.50k  50%    0.00kB/s    0:00:00
//
// 完成行的 (xfr#, to-chk) 后缀只在 FileDone 时出现。
func (p *ProgressReporter) perFileLiveLine() string {
	pct := percentOf(p.fileDone, p.fileSize)
	elapsed := time.Since(p.fileStart)
	rate := humanRate(float64(p.fileDone) / max(elapsed.Seconds(), 1e-9))
	return fmt.Sprintf("%10s %3d%% %8s  %s",
		humanSize(p.fileDone), pct, rate, formatElapsed(elapsed))
}

// globalLine 生成 progress2 全量行（对齐 log.c: rprint_progress）：
//
//	3.00k  75%    0.00kB/s    0:00:03 (xfr#2, to-chk=1/4)
//
// 第 4 列语义（02e630a）：
//   - 最终行（final=true）：显示 elapsed（已用时间）；
//   - 中间行（final=false）：显示 ETA（剩余字节 / 当前速率）；若速率为 0
//     且仍有数据待传，显示 ??:??:??（C 端 (!show_elapsed && !rate && ofs<size)）。
func (p *ProgressReporter) globalLine(final bool) string {
	pct := percentOf(p.doneBytes, p.totalBytes)
	elapsed := time.Since(p.startTime)
	bps := float64(p.doneBytes) / max(elapsed.Seconds(), 1e-9)
	rate := humanRate(bps)

	timeField := formatElapsed(elapsed)
	if !final {
		timeField = formatETA(p.doneBytes, p.totalBytes, elapsed)
	}
	return fmt.Sprintf("%10s %3d%% %8s  %s (xfr#%d, to-chk=%d/%d)",
		humanSize(p.doneBytes), pct, rate, timeField,
		p.xfr, p.chkLeft, p.chkTotal)
}

// formatETA 计算 ETA（对齐 progress.c rprint_progress 的 remain 计算）。
// remain = (size - ofs) / rate；rate=0 且仍有数据待传时显示 ??:??:??。
func formatETA(done, total int64, elapsed time.Duration) string {
	remaining := total - done
	if remaining <= 0 {
		return formatElapsed(0)
	}
	secs := elapsed.Seconds()
	var rate float64
	if secs > 0 {
		rate = float64(done) / secs
	}
	if rate <= 0 {
		return "??:??:??"
	}
	remain := float64(remaining) / rate
	// 对齐 C 端：负数或超过 9999 小时视为未知。
	if remain < 0 || remain > 9999.0*3600.0 {
		return "??:??:??"
	}
	return formatElapsed(time.Duration(remain * float64(time.Second)))
}

func percentOf(done, total int64) int {
	if total <= 0 {
		return 0
	}
	pct := int(100 * done / total)
	if pct > 100 {
		pct = 100
	}
	return pct
}

// pad 保证 \r 覆盖后不残留上一行的多余字符。
func (p *ProgressReporter) pad(line string) string {
	if len(line) < p.lastWidth {
		line += strings.Repeat(" ", p.lastWidth-len(line))
	}
	p.lastWidth = len(line)
	return line
}
