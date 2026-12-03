package rsync

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// --stats 统计（对齐原版 rsync main.c summarize / log.c 输出样式）。
// 数字按 rsync 默认 human-readable 风格用逗号分组。
//
// push 与 pull 的信息面差异（保持诚实，不编造远端数据）：
//   - pull：本地就是 generator+receiver，created/deleted 计数可知；
//   - push：created/deleted 由远端 receiver 执行，客户端不可知，
//     对应行省略（原版通过 MSG_STATS 回传，gosync 尚未解析）。

// TransferStats 汇总一次传输的统计信息。
type TransferStats struct {
	// 文件清单规模（对应 "Number of files: N (reg: x, dir: y, link: z)"）
	TotalFiles int
	RegFiles   int
	DirFiles   int
	LinkFiles  int

	// 新建计数（仅 pull 侧可知）
	KnowsCreated bool
	CreatedFiles int
	CreatedDirs  int
	CreatedLinks int

	// 删除计数（仅 pull 侧可知）
	KnowsDeleted bool
	DeletedFiles int
	DeletedDirs  int
	DeletedLinks int

	TransferredFiles    int
	TotalFileSize       int64
	TransferredFileSize int64

	LiteralBytes int64
	MatchedBytes int64

	FileListBytes    int64
	FileListGenTime  time.Duration
	FileListXferTime time.Duration

	BytesSent     int64
	BytesReceived int64

	Duration time.Duration
}

// Format 生成原版 rsync --stats 风格的统计块（以换行结尾）。
func (ts TransferStats) Format() string {
	var b strings.Builder

	fmt.Fprintf(&b, "\nNumber of files: %s", commaNum(int64(ts.TotalFiles)))
	if parts := fileBreakdown(ts.RegFiles, ts.DirFiles, ts.LinkFiles); parts != "" {
		fmt.Fprintf(&b, " (%s)", parts)
	}
	b.WriteString("\n")

	if ts.KnowsCreated {
		fmt.Fprintf(&b, "Number of created files: %s",
			commaNum(int64(ts.CreatedFiles+ts.CreatedDirs+ts.CreatedLinks)))
		if parts := fileBreakdown(ts.CreatedFiles, ts.CreatedDirs, ts.CreatedLinks); parts != "" {
			fmt.Fprintf(&b, " (%s)", parts)
		}
		b.WriteString("\n")
	}
	if ts.KnowsDeleted {
		fmt.Fprintf(&b, "Number of deleted files: %s",
			commaNum(int64(ts.DeletedFiles+ts.DeletedDirs+ts.DeletedLinks)))
		if parts := fileBreakdown(ts.DeletedFiles, ts.DeletedDirs, ts.DeletedLinks); parts != "" {
			fmt.Fprintf(&b, " (%s)", parts)
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "Number of regular files transferred: %s\n",
		commaNum(int64(ts.TransferredFiles)))
	fmt.Fprintf(&b, "Total file size: %s bytes\n", commaNum(ts.TotalFileSize))
	fmt.Fprintf(&b, "Total transferred file size: %s bytes\n", commaNum(ts.TransferredFileSize))
	fmt.Fprintf(&b, "Literal data: %s bytes\n", commaNum(ts.LiteralBytes))
	fmt.Fprintf(&b, "Matched data: %s bytes\n", commaNum(ts.MatchedBytes))
	if ts.FileListBytes > 0 {
		fmt.Fprintf(&b, "File list size: %s\n", commaNum(ts.FileListBytes))
	}
	if ts.FileListGenTime > 0 {
		fmt.Fprintf(&b, "File list generation time: %.3f seconds\n", ts.FileListGenTime.Seconds())
	}
	if ts.FileListXferTime > 0 {
		fmt.Fprintf(&b, "File list transfer time: %.3f seconds\n", ts.FileListXferTime.Seconds())
	}

	fmt.Fprintf(&b, "\nTotal bytes sent: %s\n", commaNum(ts.BytesSent))
	fmt.Fprintf(&b, "Total bytes received: %s\n", commaNum(ts.BytesReceived))

	// 对应 main.c summarize：bytes/sec 取 (sent+received)/耗时，
	// speedup = total size / (sent+received)。
	totalWire := ts.BytesSent + ts.BytesReceived
	rate := float64(totalWire) / max(ts.Duration.Seconds(), 1e-9)
	var speedup float64
	if totalWire > 0 {
		speedup = float64(ts.TotalFileSize) / float64(totalWire)
	}
	fmt.Fprintf(&b, "\nsent %s bytes  received %s bytes  %s bytes/sec\n",
		commaNum(ts.BytesSent), commaNum(ts.BytesReceived), commaNum(int64(rate)))
	fmt.Fprintf(&b, "total size is %s  speedup is %.2f\n",
		commaNum(ts.TotalFileSize), speedup)
	return b.String()
}

// fileBreakdown 生成 "reg: x, dir: y, link: z"（跳过零值项）。
func fileBreakdown(reg, dir, link int) string {
	var parts []string
	if reg > 0 {
		parts = append(parts, fmt.Sprintf("reg: %s", commaNum(int64(reg))))
	}
	if dir > 0 {
		parts = append(parts, fmt.Sprintf("dir: %s", commaNum(int64(dir))))
	}
	if link > 0 {
		parts = append(parts, fmt.Sprintf("link: %s", commaNum(int64(link))))
	}
	return strings.Join(parts, ", ")
}

// commaNum 逗号分组数字（对齐 rsync 默认数字输出：13,631,494）。
func commaNum(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}

// countingWriter / countingReader 统计线路字节量（对应
// "Total bytes sent/received"），对底层读写完全透明。
// Flush 转发给内层（sender/receiver 的 flush 断言已改为接口式，
// 保证包装后 bufio 缓冲仍能冲刷）。
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (c *countingWriter) Flush() error {
	if f, ok := c.w.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	return nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
