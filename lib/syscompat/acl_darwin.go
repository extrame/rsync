//go:build darwin && cgo

package syscompat

/*
#cgo LDFLAGS: -lSystem
#include <sys/acl.h>
#include <membership.h>
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

// 读取 macOS 扩展 ACL 的 named entries（uid/gid + allow perms）。
// 返回 malloc 的 acl_name_item 数组，调用方 Go 侧释放。
typedef struct {
    int is_user;
    unsigned int id;
    unsigned int perms;
} acl_name_item;

static int get_acl_names(const char *path, acl_name_item **out, int *count) {
    *out = NULL; *count = 0;
    acl_t acl = acl_get_file(path, ACL_TYPE_EXTENDED);
    if (!acl) return 0;
    acl_entry_t entry;
    int i = 0;
    acl_name_item *arr = NULL;
    for (int rc = acl_get_entry(acl, ACL_FIRST_ENTRY, &entry);
         rc == 0; rc = acl_get_entry(acl, ACL_NEXT_ENTRY, &entry)) {
        acl_tag_t tag;
        if (acl_get_tag_type(entry, &tag) != 0) continue;
        if (tag != ACL_EXTENDED_ALLOW && tag != ACL_EXTENDED_DENY) continue;
        uuid_t *uuid = (uuid_t*)acl_get_qualifier(entry);
        if (!uuid) continue;
        id_t id; int id_type;
        if (mbr_uuid_to_id(*uuid, &id, &id_type) != 0) { acl_free(uuid); continue; }
        acl_free(uuid);
        acl_permset_t ps;
        if (acl_get_permset(entry, &ps) != 0) continue;
        unsigned int perms = 0;
        // ACL_READ/WRITE/EXECUTE 等 perm 常量值与 rsync 的 bit 映射简化：
        // read→4, write→2, execute→1；tag==DENY 时 rsync wire 用高位表示，
        // macOS 侧简化为仅 ALLOW 条目。
        if (tag == ACL_EXTENDED_DENY) continue;
        if (acl_get_perm_np(ps, ACL_READ_DATA) == 1) perms |= 4;
        if (acl_get_perm_np(ps, ACL_WRITE_DATA) == 1) perms |= 2;
        if (acl_get_perm_np(ps, ACL_EXECUTE) == 1) perms |= 1;
        arr = realloc(arr, (i+1)*sizeof(acl_name_item));
        arr[i].is_user = (id_type == ID_TYPE_UID);
        arr[i].id = (unsigned int)id;
        arr[i].perms = perms;
        i++;
    }
    acl_free(acl);
    *out = arr; *count = i;
    return 1;
}

// 构造并写入 macOS 扩展 ACL。
// macOS 的扩展 ACL 不是 POSIX ACL：每个 ACE 有 allow/deny 语义、主体用 UUID 表示。
// 这里只重建 "allow" ACE（POSIX ACL 只有 allow 语义），主体 uuid 由 mbr_*_to_uuid
// 生成，因此 uid/gid → uuid 的映射必须在本机目录服务里可解析（本地账户均满足）。
// 对应上游 sysacls.c 的 sys_acl_set_info() 实现。
static int set_acl_names(const char *path, const acl_name_item *items, int count,
                         char *err, size_t errlen) {
    acl_t acl = acl_init(count);
    if (!acl) {
        snprintf(err, errlen, "acl_init(%d): %s", count, strerror(errno));
        return -1;
    }
    for (int i = 0; i < count; i++) {
        acl_entry_t entry;
        if (acl_create_entry(&acl, &entry) != 0) {
            snprintf(err, errlen, "acl_create_entry: %s", strerror(errno));
            acl_free(acl);
            return -1;
        }
        if (acl_set_tag_type(entry, ACL_EXTENDED_ALLOW) != 0) {
            snprintf(err, errlen, "acl_set_tag_type: %s", strerror(errno));
            acl_free(acl);
            return -1;
        }
        acl_permset_t ps;
        if (acl_get_permset(entry, &ps) != 0) {
            snprintf(err, errlen, "acl_get_permset: %s", strerror(errno));
            acl_free(acl);
            return -1;
        }
        acl_clear_perms(ps);
        if (items[i].perms & 4) acl_add_perm(ps, ACL_READ_DATA);
        if (items[i].perms & 2) acl_add_perm(ps, ACL_WRITE_DATA);
        if (items[i].perms & 1) acl_add_perm(ps, ACL_EXECUTE);
        if (acl_set_permset(entry, ps) != 0) {
            snprintf(err, errlen, "acl_set_permset: %s", strerror(errno));
            acl_free(acl);
            return -1;
        }
        uuid_t uu;
        int rc = items[i].is_user ? mbr_uid_to_uuid((uid_t)items[i].id, uu)
                                  : mbr_gid_to_uuid((gid_t)items[i].id, uu);
        if (rc != 0) {
            snprintf(err, errlen, "mbr_%s_to_uuid(%u): rc=%d", items[i].is_user ? "uid" : "gid",
                     items[i].id, rc);
            acl_free(acl);
            return -1;
        }
        if (acl_set_qualifier(entry, uu) != 0) {
            snprintf(err, errlen, "acl_set_qualifier: %s", strerror(errno));
            acl_free(acl);
            return -1;
        }
    }
    if (acl_set_file(path, ACL_TYPE_EXTENDED, acl) != 0) {
        snprintf(err, errlen, "acl_set_file(%s): %s", path, strerror(errno));
        acl_free(acl);
        return -2;
    }
    acl_free(acl);
    return 0;
}
*/
import "C"

import (
	"fmt"
	"os"
	"unsafe"
)

// ACL 是 POSIX 风格的 ACL 抽象（darwin 上映射到扩展 ACL 的 allow ACE）。
type ACL struct {
	UserObj  int
	GroupObj int
	MaskObj  int
	OtherObj int
	Names    []ACLName
}

type ACLName struct {
	ID     uint32
	Perms  uint32
	IsUser bool
}

func (a *ACL) HasEntries() bool { return a != nil && len(a.Names) > 0 }

// GetFileACL 读取 macOS 扩展 ACL（仅 named allow ACEs）。
func GetFileACL(path string) (*ACL, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var arr *C.acl_name_item
	var count C.int
	if C.get_acl_names(cpath, &arr, &count) == 0 {
		return nil, nil // 无 ACL
	}
	defer C.free(unsafe.Pointer(arr))
	a := &ACL{UserObj: 0x80, GroupObj: 0x80, MaskObj: 0x80, OtherObj: 0x80} // NO_ENTRY
	if count > 0 {
		items := unsafe.Slice(arr, int(count))
		for _, item := range items {
			a.Names = append(a.Names, ACLName{
				ID:     uint32(item.id),
				Perms:  uint32(item.perms),
				IsUser: item.is_user != 0,
			})
		}
	}
	return a, nil
}

// GetDefaultACL macOS 无 default ACL 概念，返回 nil。
func GetDefaultACL(path string) (*ACL, error) { return nil, nil }

// SetFileACL 写入 macOS 扩展 ACL（逐个 named ACE 重建）。
//
// 语义差异：POSIX ACL 的 user_obj/group_obj/mask/other 四项在 macOS 上由文件
// mode 位表达（GetFileACL 返回 NO_ENTRY 正因如此），所以这里只重建 named 条目；
// 传空 names 即清除该文件上的扩展 ACL。
func SetFileACL(path string, a *ACL) error {
	if a == nil {
		return nil
	}
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))

	errbuf := make([]byte, 512)
	cerr := (*C.char)(unsafe.Pointer(&errbuf[0]))

	if len(a.Names) == 0 {
		// acl_init(0) + acl_set_file 即为「清空扩展 ACL」，已实测有效。
		if rc := C.set_acl_names(cpath, nil, 0, cerr, C.size_t(len(errbuf))); rc != 0 {
			return fmt.Errorf("%s", C.GoString(cerr))
		}
		return nil
	}

	items := make([]C.acl_name_item, 0, len(a.Names))
	for _, n := range a.Names {
		if n.Perms == 0 {
			continue // 无任何权限的 ACE 对 rsync 语义无意义，跳过
		}
		items = append(items, C.acl_name_item{
			is_user: boolToCInt(n.IsUser),
			id:      C.uint(n.ID),
			perms:   C.uint(n.Perms),
		})
	}
	if len(items) == 0 {
		if rc := C.set_acl_names(cpath, nil, 0, cerr, C.size_t(len(errbuf))); rc != 0 {
			return fmt.Errorf("%s", C.GoString(cerr))
		}
		return nil
	}
	rc := C.set_acl_names(cpath, &items[0], C.int(len(items)), cerr, C.size_t(len(errbuf)))
	if rc != 0 {
		return fmt.Errorf("%s", C.GoString(cerr))
	}
	return nil
}

func boolToCInt(b bool) C.int {
	if b {
		return 1
	}
	return 0
}

func SetDefaultACL(path string, a *ACL) error { return nil }
func RemoveDefaultACL(path string) error      { return nil }

var _ = os.IsNotExist
