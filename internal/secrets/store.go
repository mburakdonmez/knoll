package secrets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Store keeps the marshaled Keyring (bytes) safe. Load returns ErrNoKey
// when the store holds nothing.
type Store interface {
	// Kind is file, file:plain, keychain, dpapi, secret-service or systemd-creds.
	Kind() string
	Load(ctx context.Context) ([]byte, error)
	Save(ctx context.Context, data []byte) error
	Delete(ctx context.Context) error
	// Describe tells where the key lives, for status text. It never holds the key.
	Describe() string
}

// locator is the place of a store. Two stores with the same location
// write the same bytes (file and file:plain share Dir/secrets.key).
type locator interface {
	location() string
}

// ErrNoKey means that the store holds no master key.
var ErrNoKey = errors.New("no master key in the store")

// Store kinds.
const (
	KindAuto          = "auto"
	KindFile          = "file"
	KindFilePlain     = "file:plain"
	KindKeychain      = "keychain"
	KindDPAPI         = "dpapi"
	KindSecretService = "secret-service"
	KindSystemdCreds  = "systemd-creds"
)

// Kinds are the store settings that OpenStore accepts.
var Kinds = []string{KindAuto, KindFile, KindFilePlain, KindKeychain, KindDPAPI, KindSecretService, KindSystemdCreds}

// Options configure a store.
type Options struct {
	// Dir is $KNOLL_HOME/relay. The file store uses Dir/secrets.key,
	// systemd-creds Dir/secrets.key.cred, dpapi Dir/secrets.key.dpapi.
	Dir string
	// PassphraseFile holds the Argon2id passphrase of the file store
	// (first line, trailing newline trimmed).
	PassphraseFile string
	// Passphrase is the file store passphrase when PassphraseFile is empty.
	// OpenStore copies it. Empty: the store opens locked.
	Passphrase []byte
	// Item is the keychain / secret-service item account. Default:
	// "relay-" + 12 hex of sha256(abs Dir).
	Item string
	// Keychain is a macOS keychain file. "" is the default keychain.
	Keychain string
	// CredName is the systemd-creds credential name. Default: knoll-relay-secrets.
	CredName string
	// Exec runs external commands. nil uses os/exec.
	Exec Runner
	// Getenv reads the environment. nil uses os.Getenv.
	Getenv func(string) string
}

// DefaultCredName is the default systemd-creds credential name.
const DefaultCredName = "knoll-relay-secrets"

// RunResult is the outcome of a command that started.
type RunResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Runner runs external commands. Run returns an error only when the command
// does not start (for example a missing binary) or ctx ends. A non-zero
// exit is RunResult.ExitCode with a nil error.
type Runner interface {
	Run(ctx context.Context, name string, args []string, stdin []byte) (RunResult, error)
	LookPath(name string) (string, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args []string, stdin []byte) (RunResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := RunResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	return res, err
}

func (execRunner) LookPath(name string) (string, error) { return exec.LookPath(name) }

// Test hooks.
var (
	goos    = runtime.GOOS
	geteuid = os.Geteuid
)

func (o Options) withDefaults() Options {
	if o.Exec == nil {
		o.Exec = execRunner{}
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.CredName == "" {
		o.CredName = DefaultCredName
	}
	if o.Item == "" {
		abs, err := filepath.Abs(o.Dir)
		if err != nil {
			abs = o.Dir
		}
		sum := sha256.Sum256([]byte(abs))
		o.Item = "relay-" + hex.EncodeToString(sum[:])[:12]
	}
	return o
}

// AutoKind is the store that auto picks on this OS: keychain on macOS, dpapi
// on Windows, systemd-creds on Linux under systemd (INVOCATION_ID or
// CREDENTIALS_DIRECTORY set and systemd-creds on PATH), else file.
func AutoKind(o Options) string {
	o = o.withDefaults()
	switch goos {
	case "darwin":
		return KindKeychain
	case "windows":
		return KindDPAPI
	case "linux":
		if o.Getenv("INVOCATION_ID") != "" || o.Getenv("CREDENTIALS_DIRECTORY") != "" {
			if _, err := o.Exec.LookPath("systemd-creds"); err == nil && systemdCredsUsable(o) {
				return KindSystemdCreds
			}
		}
	}
	return KindFile
}

// OpenStore returns the store of setting: auto, file, file:plain, keychain,
// dpapi, secret-service or systemd-creds. It does not read the key.
func OpenStore(setting string, o Options) (Store, error) {
	o = o.withDefaults()
	kind := strings.TrimSpace(setting)
	if kind == "" || kind == KindAuto {
		kind = AutoKind(o)
	}
	if kind != KindKeychain && kind != KindSecretService && o.Dir == "" {
		return nil, fmt.Errorf("the %s store needs a directory", kind)
	}
	if !validItem(o.Item) {
		return nil, fmt.Errorf("the item name %q has characters that are not allowed (use A-Z a-z 0-9 _ . -)", o.Item)
	}
	switch kind {
	case KindFile:
		fs := &fileStore{path: filepath.Join(o.Dir, "secrets.key"), passphraseFile: o.PassphraseFile}
		if o.PassphraseFile == "" && len(o.Passphrase) > 0 {
			fs.pass = bytes.Clone(o.Passphrase)
		}
		return fs, nil
	case KindFilePlain:
		return &fileStore{path: filepath.Join(o.Dir, "secrets.key"), plain: true}, nil
	case KindKeychain:
		if goos != "darwin" {
			return nil, errors.New("the keychain store works only on macOS")
		}
		return &keychainStore{item: o.Item, keychain: o.Keychain, run: o.Exec}, nil
	case KindDPAPI:
		if goos != "windows" {
			return nil, errors.New("the dpapi store works only on Windows")
		}
		return &dpapiStore{path: filepath.Join(o.Dir, "secrets.key.dpapi"), protect: dpapiProtect, unprotect: dpapiUnprotect}, nil
	case KindSecretService:
		if goos != "linux" {
			return nil, errors.New("the secret-service store works only on Linux")
		}
		return &secretServiceStore{item: o.Item}, nil
	case KindSystemdCreds:
		if goos != "linux" {
			return nil, errors.New("the systemd-creds store works only on Linux")
		}
		if wrap := wrapCredPath(o); wrap != "" {
			return &credWrapStore{fileStore: &fileStore{path: filepath.Join(o.Dir, "secrets.key.wrapped"), passphraseFile: wrap}}, nil
		}
		return &systemdCredsStore{
			path: filepath.Join(o.Dir, "secrets.key.cred"), name: o.CredName,
			run: o.Exec, getenv: o.Getenv, user: geteuid() != 0,
		}, nil
	}
	return nil, fmt.Errorf("unknown secrets store %q (use %s)", setting, strings.Join(Kinds, ", "))
}

// forget zeroes a passphrase that st keeps in memory.
func forget(st Store) {
	if fs, ok := st.(*fileStore); ok {
		fs.forget()
	}
}

// unlockModel reports whether st waits for a passphrase that an operator types.
func unlockModel(st Store) bool {
	fs, ok := st.(*fileStore)
	return ok && fs.unlockModel()
}

func validItem(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// cmdError makes an error of a failed command. stderr never holds the value
// because the stores send values only on stdin.
func cmdError(what string, res RunResult) error {
	msg := strings.TrimSpace(string(res.Stderr))
	if len(msg) > 300 {
		msg = msg[:300]
	}
	if msg == "" {
		return fmt.Errorf("%s: exit status %d", what, res.ExitCode)
	}
	return fmt.Errorf("%s: exit status %d: %s", what, res.ExitCode, msg)
}
