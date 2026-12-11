package rsync

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// DestBasisKind 是基准目录的命中动作，对齐 rsync 的 BDIR_LINK / BDIR_COPY /
// BDIR_COMPARE（generator.c）。
type DestBasisKind int

const (
	// DestBasisLink：--link-dest，命中时在目标处创建指向基准文件的硬链接。
	DestBasisLink DestBasisKind = iota
	// DestBasisCopy：--copy-dest，命中时把基准文件复制到目标。
	DestBasisCopy
	// DestBasisCompare：--compare-dest，命中时既不传输也不创建（目标保持空缺）。
	DestBasisCompare
)

// DestBasisEntry 是一个基准目录及其命中动作。
type DestBasisEntry struct {
	Kind DestBasisKind
	Dir  string
}

// DestBasis 是一组按顺序尝试的基准目录。rsync 允许重复指定
// --link-dest，按出现顺序取第一个命中项。
type DestBasis struct {
	Entries []DestBasisEntry
	// ModifyWindow --modify-window：命中时的 mtime 容差（秒），0 为精确。
	ModifyWindow int64
}

// Empty 表示没有配置任何基准目录。
func (d DestBasis) Empty() bool { return len(d.Entries) == 0 }

// resolveDir 把基准目录解析为绝对路径：相对路径以目标根目录为基准
// （--link-dest 的相对路径语义即相对于目标目录）。
func (e DestBasisEntry) resolveDir(destRoot string) string {
	if filepath.IsAbs(e.Dir) {
		return e.Dir
	}
	return filepath.Join(destRoot, e.Dir)
}

// basisMatches 判断基准文件是否与源条目一致。默认走 rsync 的 quick check：
// 普通文件、大小相同、mtime 相同（秒级）。srcPath 非空且 checksum 为真时
// 改为内容比较（仅本地源可用）。
func basisMatches(basisPath string, size, mtime int64, srcPath string, checksum bool, modifyWindow int64) bool {
	fi, err := os.Lstat(basisPath)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if fi.Size() != size {
		return false
	}
	if checksum && srcPath != "" {
		return filesEqual(srcPath, basisPath)
	}
	return sameTime(fi.ModTime().Unix(), mtime, modifyWindow)
}

// filesEqual 逐字节比较两个文件。
func filesEqual(a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()

	bufA := make([]byte, 64*1024)
	bufB := make([]byte, 64*1024)
	for {
		na, ea := io.ReadFull(fa, bufA)
		nb, eb := io.ReadFull(fb, bufB)
		if na != nb || string(bufA[:na]) != string(bufB[:nb]) {
			return false
		}
		doneA := ea == io.EOF || ea == io.ErrUnexpectedEOF
		doneB := eb == io.EOF || eb == io.ErrUnexpectedEOF
		if doneA || doneB {
			return doneA && doneB
		}
		if ea != nil || eb != nil {
			return false
		}
	}
}

// copyFileContents 把 src 的内容复制到 dst（不保留元数据，由调用方补）。
func copyFileContents(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// TryBasis 依次在基准目录中查找与源条目一致的文件，命中时按动作落盘：
//
//	link    -> dst 处硬链接到基准文件
//	copy    -> 把基准文件复制到 dst 并回填 mtime
//	compare -> 不创建，直接视为“无需传输”
//
// 返回 handled=true 表示调用方不应再传输该文件。srcPath 非空且 checksum
// 为真时用内容比较（仅本地源可用；远端 flist 只有 size/mtime）。
func (d DestBasis) TryBasis(destRoot, rel, dst string, size, mtime int64, srcPath string, checksum bool) (handled bool, err error) {
	for _, e := range d.Entries {
		dir := e.resolveDir(destRoot)
		basisPath := filepath.Join(dir, filepath.FromSlash(rel))
		if !basisMatches(basisPath, size, mtime, srcPath, checksum, d.ModifyWindow) {
			continue
		}
		switch e.Kind {
		case DestBasisCompare:
			// 只比较不落地：目标保持空缺（rsync 的稀疏备份语义）。
			return true, nil
		case DestBasisLink:
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return false, err
			}
			if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				return false, err
			}
			if err := os.Link(basisPath, dst); err != nil {
				return false, fmt.Errorf("link-dest %s -> %s: %w", basisPath, dst, err)
			}
			return true, nil
		case DestBasisCopy:
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return false, err
			}
			if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				return false, err
			}
			if err := copyFileContents(basisPath, dst); err != nil {
				return false, fmt.Errorf("copy-dest %s -> %s: %w", basisPath, dst, err)
			}
			// 复用源条目的 mtime，使目标与源 quick-check 一致。
			_ = os.Chtimes(dst, time.Unix(mtime, 0), time.Unix(mtime, 0))
			return true, nil
		}
	}
	return false, nil
}
