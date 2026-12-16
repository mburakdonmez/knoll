// Package clipath keeps the desktop app's bundled `knoll` on the PATH
// (Settings.install_cli) and never replaces a `knoll` it did not install.
package clipath

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// States of Status.State.
const (
	StateInstalled   = "installed"   // knoll is at Path (ours, or the package's)
	StateRemoved     = "removed"     // install_cli is off and nothing of the app's is left
	StateConflict    = "conflict"    // a knoll the app did not install is in the way
	StateUnsupported = "unsupported" // this build of the app has no bundled knoll
	StateError       = "error"
	StatePending     = "pending" // the app has not checked yet
)

// Status is GET /api/v1/desktop/cli, served by the desktop app.
type Status struct {
	Enabled  bool   `json:"enabled"`
	State    string `json:"state"`
	Path     string `json:"path,omitempty"`      // where the command is (or would be)
	Target   string `json:"target,omitempty"`    // the binary Path runs
	PathNote string `json:"path_note,omitempty"` // what the user still has to do, or what changed in the PATH
	Message  string `json:"message"`
}

// Options describe this machine. DetectOptions fills them; tests set them.
type Options struct {
	GOOS   string // darwin, linux, windows
	Source string // the knoll binary inside the app; "" when the app has none
	Home   string // user home directory

	// macOS and Linux.
	PathEnv        string // the PATH a new terminal gets (os.PathListSeparator separated)
	SystemBinDir   string // macOS: /usr/local/bin, used when writable and on PathEnv; "" to skip
	CopyDir        string // Linux AppImage: Source is copied here and the link points to the copy
	PackageManaged bool   // Linux package: /usr/bin/knoll comes from the package
	PackagePath    string // the package's knoll (default /usr/bin/knoll)

	// Windows.
	LocalAppData string  // %LOCALAPPDATA%
	UserEnv      UserEnv // the user's PATH (registry HKCU\Environment)
}

// UserEnv reads and writes the user's persistent PATH (Windows).
type UserEnv interface {
	Path() (string, error) // "" when the user has no PATH value
	SetPath(value string) error
}

// Apply installs (enabled) or uninstalls (not enabled) the command and
// returns the result. It is idempotent: a second call changes nothing.
func Apply(o Options, enabled bool) Status {
	var st Status
	switch {
	case o.GOOS == "windows":
		st = applyWindows(o, enabled)
	case o.PackageManaged:
		p := o.PackagePath
		if p == "" {
			p = "/usr/bin/knoll"
		}
		st = Status{State: StateInstalled, Path: p, Target: p, Message: "The Knoll package installs the knoll command at " + p + "."}
		if !enabled {
			st.Message += " Remove the package to remove it."
		}
	default:
		st = applyUnix(o, enabled)
	}
	st.Enabled = enabled
	return st
}

func errorStatus(path string, err error) Status {
	return Status{State: StateError, Path: path, Message: "Cannot update the knoll command: " + err.Error()}
}

// sameFile reports whether a and b have the same bytes.
func sameFile(a, b string) (bool, error) {
	sa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	sb, err := os.Stat(b)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if sa.Size() != sb.Size() {
		return false, nil
	}
	ha, err := fileHash(a)
	if err != nil {
		return false, err
	}
	hb, err := fileHash(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ha, hb), nil
}

func fileHash(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// copyExecutable copies src to dst through a temporary file in dst's
// directory, so a reader never sees half a file. When dst is busy (a running
// knoll.exe on Windows cannot be replaced), it is first renamed aside.
func copyExecutable(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".knoll-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err == nil {
		return nil
	}
	old := dst + ".old"
	os.Remove(old)
	if err := os.Rename(dst, old); err != nil {
		return fmt.Errorf("replace %s: %w", dst, err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	os.Remove(old) // fails while the old copy still runs; the next update removes it
	return nil
}
