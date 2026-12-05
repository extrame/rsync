package rsync

import (
	"bytes"
	"testing"

	"github.com/extrame/rsync/lib/syscompat"
)

// noEntryACL 返回一个所有 obj 位都是 NO_ENTRY 的空 ACL（strip 之后的常态）。
func noEntryACL(names ...syscompat.ACLName) *syscompat.ACL {
	return &syscompat.ACL{
		UserObj: aclNoEntry, GroupObj: aclNoEntry,
		MaskObj: aclNoEntry, OtherObj: aclNoEntry,
		Names: names,
	}
}

// TestWriteRSyncACLLiteral 校验字面 ACL 的字节布局（对齐 acls.c:send_rsync_acl）：
//
//	varint(0)                    // ndx+1 == 0 → 字面数据跟随
//	byte(0x10)                   // flags: XMIT_NAME_LIST
//	varint(2)                    // named count
//	varint(20) varint(4<<2)      // gid 20, 组条目 r--
//	varint(501) varint(6<<2|0x2) // uid 501, 用户条目 rw-（0x2 = XFLAG_NAME_IS_USER）
func TestWriteRSyncACLLiteral(t *testing.T) {
	a := noEntryACL(
		syscompat.ACLName{ID: 20, Perms: 4, IsUser: false},
		syscompat.ACLName{ID: 501, Perms: 6, IsUser: true},
	)
	var buf bytes.Buffer
	var cache []*syscompat.ACL
	writeRSyncACL(&buf, a, &cache)

	want := []byte{0x00, 0x10, 0x02, 0x14, 0x10, 0x81, 0xf5, 0x1a}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("wire mismatch\n got=% x\nwant=% x", buf.Bytes(), want)
	}
}

// TestWriteRSyncACLCacheReuse 相同 ACL 第二次只发 ndx，不再重复字面数据。
func TestWriteRSyncACLCacheReuse(t *testing.T) {
	a1 := noEntryACL(syscompat.ACLName{ID: 501, Perms: 6, IsUser: true})
	a2 := noEntryACL(syscompat.ACLName{ID: 501, Perms: 6, IsUser: true})
	var buf bytes.Buffer
	var cache []*syscompat.ACL
	writeRSyncACL(&buf, a1, &cache)
	first := buf.Len()
	writeRSyncACL(&buf, a2, &cache)
	if buf.Len()-first != 1 {
		t.Fatalf("cached ACL 应只写 1 字节 ndx，实际写了 %d 字节", buf.Len()-first)
	}
	if buf.Bytes()[first] != 0x01 { // ndx 0 + 1
		t.Fatalf("缓存的 ndx 应为 1，实际 %#x", buf.Bytes()[first])
	}
}

// TestSortACLNames 校验 named 条目排序：用户在前、组在后，同类按 id 升序。
// 顺序错误会让 Linux 接收端把用户条目落成组条目（SMB_ACL_NEED_SORT 分段逻辑）。
func TestSortACLNames(t *testing.T) {
	a := noEntryACL(
		syscompat.ACLName{ID: 20, Perms: 4, IsUser: false},
		syscompat.ACLName{ID: 501, Perms: 6, IsUser: true},
		syscompat.ACLName{ID: 12, Perms: 4, IsUser: false},
		syscompat.ACLName{ID: 1024, Perms: 2, IsUser: true},
	)
	sortACLNames(a)

	want := []syscompat.ACLName{
		{ID: 501, Perms: 6, IsUser: true},
		{ID: 1024, Perms: 2, IsUser: true},
		{ID: 12, Perms: 4, IsUser: false},
		{ID: 20, Perms: 4, IsUser: false},
	}
	for i := range want {
		if a.Names[i] != want[i] {
			t.Fatalf("names[%d]=%+v, want %+v", i, a.Names[i], want[i])
		}
	}
}

// TestStripACL 校验 rsync_acl_strip_perms：能从 mode 推导的 obj 位必须置 NO_ENTRY。
func TestStripACL(t *testing.T) {
	// mode 0664：user=6 group=6 other=4
	a := &syscompat.ACL{UserObj: 6, GroupObj: 6, MaskObj: aclNoEntry, OtherObj: 4}
	stripACL(a, 0o664)
	if a.UserObj != aclNoEntry || a.OtherObj != aclNoEntry {
		t.Fatalf("user_obj/other_obj 应置 NO_ENTRY，实际 %#x/%#x", a.UserObj, a.OtherObj)
	}
	if a.GroupObj != aclNoEntry {
		t.Fatalf("group_obj 等于 mode group bits 时应置 NO_ENTRY，实际 %#x", a.GroupObj)
	}

	// group_obj 与 mode group bits 不同则保留；mask 等于 mode group bits 且有
	// names 时 mask 也去掉（acls.c:150 `mask_obj == group_perms`）
	b := &syscompat.ACL{
		UserObj: 6, GroupObj: 7, MaskObj: 5, OtherObj: 4,
		Names: []syscompat.ACLName{{ID: 501, Perms: 6, IsUser: true}},
	}
	stripACL(b, 0o654)
	if b.GroupObj != 7 {
		t.Fatalf("group_obj 应保留 7，实际 %#x", b.GroupObj)
	}
	if b.MaskObj != aclNoEntry {
		t.Fatalf("mask==group bits 时应置 NO_ENTRY，实际 %#x", b.MaskObj)
	}
}
