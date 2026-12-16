package clipath

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ZprofileMarker ends the one line the app adds to ~/.zprofile.
const ZprofileMarker = "# added by the Knoll app (install_cli)"

const zprofileLine = `export PATH="$HOME/.local/bin:$PATH" ` + ZprofileMarker

// bundledMac matches the knoll inside any copy of Knoll.app, so a link
// made by an app that has since moved still counts as the app's.
var bundledMac = regexp.MustCompile(`/Knoll[^/]*\.app/Contents/Resources/bin/knoll$`)

type owner int

const (
	absent owner = iota
	ours
	foreign
)

// linkOwner tells who made the file at p.
func linkOwner(o Options, p, target string) (owner, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return absent, nil
	}
	if err != nil {
		return foreign, err
	}
	if fi.Mode()&fs.ModeSymlink == 0 {
		return foreign, nil
	}
	dest, err := os.Readlink(p)
	if err != nil {
		return foreign, err
	}
	if !filepath.IsAbs(dest) {
		dest = filepath.Join(filepath.Dir(p), dest)
	}
	dest = filepath.Clean(dest)
	switch {
	case dest == filepath.Clean(target), o.Source != "" && dest == filepath.Clean(o.Source):
		return ours, nil
	case o.CopyDir != "" && dest == filepath.Join(o.CopyDir, "knoll"):
		return ours, nil
	case o.GOOS == "darwin" && bundledMac.MatchString(dest):
		return ours, nil
	}
	return foreign, nil
}

func onPath(pathEnv, dir string) bool {
	dir = filepath.Clean(dir)
	for _, d := range filepath.SplitList(pathEnv) {
		if d != "" && filepath.Clean(d) == dir {
			return true
		}
	}
	return false
}

func dirWritable(dir string) bool {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	f, err := os.CreateTemp(dir, ".knoll-write-test-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

func applyUnix(o Options, enabled bool) Status {
	localBin := filepath.Join(o.Home, ".local", "bin")
	dirs := []string{localBin}
	if o.SystemBinDir != "" {
		dirs = append([]string{o.SystemBinDir}, dirs...)
	}
	target := o.Source
	if o.CopyDir != "" {
		target = filepath.Join(o.CopyDir, "knoll")
	}
	if !enabled {
		return uninstallUnix(o, dirs, target, localBin)
	}
	if o.Source == "" {
		return Status{State: StateUnsupported, Message: "This build of the app has no knoll command inside."}
	}

	owners := make([]owner, len(dirs))
	keep := -1
	for i, d := range dirs {
		p := filepath.Join(d, "knoll")
		w, err := linkOwner(o, p, target)
		if err != nil {
			return errorStatus(p, err)
		}
		owners[i] = w
		if w == foreign {
			return Status{State: StateConflict, Path: p, Message: fmt.Sprintf(
				"%s was not installed by the Knoll app, so the app leaves it as is. Remove it to let the app manage the knoll command.", p)}
		}
		if w == ours && keep < 0 {
			keep = i
		}
	}
	if keep < 0 {
		keep = len(dirs) - 1 // ~/.local/bin
		if o.SystemBinDir != "" && onPath(o.PathEnv, o.SystemBinDir) && dirWritable(o.SystemBinDir) {
			keep = 0
		}
	}
	for i, d := range dirs {
		if i != keep && owners[i] == ours {
			os.Remove(filepath.Join(d, "knoll"))
		}
	}

	if o.CopyDir != "" {
		same, err := sameFile(o.Source, target)
		if err != nil {
			return errorStatus(target, err)
		}
		if !same {
			if err := copyExecutable(o.Source, target); err != nil {
				return errorStatus(target, err)
			}
		}
	}
	link := filepath.Join(dirs[keep], "knoll")
	if err := ensureSymlink(link, target); err != nil {
		return errorStatus(link, err)
	}
	st := Status{State: StateInstalled, Path: link, Target: target, Message: "The knoll command is installed at " + link + "."}

	switch {
	case dirs[keep] != localBin || onPath(o.PathEnv, localBin):
		if first := firstOnPath(o.PathEnv, "knoll"); first != "" && filepath.Clean(first) != link {
			st.PathNote = first + " comes first on the PATH, so terminals run that knoll."
		}
	case o.GOOS == "darwin":
		added, err := ensureZprofile(o.Home)
		if err != nil {
			return errorStatus(link, err)
		}
		st.PathNote = "~/.local/bin is on the PATH through ~/.zprofile. Open a new terminal to use knoll."
		if added {
			st.PathNote = "Added ~/.local/bin to the PATH in ~/.zprofile. Open a new terminal to use knoll."
		}
	default:
		st.PathNote = "~/.local/bin is not on your PATH. Add it in your shell profile to use knoll."
	}
	return st
}

func uninstallUnix(o Options, dirs []string, target, localBin string) Status {
	st := Status{State: StateRemoved, Path: filepath.Join(localBin, "knoll"), Message: "The app keeps no knoll command on the PATH."}
	for _, d := range dirs {
		p := filepath.Join(d, "knoll")
		w, err := linkOwner(o, p, target)
		if err != nil {
			return errorStatus(p, err)
		}
		switch w {
		case ours:
			if err := os.Remove(p); err != nil {
				return errorStatus(p, err)
			}
		case foreign:
			st.Path = p
			st.Message = p + " was not installed by the Knoll app and stays."
		}
	}
	if o.CopyDir != "" {
		if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errorStatus(target, err)
		}
		os.Remove(o.CopyDir)               // only when empty
		os.Remove(filepath.Dir(o.CopyDir)) // only when empty
	}
	if o.GOOS == "darwin" {
		if err := removeZprofile(o.Home); err != nil {
			return errorStatus(filepath.Join(o.Home, ".zprofile"), err)
		}
	}
	return st
}

// ensureSymlink makes link point to target, replacing an older link atomically.
func ensureSymlink(link, target string) error {
	if cur, err := os.Readlink(link); err == nil && cur == target {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	tmp := link + ".knoll-tmp"
	os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func firstOnPath(pathEnv, name string) string {
	for _, d := range filepath.SplitList(pathEnv) {
		if d == "" {
			continue
		}
		p := filepath.Join(d, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// ensureZprofile adds zprofileLine to ~/.zprofile once. It reports whether it wrote the file.
func ensureZprofile(home string) (bool, error) {
	p := filepath.Join(home, ".zprofile")
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if strings.Contains(string(b), ZprofileMarker) {
		return false, nil
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return false, err
	}
	line := zprofileLine + "\n"
	if len(b) > 0 && b[len(b)-1] != '\n' {
		line = "\n" + line
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		return false, err
	}
	return true, f.Close()
}

// removeZprofile deletes the lines with ZprofileMarker and keeps the rest of the file as it is.
func removeZprofile(home string) error {
	p := filepath.Join(home, ".zprofile")
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real // a dotfile manager's link stays a link
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !strings.Contains(string(b), ZprofileMarker) {
		return nil
	}
	var out strings.Builder
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		if strings.Contains(sc.Text(), ZprofileMarker) {
			continue
		}
		out.WriteString(sc.Text())
		out.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		return err
	}
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	tmp := p + ".knoll-tmp"
	if err := os.WriteFile(tmp, []byte(out.String()), fi.Mode().Perm()); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
