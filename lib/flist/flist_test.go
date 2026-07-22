package flist

import (
	"testing"
)

func TestFileList(t *testing.T) {
	fl := New()

	t.Logf("FileList created: %d entries", len(fl.Entries))
}

func TestFileType(t *testing.T) {
	t.Logf("FileTypeRegular: %d", FileTypeRegular)
	t.Logf("FileTypeDirectory: %d", FileTypeDirectory)
	t.Logf("FileTypeSymlink: %d", FileTypeSymlink)
}

func TestChangeType(t *testing.T) {
	t.Logf("ChangeAdd: %d", ChangeAdd)
	t.Logf("ChangeDelete: %d", ChangeDelete)
	t.Logf("ChangeModify: %d", ChangeModify)
	t.Logf("ChangeKeep: %d", ChangeKeep)
}
