package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// saveBackup keeps a copy of the old version in BackupDir (the swap of a macOS app keeps it next to the app).
func (u *Updater) saveBackup(ctx context.Context) error {
	r := u.Req
	if isSystem(r) {
		return u.systemBackup(ctx) // next to the target, as root
	}
	dir := BackupDir(u.Home)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	switch r.Kind {
	case KindMacApp:
		u.backup = Backup(r.Target) // Staged.Install moves the old app there
		return nil
	case KindBrewCask:
		dst := filepath.Join(dir, filepath.Base(r.Target))
		u.note("Copying %s to %s", r.Target, dst)
		if err := runTail(ctx, u.Sys.Run, Command{Path: "/usr/bin/ditto", Args: []string{r.Target, dst}}, u.line); err != nil {
			return err
		}
		u.backup = dst
	case KindBrewFormula:
		bin, err := filepath.EvalSymlinks(r.Brew.FormulaBin())
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, "knoll")
		if err := copyFile(bin, dst, 0o755); err != nil {
			return err
		}
		u.backup = dst
	case KindCLI, KindAppImage:
		dst := filepath.Join(dir, filepath.Base(r.Target))
		if err := copyFile(r.Target, dst, 0o755); err != nil {
			return err
		}
		u.backup = dst
	case KindWindowsPortable:
		dst := filepath.Join(dir, "app")
		if err := copyDirFiles(r.Target, dst); err != nil {
			return err
		}
		u.backup = dst
	default:
		return fmt.Errorf("no backup for %s", r.Kind)
	}
	return nil
}

// restore puts the kept copy back in place of the new version.
func (u *Updater) restore(ctx context.Context) error {
	r := u.Req
	if isSystem(r) {
		return u.systemRestore(ctx)
	}
	switch r.Kind {
	case KindMacApp:
		if !exists(u.backup) {
			return fmt.Errorf("%s is missing", u.backup)
		}
		if err := swapDirs(u.backup, r.Target); err == nil {
			return nil // the new app is now in the backup place; the next update replaces it
		}
		if err := os.RemoveAll(r.Target); err != nil {
			return err
		}
		return os.Rename(u.backup, r.Target)
	case KindBrewCask:
		if u.app != "" && u.app != r.Target && filepath.Base(u.app) == filepath.Base(r.Target) {
			os.RemoveAll(u.app) // brew put the new app in another appdir
		}
		if err := os.RemoveAll(r.Target); err != nil {
			return err
		}
		u.note("Copying %s back to %s", u.backup, r.Target)
		return runTail(ctx, u.Sys.Run, Command{Path: "/usr/bin/ditto", Args: []string{u.backup, r.Target}}, u.line)
	case KindBrewFormula:
		bin, err := filepath.EvalSymlinks(r.Brew.FormulaBin())
		if err != nil {
			return err
		}
		return replaceFile(u.backup, bin, r.GOOS)
	case KindCLI, KindAppImage:
		return replaceFile(u.backup, r.Target, r.GOOS)
	case KindWindowsPortable:
		entries, err := os.ReadDir(u.backup)
		if err != nil {
			return err
		}
		var moves [][2]string
		for _, e := range entries {
			moves = append(moves, [2]string{filepath.Join(u.backup, e.Name()), filepath.Join(r.Target, e.Name())})
		}
		return replaceRunning(moves)
	}
	return fmt.Errorf("no rollback for %s", r.Kind)
}

// removeBackup deletes the copy in BackupDir (the copy of a system install next to it). The old macOS app stays next to the new one.
func (u *Updater) removeBackup() {
	if isSystem(u.Req) {
		u.dropSystemBackup()
	}
	if err := os.RemoveAll(BackupDir(u.Home)); err != nil {
		u.Log.Warn("remove the backup", "err", err)
	}
}

// stopApp ends the new app that did not answer, so that the old one can take its place and start.
func (u *Updater) stopApp(ctx context.Context) {
	r := u.Req
	run := func(c Command) error { return u.Sys.Run(ctx, c, nil) }
	if r.GOOS == "windows" {
		run(Command{Path: "taskkill", Args: []string{"/F", "/IM", "knoll-desktop.exe"}})
		return
	}
	pattern := regexp.QuoteMeta(r.Target)
	if r.GOOS == "darwin" {
		pattern = regexp.QuoteMeta(filepath.Join(r.Target, "Contents", "MacOS") + "/")
	}
	u.note("Stopping v%s", r.To)
	run(Command{Path: "/usr/bin/pkill", Args: []string{"-TERM", "-f", pattern}})
	for range 20 {
		if run(Command{Path: "/usr/bin/pgrep", Args: []string{"-f", pattern}}) != nil {
			return // exit 1: no process matches
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
	run(Command{Path: "/usr/bin/pkill", Args: []string{"-KILL", "-f", pattern}})
}

// replaceFile puts a copy of src in place of dst in one step.
func replaceFile(src, dst, goos string) error {
	tmp := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".rollback")
	if err := copyFile(src, tmp, 0o755); err != nil {
		return err
	}
	if goos == "windows" {
		return replaceRunning([][2]string{{tmp, dst}})
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// copyDirFiles copies the regular files of dir (not its folders) into dst.
func copyDirFiles(dir, dst string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.Type().IsRegular() {
			errs = append(errs, copyFile(filepath.Join(dir, e.Name()), filepath.Join(dst, e.Name()), 0o755))
		}
	}
	return errors.Join(errs...)
}
