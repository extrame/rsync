package wrapper

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type Error struct {
	Code    int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("rsync error (code %d): %s", e.Code, e.Message)
}

type Progress struct {
	FileName         string
	TotalFiles       int
	CurrentFile     int
	TotalBytes      int64
	TransferredBytes int64
	SpeedBps        float64
	Percent         float64
}

type ProgressCallback func(*Progress)

type RsyncResult struct {
	ExitCode         int
	FilesTransferred int
	TotalBytes      int64
	TransferredBytes int64
	SpeedBps        float64
}

type Rsync struct {
	rsyncPath string
}

func New() *Rsync {
	return &Rsync{rsyncPath: findRsyncBinary()}
}

func (r *Rsync) Close() {}

func (r *Rsync) SetPath(path string) {
	r.rsyncPath = path
}

func (r *Rsync) Run(source, dest string, opts *Options) error {
	argv := BuildArgv(opts, []string{source}, dest)
	return r.exec(argv)
}

func (r *Rsync) RunMulti(sources []string, dest string, opts *Options) error {
	argv := BuildArgv(opts, sources, dest)
	return r.exec(argv)
}

func (r *Rsync) RunWithProgress(source, dest string, opts *Options, cb ProgressCallback) (*RsyncResult, error) {
	err := r.Run(source, dest, opts)
	if err != nil {
		return nil, err
	}
	return &RsyncResult{}, nil
}

func (r *Rsync) exec(argv []string) error {
	if r.rsyncPath == "" {
		return &Error{Code: 1, Message: "rsync binary not found"}
	}

	cmd := exec.Command(r.rsyncPath, argv...)
	cmd.Env = os.Environ()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	err := cmd.Run()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return &Error{Code: exit.ExitCode(), Message: err.Error()}
		}
		return &Error{Code: 1, Message: err.Error()}
	}
	return nil
}

func findRsyncBinary() string {
	searchPaths := []string{
		"./rsync",
		"../rsync",
		"../../rsync",
		"../../../rsync",
	}
	for _, p := range searchPaths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if path, err := exec.LookPath("rsync"); err == nil {
		return path
	}
	execPath, _ := os.Executable()
	if execPath != "" {
		absPath, _ := filepath.EvalSymlinks(execPath)
		rsyncPath := filepath.Join(filepath.Dir(absPath), "..", "..", "..", "rsync")
		if _, err := os.Stat(rsyncPath); err == nil {
			return rsyncPath
		}
	}
	return ""
}

func CheckAvailable() error {
	if findRsyncBinary() == "" {
		return &Error{Code: 1, Message: "rsync binary not found"}
	}
	return nil
}

func GetVersion() (string, error) {
	path := findRsyncBinary()
	if path == "" {
		return "", &Error{Code: 1, Message: "rsync binary not found"}
	}
	cmd := exec.Command(path, "--version")
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(output), "\n")
	if len(lines) > 0 {
		return lines[0], nil
	}
	return string(output), nil
}

type Options struct {
	Verbose         int
	Quiet          bool
	Archive        bool
	Recursive      bool
	Compress       bool
	Delete         bool
	Update         bool
	DryRun         bool
	Progress       bool
	Links          bool
	Perms          bool
	Times          bool
	Owner          bool
	Group          bool
	Devices        bool
	Specials       bool
	WholeFile      bool
	Checksum       bool
	Inplace        bool
	Partial        bool
	PartialDir     string
	Backup         bool
	BackupDir      string
	CopyLinks      bool
	Existing       bool
	IgnoreExisting bool
	MaxSize        string
	MinSize        string
	BwLimit        string
	Timeout        int
	Stats          bool
	ItemizeChanges bool
	Rsh            string
	Port           int
	PasswordFile   string
	Exclude        []string
	Include        []string
	ExcludeFrom    []string
	CvsExclude     bool
	FilesFrom      string
	From0          bool
}

func BuildArgv(opts *Options, sources []string, dest string) []string {
	var a []string
	a = append(a, "rsync")

	for i := 0; i < opts.Verbose; i++ {
		a = append(a, "-v")
	}
	if opts.Quiet { a = append(a, "-q") }
	if opts.DryRun { a = append(a, "-n") }
	if opts.Archive { a = append(a, "-a") }
	if opts.Recursive { a = append(a, "-r") }
	if opts.Compress { a = append(a, "-z") }
	if opts.Links { a = append(a, "-l") }
	if opts.Perms { a = append(a, "-p") }
	if opts.Times { a = append(a, "-t") }
	if opts.Owner { a = append(a, "-o") }
	if opts.Group { a = append(a, "-g") }
	if opts.Devices { a = append(a, "--devices") }
	if opts.Specials { a = append(a, "--specials") }
	if opts.Progress { a = append(a, "-P") }
	if opts.Update { a = append(a, "-u") }
	if opts.WholeFile { a = append(a, "--whole-file") }
	if opts.Checksum { a = append(a, "--checksum") }
	if opts.Inplace { a = append(a, "--inplace") }
	if opts.Delete { a = append(a, "--delete") }
	if opts.Partial { a = append(a, "--partial") }
	if opts.PartialDir != "" { a = append(a, "--partial-dir="+opts.PartialDir) }
	if opts.CopyLinks { a = append(a, "--copy-links") }
	if opts.Existing { a = append(a, "--existing") }
	if opts.IgnoreExisting { a = append(a, "--ignore-existing") }
	if opts.MaxSize != "" { a = append(a, "--max-size="+opts.MaxSize) }
	if opts.MinSize != "" { a = append(a, "--min-size="+opts.MinSize) }
	if opts.BwLimit != "" { a = append(a, "--bwlimit="+opts.BwLimit) }
	if opts.Timeout > 0 { a = append(a, "--timeout="+strconv.Itoa(opts.Timeout)) }
	if opts.Stats { a = append(a, "--stats") }
	if opts.ItemizeChanges { a = append(a, "-i") }
	for _, p := range opts.Exclude { a = append(a, "--exclude="+p) }
	for _, p := range opts.Include { a = append(a, "--include="+p) }
	for _, f := range opts.ExcludeFrom { a = append(a, "--exclude-from="+f) }
	if opts.CvsExclude { a = append(a, "--cvs-exclude") }
	if opts.FilesFrom != "" { a = append(a, "--files-from="+opts.FilesFrom) }
	if opts.From0 { a = append(a, "--from0") }
	if opts.Rsh != "" { a = append(a, "-e="+opts.Rsh) }
	if opts.Port > 0 { a = append(a, "--port="+strconv.Itoa(opts.Port)) }
	if opts.PasswordFile != "" { a = append(a, "--password-file="+opts.PasswordFile) }
	a = append(a, "--")
	a = append(a, sources...)
	a = append(a, dest)
	return a
}
