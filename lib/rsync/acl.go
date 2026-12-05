package rsync

// ACL wire 协议移植（acls.c）：
// - 每条 file entry（非 symlink）在 xattr 之前附带 access ACL +（目录）default ACL；
// - 每条 ACL = varint(ndx+1)，ndx<0 时跟字面数据：byte(flags) + 各 obj varint +
//   named entries（varint count + 每条 varint(id) + varint(access<<2|flags)）；
// - 去重：相同 ACL 可复用之前发送的 ndx（send_rsync_acl / recv_rsync_acl）。
//
// 注意：NO_ENTRY=0x80（uchar），wire 上 obj 值用 varint 发送；
// named access 低 2 位为 flag（NAME_FOLLOWS/NAME_IS_USER），实际 perms = access>>2。

import (
	"bytes"
	"fmt"
	"sort"

	"github.com/extrame/rsync/lib/syscompat"
)

const (
	aclXmitUserObj   = 1 << 0
	aclXmitGroupObj  = 1 << 1
	aclXmitMaskObj   = 1 << 2
	aclXmitOtherObj  = 1 << 3
	aclXmitNameList  = 1 << 4
	aclNoEntry       = 0x80
	aclNameIsUserBit = 1 << 1 // XFLAG_NAME_IS_USER（wire access 低 2 位）
	aclMaxFullDatum  = 32     // 与 xattrs.c 对齐（未直接用）
)

// aclCache 是 send/recv 双方各自的 ACL 去重缓存。
type aclCache struct {
	access     []*syscompat.ACL
	defaultACL []*syscompat.ACL
}

func (c *aclCache) reset() {
	c.access = nil
	c.defaultACL = nil
}

// aclEqual 比较两个 ACL 是否完全相同（去重判定，对齐 rsync_acl_equal）。
func aclEqual(a, b *syscompat.ACL) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.UserObj != b.UserObj || a.GroupObj != b.GroupObj ||
		a.MaskObj != b.MaskObj || a.OtherObj != b.OtherObj ||
		len(a.Names) != len(b.Names) {
		return false
	}
	for i := range a.Names {
		if a.Names[i] != b.Names[i] {
			return false
		}
	}
	return true
}

// aclCacheFind 在缓存中查找 ACL，命中返回索引，未命中返回 -1。
// 上游 send_rsync_acl：未命中时 write_varint(0) + 字面数据，并把 ACL 存入缓存。
func aclCacheFind(cache *[]*syscompat.ACL, a *syscompat.ACL) int {
	for i, existing := range *cache {
		if aclEqual(existing, a) {
			return i
		}
	}
	return -1
}

// sortACLNames 对齐上游 unpack_smb_acl 里的 id_access_sorter：
// named 条目按「用户在前、组在后，同类按 id 升序」排列。
//
// 这个顺序不是可选项：接收端在 SMB_ACL_NEED_SORT（Linux）下用
// 「遇到第一条 group 就 break」的方式把 list 拆成 user 段 + group 段，
// 用户条目排在组条目之后会被当成组条目落盘（表现为 user:501 变成 group:501）。
func sortACLNames(a *syscompat.ACL) {
	if a == nil || len(a.Names) < 2 {
		return
	}
	sort.SliceStable(a.Names, func(i, j int) bool {
		if a.Names[i].IsUser != a.Names[j].IsUser {
			return a.Names[i].IsUser
		}
		return a.Names[i].ID < a.Names[j].ID
	})
}

// stripACL 去掉可从 mode 推导的 obj perms（rsync_acl_strip_perms）：
//
//	user_obj / other_obj 恒置 NO_ENTRY；
//	group_obj 若等于 (mode>>3)&7 则置 NO_ENTRY；
//	有 named entries 且 mask==group perms 时 mask 也置 NO_ENTRY。
func stripACL(a *syscompat.ACL, mode uint32) {
	if a == nil {
		return
	}
	a.UserObj = aclNoEntry
	groupPerms := int((mode >> 3) & 7)
	if a.MaskObj == aclNoEntry {
		a.GroupObj = aclNoEntry
	} else {
		if a.GroupObj == groupPerms {
			a.GroupObj = aclNoEntry
		}
		if len(a.Names) > 0 && a.MaskObj == groupPerms {
			a.MaskObj = aclNoEntry
		}
	}
	a.OtherObj = aclNoEntry
}

// fakeACL 从 mode 构造“默认 ACL”（rsync_acl_fake_perms）。
func fakeACL(mode uint32) *syscompat.ACL {
	return &syscompat.ACL{
		UserObj:  int((mode >> 6) & 7),
		GroupObj: int((mode >> 3) & 7),
		OtherObj: int(mode & 7),
		MaskObj:  aclNoEntry,
	}
}

// writeRSyncACL 发送单条 ACL（send_rsync_acl）：
//
//	varint(ndx+1)；若 ndx<0 写 byte(flags) + obj varints + named list。
func writeRSyncACL(buf *bytes.Buffer, a *syscompat.ACL, cache *[]*syscompat.ACL) {
	if a == nil || !a.HasEntries() {
		a = &syscompat.ACL{UserObj: aclNoEntry, GroupObj: aclNoEntry, MaskObj: aclNoEntry, OtherObj: aclNoEntry}
	}
	ndx := aclCacheFind(cache, a)
	buf.Write(EncodeVarint(int32(ndx + 1)))
	if ndx >= 0 {
		return // 复用缓存，无字面数据
	}
	// 未命中：发送字面数据后把 ACL 存入缓存（对应 rsync_xal_store）。
	*cache = append(*cache, a)
	var flags uint16
	if a.UserObj != aclNoEntry {
		flags |= aclXmitUserObj
	}
	if a.GroupObj != aclNoEntry {
		flags |= aclXmitGroupObj
	}
	if a.MaskObj != aclNoEntry {
		flags |= aclXmitMaskObj
	}
	if a.OtherObj != aclNoEntry {
		flags |= aclXmitOtherObj
	}
	if len(a.Names) > 0 {
		flags |= aclXmitNameList
	}
	buf.WriteByte(byte(flags))
	if flags&aclXmitUserObj != 0 {
		buf.Write(EncodeVarint(int32(a.UserObj)))
	}
	if flags&aclXmitGroupObj != 0 {
		buf.Write(EncodeVarint(int32(a.GroupObj)))
	}
	if flags&aclXmitMaskObj != 0 {
		buf.Write(EncodeVarint(int32(a.MaskObj)))
	}
	if flags&aclXmitOtherObj != 0 {
		buf.Write(EncodeVarint(int32(a.OtherObj)))
	}
	if flags&aclXmitNameList != 0 {
		buf.Write(EncodeVarint(int32(len(a.Names))))
		for _, n := range a.Names {
			buf.Write(EncodeVarint(int32(n.ID)))
			access := n.Perms << 2
			if n.IsUser {
				access |= aclNameIsUserBit
			}
			buf.Write(EncodeVarint(int32(access)))
		}
	}
}

// readRSyncACL 接收单条 ACL（recv_rsync_acl）：
//
//	varint(ndx)；ndx==0 读字面数据并存入缓存，ndx>0 返回缓存[ndx-1]。
func readRSyncACL(m *MultiplexedReader, cache *[]*syscompat.ACL, mode uint32, isDir bool) (*syscompat.ACL, error) {
	ndx, err := m.ReadVarint()
	if err != nil {
		return nil, err
	}
	if ndx > 0 {
		idx := int(ndx) - 1
		if idx < 0 || idx >= len(*cache) {
			return nil, fmt.Errorf("ACL index %d out of range (%d cached)", idx, len(*cache))
		}
		return (*cache)[idx], nil
	}
	flags, err := m.ReadByte()
	if err != nil {
		return nil, err
	}
	a := &syscompat.ACL{UserObj: aclNoEntry, GroupObj: aclNoEntry, MaskObj: aclNoEntry, OtherObj: aclNoEntry}
	if flags&aclXmitUserObj != 0 {
		v, err := m.ReadVarint()
		if err != nil {
			return nil, err
		}
		a.UserObj = int(v)
	}
	if flags&aclXmitGroupObj != 0 {
		v, err := m.ReadVarint()
		if err != nil {
			return nil, err
		}
		a.GroupObj = int(v)
	}
	if flags&aclXmitMaskObj != 0 {
		v, err := m.ReadVarint()
		if err != nil {
			return nil, err
		}
		a.MaskObj = int(v)
	}
	if flags&aclXmitOtherObj != 0 {
		v, err := m.ReadVarint()
		if err != nil {
			return nil, err
		}
		a.OtherObj = int(v)
	}
	if flags&aclXmitNameList != 0 {
		count, err := m.ReadVarint()
		if err != nil {
			return nil, err
		}
		for i := int32(0); i < count; i++ {
			id, err := m.ReadVarint()
			if err != nil {
				return nil, err
			}
			access, err := m.ReadVarint()
			if err != nil {
				return nil, err
			}
			a.Names = append(a.Names, syscompat.ACLName{
				ID:     uint32(id),
				Perms:  uint32(access) >> 2,
				IsUser: uint32(access)&aclNameIsUserBit != 0,
			})
		}
	}
	// 上游 recv_rsync_acl 的 mask 补全：有 named entries 且 mask==NO_ENTRY 时，
	// access ACL 用 mode 的 group bits 补 mask（default ACL 用 group_obj）。
	if len(a.Names) > 0 && a.MaskObj == aclNoEntry {
		if !isDir {
			a.MaskObj = int((mode >> 3) & 7)
		} else if a.GroupObj != aclNoEntry {
			a.MaskObj = a.GroupObj & ^aclNoEntry
		}
	}
	*cache = append(*cache, a)
	return a, nil
}
