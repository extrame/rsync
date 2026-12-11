package rsync

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// readFilesFrom 读取 --files-from 指定的文件列表，对齐 C rsync io.c:read_line
// 的语义（RL_DUMP_COMMENTS + RL_EOL_NULLS）：
//   - from0=true 时以 NUL 分隔；否则按行（\n / \r\n）
//   - 跳过空行与 '#' / ';' 开头的注释行
//   - 清洗路径（去掉 ./、重复 /、尾部 /），拒绝含 ".." 的越界路径
//   - 保留顺序
//
// 返回的路径是相对 source 根的 Unix 风格路径，与 flist 条目名一致。
func readFilesFrom(path string, from0 bool) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open files-from %s: %w", path, err)
	}
	defer f.Close()

	var names []string
	if from0 {
		data, err := io.ReadAll(f)
		if err != nil {
			return nil, fmt.Errorf("read files-from %s: %w", path, err)
		}
		for _, raw := range strings.Split(string(data), "\x00") {
			if name, ok := cleanFilesFromName(raw); ok {
				names = append(names, name)
			}
		}
		return names, nil
	}

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if name, ok := cleanFilesFromName(sc.Text()); ok {
			names = append(names, name)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read files-from %s: %w", path, err)
	}
	return names, nil
}

// cleanFilesFromName 清洗单行 files-from 条目。返回 (name, ok)，
// ok=false 表示空行/注释/非法路径，应跳过。
func cleanFilesFromName(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, ";") {
		return "", false
	}
	// 拒绝 ".." 路径段（对齐 rsync "found .. dir in relative path"）。
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", false
		}
	}
	// 去 ./、重复 /；保留相对路径语义。
	cleaned := filepath.ToSlash(filepath.Clean(s))
	if cleaned == "." || cleaned == "" {
		return "", false
	}
	return cleaned, true
}

// FilesFrom 是 --files-from 的已解析配置。Names 为清洗后的相对路径列表，
// Allow 是含隐含父目录的白名单集合；未启用时 Enabled() 为 false。
type FilesFrom struct {
	Path  string
	From0 bool
	Names []string
	Allow map[string]bool
}

func (f FilesFrom) Enabled() bool { return f.Path != "" }

// LoadFilesFrom 读取并解析 --files-from 文件，构建白名单（含隐含父目录）。
func LoadFilesFrom(path string, from0 bool) (FilesFrom, error) {
	f := FilesFrom{Path: path, From0: from0}
	if path == "" {
		return f, nil
	}
	names, err := readFilesFrom(path, from0)
	if err != nil {
		return f, err
	}
	f.Names = names
	f.Allow = filesFromFilter(names)
	return f, nil
}

// filesFromFilter 把 files-from 列表（含隐含父目录）整理成名字集合，
// 用于从已收集的 flist 中筛选条目。
//
// rsync 的 --files-from 隐含 --relative（子路径带父目录），且会自动发送
// 列表各项的各级父目录（implied dirs）。这里把每个名字的所有祖先目录
// 一并加入集合，确保目标端能建立目录结构。
func filesFromFilter(names []string) map[string]bool {
	set := make(map[string]bool, len(names)*2)
	for _, name := range names {
		set[name] = true
		// 加入所有祖先目录（如 a/b/c -> a, a/b）。
		parts := strings.Split(name, "/")
		for i := 1; i < len(parts); i++ {
			set[strings.Join(parts[:i], "/")] = true
		}
	}
	return set
}

// filterEntriesByFilesFrom 按 files-from 白名单过滤 FileToSend 列表。
// 顶层 "." 目录条目始终保留（传输根）。
func filterEntriesByFilesFrom(files []FileToSend, allow map[string]bool) []FileToSend {
	if allow == nil {
		return files
	}
	out := files[:0]
	for _, file := range files {
		if file.Name == "." || allow[file.Name] {
			out = append(out, file)
		}
	}
	return out
}
