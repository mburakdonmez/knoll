package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// WaitFlag makes a relaunched app wait until the old process has exited.
const WaitFlag = "--wait-pid"

// Launch is a command that starts the new version, the Windows installer or the updater.
type Launch struct {
	Path string   `json:"path"`
	Args []string `json:"args,omitempty"`
	Env  []string `json:"env,omitempty"` // nil: the environment of the starting process
}

// Staged is a verified download unpacked next to its target, ready to install.
type Staged struct {
	Plan    Plan
	Version Version
	File    string // the verified download
	item    string // the new bundle, binary or AppImage beside the target
	dir     string // scratch folder to remove after install
}

// Stage unpacks the verified file next to the target and checks what it unpacked.
func (p Plan) Stage(ctx context.Context, file string, v Version) (*Staged, error) {
	s := &Staged{Plan: p, Version: v, File: file}
	var err error
	switch p.Kind {
	case KindCLI:
		err = s.stageCLI(ctx)
	case KindMacApp:
		err = s.stageMacApp(ctx)
	case KindWindowsPortable:
		err = s.stagePortable(ctx)
	case KindAppImage:
		s.item = filepath.Join(filepath.Dir(p.Target), "."+filepath.Base(p.Target)+".new")
		err = copyFile(file, s.item, 0o755)
	case KindWindowsSetup:
		s.item = file // the installer does the work when it starts
	default:
		err = fmt.Errorf("this installation (%s) cannot install updates itself", p.Kind)
	}
	if err != nil {
		s.Discard()
		return nil, err
	}
	return s, nil
}

func (s *Staged) stageCLI(ctx context.Context) error {
	name := "knoll"
	if s.Plan.GOOS == "windows" {
		name = "knoll.exe"
	}
	s.item = filepath.Join(filepath.Dir(s.Plan.Target), "."+name+".new")
	var err error
	if strings.HasSuffix(s.File, ".zip") {
		err = extractZipFile(s.File, name, s.item)
	} else {
		err = extractTarFile(s.File, name, s.item)
	}
	if err != nil {
		return err
	}
	return checkVersion(ctx, s.item, s.Version)
}

// StageSystem unpacks the new knoll of a system install to item (SystemStagePath), which this user
// owns: the root step copies it next to the target later. It checks the version like Stage.
func (p Plan) StageSystem(ctx context.Context, file string, v Version, item string) (*Staged, error) {
	s := &Staged{Plan: p, Version: v, File: file, item: item}
	err := os.MkdirAll(filepath.Dir(item), 0o700)
	if err == nil {
		err = extractTarFile(file, "knoll", item)
	}
	if err == nil {
		err = checkVersion(ctx, item, v)
	}
	if err != nil {
		s.Discard()
		return nil, err
	}
	return s, nil
}

func (s *Staged) stageMacApp(ctx context.Context) error {
	s.dir = filepath.Join(filepath.Dir(s.Plan.Target), ".Knoll-update-"+s.Version.String())
	os.RemoveAll(s.dir)
	if err := os.Mkdir(s.dir, 0o755); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "ditto", "-x", "-k", s.File, s.dir).CombinedOutput(); err != nil {
		return fmt.Errorf("unpack %s: %v: %s", filepath.Base(s.File), err, out)
	}
	apps, _ := filepath.Glob(filepath.Join(s.dir, "*.app"))
	if len(apps) != 1 {
		return fmt.Errorf("%s has %d apps, want 1", filepath.Base(s.File), len(apps))
	}
	s.item = apps[0]
	if out, err := exec.CommandContext(ctx, "codesign", "--verify", "--strict", s.item).CombinedOutput(); err != nil {
		return fmt.Errorf("the signature of the new app does not verify: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return checkVersion(ctx, filepath.Join(s.item, "Contents", "Resources", "bin", "knoll"), s.Version)
}

func (s *Staged) stagePortable(ctx context.Context) error {
	s.dir = filepath.Join(s.Plan.Target, ".update-"+s.Version.String())
	os.RemoveAll(s.dir)
	if err := extractZip(s.File, s.dir); err != nil {
		return err
	}
	for _, f := range []string{"knoll-desktop.exe", "knoll.exe"} {
		if !exists(filepath.Join(s.dir, f)) {
			return fmt.Errorf("%s has no %s", filepath.Base(s.File), f)
		}
	}
	s.item = s.dir
	return checkVersion(ctx, filepath.Join(s.dir, "knoll.exe"), s.Version)
}

// checkVersion runs bin --version: a binary that does not start, or reports
// another version, is not installed.
func checkVersion(ctx context.Context, bin string, v Version) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return fmt.Errorf("the new knoll does not run: %v", err)
	}
	got := strings.TrimSpace(string(out))
	if want := "knoll version v" + v.String(); got != want {
		return fmt.Errorf("the new knoll reports %q, want %q", got, want)
	}
	return nil
}

// Backup is where the previous app bundle stays after an update (one is kept).
func Backup(bundle string) string {
	return filepath.Join(filepath.Dir(bundle), "."+filepath.Base(bundle)+".previous")
}

// Install puts the staged version in place. The running process keeps the old files open.
func (s *Staged) Install() error {
	defer s.Discard()
	t := s.Plan.Target
	switch s.Plan.Kind {
	case KindCLI:
		if s.Plan.GOOS == "windows" {
			return replaceRunning([][2]string{{s.item, t}})
		}
		return os.Rename(s.item, t)
	case KindAppImage:
		return os.Rename(s.item, t)
	case KindMacApp:
		backup := Backup(t)
		if err := os.RemoveAll(backup); err != nil {
			return fmt.Errorf("remove the old backup %s: %w", backup, err)
		}
		if err := swapDirs(s.item, t); err == nil {
			return os.Rename(s.item, backup) // s.item now holds the old app
		}
		if err := os.Rename(t, backup); err != nil {
			return err
		}
		if err := os.Rename(s.item, t); err != nil {
			os.Rename(backup, t)
			return err
		}
		return nil
	case KindWindowsPortable:
		entries, err := os.ReadDir(s.item)
		if err != nil {
			return err
		}
		var moves [][2]string
		for _, e := range entries {
			if !e.IsDir() {
				moves = append(moves, [2]string{filepath.Join(s.item, e.Name()), filepath.Join(t, e.Name())})
			}
		}
		return replaceRunning(moves)
	case KindWindowsSetup:
		return nil
	}
	return fmt.Errorf("cannot install %s", s.Plan.Kind)
}

// replaceRunning moves each new file over its target. Windows cannot replace
// a running .exe, but it can rename it: such a file moves aside to .old.
func replaceRunning(moves [][2]string) error {
	type aside struct{ to, old string }
	var undo []aside
	rollback := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			os.Remove(undo[i].to)
			os.Rename(undo[i].old, undo[i].to)
		}
	}
	for _, m := range moves {
		from, to := m[0], m[1]
		if err := os.Rename(from, to); err == nil {
			continue
		}
		old := to + ".old"
		if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
			old = to + ".old-" + strconv.Itoa(os.Getpid()) // still in use by an earlier version
		}
		if err := os.Rename(to, old); err != nil {
			rollback()
			return fmt.Errorf("move %s aside: %w", filepath.Base(to), err)
		}
		undo = append(undo, aside{to, old})
		if err := os.Rename(from, to); err != nil {
			rollback()
			return err
		}
	}
	return nil
}

// Launch is the command that starts the installed version. relaunch false
// is an install at quit: only the Windows installer runs then, without starting the app.
func (s *Staged) Launch(pid int, args []string, relaunch bool, exeName string) (Launch, bool) {
	wait := append([]string{WaitFlag + "=" + strconv.Itoa(pid)}, args...)
	t := s.Plan.Target
	switch s.Plan.Kind {
	case KindWindowsSetup:
		a := []string{"/S"}
		if relaunch {
			a = append(a, "/RELAUNCH")
		}
		return Launch{Path: s.item, Args: append(a, "/D="+t)}, true // /D= must come last
	}
	if !relaunch {
		return Launch{}, false
	}
	switch s.Plan.Kind {
	case KindMacApp:
		return Launch{Path: filepath.Join(t, "Contents", "MacOS", exeName), Args: wait}, true
	case KindWindowsPortable:
		return Launch{Path: filepath.Join(t, "knoll-desktop.exe"), Args: wait}, true
	case KindAppImage:
		return Launch{Path: t, Args: wait}, true
	case KindCLI:
		return Launch{Path: t, Args: args}, true
	}
	return Launch{}, false
}

// Discard removes what Stage unpacked and Install did not use.
func (s *Staged) Discard() {
	if s.dir != "" {
		os.RemoveAll(s.dir)
	}
	if s.item != "" && s.item != s.File && s.Plan.Kind != KindWindowsPortable {
		os.RemoveAll(s.item)
	}
}

// Cleanup removes what earlier updates left next to the target: files moved
// aside on Windows and unpacked copies of interrupted updates. Only Knoll's own names match.
// While an updater of home runs, the unpacked copy stays: the updater installs it and then removes it.
func Cleanup(p Plan, home string) {
	var patterns []string
	unpacked := ""
	switch t, base := p.Target, filepath.Base(p.Target); p.Kind {
	case KindCLI:
		patterns, unpacked = []string{t + ".old", t + ".old-*"}, filepath.Join(filepath.Dir(t), "."+base+".new")
	case KindAppImage:
		unpacked = filepath.Join(filepath.Dir(t), "."+base+".new")
	case KindMacApp:
		unpacked = filepath.Join(filepath.Dir(t), ".Knoll-update-*")
	case KindWindowsPortable, KindWindowsSetup:
		patterns, unpacked = []string{filepath.Join(t, "*.exe.old"), filepath.Join(t, "*.exe.old-*")}, filepath.Join(t, ".update-*")
	}
	if !UpdaterRunning(home) {
		patterns = append(patterns, unpacked)
	}
	for _, pattern := range patterns {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			os.RemoveAll(m) // a file still in use stays until the next start
		}
	}
}

// TakeWaitFlag removes --wait-pid=N from args.
func TakeWaitFlag(args []string) (pid int, rest []string) {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, WaitFlag+"="); ok {
			if n, err := strconv.Atoi(v); err == nil {
				pid = n
				continue
			}
		}
		rest = append(rest, a)
	}
	return pid, rest
}

// copyFile copies from to to. After an error, no partial copy stays.
func copyFile(from, to string, mode os.FileMode) (err error) {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(to)
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(to, mode)
}

// extractTarFile writes the file named name (at any depth) of a .tar.gz to dst.
func extractTarFile(archive, name, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("%s has no %s", filepath.Base(archive), name)
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg && filepath.Base(h.Name) == name {
			return writeFile(dst, tr, 0o755)
		}
	}
}

// extractZipFile writes the file named name (at any depth) of a .zip to dst.
func extractZipFile(archive, name, dst string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		if !zf.FileInfo().IsDir() && filepath.Base(zf.Name) == name {
			r, err := zf.Open()
			if err != nil {
				return err
			}
			defer r.Close()
			return writeFile(dst, r, 0o755)
		}
	}
	return fmt.Errorf("%s has no %s", filepath.Base(archive), name)
}

// extractZip unpacks the regular files of a .zip into dir.
func extractZip(archive, dir string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(zf.Name))
		if !strings.HasPrefix(dst, filepath.Clean(dir)+string(filepath.Separator)) {
			return fmt.Errorf("%s: unsafe path %q", filepath.Base(archive), zf.Name)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		r, err := zf.Open()
		if err != nil {
			return err
		}
		err = writeFile(dst, r, 0o755)
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func writeFile(dst string, r io.Reader, mode os.FileMode) error {
	os.Remove(dst)
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}
