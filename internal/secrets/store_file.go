package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	fileFormat      = "knoll-secrets-key-1"
	filePlainFormat = "knoll-secrets-key-plain-1"
)

// ErrLocked means that the file store waits for its passphrase.
var ErrLocked = errors.New("the master key is sealed with a passphrase: unlock it first")

// fileStore keeps the ring in Dir/secrets.key (0600). The file kind seals it
// with AES-256-GCM under Argon2id(passphrase). The file:plain kind keeps it
// as plain JSON. Without a passphrase file the passphrase lives only in
// memory (pass): the operator types it after each start (unlock model).
type fileStore struct {
	path           string
	passphraseFile string
	plain          bool
	pass           []byte
}

type fileKey struct {
	Format     string          `json:"format"`
	KDF        string          `json:"kdf,omitempty"`
	Time       uint32          `json:"time,omitempty"`
	MemoryKiB  uint32          `json:"memory_kib,omitempty"`
	Threads    uint8           `json:"threads,omitempty"`
	Salt       []byte          `json:"salt,omitempty"`
	Nonce      []byte          `json:"nonce,omitempty"`
	Ciphertext []byte          `json:"ciphertext,omitempty"`
	Keyring    json.RawMessage `json:"keyring,omitempty"`
}

func (s *fileStore) Kind() string {
	if s.plain {
		return KindFilePlain
	}
	return KindFile
}

func (s *fileStore) Describe() string {
	switch {
	case s.plain:
		return "the file " + s.path
	case s.passphraseFile != "":
		return "the file " + s.path + " (sealed with the passphrase in " + s.passphraseFile + ")"
	}
	return "the file " + s.path + " (sealed with a passphrase that an operator types after each start)"
}

// unlockModel reports whether the passphrase comes from the operator, not a file.
func (s *fileStore) unlockModel() bool { return !s.plain && s.passphraseFile == "" }

// passphrase returns a copy of the passphrase. The caller zeroes it.
func (s *fileStore) passphrase() ([]byte, error) {
	if s.passphraseFile != "" {
		return readPassphrase(s.passphraseFile)
	}
	if len(s.pass) == 0 {
		return nil, ErrLocked
	}
	return bytes.Clone(s.pass), nil
}

// forget zeroes the passphrase in memory.
func (s *fileStore) forget() {
	Zero(s.pass)
	s.pass = nil
}

func (s *fileStore) location() string { return "file:" + filepath.Clean(s.path) }

func (s *fileStore) Load(ctx context.Context) ([]byte, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoKey
	}
	if err != nil {
		return nil, err
	}
	defer Zero(raw)
	var fk fileKey
	if err := json.Unmarshal(raw, &fk); err != nil {
		return nil, fmt.Errorf("read %s: the file is not valid JSON", s.path)
	}
	defer Zero(fk.Keyring)
	switch {
	case s.plain && fk.Format == filePlainFormat:
		if len(fk.Keyring) == 0 {
			return nil, fmt.Errorf("read %s: the file has no key ring", s.path)
		}
		return bytes.Clone(fk.Keyring), nil
	case !s.plain && fk.Format == fileFormat:
		if fk.KDF != kdfArgon2id {
			return nil, fmt.Errorf("read %s: unknown key derivation %q", s.path, fk.KDF)
		}
		pass, err := s.passphrase()
		if err != nil {
			return nil, err
		}
		defer Zero(pass)
		p := kdfParams{Time: fk.Time, MemoryKiB: fk.MemoryKiB, Threads: fk.Threads, Salt: fk.Salt}
		data, err := openWithPassphrase(p, pass, fk.Nonce, fk.Ciphertext, []byte(fileFormat))
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", s.path, err)
		}
		return data, nil
	case fk.Format == fileFormat:
		return nil, fmt.Errorf("%s holds a key sealed with a passphrase: choose the file store", s.path)
	case fk.Format == filePlainFormat:
		return nil, fmt.Errorf("%s holds a plain key: choose the file:plain store", s.path)
	}
	return nil, fmt.Errorf("read %s: unknown format %q", s.path, fk.Format)
}

func (s *fileStore) Save(ctx context.Context, data []byte) error {
	fk := fileKey{Format: filePlainFormat, Keyring: data}
	if !s.plain {
		pass, err := s.passphrase()
		if err != nil {
			return err
		}
		defer Zero(pass)
		p, err := newKDFParams()
		if err != nil {
			return err
		}
		fk = fileKey{Format: fileFormat, KDF: kdfArgon2id, Time: p.Time, MemoryKiB: p.MemoryKiB, Threads: p.Threads, Salt: p.Salt}
		fk.Nonce, fk.Ciphertext, err = sealWithPassphrase(p, pass, data, []byte(fileFormat))
		if err != nil {
			return fmt.Errorf("seal the master key: %w", err)
		}
	}
	out, err := json.Marshal(fk)
	if err != nil {
		return err
	}
	defer Zero(out)
	return writeFileAtomic(s.path, append(out, '\n'))
}

func (s *fileStore) Delete(ctx context.Context) error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// readPassphrase returns the first line of path without the line end.
func readPassphrase(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the passphrase file: %w", err)
	}
	line := raw
	if i := bytes.IndexByte(raw, '\n'); i >= 0 {
		line = raw[:i]
	}
	line = bytes.TrimSuffix(line, []byte("\r"))
	if len(line) == 0 {
		Zero(raw)
		return nil, fmt.Errorf("the passphrase file %s is empty", path)
	}
	pass := bytes.Clone(line)
	Zero(raw)
	return pass, nil
}

// writeFileAtomic writes data to path with mode 0600 (temp file + rename).
// It makes the directory with mode 0700 when it is missing.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
