//go:build !linux && !darwin

package syscompat

// ACL 是 POSIX ACL 抽象（非 Linux/darwin 平台为 no-op stub）。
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

func (a *ACL) HasEntries() bool               { return a != nil && len(a.Names) > 0 }
func GetFileACL(path string) (*ACL, error)    { return nil, nil }
func GetDefaultACL(path string) (*ACL, error) { return nil, nil }
func SetFileACL(path string, a *ACL) error    { return nil }
func SetDefaultACL(path string, a *ACL) error { return nil }
func RemoveDefaultACL(path string) error      { return nil }
