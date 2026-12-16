package clipath

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// MarkerName is the file next to %LOCALAPPDATA%\Knoll\bin\knoll.exe that
// says the app installed it.
const MarkerName = "knoll-desktop.json"

type marker struct {
	Source    string `json:"source"`
	AddedPath bool   `json:"added_path"` // the app put the directory in the user PATH
}

// WindowsBinDir is %LOCALAPPDATA%\Knoll\bin.
func WindowsBinDir(localAppData string) string {
	return filepath.Join(localAppData, "Knoll", "bin")
}

func readMarker(p string) (marker, bool, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return marker{}, false, nil
	}
	if err != nil {
		return marker{}, false, err
	}
	var m marker
	if err := json.Unmarshal(b, &m); err != nil {
		return marker{}, true, nil // a damaged marker still marks the app's copy
	}
	return m, true, nil
}

func writeMarker(p string, m marker) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// pathEntries splits a Windows PATH value; empty entries are dropped.
func pathEntries(v string) []string {
	var out []string
	for _, e := range strings.Split(v, ";") {
		if strings.TrimSpace(e) != "" {
			out = append(out, e)
		}
	}
	return out
}

func samePathEntry(a, b string) bool {
	norm := func(s string) string {
		return strings.ToLower(strings.TrimRight(strings.TrimSpace(strings.Trim(s, `"`)), `\/`))
	}
	return norm(a) == norm(b)
}

func applyWindows(o Options, enabled bool) Status {
	if o.LocalAppData == "" {
		return errorStatus("", errors.New("LOCALAPPDATA is not set"))
	}
	if o.UserEnv == nil {
		return errorStatus("", errors.New("no access to the user PATH"))
	}
	dir := WindowsBinDir(o.LocalAppData)
	exe := filepath.Join(dir, "knoll.exe")
	markerPath := filepath.Join(dir, MarkerName)
	m, marked, err := readMarker(markerPath)
	if err != nil {
		return errorStatus(exe, err)
	}
	_, statErr := os.Stat(exe)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return errorStatus(exe, statErr)
	}
	if exists && !marked {
		msg := fmt.Sprintf("%s was not installed by the Knoll app, so the app leaves it as is.", exe)
		if enabled {
			return Status{State: StateConflict, Path: exe, Message: msg + " Remove it to let the app manage the knoll command."}
		}
		return Status{State: StateRemoved, Path: exe, Message: msg}
	}
	if !enabled {
		return uninstallWindows(o, dir, exe, markerPath, m, marked)
	}
	if o.Source == "" {
		return Status{State: StateUnsupported, Message: "This build of the app has no knoll command inside."}
	}

	same, err := sameFile(o.Source, exe)
	if err != nil {
		return errorStatus(exe, err)
	}
	if !same {
		// The marker goes first: a copy without a marker would look like someone else's.
		m.Source = o.Source
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errorStatus(exe, err)
		}
		if err := writeMarker(markerPath, m); err != nil {
			return errorStatus(exe, err)
		}
		if err := copyExecutable(o.Source, exe); err != nil {
			return errorStatus(exe, err)
		}
	}

	cur, err := o.UserEnv.Path()
	if err != nil {
		return errorStatus(exe, err)
	}
	st := Status{State: StateInstalled, Path: exe, Target: exe, Message: "The knoll command is installed at " + exe + "."}
	entries := pathEntries(cur)
	found := false
	for _, e := range entries {
		if samePathEntry(e, dir) {
			found = true
			break
		}
	}
	if !found {
		if err := o.UserEnv.SetPath(strings.Join(append(entries, dir), ";")); err != nil {
			return errorStatus(exe, err)
		}
		st.PathNote = "Added " + dir + " to your PATH. Open a new terminal to use knoll."
	}
	if (!found && !m.AddedPath) || m.Source != o.Source {
		m.AddedPath = m.AddedPath || !found
		m.Source = o.Source
		if err := writeMarker(markerPath, m); err != nil {
			return errorStatus(exe, err)
		}
	}
	return st
}

func uninstallWindows(o Options, dir, exe, markerPath string, m marker, marked bool) Status {
	st := Status{State: StateRemoved, Path: exe, Message: "The app keeps no knoll command on the PATH."}
	if !marked {
		return st
	}
	if err := os.Remove(exe); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errorStatus(exe, err)
	}
	os.Remove(exe + ".old")
	if m.AddedPath {
		cur, err := o.UserEnv.Path()
		if err != nil {
			return errorStatus(exe, err)
		}
		entries := pathEntries(cur)
		kept := entries[:0:0]
		for _, e := range entries {
			if !samePathEntry(e, dir) {
				kept = append(kept, e)
			}
		}
		if len(kept) != len(entries) {
			if err := o.UserEnv.SetPath(strings.Join(kept, ";")); err != nil {
				return errorStatus(exe, err)
			}
		}
	}
	if err := os.Remove(markerPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errorStatus(exe, err)
	}
	os.Remove(dir)               // only when empty
	os.Remove(filepath.Dir(dir)) // %LOCALAPPDATA%\Knoll, only when empty
	return st
}
