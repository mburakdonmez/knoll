package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

const systemdCredsBin = "systemd-creds"

// systemdUserCreds is the first systemd with "systemd-creds --user".
const systemdUserCreds = 256

// systemdVersion is the major version from "systemd-creds --version", or 0.
func systemdVersion(ctx context.Context, run Runner) int {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := run.Run(ctx, systemdCredsBin, []string{"--version"}, nil)
	if err != nil || res.ExitCode != 0 {
		return 0
	}
	f := bytes.Fields(res.Stdout)
	if len(f) < 2 || string(f[0]) != "systemd" {
		return 0
	}
	v, _ := strconv.Atoi(string(f[1]))
	return v
}

// WrapCredName is the credential that root encrypts one time for a relay
// that cannot run systemd-creds itself; the unit loads it with
// LoadCredentialEncrypted=, and it seals the key file secrets.key.wrapped.
const WrapCredName = "knoll-relay-wrap"

// wrapCredPath is $CREDENTIALS_DIRECTORY/knoll-relay-wrap when the unit
// loads it, else "".
func wrapCredPath(o Options) string {
	dir := o.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" {
		return ""
	}
	p := filepath.Join(dir, WrapCredName)
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// credWrapStore is the systemd-creds store of a relay that runs as a user
// that is not root with systemd before 256: the ring is in a file sealed
// with the wrap credential, so a rotation needs no root.
type credWrapStore struct {
	*fileStore
}

func (s *credWrapStore) Kind() string { return KindSystemdCreds }

func (s *credWrapStore) Describe() string {
	return "the file " + s.path + " (sealed with the systemd credential " + WrapCredName + ")"
}

func (s *credWrapStore) location() string { return "systemd-creds:" + filepath.Clean(s.path) }

// systemdCredsUsable reports whether this process can use the store: as
// root, with a credential from the unit, or with systemd 256+ (--user).
func systemdCredsUsable(o Options) bool {
	if geteuid() == 0 || wrapCredPath(o) != "" {
		return true
	}
	if dir := o.Getenv("CREDENTIALS_DIRECTORY"); dir != "" {
		if _, err := os.Stat(filepath.Join(dir, o.CredName)); err == nil {
			return true
		}
	}
	return systemdVersion(context.Background(), o.Exec) >= systemdUserCreds
}

// systemdCredsStore keeps the ring in Dir/secrets.key.cred, encrypted by
// systemd-creds. Under the unit (LoadCredentialEncrypted) systemd puts the
// plaintext in $CREDENTIALS_DIRECTORY, and Load reads it from there.
type systemdCredsStore struct {
	path   string
	name   string
	run    Runner
	getenv func(string) string
	user   bool // --user when the relay does not run as root
	// stale: the copy in $CREDENTIALS_DIRECTORY is older than the file.
	stale bool
}

func (s *systemdCredsStore) Kind() string { return KindSystemdCreds }

func (s *systemdCredsStore) Describe() string {
	return "the systemd credential " + s.name + " in " + s.path
}

func (s *systemdCredsStore) location() string { return "systemd-creds:" + filepath.Clean(s.path) }

func (s *systemdCredsStore) flags() []string {
	f := []string{"--name=" + s.name}
	if s.user {
		f = append(f, "--user")
	}
	return f
}

func (s *systemdCredsStore) runCreds(ctx context.Context, args []string, stdin []byte) (RunResult, error) {
	if s.user {
		if v := systemdVersion(ctx, s.run); v > 0 && v < systemdUserCreds {
			return RunResult{}, fmt.Errorf("systemd %d cannot encrypt or decrypt credentials for a user that is not root (that needs systemd %d). "+
				"Run the relay as root, load the key with LoadCredentialEncrypted=, or choose the file store", v, systemdUserCreds)
		}
	}
	res, err := s.run.Run(ctx, systemdCredsBin, args, stdin)
	if errors.Is(err, exec.ErrNotFound) {
		return res, errors.New("systemd-creds is not installed (it needs systemd 250 or later). Choose the file store")
	}
	if err != nil {
		return res, fmt.Errorf("run systemd-creds: %w", err)
	}
	return res, nil
}

func (s *systemdCredsStore) Load(ctx context.Context) ([]byte, error) {
	if dir := s.getenv("CREDENTIALS_DIRECTORY"); dir != "" && !s.stale {
		data, err := os.ReadFile(filepath.Join(dir, s.name))
		if err == nil {
			return data, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	if _, err := os.Stat(s.path); errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoKey
	} else if err != nil {
		return nil, err
	}
	args := append([]string{"decrypt"}, s.flags()...)
	res, err := s.runCreds(ctx, append(args, s.path, "-"), nil)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		Zero(res.Stdout)
		return nil, cmdError("systemd-creds decrypt", res)
	}
	return res.Stdout, nil
}

func (s *systemdCredsStore) Save(ctx context.Context, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	// Encrypt to a temp file, then rename: a failure keeps the old credential.
	tmp := s.path + ".tmp"
	defer os.Remove(tmp)
	args := append([]string{"encrypt"}, s.flags()...)
	res, err := s.runCreds(ctx, append(args, "-", tmp), data)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return cmdError("systemd-creds encrypt", res)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.stale = true
	return nil
}

func (s *systemdCredsStore) Delete(ctx context.Context) error {
	s.stale = true
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
