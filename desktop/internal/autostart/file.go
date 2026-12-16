package autostart

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// syncFile makes the file entry at path match enabled. It changes only a
// file that ours accepts. userOff (optional) reports an own file that the
// user turned off outside Knoll: the file stays as it is.
func syncFile(path, want string, ours, userOff func([]byte) bool, enabled bool) (string, error) {
	cur, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	switch {
	case exists && !ours(cur):
		if enabled {
			return StateConflict, nil
		}
		return StateOff, nil
	case !enabled:
		if exists {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
		}
		return StateOff, nil
	case exists && userOff != nil && userOff(cur):
		return StateUserOff, nil
	case exists && string(cur) == want:
		return StateOn, nil
	}
	if err := writeFile(path, want); err != nil {
		return "", err
	}
	return StateOn, nil
}

// writeFile writes through a temporary file, so a reader never sees half a file.
func writeFile(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".knoll-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
