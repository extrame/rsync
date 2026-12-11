package rsync

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// SizeFilter 对应 rsync 的 --max-size / --min-size（generator.c:1707/1715）。
// 未设置（-1）表示该方向不过滤。比较语义与 C 一致：
//
//	max: size > Max 的文件被跳过（即允许 size <= Max）
//	min: size < Min 的文件被跳过（即允许 size >= Min）
//
// 边界值本身是允许的。
type SizeFilter struct {
	Max int64 // --max-size，-1 表示未设置
	Min int64 // --min-size，-1 表示未设置
}

func (f SizeFilter) Enabled() bool { return f.Max >= 0 || f.Min >= 0 }

// NoSizeFilter 返回"未设置"的 SizeFilter（Max/Min 均为 -1）。
//
// 注意：SizeFilter 的**零值**是 {Max:0, Min:0}，语义是"只允许零长度文件"，
// 并不等于"未设置"。因此任何构造点都必须用本函数显式初始化，
// 否则未传 --max-size/--min-size 时会把所有非空文件过滤掉。
func NoSizeFilter() SizeFilter { return SizeFilter{Max: -1, Min: -1} }

// Allows 判断一个文件大小是否通过 max/min 过滤。
func (f SizeFilter) Allows(size int64) bool {
	if f.Max >= 0 && size > f.Max {
		return false
	}
	if f.Min >= 0 && size < f.Min {
		return false
	}
	return true
}

// parseSizeArg 解析 rsync 的大小参数，对齐 C options.c:parse_size_arg：
//
//	数字[.小数] 单位 [后缀]
//	单位: b/B=1, k/K=1024, m/M, g/G, t/T, p/P（大小写不敏感）
//	紧跟单位的 b/B 表示 1000 进制（KB/MB），ib 表示 1024 进制（KiB）；
//	无额外后缀时按 1024 进制。
//	末尾可跟 +1/-1 做一字节微调（如 1K-1 = 1023）。
//
// 默认单位 defSuffix 传 'b'（max/min-size 的 C 调用就是 'b'）。
func parseSizeArg(arg string, defSuffix byte) (int64, error) {
	if arg == "" {
		return 0, fmt.Errorf("empty size")
	}
	s := strings.TrimSpace(arg)
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}

	// 拆数字部分（允许一个小数点）。
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i == 0 || (i == 1 && s[0] == '.') {
		return 0, fmt.Errorf("invalid size %q", arg)
	}
	numPart := s[:i]
	rest := s[i:]

	// 单位：若下一个字符是单位字母则消费它，否则用默认单位。
	unit := defSuffix
	if len(rest) > 0 && rest[0] != '+' && rest[0] != '-' {
		unit = rest[0]
		rest = rest[1:]
	}
	var reps int
	switch {
	case unit == 'b' || unit == 'B':
		reps = 0
	case unit == 'k' || unit == 'K':
		reps = 1
	case unit == 'm' || unit == 'M':
		reps = 2
	case unit == 'g' || unit == 'G':
		reps = 3
	case unit == 't' || unit == 'T':
		reps = 4
	case unit == 'p' || unit == 'P':
		reps = 5
	default:
		return 0, fmt.Errorf("invalid size suffix %q in %q", unit, arg)
	}

	// 进位数：b/B->1000；空或 +/-->1024；ib->1024。
	mult := int64(1024)
	if len(rest) > 0 && (rest[0] == 'b' || rest[0] == 'B') {
		mult = 1000
		rest = rest[1:]
	} else if len(rest) >= 2 && (rest[0] == 'i' || rest[0] == 'I') && (rest[1] == 'b' || rest[1] == 'B') {
		mult = 1024
		rest = rest[2:]
	}

	num, err := strconv.ParseFloat(numPart, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %w", arg, err)
	}
	factor := float64(1)
	for j := 0; j < reps; j++ {
		factor *= float64(mult)
	}
	size := num * factor

	// 末尾 +1/-1 微调（rsync 的 "1K-1"）。
	if len(rest) >= 2 && (rest[0] == '+' || rest[0] == '-') && rest[1] == '1' {
		if rest[0] == '+' {
			size++
		} else {
			size--
		}
		rest = rest[2:]
	}
	if rest != "" {
		return 0, fmt.Errorf("invalid size %q: trailing %q", arg, rest)
	}
	if size < 0 || size > math.MaxInt64 {
		return 0, fmt.Errorf("size %q out of range", arg)
	}
	return int64(size), nil
}

// BuildSizeFilter 从 CLI 的 --max-size / --min-size 字符串构建 SizeFilter。
// 空字符串表示未设置；解析失败返回错误（对齐 C 端对非法参数的拒绝）。
func BuildSizeFilter(maxSize, minSize string) (SizeFilter, error) {
	f := NoSizeFilter()
	if maxSize != "" {
		v, err := parseSizeArg(maxSize, 'b')
		if err != nil {
			return f, fmt.Errorf("--max-size: %w", err)
		}
		f.Max = v
	}
	if minSize != "" {
		v, err := parseSizeArg(minSize, 'b')
		if err != nil {
			return f, fmt.Errorf("--min-size: %w", err)
		}
		f.Min = v
	}
	return f, nil
}

// sizeFilterArgs 生成转发给远端 generator 的 server option（SSH/daemon push）。
func (f SizeFilter) sizeFilterArgs() string {
	s := ""
	if f.Max >= 0 {
		s += fmt.Sprintf(" --max-size=%d", f.Max)
	}
	if f.Min >= 0 {
		s += fmt.Sprintf(" --min-size=%d", f.Min)
	}
	return s
}

// isRegularFileMode 判断 unix mode 是否为普通文件（S_IFREG）。
func isRegularFileMode(mode uint32) bool {
	return mode&0170000 == 0100000
}

// filterFilesBySize 从收集到的 FileToSend 列表中剔除大小不符的普通文件。
// 目录、符号链接、设备/特殊文件不受 max/min-size 影响（对齐 C generator：
// 过滤针对被认为有长度的普通文件；这里保守地只对普通文件生效）。
func filterFilesBySize(files []FileToSend, f SizeFilter) []FileToSend {
	if !f.Enabled() {
		return files
	}
	out := files[:0]
	for _, file := range files {
		if isRegularFileMode(file.Mode) && !f.Allows(file.Size) {
			continue
		}
		out = append(out, file)
	}
	return out
}
