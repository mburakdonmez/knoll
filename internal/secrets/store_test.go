package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// fakeRunner records commands and answers with respond.
type fakeRunner struct {
	mu      sync.Mutex
	calls   []fakeCall
	respond func(c fakeCall) (RunResult, error)
	path    map[string]bool
}

type fakeCall struct {
	Name  string
	Args  []string
	Stdin []byte
}

func (f *fakeRunner) Run(ctx context.Context, name string, args []string, stdin []byte) (RunResult, error) {
	c := fakeCall{Name: name, Args: append([]string(nil), args...), Stdin: bytes.Clone(stdin)}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if f.respond == nil {
		return RunResult{}, nil
	}
	return f.respond(c)
}

func (f *fakeRunner) LookPath(name string) (string, error) {
	if f.path[name] {
		return "/usr/bin/" + name, nil
	}
	return "", exec.ErrNotFound
}

// assertNoValueInArgv fails when any argument holds value or its base64.
func assertNoValueInArgv(t *testing.T, calls []fakeCall, value []byte) {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString(value)
	for _, c := range calls {
		for _, a := range c.Args {
			if strings.Contains(a, string(value)) || strings.Contains(a, b64) {
				t.Fatalf("value on argv: %s %v", c.Name, c.Args)
			}
		}
	}
}

func setGOOS(t *testing.T, os string) {
	t.Helper()
	old := goos
	goos = os
	t.Cleanup(func() { goos = old })
}

func writePassphrase(t *testing.T, dir, pass string) string {
	t.Helper()
	p := filepath.Join(dir, "pass.txt")
	if err := os.WriteFile(p, []byte(pass+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFileStore(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "relay")
	locked, err := OpenStore(KindFile, Options{Dir: dir})
	if err != nil || !unlockModel(locked) {
		t.Fatalf("file without passphrase: %v", err)
	}
	if err := locked.Save(ctx, []byte("x")); !errors.Is(err, ErrLocked) {
		t.Fatalf("save without passphrase: %v", err)
	}
	pf := writePassphrase(t, t.TempDir(), "first passphrase")
	st, err := OpenStore(KindFile, Options{Dir: dir, PassphraseFile: pf})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(ctx); !errors.Is(err, ErrNoKey) {
		t.Fatalf("empty load: %v", err)
	}
	ring := newRing(t).Marshal()
	if err := st.Save(ctx, ring); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "secrets.key")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("file mode %v", fi.Mode().Perm())
		}
		if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode %v", di.Mode().Perm())
		}
	}
	raw, _ := os.ReadFile(path)
	if !bytes.Contains(raw, []byte(`"format":"knoll-secrets-key-1"`)) || !bytes.Contains(raw, []byte(`"kdf":"argon2id"`)) {
		t.Fatalf("file format: %s", raw)
	}
	r, _ := ParseKeyring(ring)
	if bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(r.Keys[0].Key))) {
		t.Fatal("the file holds the key in the clear")
	}
	got, err := st.Load(ctx)
	if err != nil || !bytes.Equal(got, ring) {
		t.Fatalf("load = %v", err)
	}

	wrong := writePassphrase(t, t.TempDir(), "other passphrase")
	st2, _ := OpenStore(KindFile, Options{Dir: dir, PassphraseFile: wrong})
	if _, err := st2.Load(ctx); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	plain, _ := OpenStore(KindFilePlain, Options{Dir: dir})
	if _, err := plain.Load(ctx); err == nil || !strings.Contains(err.Error(), "choose the file store") {
		t.Fatalf("plain on sealed file: %v", err)
	}
	if err := st.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("delete left the file")
	}
	if err := st.Delete(ctx); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}

func TestFilePlainStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := OpenStore(KindFilePlain, Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	ring := newRing(t).Marshal()
	if err := st.Save(ctx, ring); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "secrets.key"))
	if !bytes.Contains(raw, []byte(`"format":"knoll-secrets-key-plain-1"`)) {
		t.Fatalf("format: %s", raw)
	}
	got, err := st.Load(ctx)
	if err != nil || !bytes.Equal(got, ring) {
		t.Fatalf("load: %v", err)
	}
}

func TestOpenStoreErrors(t *testing.T) {
	if _, err := OpenStore("vault", Options{Dir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "unknown secrets store") {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := OpenStore(KindFilePlain, Options{}); err == nil {
		t.Fatal("no dir accepted")
	}
	if _, err := OpenStore(KindFilePlain, Options{Dir: t.TempDir(), Item: "a b"}); err == nil {
		t.Fatal("bad item accepted")
	}
	setGOOS(t, "plan9")
	for _, k := range []string{KindKeychain, KindDPAPI, KindSecretService, KindSystemdCreds} {
		if _, err := OpenStore(k, Options{Dir: t.TempDir()}); err == nil {
			t.Errorf("%s on plan9 accepted", k)
		}
	}
}

func TestAutoKind(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	version := func(v string) *fakeRunner {
		return &fakeRunner{path: map[string]bool{"systemd-creds": true}, respond: func(c fakeCall) (RunResult, error) {
			return RunResult{Stdout: []byte("systemd " + v + " (" + v + ".4-1ubuntu8)\n+PAM +AUDIT\n")}, nil
		}}
	}
	withCreds := version("256")
	unit := env(map[string]string{"INVOCATION_ID": "x"})
	cases := []struct {
		goos string
		o    Options
		want string
	}{
		{"darwin", Options{}, KindKeychain},
		{"windows", Options{}, KindDPAPI},
		{"freebsd", Options{}, KindFile},
		{"linux", Options{Exec: withCreds, Getenv: env(nil)}, KindFile},
		{"linux", Options{Exec: withCreds, Getenv: unit}, KindSystemdCreds},
		{"linux", Options{Exec: withCreds, Getenv: env(map[string]string{"CREDENTIALS_DIRECTORY": "/run/x"})}, KindSystemdCreds},
		{"linux", Options{Exec: &fakeRunner{}, Getenv: unit}, KindFile},
		// systemd 255 has no --user: a relay that is not root falls back to file.
		{"linux", Options{Exec: version("255"), Getenv: unit}, KindFile},
	}
	for i, c := range cases {
		setGOOS(t, c.goos)
		if got := AutoKind(c.o); got != c.want {
			t.Errorf("%s case %d: got %s, want %s", c.goos, i, got, c.want)
		}
	}
}

func TestDefaultItem(t *testing.T) {
	o := Options{Dir: "/srv/knoll/relay"}.withDefaults()
	if !strings.HasPrefix(o.Item, "relay-") || len(o.Item) != len("relay-")+12 {
		t.Fatalf("item %q", o.Item)
	}
	if o.CredName != DefaultCredName {
		t.Fatalf("cred name %q", o.CredName)
	}
}

func TestKeychainCommandShapes(t *testing.T) {
	setGOOS(t, "darwin")
	ctx := context.Background()
	kc := filepath.Join(t.TempDir(), "test.keychain-db")
	if err := os.WriteFile(kc, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stored string
	f := &fakeRunner{}
	f.respond = func(c fakeCall) (RunResult, error) {
		switch {
		case len(c.Args) == 1 && c.Args[0] == "-i":
			fields := strings.Fields(string(c.Stdin))
			for i, a := range fields {
				if a == "-w" {
					stored = fields[i+1]
				}
			}
			return RunResult{}, nil
		case c.Args[0] == "find-generic-password":
			if stored == "" {
				return RunResult{ExitCode: 44, Stderr: []byte("could not be found")}, nil
			}
			return RunResult{Stdout: []byte(stored + "\n")}, nil
		case c.Args[0] == "delete-generic-password":
			stored = ""
			return RunResult{}, nil
		}
		return RunResult{ExitCode: 1}, nil
	}
	st, err := OpenStore(KindKeychain, Options{Item: "relay-abc", Keychain: kc, Exec: f})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(ctx); !errors.Is(err, ErrNoKey) {
		t.Fatalf("exit 44: %v", err)
	}
	ring := newRing(t).Marshal()
	if err := st.Save(ctx, ring); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load(ctx)
	if err != nil || !bytes.Equal(got, ring) {
		t.Fatalf("load: %v", err)
	}
	if err := st.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	assertNoValueInArgv(t, f.calls, ring)
	want := []string{
		"/usr/bin/security find-generic-password -s knoll-relay-secrets -a relay-abc -w " + kc,
		"/usr/bin/security -i",
		"/usr/bin/security find-generic-password -s knoll-relay-secrets -a relay-abc -w " + kc,
		"/usr/bin/security delete-generic-password -s knoll-relay-secrets -a relay-abc " + kc,
	}
	for i, c := range f.calls {
		if got := c.Name + " " + strings.Join(c.Args, " "); got != want[i] {
			t.Errorf("call %d = %q, want %q", i, got, want[i])
		}
	}
	line := string(f.calls[1].Stdin)
	wantLine := `add-generic-password -U -s knoll-relay-secrets -a relay-abc -l "Knoll relay master key" -w ` +
		base64.StdEncoding.EncodeToString(ring) + ` "` + kc + `"` + "\n"
	if line != wantLine {
		t.Fatalf("stdin = %q", line)
	}

	f.respond = func(fakeCall) (RunResult, error) {
		return RunResult{ExitCode: 45, Stderr: []byte("add-generic-password: returned -25299")}, nil
	}
	if err := st.Save(ctx, ring); err == nil || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString(ring)) {
		t.Fatalf("failed save: %v", err)
	}
	gone, _ := OpenStore(KindKeychain, Options{Item: "relay-abc", Keychain: filepath.Join(t.TempDir(), "missing.keychain-db"), Exec: f})
	n := len(f.calls)
	if err := gone.Save(ctx, ring); err == nil {
		t.Fatal("save to a missing keychain file accepted")
	}
	if len(f.calls) != n {
		t.Fatal("security ran for a missing keychain file")
	}
}

func TestSystemdCredsCommandShapes(t *testing.T) {
	setGOOS(t, "linux")
	ctx := context.Background()
	dir := ""
	credDir := t.TempDir()
	var sealed []byte
	f := &fakeRunner{}
	f.respond = func(c fakeCall) (RunResult, error) {
		switch c.Args[0] {
		case "encrypt":
			sealed = append([]byte("SEALED:"), c.Stdin...)
			return RunResult{}, os.WriteFile(c.Args[len(c.Args)-1], []byte("cred-blob"), 0o400)
		case "decrypt":
			return RunResult{Stdout: bytes.TrimPrefix(sealed, []byte("SEALED:"))}, nil
		case "--version":
			return RunResult{Stdout: []byte("systemd 256 (256.1)\n")}, nil
		}
		return RunResult{ExitCode: 1}, nil
	}
	envs := map[string]string{}
	o := Options{Dir: dir, Exec: f, Getenv: func(k string) string { return envs[k] }}
	for _, root := range []bool{false, true} {
		dir = t.TempDir()
		o.Dir = dir
		old := geteuid
		geteuid = func() int {
			if root {
				return 0
			}
			return 1000
		}
		st, err := OpenStore(KindSystemdCreds, o)
		geteuid = old
		if err != nil {
			t.Fatal(err)
		}
		f.calls = nil
		if _, err := st.Load(ctx); !errors.Is(err, ErrNoKey) {
			t.Fatalf("empty: %v", err)
		}
		ring := newRing(t).Marshal()
		if err := st.Save(ctx, ring); err != nil {
			t.Fatal(err)
		}
		got, err := st.Load(ctx)
		if err != nil || !bytes.Equal(got, ring) {
			t.Fatalf("load: %v", err)
		}
		assertNoValueInArgv(t, f.calls, ring)
		cred := filepath.Join(dir, "secrets.key.cred")
		user := ""
		if !root {
			user = " --user"
		}
		want := []string{
			"systemd-creds encrypt --name=knoll-relay-secrets" + user + " - " + cred + ".tmp",
			"systemd-creds decrypt --name=knoll-relay-secrets" + user + " " + cred + " -",
		}
		var calls []fakeCall
		for _, c := range f.calls {
			if c.Args[0] != "--version" {
				calls = append(calls, c)
			}
		}
		if len(calls) != len(want) {
			t.Fatalf("root=%v calls %v", root, calls)
		}
		for i, c := range calls {
			if got := c.Name + " " + strings.Join(c.Args, " "); got != want[i] {
				t.Errorf("root=%v call %d = %q, want %q", root, i, got, want[i])
			}
		}
		if !bytes.Equal(calls[0].Stdin, ring) {
			t.Fatal("encrypt did not get the ring on stdin")
		}
		if fi, _ := os.Stat(cred); fi.Mode().Perm() != 0o600 {
			t.Fatalf("cred mode %v", fi.Mode().Perm())
		}
	}

	// Under the unit: $CREDENTIALS_DIRECTORY wins and no command runs.
	ring := []byte(`{"from":"credentials-directory"}`)
	if err := os.WriteFile(filepath.Join(credDir, "knoll-relay-secrets"), ring, 0o400); err != nil {
		t.Fatal(err)
	}
	envs["CREDENTIALS_DIRECTORY"] = credDir
	st, _ := OpenStore(KindSystemdCreds, o)
	f.calls = nil
	got, err := st.Load(ctx)
	if err != nil || !bytes.Equal(got, ring) || len(f.calls) != 0 {
		t.Fatalf("credentials directory: %q %v %d calls", got, err, len(f.calls))
	}

	missing := &fakeRunner{respond: func(fakeCall) (RunResult, error) { return RunResult{}, exec.ErrNotFound }}
	st, _ = OpenStore(KindSystemdCreds, Options{Dir: t.TempDir(), Exec: missing})
	if err := st.Save(ctx, ring); err == nil || !strings.Contains(err.Error(), "systemd-creds is not installed") {
		t.Fatalf("missing binary: %v", err)
	}
}

func TestDPAPIStoreFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	xor := func(b []byte) ([]byte, error) {
		out := make([]byte, len(b))
		for i := range b {
			out[i] = b[i] ^ 0x5a
		}
		return out, nil
	}
	st := &dpapiStore{path: filepath.Join(dir, "secrets.key.dpapi"), protect: xor, unprotect: xor}
	if _, err := st.Load(ctx); !errors.Is(err, ErrNoKey) {
		t.Fatalf("empty: %v", err)
	}
	ring := newRing(t).Marshal()
	if err := st.Save(ctx, ring); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(st.path)
	if bytes.Equal(raw, ring) {
		t.Fatal("blob is the plain ring")
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(st.path); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode().Perm())
		}
	}
	got, err := st.Load(ctx)
	if err != nil || !bytes.Equal(got, ring) {
		t.Fatalf("load: %v", err)
	}
	if runtime.GOOS != "windows" {
		real := &dpapiStore{path: st.path, protect: dpapiProtect, unprotect: dpapiUnprotect}
		if _, err := real.Load(ctx); err == nil {
			t.Fatal("dpapi worked outside Windows")
		}
	}
}

func TestSystemdCredsOldSystemdNotRoot(t *testing.T) {
	setGOOS(t, "linux")
	old := geteuid
	geteuid = func() int { return 1000 }
	defer func() { geteuid = old }()
	f := &fakeRunner{respond: func(c fakeCall) (RunResult, error) {
		return RunResult{Stdout: []byte("systemd 255 (255.4-1ubuntu8.18)\n")}, nil
	}}
	st, err := OpenStore(KindSystemdCreds, Options{Dir: t.TempDir(), Exec: f, Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	err = st.Save(context.Background(), []byte("ring"))
	if err == nil || !strings.Contains(err.Error(), "systemd 255 cannot encrypt") {
		t.Fatalf("Save on systemd 255 as a user: %v", err)
	}
	for _, c := range f.calls {
		if c.Args[0] == "encrypt" {
			t.Fatal("encrypt ran on systemd 255 as a user")
		}
	}
}
