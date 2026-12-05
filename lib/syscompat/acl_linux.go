//go:build linux

package syscompat

import (
	"encoding/binary"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// POSIX ACL xattr 二进制格式（linux/posix_acl_xattr.h）：
//
//	uint32 version (=2)
//	entries: uint16 tag, uint16 perm, uint32 id（小端）
//
// tag: USER_OBJ=1 USER=2 GROUP_OBJ=4 GROUP=8 MASK=16 OTHER=32
const (
	aclUserObj  = 1
	aclUser     = 2
	aclGroupObj = 4
	aclGroup    = 8
	aclMask     = 16
	aclOther    = 32
	aclVersion  = 2
)

// ACL 表示一条 POSIX access ACL（对应 rsync 的 rsync_acl）。
type ACL struct {
	UserObj  int // -1 = NO_ENTRY
	GroupObj int
	MaskObj  int
	OtherObj int
	Names    []ACLName // (uid/gid, perms, isUser)
}

// ACLName 是一条 named user/group ACL 条目。
type ACLName struct {
	ID     uint32
	Perms  uint32
	IsUser bool
}

// HasEntries 判断 ACL 是否有实际条目（named list 非空）。
func (a *ACL) HasEntries() bool {
	return a != nil && (len(a.Names) > 0 || a.UserObj >= 0 || a.GroupObj >= 0 || a.MaskObj >= 0 || a.OtherObj >= 0)
}

// GetFileACL 读取 path 的 POSIX access ACL（system.posix_acl_access xattr）。
// 不存在 ACL 时返回 nil, nil（表示继承 mode 的默认 ACL）。
func GetFileACL(path string) (*ACL, error) {
	size, err := unix.Getxattr(path, "system.posix_acl_access", nil)
	if err != nil {
		if err == syscall.ENODATA || err == syscall.EOPNOTSUPP || err == syscall.ENOTSUP {
			return nil, nil
		}
		return nil, err
	}
	buf := make([]byte, size)
	n, err := unix.Getxattr(path, "system.posix_acl_access", buf)
	if err != nil {
		return nil, err
	}
	return parseACL(buf[:n])
}

// GetDefaultACL 读取目录的默认 ACL（system.posix_acl_default xattr）。
func GetDefaultACL(path string) (*ACL, error) {
	size, err := unix.Getxattr(path, "system.posix_acl_default", nil)
	if err != nil {
		if err == syscall.ENODATA || err == syscall.EOPNOTSUPP || err == syscall.ENOTSUP {
			return nil, nil
		}
		return nil, err
	}
	buf := make([]byte, size)
	n, err := unix.Getxattr(path, "system.posix_acl_default", buf)
	if err != nil {
		return nil, err
	}
	return parseACL(buf[:n])
}

func parseACL(buf []byte) (*ACL, error) {
	if len(buf) < 4 {
		return nil, fmt.Errorf("ACL xattr too short")
	}
	ver := binary.LittleEndian.Uint32(buf[:4])
	if ver != aclVersion {
		return nil, fmt.Errorf("unsupported ACL xattr version %d", ver)
	}
	a := &ACL{UserObj: -1, GroupObj: -1, MaskObj: -1, OtherObj: -1}
	for off := 4; off+8 <= len(buf); off += 8 {
		tag := binary.LittleEndian.Uint16(buf[off : off+2])
		perm := binary.LittleEndian.Uint16(buf[off+2 : off+4])
		id := binary.LittleEndian.Uint32(buf[off+4 : off+8])
		switch tag {
		case aclUserObj:
			a.UserObj = int(perm)
		case aclGroupObj:
			a.GroupObj = int(perm)
		case aclMask:
			a.MaskObj = int(perm)
		case aclOther:
			a.OtherObj = int(perm)
		case aclUser:
			a.Names = append(a.Names, ACLName{ID: id, Perms: uint32(perm), IsUser: true})
		case aclGroup:
			a.Names = append(a.Names, ACLName{ID: id, Perms: uint32(perm), IsUser: false})
		}
	}
	return a, nil
}

// SetFileACL 写入 path 的 POSIX access ACL。
func SetFileACL(path string, a *ACL) error {
	return setACL(path, "system.posix_acl_access", a)
}

// SetDefaultACL 写入目录的默认 ACL。
func SetDefaultACL(path string, a *ACL) error {
	return setACL(path, "system.posix_acl_default", a)
}

// RemoveDefaultACL 删除目录的默认 ACL（对应 sys_acl_delete_def_file）。
func RemoveDefaultACL(path string) error {
	err := unix.Removexattr(path, "system.posix_acl_default")
	if err == syscall.ENODATA {
		return nil
	}
	return err
}

func setACL(path, attr string, a *ACL) error {
	if a == nil {
		return nil
	}
	buf := make([]byte, 4+8*(len(a.Names)+4))
	binary.LittleEndian.PutUint32(buf[:4], aclVersion)
	off := 4
	put := func(tag uint16, perm int, id uint32) {
		binary.LittleEndian.PutUint16(buf[off:off+2], tag)
		binary.LittleEndian.PutUint16(buf[off+2:off+4], uint16(perm))
		binary.LittleEndian.PutUint32(buf[off+4:off+8], id)
		off += 8
	}
	if a.UserObj >= 0 {
		put(aclUserObj, a.UserObj, 0xffffffff)
	} else {
		put(aclUserObj, 0, 0xffffffff)
	}
	for _, n := range a.Names {
		if n.IsUser {
			put(aclUser, int(n.Perms), n.ID)
		}
	}
	if a.GroupObj >= 0 {
		put(aclGroupObj, a.GroupObj, 0xffffffff)
	} else {
		put(aclGroupObj, 0, 0xffffffff)
	}
	for _, n := range a.Names {
		if !n.IsUser {
			put(aclGroup, int(n.Perms), n.ID)
		}
	}
	if a.MaskObj >= 0 {
		put(aclMask, a.MaskObj, 0xffffffff)
	} else if len(a.Names) > 0 {
		put(aclMask, 7, 0xffffffff) // named entries 需要 mask
	}
	if a.OtherObj >= 0 {
		put(aclOther, a.OtherObj, 0xffffffff)
	} else {
		put(aclOther, 0, 0xffffffff)
	}
	return unix.Setxattr(path, attr, buf[:off], 0)
}

// ensure os import is used (file path helper path untouched)
var _ = os.IsNotExist
