package flist

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/extrame/rsync/lib/checksum"
)

type FileType int

const (
	FileTypeRegular FileType = iota
	FileTypeDirectory
	FileTypeSymlink
	FileTypeDevice
	FileTypeSpecial
)

type FileEntry struct {
	Name       string
	Path       string
	FileType   FileType
	Mode       os.FileMode
	Size       int64
	Mtime      time.Time
	Uid        uint32
	Gid        uint32
	Rdev       uint64
	LinkTarget string
	BasePath   string
	Flags      uint32
	Sum        []byte
	Index      int
	Flags2     uint32
}

type FileList struct {
	Entries         []*FileEntry
	DirMap          map[string]int
	ExcludePatterns []string
	IncludePatterns []string
}

func New() *FileList {
	return &FileList{
		Entries: make([]*FileEntry, 0),
		DirMap:  make(map[string]int),
	}
}

func (fl *FileList) Add(entry *FileEntry) {
	entry.Index = len(fl.Entries)
	fl.Entries = append(fl.Entries, entry)
	if entry.FileType == FileTypeDirectory {
		fl.DirMap[entry.Path] = entry.Index
	}
}

func (fl *FileList) AddEntry(path string, info os.FileInfo, linkTarget string) error {
	entry := &FileEntry{
		Name:  filepath.Base(path),
		Path:  path,
		Mode:  info.Mode(),
		Size:  info.Size(),
		Mtime: info.ModTime(),
	}

	if info.Mode().IsDir() {
		entry.FileType = FileTypeDirectory
	} else if info.Mode()&os.ModeSymlink != 0 {
		entry.FileType = FileTypeSymlink
		entry.LinkTarget = linkTarget
	} else if info.Mode()&os.ModeDevice != 0 {
		entry.FileType = FileTypeDevice
		fillDeviceStat(entry, info)
	} else {
		entry.FileType = FileTypeRegular
	}

	fillFileStat(entry, info)

	fl.Add(entry)
	return nil
}

func (fl *FileList) ScanDirectory(root string) error {
	root = filepath.Clean(root)
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}

		// 跳过源根目录自身：rsync 的 flist 不含顶层 "." 条目（目标根目录
		// 由接收端隐式创建）。否则会把 basename(root) 当成一个真实子目录
		// 发过去，产生多余的 dst/<root-name>/ 目录。
		if path == root {
			return nil
		}

		if fl.ShouldExclude(path) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		linkTarget := ""
		if info.Mode()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(path); err == nil {
				linkTarget = target
			}
		}

		if err := fl.AddEntry(path, info, linkTarget); err != nil {
			return err
		}
		// rsync flist 的 name 是相对传输根的路径（含子目录，如 sub/n.txt），
		// 不是 basename。syncDirectory 会用 filepath.Join(source, entry.Name)
		// 重建源路径；用 basename 会把子目录文件扁平化到根目录。
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		fl.Entries[len(fl.Entries)-1].Name = filepath.ToSlash(rel)
		return nil
	})
}

func (fl *FileList) ShouldExclude(path string) bool {
	for _, pattern := range fl.ExcludePatterns {
		if matchPattern(pattern, path) {
			return true
		}
	}
	return false
}

func matchPattern(pattern, path string) bool {
	if strings.HasPrefix(pattern, "*.") {
		ext := pattern[1:]
		return strings.HasSuffix(path, ext)
	}
	if strings.Contains(pattern, "*") {
		parts := strings.Split(pattern, "*")
		lower := strings.ToLower(path)
		for _, part := range parts {
			if part != "" && !strings.Contains(lower, strings.ToLower(part)) {
				return false
			}
		}
		return true
	}
	return strings.Contains(path, pattern)
}

func (fl *FileList) BuildFileList(localName string) error {
	for _, entry := range fl.Entries {
		entry.BasePath = localName
	}
	return nil
}

func (fl *FileList) GenerateFileList(outChan chan *FileEntry, flags uint32) error {
	for _, entry := range fl.Entries {
		if outChan != nil {
			outChan <- entry
		}
	}
	if outChan != nil {
		close(outChan)
	}
	return nil
}

func (fl *FileList) SendFileList(w io.Writer) error {
	for _, entry := range fl.Entries {
		if err := entry.WriteTo(w); err != nil {
			return err
		}
	}
	return nil
}

func (fl *FileList) ReceiveFileList(r io.Reader) error {
	for {
		entry := &FileEntry{}
		if err := entry.ReadFrom(r); err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
		fl.Add(entry)
	}
	return nil
}

func (entry *FileEntry) WriteTo(w io.Writer) error {
	var buf [32]byte

	binary.LittleEndian.PutUint32(buf[0:4], uint32(entry.FileType))
	binary.LittleEndian.PutUint64(buf[4:12], uint64(entry.Size))
	modTime := entry.Mtime.Unix()
	binary.LittleEndian.PutUint32(buf[12:16], uint32(modTime))
	binary.LittleEndian.PutUint32(buf[16:20], uint32(entry.Mode.Perm()))
	binary.LittleEndian.PutUint32(buf[20:24], entry.Uid)
	binary.LittleEndian.PutUint32(buf[24:28], entry.Gid)

	if _, err := w.Write(buf[:]); err != nil {
		return err
	}

	nameBytes := []byte(entry.Name)
	binary.LittleEndian.PutUint16(buf[0:2], uint16(len(nameBytes)))
	if _, err := w.Write(buf[:2]); err != nil {
		return err
	}
	if _, err := w.Write(nameBytes); err != nil {
		return err
	}

	if entry.FileType == FileTypeSymlink && entry.LinkTarget != "" {
		linkBytes := []byte(entry.LinkTarget)
		binary.LittleEndian.PutUint16(buf[0:2], uint16(len(linkBytes)))
		if _, err := w.Write(buf[:2]); err != nil {
			return err
		}
		if _, err := w.Write(linkBytes); err != nil {
			return err
		}
	}

	return nil
}

func (entry *FileEntry) ReadFrom(r io.Reader) error {
	var hdr [28]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}

	offset := 0
	entry.FileType = FileType(binary.LittleEndian.Uint32(hdr[offset:]))
	offset += 4

	entry.Size = int64(binary.LittleEndian.Uint64(hdr[offset:]))
	offset += 8

	modTime := int64(binary.LittleEndian.Uint32(hdr[offset:]))
	entry.Mtime = time.Unix(modTime, 0)
	offset += 4

	entry.Mode = os.FileMode(binary.LittleEndian.Uint32(hdr[offset:]))
	offset += 4

	entry.Uid = binary.LittleEndian.Uint32(hdr[offset:])
	offset += 4

	entry.Gid = binary.LittleEndian.Uint32(hdr[offset:])
	offset += 4

	var nameLenBuf [2]byte
	if _, err := io.ReadFull(r, nameLenBuf[:]); err != nil {
		return err
	}
	nameLen := binary.LittleEndian.Uint16(nameLenBuf[:])

	nameBuf := make([]byte, nameLen)
	if _, err := io.ReadFull(r, nameBuf); err != nil {
		return err
	}
	entry.Name = string(nameBuf)
	entry.Path = entry.Name

	if entry.FileType == FileTypeSymlink {
		var linkLenBuf [2]byte
		if _, err := io.ReadFull(r, linkLenBuf[:]); err != nil {
			return err
		}
		linkLen := binary.LittleEndian.Uint16(linkLenBuf[:])
		linkBuf := make([]byte, linkLen)
		if _, err := io.ReadFull(r, linkBuf); err != nil {
			return err
		}
		entry.LinkTarget = string(linkBuf)
	}

	return nil
}

func (fl *FileList) Sort() {
	sort.Slice(fl.Entries, func(i, j int) bool {
		return fl.Entries[i].Path < fl.Entries[j].Path
	})
}

func (fl *FileList) CalculateChecksums(dataDir string) error {
	c := checksum.New()

	for _, entry := range fl.Entries {
		if entry.FileType != FileTypeRegular {
			continue
		}

		fullPath := filepath.Join(dataDir, entry.Path)
		f, err := os.Open(fullPath)
		if err != nil {
			continue
		}
		defer f.Close()

		data := make([]byte, entry.Size)
		n, _ := f.Read(data)
		if int64(n) != entry.Size {
			continue
		}

		sum := c.MD4Sum(data)
		entry.Sum = sum[:]
	}

	return nil
}

func (fl *FileList) CountFiles() int {
	return len(fl.Entries)
}

func (fl *FileList) CountDirs() int {
	count := 0
	for _, entry := range fl.Entries {
		if entry.FileType == FileTypeDirectory {
			count++
		}
	}
	return count
}

func (fl *FileList) TotalSize() int64 {
	var total int64
	for _, entry := range fl.Entries {
		if entry.FileType == FileTypeRegular {
			total += entry.Size
		}
	}
	return total
}

type FileListDelta struct {
	OldList *FileList
	NewList *FileList
	Changes []FileChange
}

type FileChange struct {
	Type   ChangeType
	Path   string
	OldSum []byte
	NewSum []byte
}

type ChangeType int

const (
	ChangeAdd ChangeType = iota
	ChangeDelete
	ChangeModify
	ChangeKeep
)

func CompareFileLists(oldList, newList *FileList) *FileListDelta {
	delta := &FileListDelta{
		OldList: oldList,
		NewList: newList,
		Changes: make([]FileChange, 0),
	}

	oldMap := make(map[string]*FileEntry)
	for _, entry := range oldList.Entries {
		oldMap[entry.Path] = entry
	}

	newMap := make(map[string]*FileEntry)
	for _, entry := range newList.Entries {
		newMap[entry.Path] = entry
	}

	for path, newEntry := range newMap {
		oldEntry, exists := oldMap[path]
		if !exists {
			delta.Changes = append(delta.Changes, FileChange{
				Type:   ChangeAdd,
				Path:   path,
				NewSum: newEntry.Sum,
			})
		} else if !bytes.Equal(oldEntry.Sum, newEntry.Sum) {
			delta.Changes = append(delta.Changes, FileChange{
				Type:   ChangeModify,
				Path:   path,
				OldSum: oldEntry.Sum,
				NewSum: newEntry.Sum,
			})
		} else {
			delta.Changes = append(delta.Changes, FileChange{
				Type: ChangeKeep,
				Path: path,
			})
		}
	}

	for path := range oldMap {
		if _, exists := newMap[path]; !exists {
			delta.Changes = append(delta.Changes, FileChange{
				Type:   ChangeDelete,
				Path:   path,
				OldSum: oldMap[path].Sum,
			})
		}
	}

	return delta
}
