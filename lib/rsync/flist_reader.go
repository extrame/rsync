package rsync

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"github.com/extrame/rsync/lib/syscompat"
)

// FileEntry 表示 rsync file list 中的一个条目
type FileEntry struct {
	Index       int    // 文件在 file list 中的索引
	Name        string // 完整文件名
	DirName     string // 目录部分
	Basename    string // 基本名
	Size        int64  // 文件大小
	ModTime     int64  // 修改时间
	ModTimeNsec int32  // 修改时间纳秒部分
	Mode        uint32 // 文件模式
	UID         uint32 // 用户 ID
	GID         uint32 // 组 ID
	UserName    string // 用户名（如果 XMIT_USER_NAME_FOLLOWS）
	GroupName   string // 组名（如果 XMIT_GROUP_NAME_FOLLOWS）
	RdevMajor   uint32 // 设备号主号
	RdevMinor   uint32 // 设备号次号
	LinkName    string // 符号链接目标
	Depth       int    // 目录深度
	Flags       uint16 // xflags
	IsDir       bool   // 是否是目录
	IsSymlink   bool   // 是否是符号链接
	IsDevice    bool   // 是否是设备文件
	IsSpecial   bool   // 是否是特殊文件
	HlinkIndex  int    // 硬链接组首的 wire 序索引（-1 表示无硬链接）
	// HlinkFirst 标记组首条目（XMIT_HLINK_FIRST）；其 HlinkIndex 是自身
	// 的 wire 序索引（对应 C 端 F_HL_GNUM=own，收端按 gnum 值分组）。
	HlinkFirst bool
	// HlinkLeaderName 是组首条目的名字（pull 落盘 os.Link 的目标源）。
	// 在排序后依然有效（名字跨排序稳定），弥补 wire 序索引与排序槽位的错位。
	HlinkLeaderName string
	Active          bool // 排序去重后是否仍激活（对应 F_IS_ACTIVE；去重保留槽位）
	// Xattrs 是 -X 模式的扩展属性列表（wire ndx=0 时逐条读取）。
	// 引用条目（ndx>0）由 FileListReader 的缓存还原，同样填到这里。
	Xattrs []syscompat.XAttr
	// AccessACL / DefaultACL 是 -A 模式的 ACL（nil 表示不涉及）。
	AccessACL  *syscompat.ACL
	DefaultACL *syscompat.ACL
}

// FileList 表示 rsync 的文件列表
type FileList struct {
	Entries  []FileEntry
	IOError  int32
	RawBytes []byte // 原始字节记录
}

// FileListReader 读取 file list，保持跨 entry 的状态（如 lastname, 上一个 mode/uid/gid 等）
// 参考 flist.c:recv_file_list + recv_file_entry
type FileListReader struct {
	mplex       *MultiplexedReader
	compatFlags int32
	lastname    string
	// 跨 entry 的 static 变量
	prevMode      uint32
	prevUID       uint32
	prevGID       uint32
	prevModTime   int64
	prevRdevMajor uint32
	// preserve 标志 — 默认按 protocol 30 标准设置
	preserveUID    bool
	preserveGID    bool
	preserveLinks  bool
	preserveDevs   bool
	preserveSpecs  bool
	preserveAtime  bool     // atime 不是默认启用的
	preserveXattrs bool     // -X：扩展属性（entry 尾部字段）
	preserveAcls   bool     // -A：ACL（entry 尾部字段）
	aclCacheState  aclCache // ACL 去重缓存
	// xattrSumLen 是缩写 xattr 值（>32 字节）的摘要字节数（固定 MD5=16）。
	xattrSumLen int
	// xattrCache 保存 ndx=0 的字面列表，供 ndx>0 的引用条目还原。
	xattrCache [][]syscompat.XAttr
	// skippedLongXattrs 统计因「二次请求未实现」而被跳过的超长值条数，
	// 由 ReadFileList 结束时统一告警（避免静默丢属性）。
	skippedLongXattrs int
	// -H 硬链接保留：必须与远端 sender 的 'H' 选项一致，否则
	// XMIT_HLINKED 条目解析错位（缺失会死锁，多余会误读）
	preserveHardLinks bool
	incRecurse        bool
	numericIDs        bool
}

// NewFileListReader 创建一个 FileListReader
func NewFileListReader(mplex *MultiplexedReader, compatFlags int32) *FileListReader {
	return &FileListReader{
		mplex:       mplex,
		compatFlags: compatFlags,
		// preserve 标志 — 需要与 sender 端的选项一致
		// rsync 默认（不带 -a/-D）不 preserve devices/specials
		// 但 preserve uid/gid 在 -o/-g 时启用
		preserveUID:   false,
		preserveGID:   false,
		preserveLinks: false,
		preserveDevs:  false,
		preserveSpecs: false,
		xattrSumLen:   16, // 默认 MD5；Receiver 会按协商 checksum 覆盖
		incRecurse:    compatFlags&CF_INC_RECURSE != 0,
		numericIDs:    false,
	}
}

// SetPreserveFlags 设置 preserve 选项
func (r *FileListReader) SetPreserveFlags(uid, gid, links, devs, specs bool) {
	r.preserveUID = uid
	r.preserveGID = gid
	r.preserveLinks = links
	r.preserveDevs = devs
	r.preserveSpecs = specs
}

// SetPreserveHardLinks 设置 -H（必须与远端 sender 的 'H' 选项一致）。
func (r *FileListReader) SetPreserveHardLinks(v bool) { r.preserveHardLinks = v }

// SetPreserveAcls 设置 -A（须与远端 sender 的 'A' 选项一致）。
func (r *FileListReader) SetPreserveAcls(v bool) { r.preserveAcls = v }

// SetPreserveXattrs 设置 -X 及缩写值的摘要长度（须与远端 sender 的协商算法一致）。
func (r *FileListReader) SetPreserveXattrs(v bool, sumLen int) {
	r.preserveXattrs = v
	if sumLen > 0 {
		r.xattrSumLen = sumLen
	}
}

// ReadFileList 从 MultiplexedReader 读取完整的 file list
// 参考 flist.c:recv_file_list (line 2600)
// 注意：调用者应该先调用 mplex.EnableRawLog() 来记录原始字节
func ReadFileList(mplex *MultiplexedReader, compatFlags int32) (*FileList, error) {
	reader := NewFileListReader(mplex, compatFlags)
	return reader.ReadFileList()
}

// ReadFileList 读取完整的 file list
func (r *FileListReader) ReadFileList() (*FileList, error) {
	flist := &FileList{
		Entries: make([]FileEntry, 0),
	}
	r.aclCacheState.reset()

	xferFlagsAsVarint := r.compatFlags&CF_VARINT_FLIST_FLAGS != 0

	for {
		var xflags uint16
		var done bool

		if xferFlagsAsVarint {
			// flags 用 varint 读取
			flagsInt, err := r.mplex.ReadVarint()
			if err != nil {
				return flist, fmt.Errorf("reading varint flags: %w", err)
			}
			if flagsInt == 0 {
				// 后面跟 IO_ERROR (varint)
				ioErr, err := r.mplex.ReadVarint()
				if err != nil {
					return flist, fmt.Errorf("reading io_error: %w", err)
				}
				flist.IOError = ioErr
				done = true
			} else {
				xflags = uint16(flagsInt)
			}
		} else {
			// flags 用 read_byte 读取
			flagsByte, err := r.mplex.ReadByte()
			if err != nil {
				return flist, fmt.Errorf("reading flags byte: %w", err)
			}
			if flagsByte == 0 {
				done = true
			} else {
				xflags = uint16(flagsByte)
				// 检查 extended flags
				if flagsByte&XMIT_EXTENDED_FLAGS != 0 {
					hiByte, err := r.mplex.ReadByte()
					if err != nil {
						return flist, fmt.Errorf("reading extended flags: %w", err)
					}
					xflags |= uint16(hiByte) << 8
				}
				// 检查 IO_ERROR_ENDLIST
				if xflags == XMIT_EXTENDED_FLAGS|XMIT_IO_ERROR_ENDLIST {
					ioErr, err := r.mplex.ReadVarint()
					if err != nil {
						return flist, fmt.Errorf("reading io_error: %w", err)
					}
					flist.IOError = ioErr
					done = true
				}
			}
		}

		if done {
			break
		}

		// wireIdx = 当前条目的 wire 序索引（含 "." 条目）；wireEntries
		// 是已按 wire 顺序读到的条目（排序前），供缩写硬链接条目复制组首属性。
		entry, err := r.readOneFileEntry(xflags, len(flist.Entries), flist.Entries)
		if err != nil {
			return flist, err
		}
		flist.Entries = append(flist.Entries, *entry)
	}

	// 关键：对应 recv_file_list 末尾的 flist_sort_and_clean(flist, relative_paths)。
	// sender 在 wire 上按遍历顺序发送，收端必须排序后才能让 NDX 索引与
	// sender 端排序后的数组对齐（wire 顺序 ≠ 索引顺序）。
	flist.SortAndClean()

	if r.skippedLongXattrs > 0 {
		fmt.Fprintf(os.Stderr,
			"rsync warning: %d extended attribute value(s) larger than 32 bytes were skipped "+
				"(abbreviated-value request round-trip is not implemented)\n", r.skippedLongXattrs)
		r.skippedLongXattrs = 0
	}

	flist.RawBytes = r.mplex.GetRawLog()
	return flist, nil
}

// readOneFileEntry 读取一个 file list entry
// 参考 flist.c:recv_file_entry (line 694)
// wireIdx 是本条目的 wire 序索引；wireEntries 是此前已读的条目（wire 顺序），
// 供硬链接缩写条目复制组首属性。
func (r *FileListReader) readOneFileEntry(xflags uint16, wireIdx int, wireEntries []FileEntry) (*FileEntry, error) {
	entry := &FileEntry{
		Flags:      xflags,
		HlinkIndex: -1,
		Active:     true,
	}

	// ==========================================
	// 读取文件名
	// ==========================================
	var l1, l2 int

	if xflags&XMIT_SAME_NAME != 0 {
		b, err := r.mplex.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("reading l1: %w", err)
		}
		l1 = int(b)
	}

	if xflags&XMIT_LONG_NAME != 0 {
		l2Int, err := r.mplex.ReadVarint30()
		if err != nil {
			return nil, fmt.Errorf("reading l2 (varint30): %w", err)
		}
		l2 = int(l2Int)
	} else {
		b, err := r.mplex.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("reading l2: %w", err)
		}
		l2 = int(b)
	}

	// 构造完整文件名
	nameBuf := make([]byte, l2)
	if l2 > 0 {
		_, err := io.ReadFull(r.mplex, nameBuf)
		if err != nil {
			return nil, fmt.Errorf("reading filename: %w", err)
		}
	}

	// l1 来自 lastname 前缀
	if l1 > len(r.lastname) {
		l1 = len(r.lastname)
	}
	fullName := r.lastname[:l1] + string(nameBuf)
	entry.Name = fullName
	r.lastname = fullName

	// 解析 basename 和 dirname
	for i := len(fullName) - 1; i >= 0; i-- {
		if fullName[i] == '/' {
			entry.DirName = fullName[:i]
			entry.Basename = fullName[i+1:]
			break
		}
	}
	if entry.Basename == "" {
		entry.Basename = fullName
	}

	// ==========================================
	// 硬链接条目（protocol >= 30，flist.c:recv_file_entry XMIT_HLINKED 分支）
	// 仅当双方 -H 一致时出现：组首（XMIT_HLINK_FIRST）继续正常字段；
	// 后续条目为缩写条目——只读 varint(组首 wire 序 ndx) 后条目即结束，
	// 属性从组首复制（C 端 goto create_object 复制 file 结构）。
	// ==========================================
	if r.preserveHardLinks && xflags&XMIT_HLINKED != 0 {
		if xflags&XMIT_HLINK_FIRST != 0 {
			// 组首条目：gnum = 自身 wire 序索引（F_HL_GNUM = ndx_start + used）
			entry.HlinkFirst = true
			entry.HlinkIndex = wireIdx
		} else {
			hlinkNdx, err := r.mplex.ReadVarint()
			if err != nil {
				return nil, fmt.Errorf("reading hlink_ndx: %w", err)
			}
			entry.HlinkIndex = int(hlinkNdx)
			if entry.HlinkIndex < 0 || entry.HlinkIndex >= len(wireEntries) {
				return nil, fmt.Errorf("hlink ndx %d out of range (%d entries read)",
					entry.HlinkIndex, len(wireEntries))
			}
			leader := &wireEntries[entry.HlinkIndex]
			entry.HlinkLeaderName = leader.Name
			entry.Size = leader.Size
			entry.ModTime = leader.ModTime
			entry.Mode = leader.Mode
			entry.UID = leader.UID
			entry.GID = leader.GID
			entry.UserName = leader.UserName
			entry.GroupName = leader.GroupName
			entry.IsDir = leader.IsDir
			entry.IsSymlink = leader.IsSymlink
			entry.LinkName = leader.LinkName
			// 缩写条目到此结束：后面没有 size/mtime/mode/uid/gid/symlink 字段
			return entry, nil
		}
	} else if xflags&XMIT_HLINKED != 0 {
		// 对端带 -H 而本端未带 → 条目字段预期不一致，继续读必然错位死锁
		return nil, fmt.Errorf("unexpected XMIT_HLINKED entry (remote has -H, local does not)")
	}

	// ==========================================
	// 读取文件大小 (varlong30, min_bytes=3)
	// ==========================================
	size, err := r.mplex.ReadVarlong30()
	if err != nil {
		return nil, fmt.Errorf("reading size: %w", err)
	}
	entry.Size = size

	// ==========================================
	// 读取 mtime (varlong, 4 bytes min for protocol >= 30)
	// ==========================================
	if xflags&XMIT_SAME_TIME == 0 {
		mtime, err := r.mplex.ReadVarlong(4)
		if err != nil {
			return nil, fmt.Errorf("reading mtime: %w", err)
		}
		r.prevModTime = mtime
	}
	entry.ModTime = r.prevModTime

	// ==========================================
	// 读取 modtime_nsec (protocol >= 31)
	// ==========================================
	if xflags&XMIT_MOD_NSEC != 0 {
		nsec, err := r.mplex.ReadVarint()
		if err != nil {
			return nil, fmt.Errorf("reading modtime_nsec: %w", err)
		}
		entry.ModTimeNsec = nsec
	}

	// ==========================================
	// 读取 mode (4 bytes int, if not XMIT_SAME_MODE)
	// ==========================================
	if xflags&XMIT_SAME_MODE == 0 {
		mode, err := r.mplex.ReadInt()
		if err != nil {
			return nil, fmt.Errorf("reading mode: %w", err)
		}
		r.prevMode = fromWireMode(mode)
	}
	entry.Mode = r.prevMode

	// 判断文件类型
	entry.IsDir = (entry.Mode & 0170000) == 0040000
	entry.IsSymlink = (entry.Mode & 0170000) == 0120000
	entry.IsDevice = (entry.Mode&0170000) == 0020000 || (entry.Mode&0170000) == 0060000
	entry.IsSpecial = (entry.Mode&0170000) == 0010000 || (entry.Mode&0170000) == 0140000

	// ==========================================
	// 读取 UID (protocol >= 30: varint)
	// 注意：无论是否 preserve UID，都必须读取字段，否则会导致数据错位。
	// preserve 选项只影响是否在本地应用，不影响是否从流中读取。
	// ==========================================
	if xflags&XMIT_SAME_UID == 0 {
		uid, err := r.mplex.ReadVarint()
		if err != nil {
			return nil, fmt.Errorf("reading uid: %w", err)
		}
		r.prevUID = uint32(uid)
		if xflags&XMIT_USER_NAME_FOLLOWS != 0 {
			nameLen, err := r.mplex.ReadByte()
			if err != nil {
				return nil, fmt.Errorf("reading username len: %w", err)
			}
			nameBytes := make([]byte, nameLen)
			if nameLen > 0 {
				_, err = io.ReadFull(r.mplex, nameBytes)
				if err != nil {
					return nil, fmt.Errorf("reading username: %w", err)
				}
			}
			entry.UserName = string(nameBytes)
		}
	}
	entry.UID = r.prevUID

	// ==========================================
	// 读取 GID (protocol >= 30: varint)
	// 注意：无论是否 preserve GID，都必须读取字段。
	// ==========================================
	if xflags&XMIT_SAME_GID == 0 {
		gid, err := r.mplex.ReadVarint()
		if err != nil {
			return nil, fmt.Errorf("reading gid: %w", err)
		}
		r.prevGID = uint32(gid)
		if xflags&XMIT_GROUP_NAME_FOLLOWS != 0 {
			nameLen, err := r.mplex.ReadByte()
			if err != nil {
				return nil, fmt.Errorf("reading groupname len: %w", err)
			}
			nameBytes := make([]byte, nameLen)
			if nameLen > 0 {
				_, err = io.ReadFull(r.mplex, nameBytes)
				if err != nil {
					return nil, fmt.Errorf("reading groupname: %w", err)
				}
			}
			entry.GroupName = string(nameBytes)
		}
	}
	entry.GID = r.prevGID

	// ==========================================
	// 读取 rdev（flist.c:904-922 recv_file_entry）
	// 仅字符/块设备携带 rdev 字段；fifo/socket（IS_SPECIAL）在
	// protocol >= 31 起不再传输 rdev（flist.c:905 的条件），gosync
	// 协商的协议为 30+，若对 special 也读两个 varint 会与 C sender
	// 错位（v0.8 修复）。sender 未启用 -D 时根本不写这些字段，
	// 但同样只在它写了设备条目时才读。
	// ==========================================
	if entry.IsDevice && r.preserveDevs {
		if xflags&XMIT_SAME_RDEV_MAJOR == 0 {
			rdevMajor, err := r.mplex.ReadVarint30()
			if err != nil {
				return nil, fmt.Errorf("reading rdev_major: %w", err)
			}
			r.prevRdevMajor = uint32(rdevMajor)
		}
		rdevMinor, err := r.mplex.ReadVarint()
		if err != nil {
			return nil, fmt.Errorf("reading rdev_minor: %w", err)
		}
		entry.RdevMajor = r.prevRdevMajor
		entry.RdevMinor = uint32(rdevMinor)
		entry.Size = 0 // 设备文件 size = 0
	}

	// ==========================================
	// 读取 symlink 目标 (符号链接)
	// 对齐 flist.c:recv_file_entry —— 只有 preserve_links（-l/-a）时 sender
	// 才在 file entry 内写入链接目标（write_varint30 + buf）；不启用时
	// sender 根本不写，此处若无条件读取会把下一条目的字节吞掉，导致 file
	// list 解析错位、流式等待下一帧而死锁。
	// ==========================================
	if entry.IsSymlink && r.preserveLinks {
		linkLen, err := r.mplex.ReadVarint30()
		if err != nil {
			return nil, fmt.Errorf("reading symlink len: %w", err)
		}
		if linkLen > 0 {
			linkBuf := make([]byte, linkLen)
			_, err = io.ReadFull(r.mplex, linkBuf)
			if err != nil {
				return nil, fmt.Errorf("reading symlink target: %w", err)
			}
			entry.LinkName = string(linkBuf)
		}
	}

	// 读取 ACL（flist.c:1207 receive_acl，位于 checksum 之后、xattr 之前）：
	// 非符号链接恒读 access ACL，目录额外读 default ACL。
	if r.preserveAcls && !entry.IsSymlink {
		acc, err := readRSyncACL(r.mplex, &r.aclCacheState.access, entry.Mode, false)
		if err != nil {
			return nil, fmt.Errorf("reading access ACL for %s: %w", entry.Name, err)
		}
		entry.AccessACL = acc
		if entry.IsDir {
			def, err := readRSyncACL(r.mplex, &r.aclCacheState.defaultACL, 0, true)
			if err != nil {
				return nil, fmt.Errorf("reading default ACL for %s: %w", entry.Name, err)
			}
			entry.DefaultACL = def
		}
	}

	// ==========================================
	// 读取 xattr（flist.c:1210 receive_xattr，位于 entry 尾部）
	// wire 格式：varint(ndx+1)；ndx==0 → 字面列表 varint(count) +
	// 每条 varint(name_len) + varint(datum_len) + name(含 '\0') + datum。
	// 只保留 ≤32 字节的完整值；长值为缩写（datum_len>32 时只发 1+sumlen
	// 字节的 digest + 二次请求），gosync 消费字节但不落地，避免流错位。
	// ==========================================
	if r.preserveXattrs {
		xa, err := r.readXattrs()
		if err != nil {
			return nil, fmt.Errorf("reading xattrs for %s: %w", entry.Name, err)
		}
		entry.Xattrs = xa
	}

	return entry, nil
}

// readXattrs 读取一条 file entry 尾部的 xattr 字段，返回可落地的短值列表。
// 引用条目（ndx>0）从 r.xattrCache 还原（缓存索引 = ndx-1）。
func (r *FileListReader) readXattrs() ([]syscompat.XAttr, error) {
	ndx, err := r.mplex.ReadVarint()
	if err != nil {
		return nil, err
	}
	if ndx > 0 {
		idx := int(ndx) - 1
		if idx < 0 || idx >= len(r.xattrCache) {
			return nil, fmt.Errorf("xattr index %d out of range (%d cached)", idx, len(r.xattrCache))
		}
		return r.xattrCache[idx], nil
	}
	// ndx==0：字面列表
	count, err := r.mplex.ReadVarint()
	if err != nil {
		return nil, err
	}
	list := make([]syscompat.XAttr, 0, int(count))
	skippedLong := 0
	for i := int32(0); i < count; i++ {
		nameLen, err := r.mplex.ReadVarint()
		if err != nil {
			return nil, err
		}
		datumLen, err := r.mplex.ReadVarint()
		if err != nil {
			return nil, err
		}
		// name 含结尾 '\0'
		nameBuf := make([]byte, nameLen)
		if _, err := io.ReadFull(r.mplex, nameBuf); err != nil {
			return nil, err
		}
		if nameLen < 1 || nameBuf[nameLen-1] != 0 {
			return nil, fmt.Errorf("invalid xattr name (missing trailing NUL)")
		}
		// datum_len > 32 为缩写值：线上只发 xattr_sum_len 字节的摘要
		// （xattrs.c:533 `write_buf(f, rxa->datum + 1, xattr_sum_len)`，
		// 注意 XSTATE_ABBREV 状态字节不上线，只有摘要本身）。
		// gosync 不实现二次请求，消费摘要后跳过落地。
		readLen := int(datumLen)
		shortValue := true
		if datumLen > xattrMaxFullDatum {
			readLen = r.xattrSumLenValue()
			shortValue = false
			skippedLong++
		}
		buf := make([]byte, readLen)
		if _, err := io.ReadFull(r.mplex, buf); err != nil {
			return nil, err
		}
		if shortValue {
			list = append(list, syscompat.XAttr{
				Name:  string(nameBuf[:len(nameBuf)-1]),
				Value: buf,
			})
		}
	}
	r.skippedLongXattrs += skippedLong
	r.xattrCache = append(r.xattrCache, list)
	return list, nil
}

// xattrSumLen 返回缩写 xattr 值的摘要字节数（固定 16，见 xattrAbbrevSumLen）。
func (r *FileListReader) xattrSumLenValue() int {
	if r.xattrSumLen > 0 {
		return r.xattrSumLen
	}
	return xattrAbbrevSumLen
}

// fromWireMode 将 wire 格式的 mode 转换为内部格式
// 参考 ifuncs.h:from_wire_mode
// 在 macOS 上 _S_IFLNK == 0120000，所以就是 identity
func fromWireMode(mode uint32) uint32 {
	return mode
}

// toWireMode 将内部格式的 mode 转换为 wire 格式
func toWireMode(mode uint32) uint32 {
	return mode
}

// ParseFileListFromRaw 从原始字节解析 file list
// raw 数据应该包含完整的 multiplexed 流（包含 multiplexed header）
// 这使得另一个 agent 可以直接使用缓存的 RawBytes 重新解析
func ParseFileListFromRaw(raw []byte, compatFlags int32) (*FileList, error) {
	reader := bytes.NewReader(raw)
	mplex := NewMultiplexedReader(reader)
	// 不需要 EnableRawLog，因为我们已经在用原始数据了
	flistReader := NewFileListReader(mplex, compatFlags)
	return flistReader.ReadFileList()
}
