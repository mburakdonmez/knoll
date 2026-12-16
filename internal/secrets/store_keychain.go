package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

const (
	keychainService = "knoll-relay-secrets"
	keychainLabel   = "Knoll relay master key"
	securityBin     = "/usr/bin/security"
	// securityNotFound is the exit status of security when the item is missing.
	securityNotFound = 44
)

// keychainStore keeps the ring (base64) as a generic password in a macOS
// keychain through /usr/bin/security. The value goes only on the stdin of
// "security -i", never on argv.
type keychainStore struct {
	item     string
	keychain string
	run      Runner
}

func (s *keychainStore) Kind() string { return KindKeychain }

func (s *keychainStore) Describe() string {
	where := "the default keychain"
	if s.keychain != "" {
		where = "the keychain " + s.keychain
	}
	return where + " (item " + keychainService + "/" + s.item + ")"
}

func (s *keychainStore) location() string { return "keychain:" + s.keychain + ":" + s.item }

// keychainArgs checks an explicit keychain file. security uses the default
// keychain when the named file does not exist: refuse that.
func (s *keychainStore) keychainArgs() ([]string, error) {
	if s.keychain == "" {
		// A test binary never reaches the user's default (login) keychain.
		if _, real := s.run.(execRunner); real && testing.Testing() {
			return nil, errors.New("tests must not use the default keychain: set Options.Keychain to a temporary keychain")
		}
		return nil, nil
	}
	if _, err := os.Stat(s.keychain); err != nil {
		return nil, fmt.Errorf("the keychain file %s: %w", s.keychain, err)
	}
	return []string{s.keychain}, nil
}

func (s *keychainStore) Load(ctx context.Context) ([]byte, error) {
	kc, err := s.keychainArgs()
	if err != nil {
		return nil, err
	}
	args := append([]string{"find-generic-password", "-s", keychainService, "-a", s.item, "-w"}, kc...)
	res, err := s.run.Run(ctx, securityBin, args, nil)
	if err != nil {
		return nil, fmt.Errorf("run security: %w", err)
	}
	defer Zero(res.Stdout)
	if res.ExitCode == securityNotFound {
		return nil, ErrNoKey
	}
	if res.ExitCode != 0 {
		return nil, cmdError("security find-generic-password", res)
	}
	b64 := bytes.TrimSpace(res.Stdout)
	out := make([]byte, base64.StdEncoding.DecodedLen(len(b64)))
	n, err := base64.StdEncoding.Decode(out, b64)
	if err != nil {
		Zero(out)
		return nil, errors.New("the keychain item is not valid base64")
	}
	return out[:n], nil
}

func (s *keychainStore) Save(ctx context.Context, data []byte) error {
	kc, err := s.keychainArgs()
	if err != nil {
		return err
	}
	// One command line on stdin. security -i splits words at spaces and
	// takes double quotes. The value is base64 and item names have no
	// quotes, so only the keychain path needs quotes.
	var line bytes.Buffer
	line.Grow(256 + base64.StdEncoding.EncodedLen(len(data)))
	line.WriteString("add-generic-password -U -s " + keychainService + " -a " + s.item + ` -l "` + keychainLabel + `" -w `)
	enc := base64.NewEncoder(base64.StdEncoding, &line)
	enc.Write(data)
	enc.Close()
	for _, k := range kc {
		if strings.ContainsAny(k, "\"\\\n") {
			Zero(line.Bytes())
			return fmt.Errorf("the keychain path %q has characters that are not allowed", k)
		}
		line.WriteString(` "` + k + `"`)
	}
	line.WriteByte('\n')
	stdin := line.Bytes()
	defer Zero(stdin)
	res, err := s.run.Run(ctx, securityBin, []string{"-i"}, stdin)
	if err != nil {
		return fmt.Errorf("run security: %w", err)
	}
	if res.ExitCode != 0 || len(bytes.TrimSpace(res.Stderr)) > 0 {
		return cmdError("security add-generic-password", res)
	}
	return nil
}

func (s *keychainStore) Delete(ctx context.Context) error {
	kc, err := s.keychainArgs()
	if err != nil {
		return err
	}
	args := append([]string{"delete-generic-password", "-s", keychainService, "-a", s.item}, kc...)
	res, err := s.run.Run(ctx, securityBin, args, nil)
	if err != nil {
		return fmt.Errorf("run security: %w", err)
	}
	if res.ExitCode != 0 && res.ExitCode != securityNotFound {
		return cmdError("security delete-generic-password", res)
	}
	return nil
}
