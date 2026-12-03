package rsync

import (
	"os"

	"github.com/extrame/rsync/lib/syscompat"
)

// unixModeToOSFileMode 把 rsync file list 里的 Unix mode_t 权限位转换成 Go 的
// os.FileMode。低 9 位权限直接映射，setuid/setgid/sticky 特殊位映射到
// os.ModeSetuid/ModeSetgid/ModeSticky。文件类型位（S_IFREG/S_IFDIR 等）不参与
// chmod，这里一并忽略。
//
// 对齐 rsync 的 CHMOD_BITS（07777）：只应用权限位 + 三个特殊位，不动文件类型。
func unixModeToOSFileMode(mode uint32) os.FileMode {
	fm := os.FileMode(mode & 0777)
	if mode&04000 != 0 { // S_ISUID
		fm |= os.ModeSetuid
	}
	if mode&02000 != 0 { // S_ISGID
		fm |= os.ModeSetgid
	}
	if mode&01000 != 0 { // S_ISVTX
		fm |= os.ModeSticky
	}
	return fm
}

// applyFileMetadata 把 file list 条目的 mode/uid/gid 落到本地 path。
//
// 调用顺序对齐 rsync.c:set_file_attrs：先 chown（chown 会清掉 setuid/setgid），
// 再 chmod 恢复完整权限位。符号链接跳过 chmod（chmod 会跟随链接改到目标），
// 但用 lchown 改链接自身的属主/属组是安全的。
//
// -o/-g 的 chown 需要 root；失败只记 debug 日志、不使传输失败（非 root 下降级
// 继续，与 rsync 行为一致：非 root 只 warn 不 abort）。
func (r *Receiver) applyFileMetadata(path string, mode uint32, uid, gid uint32, isSymlink bool) {
	if r.preserveUID || r.preserveGID {
		u, g := -1, -1 // -1 = 该项不变（对齐 chown(2) 语义）
		if r.preserveUID {
			u = int(uid)
		}
		if r.preserveGID {
			g = int(gid)
		}
		if err := syscompat.ChownPath(path, u, g, isSymlink); err != nil {
			debugf("[META] chown %s uid=%d gid=%d failed (root required?): %v\n", path, u, g, err)
		} else {
			debugf("[META] chown %s uid=%d gid=%d OK\n", path, u, g)
		}
	}
	if r.preservePerms && !isSymlink {
		fm := unixModeToOSFileMode(mode)
		if err := syscompat.ChmodPath(path, fm); err != nil {
			debugf("[META] chmod %s mode=%04o failed: %v\n", path, mode&07777, err)
		} else {
			debugf("[META] chmod %s mode=%04o OK\n", path, mode&07777)
		}
	}
}
