package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// previousFile is where an update leaves the knoll that it replaced, "" when it leaves none. It is next to the binary, so
// that each Knoll that runs this binary finds it, also with another home. Homebrew cleans its folders, so there it is in home.
func (p Plan) previousFile(home string) string {
	switch {
	case p.Kind == KindBrewFormula:
		return Backup(filepath.Join(home, "updates", "knoll"))
	case p.Kind == KindCLI && p.Method != model.UpdateMethodSystem:
		return Backup(p.Target)
	}
	return ""
}

// wayBack is the version that takes over when version to does not start, and its file ("": the files on the disk, of
// version disk). The version that runs comes first, then a newer kept one, then the disk. An older kept one is the last
// choice: a relay does not start with the database of a newer version. It is version to when no other version is there.
func (p Plan) wayBack(home string, runs, disk, to Version) (v Version, file string) {
	if disk == runs {
		return disk, ""
	}
	file = p.previousFile(home)
	if v, ok := fileVersion(file); ok && v != to && (disk == to || v.Compare(runs) >= 0) {
		return v, file
	}
	return disk, ""
}

// diskVersion is the version of the files that an update of p replaces, from the release mark of their knoll. ok is false
// without a readable one: a development build, or an AppImage (its files are compressed).
func (p Plan) diskVersion() (v Version, ok bool) {
	switch p.Kind {
	case KindAppImage:
		return Version{}, false
	case KindMacApp, KindBrewCask:
		return fileVersion(filepath.Join(p.Target, "Contents", "Resources", "bin", "knoll"))
	case KindWindowsPortable:
		return fileVersion(filepath.Join(p.Target, "knoll.exe"))
	case KindBrewFormula:
		return fileVersion(p.Brew.FormulaBin())
	}
	return fileVersion(p.Target)
}

func fileVersion(path string) (v Version, ok bool) {
	s, err := BinaryVersion(path)
	if err != nil {
		return Version{}, false
	}
	return ParseVersion(s)
}

// findWayBack reads the version on the disk (u.disk) and finds what runs when the new version does not start (u.back; u.to
// when no other version is there). A file without a readable version counts as the version that asked.
func (u *Updater) findWayBack() {
	r := u.Req
	u.disk = u.from
	if v, ok := u.plan().diskVersion(); ok && hasBackup(r) {
		u.disk = v
	}
	if r.PID == 0 { // `knoll update` updates the version on the disk, not the one of its own process
		u.from, u.Req.From = u.disk, u.disk.String()
	}
	u.back, u.backFile = u.plan().wayBack(u.Home, u.from, u.disk, u.to)
}

// saveBackup keeps a copy of the files on the disk, then of u.backFile, which the update of another home can replace. The
// update needs only the first copy, so it comes first when the space is low.
func (u *Updater) saveBackup(ctx context.Context) error {
	u.findWayBack() // again: the files can change while the app quits
	r := u.Req
	if isSystem(r) {
		return u.systemBackup(ctx) // next to the target, as root
	}
	dir := BackupDir(u.Home)
	err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700))
	if !r.Installed { // else the disk has the new version
		if err == nil {
			err = u.saveDisk(ctx, dir)
		}
		if err != nil {
			return err
		}
	}
	if u.backFile != "" && starts(r) {
		u.saveKept(ctx, filepath.Join(dir, ".previous"))
	}
	return nil
}

// saveDisk copies the files on the disk to dir. The swap of a macOS app keeps them next to the app.
func (u *Updater) saveDisk(ctx context.Context, dir string) error {
	r := u.Req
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

// saveKept copies the kept version to dst and runs it. When that is not possible, the way back is the version on the disk.
func (u *Updater) saveKept(ctx context.Context, dst string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := copyFile(u.backFile, dst, 0o755)
	if err == nil {
		err = checkVersionRun(ctx, u.Sys.Run, dst, u.back)
	}
	if err != nil {
		os.Remove(dst)
		u.note("Knoll cannot go back to the kept v%s: %v", u.back, err)
		u.back, u.backFile = u.disk, ""
		return
	}
	u.backFile = dst
	u.note("v%s is on the disk, and Knoll runs v%s: when v%s does not start, Knoll goes back to v%s", u.disk, u.Req.From, u.Req.To, u.back)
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

// keepPrevious leaves the knoll that a good update replaced as previousFile. A knoll there that still runs stays: the next
// update can need it.
func (u *Updater) keepPrevious(ctx context.Context) {
	file := u.plan().previousFile(u.Home)
	replaced, ok := fileVersion(u.backup)
	if file == "" || !ok || replaced == u.to {
		return
	}
	if kept, ok := fileVersion(file); ok {
		me, err := u.health(ctx)
		if runs, ok := ParseVersion(me.Version); err == nil && ok && runs == kept {
			return
		}
	}
	if err := replaceFile(u.backup, file, u.Req.GOOS); err != nil {
		u.Log.Warn("keep the version that the update replaced", "err", err)
	}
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
	var err error
	if goos == "windows" {
		err = replaceRunning([][2]string{{tmp, dst}})
	} else {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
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
