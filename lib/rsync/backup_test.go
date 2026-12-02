package rsync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewBackupMode(t *testing.T) {
	tests := []struct {
		name                string
		enabled             bool
		dir, suffix         string
		wantEnabled         bool
		wantDir, wantSuffix string
	}{
		{"disabled", false, "", "", false, "", ""},
		{"default suffix", true, "", "", true, "", "~"},
		{"custom suffix", true, "", ".bak", true, "", ".bak"},
		{"backup-dir no suffix", true, "/backups", "", true, "/backups", ""},
		{"backup-dir with suffix", true, "/backups", ".old", true, "/backups", ".old"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := newBackupMode(tt.enabled, tt.dir, tt.suffix)
			if got.Enabled != tt.wantEnabled || got.Dir != tt.wantDir || got.Suffix != tt.wantSuffix {
				t.Fatalf("got %+v, want enabled=%v dir=%q suffix=%q", got, tt.wantEnabled, tt.wantDir, tt.wantSuffix)
			}
		})
	}
}

func TestBackupPathFor(t *testing.T) {
	// 同目录加后缀
	b := newBackupMode(true, "", "")
	if got := b.backupPathFor("sub/a.txt", "/dst/sub/a.txt", "/dst"); got != "/dst/sub/a.txt~" {
		t.Fatalf("same-dir backup = %q", got)
	}

	// 绝对 backup-dir，保留相对路径，无后缀
	b = newBackupMode(true, "/backups", "")
	if got := b.backupPathFor("sub/a.txt", "/dst/sub/a.txt", "/dst"); got != "/backups/sub/a.txt" {
		t.Fatalf("backup-dir backup = %q", got)
	}

	// 相对 backup-dir，相对 outputDir 解析，带后缀
	b = newBackupMode(true, "bak", ".old")
	if got := b.backupPathFor("sub/a.txt", "/dst/sub/a.txt", "/dst"); got != "/dst/bak/sub/a.txt.old" {
		t.Fatalf("relative backup-dir = %q", got)
	}
}

func TestBackupExisting(t *testing.T) {
	dir := t.TempDir()
	// 模拟接收端目录结构
	dst := filepath.Join(dir, "dst")
	if err := os.MkdirAll(filepath.Join(dst, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dst, "sub", "a.txt")
	if err := os.WriteFile(file, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	backupDir := filepath.Join(dir, "backups")

	tests := []struct {
		name string
		mode BackupMode
		want string // 备份后旧内容所在路径
	}{
		{"suffix", newBackupMode(true, "", ""), file + "~"},
		{"backup-dir", newBackupMode(true, backupDir, ""), filepath.Join(backupDir, "sub", "a.txt")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 每次重建源文件
			if err := os.WriteFile(file, []byte("old"), 0644); err != nil {
				t.Fatal(err)
			}
			os.RemoveAll(file + "~")
			os.RemoveAll(backupDir)

			r := &Receiver{outputDir: dst, backup: tt.mode}
			did, err := r.backupExisting("sub/a.txt", file)
			if err != nil {
				t.Fatal(err)
			}
			if !did {
				t.Fatal("expected backup to happen")
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatalf("source should be moved away, stat err=%v", err)
			}
			data, err := os.ReadFile(tt.want)
			if err != nil {
				t.Fatalf("backup not found at %s: %v", tt.want, err)
			}
			if string(data) != "old" {
				t.Fatalf("backup content = %q, want old", data)
			}
		})
	}
}

func TestBackupExistingNoopWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	os.WriteFile(file, []byte("x"), 0644)
	r := &Receiver{outputDir: dir}
	did, err := r.backupExisting("a.txt", file)
	if err != nil || did {
		t.Fatalf("disabled backup: did=%v err=%v", did, err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("source should remain: %v", err)
	}
}

func TestBackupExistingMissingSource(t *testing.T) {
	dir := t.TempDir()
	r := &Receiver{outputDir: dir, backup: newBackupMode(true, "", "")}
	did, err := r.backupExisting("none.txt", filepath.Join(dir, "none.txt"))
	if err != nil || did {
		t.Fatalf("missing source: did=%v err=%v", did, err)
	}
}
