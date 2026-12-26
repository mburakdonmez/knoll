// Package configfile reads and updates $KNOLL_HOME/config.json. Several
// parts of knoll own keys in the same file; Update changes only the keys
// its callback touches and keeps every other key as it is.
package configfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// mu serializes read-merge-write cycles inside one process.
var mu sync.Mutex

// Path is $home/config.json.
func Path(home string) string { return filepath.Join(home, "config.json") }

// Read returns the keys of config.json; a missing or empty file has none.
func Read(home string) (map[string]json.RawMessage, error) { return ReadFile(Path(home)) }

// ReadFile returns the keys of the JSON object file at path; a missing or
// empty file has none.
func ReadFile(path string) (map[string]json.RawMessage, error) {
	mu.Lock()
	defer mu.Unlock()
	return read(path)
}

func read(path string) (map[string]json.RawMessage, error) {
	raw := map[string]json.RawMessage{}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return raw, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	if strings.TrimSpace(string(b)) == "" {
		return raw, nil
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if raw == nil { // the file is the word null
		raw = map[string]json.RawMessage{}
	}
	return raw, nil
}

// Get decodes one key into v; ok is false when the key is absent.
func Get(home, key string, v any) (ok bool, err error) {
	raw, err := Read(home)
	if err != nil {
		return false, err
	}
	b, found := raw[key]
	if !found {
		return false, nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return true, fmt.Errorf("config key %q: %w", key, err)
	}
	return true, nil
}

// Set writes one key; a nil v deletes it.
func Set(home, key string, v any) error {
	return Update(home, func(raw map[string]json.RawMessage) error {
		if v == nil {
			delete(raw, key)
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		raw[key] = b
		return nil
	})
}

// Update reads config.json, lets fn change the key map, and writes the
// result atomically with mode 0600 (the file holds tokens). An exclusive
// lock on config.json.lock serializes writers across processes.
func Update(home string, fn func(raw map[string]json.RawMessage) error) error {
	return UpdateFile(Path(home), fn)
}

// UpdateFile is Update for any JSON object file: lock path+".lock", read,
// let fn change the key map, write atomically with mode 0600.
func UpdateFile(path string, fn func(raw map[string]json.RawMessage) error) error {
	mu.Lock()
	defer mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create home: %w", err)
	}
	lf, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open %s lock: %w", filepath.Base(path), err)
	}
	defer lf.Close()
	if err := lockFile(lf); err != nil {
		return fmt.Errorf("lock %s: %w", filepath.Base(path), err)
	}
	defer unlockFile(lf)
	raw, err := read(path)
	if err != nil {
		return err
	}
	if err := fn(raw); err != nil {
		return err
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomic(path, append(out, '\n'), 0o600)
}

// ErrLocked is a TryLock of a file that is locked already, by this process or by another one.
var ErrLocked = errors.New("the file is locked")

// TryLock takes the lock of the operating system on the file at path, or returns ErrLocked at once. It makes the file
// when it is missing. The lock ends with unlock or with the end of this process, and a child process does not get it.
// Do not remove the file: another process could then lock a new file at the same path.
func TryLock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err == nil {
		f.Chmod(0o644) // whatever the umask is: another user must be able to open the file. Only a file made here changes
	} else if errors.Is(err, fs.ErrExist) {
		f, err = os.OpenFile(path, os.O_RDWR, 0)
	}
	if errors.Is(err, fs.ErrPermission) {
		f, err = os.Open(path) // the file of another user, for example of root after a sudo: a lock needs no write access
	}
	if err != nil {
		return nil, err
	}
	if err := tryLockFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		unlockFile(f)
		f.Close()
	}, nil
}

// WriteAtomic writes data to a temporary file and renames it over path.
func WriteAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
