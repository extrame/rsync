package rsync

import (
	"sort"
	"strings"
)

// 本文件实现 rsync 的文件列表排序与去重，与 flist.c 严格对齐。
//
// 关键协议事实（这是 pull 修复的核心依据）：
//
//	sender 端 send_file_list 按遍历顺序（readdir 顺序）把条目写到 wire，
//	发送完成后才调用 flist_sort_and_clean(flist, 0)（flist.c:2544）。
//	收端 recv_file_list 读完整个列表后同样调用 flist_sort_and_clean（flist.c:2771）。
//	因此 wire 顺序 ≠ NDX 索引顺序！双方各自对本地数组排序，
//	NDX 索引引用的是"排序后"的数组位置（依赖 f_name_cmp 的确定性）。
//
//	f_name_cmp 语义（protocol >= 29, t_path = t_PATH）：
//	  - 目录的排序类型是 t_PATH，文件是 t_ITEM；
//	  - 类型不同时 t_PATH > t_ITEM（目录排在同名前缀的文件之后）；
//	  - 顶层 "." 目录特殊处理为 t_ITEM + 空串（永远排第一）；
//	  - 目录比较时 basename 之后补 '/'（s_TRAILING 状态）。

const (
	fncItem = 0 // t_ITEM
	fncPath = 1 // t_PATH
)

const (
	fncStateBase = iota
	fncStateDir
	fncStateSlash
	fncStateTrailing
)

// fncSide 对应 f_name_cmp 中一侧的状态机（c1/c2 指针 + state + type）。
type fncSide struct {
	c     []byte // 当前比较的字符串（可能被重置为 "/"、basename 等）
	i     int    // 当前下标（相当于 C 里的 c1++ 推进）
	state int
	typ   int
	isDir bool
}

func fncCh(s *fncSide) int {
	if s.i >= len(s.c) {
		return 0 // C 字符串末尾的 '\0'
	}
	return int(s.c[s.i])
}

// fncNewSide 构造初始状态，对应 f_name_cmp 开头的 dirname/basename 初始化。
// dirname 为空表示顶层条目（c1 == c2 == NULL 的分支）。
func fncNewSide(dirname, basename string, isDir bool) *fncSide {
	s := &fncSide{isDir: isDir}
	if dirname == "" {
		if isDir {
			s.typ = fncPath
		} else {
			s.typ = fncItem
		}
		s.c = []byte(basename)
		if s.typ == fncPath && len(s.c) == 1 && s.c[0] == '.' {
			// "." 目录 → t_ITEM + 空串（s_TRAILING）
			s.typ = fncItem
			s.state = fncStateTrailing
			s.c = nil
		} else {
			s.state = fncStateBase
		}
	} else {
		s.typ = fncPath
		s.state = fncStateDir
		s.c = []byte(dirname)
	}
	return s
}

// fncTransition 对应 switch(state) 中的字符串切换逻辑。
// trailingReturn 表示 s_TRAILING 分支里 c2 特有的 found_prefix + return 0 语义。
func fncTransition(s *fncSide, basename string, other *fncSide, isC2 bool) (done bool, result int) {
	switch s.state {
	case fncStateDir:
		s.state = fncStateSlash
		s.c = []byte("/")
		s.i = 0
	case fncStateSlash:
		if s.isDir {
			s.typ = fncPath
		} else {
			s.typ = fncItem
		}
		s.c = []byte(basename)
		s.i = 0
		if s.typ == fncPath && len(s.c) == 1 && s.c[0] == '.' {
			s.typ = fncItem
			s.state = fncStateTrailing
			s.c = nil
		} else {
			s.state = fncStateBase
		}
	case fncStateBase:
		s.state = fncStateTrailing
		if s.typ == fncPath {
			// 目录 basename 耗尽后补一个 '/'（s_TRAILING + t_PATH）
			s.c = []byte("/")
			s.i = 0
			break
		}
		// FALL THROUGH 到 s_TRAILING
		s.typ = fncItem
	case fncStateTrailing:
		if isC2 {
			// C 代码（仅 c2 侧）：
			//   case s_TRAILING:
			//       found_prefix = 1;
			//       if (!*c1) return 0;
			//       type2 = t_ITEM;
			if fncCh(other) == 0 {
				return true, 0
			}
		}
		s.typ = fncItem
	}
	return false, 0
}

// rsyncNameCmp 完整移植 flist.c:f_name_cmp（protocol >= 29 语义）。
// 传入 dirname/basename/isDir（对于顶层条目 dirname 传空串）。
func rsyncNameCmp(dir1, base1 string, isDir1 bool, dir2, base2 string, isDir2 bool) int {
	b1 := fncNewSide(dir1, base1, isDir1)
	b2 := fncNewSide(dir2, base2, isDir2)

	if b1.typ != b2.typ {
		if b1.typ == fncPath {
			return 1
		}
		return -1
	}

	for {
		if fncCh(b1) == 0 {
			done, res := fncTransition(b1, base1, b2, false)
			if done {
				return res
			}
			// if (*c2 && type1 != type2) return type1 == t_PATH ? 1 : -1;
			if fncCh(b2) != 0 && b1.typ != b2.typ {
				if b1.typ == fncPath {
					return 1
				}
				return -1
			}
		}
		if fncCh(b2) == 0 {
			done, res := fncTransition(b2, base2, b1, true)
			if done {
				return res
			}
			// 注意：c2 侧的类型检查不判断 *c1（C 源码如此）
			if b1.typ != b2.typ {
				if b1.typ == fncPath {
					return 1
				}
				return -1
			}
		}
		dif := fncCh(b1) - fncCh(b2)
		b1.i++
		b2.i++
		if dif != 0 {
			return dif
		}
	}
}

// splitNamePath 把完整路径拆成 (dirname, basename)。
// 顶层条目（无 '/'）返回 ("", name)。
func splitNamePath(name string) (string, string) {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[:i], name[i+1:]
	}
	return "", name
}

// entryNameCmp 用 rsync 语义比较两个 FileEntry。
func entryNameCmp(a, b *FileEntry) int {
	d1, b1 := splitNamePath(a.Name)
	d2, b2 := splitNamePath(b.Name)
	return rsyncNameCmp(d1, b1, a.IsDir, d2, b2, b.IsDir)
}

// fileToSendNameCmp 用 rsync 语义比较两个 FileToSend。
func fileToSendNameCmp(a, b *FileToSend) int {
	d1, b1 := splitNamePath(a.Name)
	d2, b2 := splitNamePath(b.Name)
	aDir := (a.Mode & 0170000) == 0040000
	bDir := (b.Mode & 0170000) == 0040000
	return rsyncNameCmp(d1, b1, aDir, d2, b2, bDir)
}

// SortAndClean 对 FileList 排序并去重，对应收端 recv_file_list 末尾的
// flist_sort_and_clean(flist, relative_paths)（strip_root=0：不做 --relative 处理）。
//
// 去重规则（receiver 侧，!am_sender → clear_file，槽位保留、仅标记失活）：
//   - 完全同名的两条目：优先保留目录（它可能带内容），否则保留先出现的；
//   - 目录与更早出现的同名普通文件：保留目录，失活普通文件（对应
//     flist_find(mode=S_IFREG) 的查找分支）。
//
// 槽位保留是刻意的：NDX 索引按排序后数组位置对齐，去重不能移动元素。
func (fl *FileList) SortAndClean() {
	n := len(fl.Entries)
	if n == 0 {
		return
	}

	sort.SliceStable(fl.Entries, func(i, j int) bool {
		return entryNameCmp(&fl.Entries[i], &fl.Entries[j]) < 0
	})

	// 去重（对应 flist_sort_and_clean 的主循环）
	prevIdx := -1
	for i := 0; i < n; i++ {
		f := &fl.Entries[i]
		if !f.Active {
			continue
		}
		if prevIdx >= 0 {
			prev := &fl.Entries[prevIdx]
			if entryNameCmp(f, prev) == 0 {
				// 同名重复：目录优先保留
				var keep, drop int
				if f.IsDir && !prev.IsDir {
					keep, drop = i, prevIdx
				} else {
					keep, drop = prevIdx, i
				}
				fl.Entries[drop].Active = false
				if keep == i {
					prevIdx = i
				}
				continue
			}
			if f.IsDir {
				// 目录与更早的同名普通文件重复（flist_find mode=S_IFREG 分支）
				for j := 0; j < i; j++ {
					o := &fl.Entries[j]
					if !o.Active || o.IsDir {
						continue
					}
					if entryNameCmp(f, o) == 0 {
						fl.Entries[j].Active = false // 保留目录，丢普通文件
						break
					}
				}
			}
		}
		prevIdx = i
	}
}

// SortFileToSendList 对 push 方向的文件列表按 rsync 排序语义排序。
// 必须在 SendFileList 之前调用：server 收到后会自行排序，
// 其 generator 回传的 NDX 引用的是排序后的位置。
func SortFileToSendList(files []FileToSend) {
	sort.SliceStable(files, func(i, j int) bool {
		return fileToSendNameCmp(&files[i], &files[j]) < 0
	})
}
