package rsync

import (
	"fmt"
	"time"
)

// 本文件提供对齐原版 rsync 输出样式的传输报告。
//
// 原版 rsync -v 每个文件传输完成后打印两行（log.c/progress.c）：
//
//	a.txt
//	          2 100%    0.00kB/s    0:00:00 (xfr#1, to-chk=0/1)
//
// 字段依次为：文件大小（human size）、传输完成百分比、平均速率、
// 耗时、已传输文件序号（xfr#）与剩余待检查条目（to-chk）。

// humanSize 对齐原版 log.c human_num()：<1000 显示整数，
// 之后按 1024 进制自适应 k/M/G/T，保留两位小数。
func humanSize(n int64) string {
	f := float64(n)
	units := []string{"", "k", "M", "G", "T"}
	i := 0
	for f >= 1000 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d", n)
	}
	return fmt.Sprintf("%.2f%s", f, units[i])
}

// humanRate 把 B/s 速率格式化为原版样式（如 0.00kB/s、12.5MB/s）。
func humanRate(bytesPerSec float64) string {
	if bytesPerSec < 0 {
		bytesPerSec = 0
	}
	units := []string{"B", "kB", "MB", "GB", "TB"}
	i := 0
	for bytesPerSec >= 1024 && i < len(units)-1 {
		bytesPerSec /= 1024
		i++
	}
	return fmt.Sprintf("%.2f%s/s", bytesPerSec, units[i])
}

// formatElapsed 对齐原版 0:00:00（时:分:秒）格式。
func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int64(d.Seconds())
	return fmt.Sprintf("%d:%02d:%02d", secs/3600, (secs/60)%60, secs%60)
}

// formatTransferLine 生成单文件统计行（不含文件名行）：
//
//	          2 100%    0.00kB/s    0:00:00 (xfr#1, to-chk=0/1)
//
// 与原版 log.c 一致：此行在文件传输完成后打印，百分比恒为 100%；
// toChk/total 与原版 to-chk 语义一致：剩余待检查条目 / 文件列表总条目数。
func formatTransferLine(size int64, elapsed time.Duration, xfrNum, toChk, total int) string {
	rate := humanRate(float64(size) / elapsed.Seconds())
	return fmt.Sprintf("%10s %3d%% %8s  %s (xfr#%d, to-chk=%d/%d)\n",
		humanSize(size), 100, rate, formatElapsed(elapsed), xfrNum, toChk, total)
}

// PrintFileTransfer 打印一次文件传输的报告（文件名行 + 统计行）。
// push/pull 两侧共用，保持输出一致。
func PrintFileTransfer(name string, size int64, elapsed time.Duration, xfrNum, toChk, total int) {
	fmt.Printf("%s\n", name)
	fmt.Printf("%s", formatTransferLine(size, elapsed, xfrNum, toChk, total))
}
