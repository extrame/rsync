package rsync

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"time"
)

// StopTime 对应 rsync 的 --stop-at / --stop-after（options.c:stop_at_utime）。
//
// 两个选项都归约为一个绝对截止时间（Unix 秒）：
//   - --stop-at=y-m-dTh:m  解析一个日历时间点；缺省字段用"今天/明天"补齐，
//     若结果不在未来则往后推（parse_time，options.c:1375）。
//   - --stop-after=MINS    当前时间 + MINS*60 秒（options.c:2231）。
//
// 到点在 IO 读循环检查（io.c:943），打印 "stopping at requested limit"
// 并以 RERR_TIMEOUT(30) 退出。gosync 侧对应 ErrStopLimit，由 main.go 映射
// 到退出码 30。
//
// 这是纯 client 侧选项：C 端 server_options 不转发 stop-at/stop-after，
// 截止时间检查在 client 进程的 perform_io 里进行。
type StopTime struct {
	deadline time.Time // 绝对截止时间（本地时区）
	set      bool
}

// Enabled 返回是否设置了任一个 stop 选项。
func (s StopTime) Enabled() bool { return s.set }

// Deadline 返回绝对截止时间。
func (s StopTime) Deadline() time.Time { return s.deadline }

// Reached 判断当前是否已到（或超过）截止时间。对齐 io.c:943 的
// `time(NULL) >= stop_at_utime`。
func (s StopTime) Reached() bool {
	return s.set && !time.Now().Before(s.deadline)
}

// NoStopTime 返回未设置的 StopTime。
func NoStopTime() StopTime { return StopTime{} }

// ErrStopLimit 是 --stop-at/--stop-after 到点的哨兵错误。对齐 C 端
// io.c:944 打印 "stopping at requested limit" 后 exit_cleanup(RERR_TIMEOUT=30)。
var ErrStopLimit = &stopLimitError{}

type stopLimitError struct{}

func (*stopLimitError) Error() string { return "stopping at requested limit" }

// IsStopLimit 判断错误链中是否含 ErrStopLimit。
func IsStopLimit(err error) bool {
	for err != nil {
		if err == ErrStopLimit {
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// BuildStopTime 从 CLI 的原始字符串构建 StopTime。两个选项互斥（C 端后
// 出现的覆盖前一个，因为都写同一个全局 stop_at_utime；这里按 CLI 语义
// 只允许一个，避免歧义）。
//
// at/after 均为空时返回未设置的 StopTime。
func BuildStopTime(at, after string) (StopTime, error) {
	if at != "" && after != "" {
		return StopTime{}, fmt.Errorf("--stop-at and --stop-after are mutually exclusive")
	}
	now := time.Now()
	if after != "" {
		dl, err := parseStopAfter(after, now)
		if err != nil {
			return StopTime{}, err
		}
		return StopTime{deadline: dl, set: true}, nil
	}
	if at != "" {
		dl, err := parseTime(at, now)
		if err != nil {
			return StopTime{}, fmt.Errorf("invalid --stop-at format: %s", at)
		}
		// --stop-at 要求严格在未来（options.c:2257）。
		if !dl.After(now) {
			return StopTime{}, fmt.Errorf("--stop-at time is not in the future: %s", at)
		}
		return StopTime{deadline: dl, set: true}, nil
	}
	return NoStopTime(), nil
}

// parseStopAfter 解析 --stop-after=MINS / --time-limit=MINS。
// 忠实移植 options.c:2231-2242：
//
//	val = strtol(arg, &end, 10)  必须全部数字、>0、<= LONG_MAX/60、
//	val*60 加到 time(NULL) 不能溢出 long。
//
// 拒绝任一条件时返回 "invalid --stop-after value: %s"。
func parseStopAfter(arg string, now time.Time) (time.Time, error) {
	bad := func() (time.Time, error) {
		return time.Time{}, fmt.Errorf("invalid --stop-after value: %s", arg)
	}
	if arg == "" {
		return bad()
	}
	val, err := strconv.ParseInt(arg, 10, 64)
	if err != nil {
		return bad()
	}
	if val <= 0 || val > math.MaxInt64/60 {
		return bad()
	}
	secs := val * 60
	nowSec := now.Unix()
	// 对齐 `LONG_MAX - (val*=60) < stop_at_utime`（options.c:2238）。
	if math.MaxInt64-secs < nowSec {
		return bad()
	}
	return time.Unix(nowSec+secs, 0), nil
}

// parseTime 解析 --stop-at 的日历时间参数，忠实移植 options.c:1375 的
// parse_time。支持的形态（分隔符 - / T t :）：
//
//	HH:MM[:SS]             今天该时刻（若已过则明天）
//	T HH:MM / :MM          同上（T/t 前缀、: 前缀表示纯时间）
//	[yy]yy-mm-dd[Thh:mm]   日期（两位年份相对今年对齐）
//	mm-dd[Thh:mm]          今年该月日
//
// 关键差异（70a6dff）：每个数字段累加前做 INT_MAX 溢出检查，超界直接
// 返回错误——这正是 --stop-at=20270101000000 等巨型值被拒的原因。
func parseTime(arg string, now time.Time) (time.Time, error) {
	if arg == "" {
		return time.Time{}, fmt.Errorf("empty time")
	}

	const intMax = int64(math.MaxInt32)

	// 解析后的各时间字段。-1 表示缺省。
	year, mon, mday := -1, -1, -1
	hour, min := -1, -1

	bs := []byte(arg)
	i := 0
	inDate := 1
	if i < len(bs) && (bs[i] == 'T' || bs[i] == 't' || bs[i] == ':') {
		if bs[i] == ':' {
			inDate = 0
		} else {
			inDate = -1
		}
		i++
	}

	fail := func() (time.Time, error) { return time.Time{}, fmt.Errorf("bad time") }

	for {
		if i >= len(bs) || !isASCIIDigit(bs[i]) {
			return fail()
		}
		n := int64(0)
		for i < len(bs) && isASCIIDigit(bs[i]) {
			digit := int64(bs[i] - '0')
			// 70a6dff: n = n*10 + digit 之前检查 int 溢出。
			if n > (intMax-digit)/10 {
				return fail()
			}
			n = n*10 + digit
			i++
		}
		if i < len(bs) && bs[i] == ':' {
			inDate = 0
		}
		if inDate > 0 {
			if year != -1 {
				return fail()
			}
			year, mon, mday = mon, mday, int(n)
			if i >= len(bs) {
				break
			}
			if bs[i] == 'T' || bs[i] == 't' {
				if i+1 >= len(bs) {
					break
				}
				inDate = -1
			} else if bs[i] != '-' && bs[i] != '/' {
				return fail()
			}
			i++
			continue
		}
		// 时间字段。
		if hour != -1 {
			return fail()
		}
		hour, min = min, int(n)
		if i >= len(bs) {
			if inDate < 0 {
				return fail()
			}
			break
		}
		if bs[i] != ':' {
			return fail()
		}
		inDate = 0
		i++
	}

	// 用"今天"补齐缺省字段（对齐 localtime_r）。
	todayY, todayM, todayD := now.Date()
	todayHour, _, _ := now.Clock()

	inDate = 0
	// C 代码在 tm_year（距 1900）空间处理年份：缺省取今天、两位年份
	// 相对今天对齐（while < today 加 100）、四位年份减 1900。
	tmYear := year
	if tmYear < 0 {
		tmYear = todayY - 1900
		inDate = 1
	} else if tmYear < 100 {
		for tmYear < todayY-1900 {
			tmYear += 100
		}
	} else {
		tmYear -= 1900
	}
	year = tmYear + 1900 // 换回公历年

	month := time.Month(mon)
	if mon < 0 {
		month = todayM
		inDate = 2
	} else {
		// C 端 mon-- 是因为 tm_mon 从 0 起；我们上面直接存的是原始月份
		// （从 1 起），所以这里不减。
	}
	if mday < 0 {
		mday = todayD
		inDate = 3
	}

	// nSeconds：只有"日期 + 分钟"形态（缺省小时）时需要用当前小时并把
	// 结果往后推到整点，对齐 options.c:1456-1461 的 n=60*60。
	nSeconds := 0
	if min < 0 {
		hour, min = 0, 0
	} else if hour < 0 {
		if inDate != 3 {
			return fail()
		}
		inDate = 0
		hour = todayHour
		nSeconds = 60 * 60
	}

	if hour > 23 || min > 59 || month < 1 || month > 12 || mday < 1 || mday > 31 {
		return fail()
	}

	loc := now.Location()
	mkTime := func(y int, m time.Month, d, h, mi int) time.Time {
		return time.Date(y, m, d, h, mi, 0, 0, loc)
	}

	val := mkTime(year, month, mday, hour, min)
	nowSec := now.Unix()
	oldMday := mday

	for inDate != 0 && (val.Unix() <= nowSec || mday < oldMday) {
		switch inDate {
		case 3:
			// 只给了时间（缺省日期）：往后推一天。
			oldMday = mday + 1
			mday++
			val = mkTime(year, month, mday, hour, min)
		case 2:
			// 缺省日：月滚动。
			if mday < oldMday {
				mday = oldMday
			} else {
				month++
				if month > 12 {
					month = 1
					year++
				}
			}
			val = mkTime(year, month, mday, hour, min)
		case 1:
			// 缺省年份：年滚动（处理 2 月 29 被 mktime 归一化的情况）。
			if mday < oldMday {
				if month != 2 || oldMday != 29 {
					return fail()
				}
				month = 2
				mday = 29
			}
			year++
			val = mkTime(year, month, mday, hour, min)
		}
	}

	if nSeconds != 0 {
		for val.Unix() <= nowSec {
			val = val.Add(time.Duration(nSeconds) * time.Second)
		}
	}
	return val, nil
}

func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

// stopDeadlineReader 包装协议流 reader，在每次 Read 前检查 --stop-at/
// --stop-after 截止时间。对齐 C 端 io.c:943 在 perform_io 读循环的
// `if (stop_at_utime && time(NULL) >= stop_at_utime)` 检查。
//
// 到点时返回 ErrStopLimit（而非底层数据），使错误沿调用链传到 main.go
// 映射为 RERR_TIMEOUT(30)。未设置截止时间时透明透传。
type stopDeadlineReader struct {
	r    io.Reader
	stop StopTime
}

func newStopDeadlineReader(r io.Reader, stop StopTime) io.Reader {
	if !stop.Enabled() {
		return r
	}
	return &stopDeadlineReader{r: r, stop: stop}
}

func (d *stopDeadlineReader) Read(p []byte) (int, error) {
	if d.stop.Reached() {
		return 0, ErrStopLimit
	}
	return d.r.Read(p)
}
