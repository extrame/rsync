package rsync

import "strings"

// LinkPolicy 汇总 sender 侧 link policy 家族的开关，语义对齐 C 端全局变量
// copy_links / copy_dirlinks / copy_unsafe_links（options.c）。
//
//   - CopyLinks       -L：所有符号链接 dereference 成目标（文件或目录）
//   - CopyDirLinks    -k：仅当目标是目录时 dereference
//   - CopyUnsafeLinks --copy-unsafe-links：仅当链接指向传输树外部时 dereference
//
// 优先级与 C 一致：-L 覆盖一切（link_stat 直接 x_stat）；-k 与 --copy-unsafe-links
// 只在未开启 -L 时生效。
type LinkPolicy struct {
	CopyLinks       bool
	CopyDirLinks    bool
	CopyUnsafeLinks bool
}

// Enabled 表示有任何需要改变“符号链接作为链接传输”语义的开关。
func (p LinkPolicy) Enabled() bool {
	return p.CopyLinks || p.CopyDirLinks || p.CopyUnsafeLinks
}

// unsafeSymlink 移植自 util1.c:unsafe_symlink。判断符号链接目标 dest
// 是否会让接收端走出传输树（指向绝对路径、或以 .. 越过传输根）。
//
// dest 是链接目标字符串；src 是链接自身相对传输根的路径（斜杠分隔）。
// 返回 true 表示“不安全”：--safe-links 会丢弃它，--copy-unsafe-links 会 deref 它。
//
// 规则（与 C 逐条对应）：
//  1. 空目标或绝对路径一律不安全。
//  2. 目标中间出现 /../ （即除开头连续的 ../ 之外的 .. 段）不安全——
//     因为前导子路径将来可能被替换成指向 . 的链接。
//  3. 目标以 /.. 结尾不安全。
//  4. 以 src 的目录深度为安全余量，逐段扫描 dest 的各级目录：每遇一个 ..
//     深度减一，减到负数即越界；普通目录段深度加一。链接自身 / 目标文件名
//     （即最后一段）不参与目录层级的计数。
func unsafeSymlink(dest, src string) bool {
	if dest == "" || dest[0] == '/' {
		return true
	}

	// 跳过开头连续的 ../（允许 ../../x 这类相对回退，深度检查会兜底）。
	d := dest
	for strings.HasPrefix(d, "../") {
		d = d[3:]
		for strings.HasPrefix(d, "/") {
			d = d[1:]
		}
	}
	// 中间出现 /../ 直接判定不安全。
	if strings.Contains(d, "/../") {
		return true
	}
	// 以 /.. 结尾不安全。
	if len(dest) > 3 && strings.HasSuffix(dest, "/..") {
		return true
	}

	// src 的安全余量 = 链接所在目录的深度；最后一段是链接自身，不计数。
	depth := 0
	srcSegs := strings.Split(src, "/")
	for i := 0; i < len(srcSegs)-1; i++ {
		switch srcSegs[i] {
		case "", ".":
			// 忽略
		case "..":
			depth = 0
		default:
			depth++
		}
	}
	// src 自身最后一段若是 ..，余量归零（C 的末尾特判）。
	if len(srcSegs) > 0 && srcSegs[len(srcSegs)-1] == ".." {
		depth = 0
	}

	// 逐段扫描 dest 的各级目录（不含最后一段文件/目标名）。
	destSegs := strings.Split(dest, "/")
	for i := 0; i < len(destSegs)-1; i++ {
		switch destSegs[i] {
		case "", ".":
			// 忽略
		case "..":
			depth--
			if depth < 0 {
				return true
			}
		default:
			depth++
		}
	}
	// 目标最后一段若是 ..，再退一层（C 的末尾特判）。
	if len(destSegs) > 0 && destSegs[len(destSegs)-1] == ".." {
		depth--
	}
	return depth < 0
}
