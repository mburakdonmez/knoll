package secrets

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// dpapiStore keeps the ring in Dir/secrets.key.dpapi (0600), sealed by DPAPI for the relay user.
// Why not Credential Manager: DPAPI works for a service account without an interactive logon,
// needs no loaded credential set, and the blob stays next to relay.db.
type dpapiStore struct {
	path      string
	protect   func([]byte) ([]byte, error)
	unprotect func([]byte) ([]byte, error)
}

// dpapiEntropy is extra input of CryptProtectData. Other programs of the
// same user need it to open the blob.
var dpapiEntropy = []byte("knoll-relay-secrets")

func (s *dpapiStore) Kind() string { return KindDPAPI }

func (s *dpapiStore) Describe() string {
	return "the file " + s.path + " (sealed with Windows DPAPI for the relay user)"
}

func (s *dpapiStore) location() string { return "dpapi:" + filepath.Clean(s.path) }

func (s *dpapiStore) Load(ctx context.Context) ([]byte, error) {
	blob, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoKey
	}
	if err != nil {
		return nil, err
	}
	data, err := s.unprotect(blob)
	if err != nil {
		return nil, fmt.Errorf("open %s with DPAPI: %w", s.path, err)
	}
	return data, nil
}

func (s *dpapiStore) Save(ctx context.Context, data []byte) error {
	blob, err := s.protect(data)
	if err != nil {
		return fmt.Errorf("seal with DPAPI: %w", err)
	}
	return writeFileAtomic(s.path, blob)
}

func (s *dpapiStore) Delete(ctx context.Context) error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
