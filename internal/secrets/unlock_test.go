package secrets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestManagerUnlockModel(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, logs := newTestManager(t, KindFile, Options{Dir: dir}, false)
	if m.Enabled() || m.Status().Health != HealthError {
		t.Fatalf("no passphrase yet: %+v", m.Status())
	}
	pass := []byte("operator passphrase 1")
	if err := m.Use(ctx, KindFile, Options{Dir: dir, Passphrase: pass}, nil); err != nil {
		t.Fatal(err)
	}
	st := m.Status()
	if !m.Enabled() || st.Health != HealthOK || !st.Unlock || st.KeyMade == nil || st.Rotated != nil {
		t.Fatalf("after setup: %+v", st)
	}
	b := Binding{TeamID: "t", SecretID: "s", Version: 1}
	sealed, _ := m.Seal(b, []byte("value"))

	// A restart starts locked.
	m2, _ := newTestManager(t, KindFile, Options{Dir: dir}, true)
	if st := m2.Status(); st.Health != HealthLocked || st.Enabled || !st.Unlock {
		t.Fatalf("restart: %+v", st)
	}
	if err := m2.Unlock(ctx, []byte("a wrong passphrase")); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if err := m2.Import(ctx, m.mustExport(t), []byte("backup passphrase"), nil); !errors.Is(err, ErrLocked) {
		t.Fatalf("import while locked: %v", err)
	}
	if err := m2.Unlock(ctx, pass); err != nil {
		t.Fatal(err)
	}
	if got, err := m2.Open(b, sealed); err != nil || string(got) != "value" {
		t.Fatalf("open after unlock: %v", err)
	}
	if err := m2.Unlock(ctx, pass); !errors.Is(err, ErrNotLocked) {
		t.Fatalf("second unlock: %v", err)
	}
	// Rotate re-seals with the passphrase in memory.
	if err := m2.Rotate(ctx, func(*Keyring) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if st := m2.Status(); st.Rotated == nil || st.KeyMade == nil || st.Rotated.Before(*st.KeyMade) {
		t.Fatalf("after rotate: %+v", st)
	}
	if err := m2.Lock(); err != nil {
		t.Fatal(err)
	}
	if st := m2.Status(); st.Health != HealthLocked || st.Enabled || st.KeyID != "" {
		t.Fatalf("after lock: %+v", st)
	}
	if err := m2.Unlock(ctx, pass); err != nil {
		t.Fatal(err)
	}
	// Change the passphrase: same store, new passphrase.
	pass2 := []byte("operator passphrase 2")
	if err := m2.Use(ctx, KindFile, Options{Dir: dir, Passphrase: pass2}, nil); err != nil {
		t.Fatal(err)
	}
	m3, _ := newTestManager(t, KindFile, Options{Dir: dir}, true)
	if err := m3.Unlock(ctx, pass); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("old passphrase after change: %v", err)
	}
	if err := m3.Unlock(ctx, pass2); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), string(pass)) {
		t.Fatal("passphrase in the log")
	}
	// Other stores cannot lock.
	plain, _ := newTestManager(t, KindFilePlain, Options{Dir: t.TempDir()}, false)
	if err := plain.Lock(); !errors.Is(err, ErrNoLock) {
		t.Fatalf("lock plain: %v", err)
	}
}

func (m *Manager) mustExport(t *testing.T) (b model.SecretsBackup) {
	t.Helper()
	b, err := m.Export([]byte("backup passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestManagerUseWithoutRing(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, _ := newTestManager(t, KindFile, Options{Dir: dir}, true)
	if m.Status().Health != HealthMissingKey {
		t.Fatalf("status %+v", m.Status())
	}
	// A store that does not open keeps the state, and commit does not run.
	committed := false
	commit := func() error { committed = true; return nil }
	setGOOS(t, "linux")
	if err := m.Use(ctx, KindKeychain, Options{Dir: dir}, commit); err == nil || committed {
		t.Fatalf("keychain on linux: %v %v", err, committed)
	}
	if err := m.Use(ctx, KindFilePlain, Options{Dir: dir}, func() error { return errors.New("db down") }); err == nil {
		t.Fatal("commit error ignored")
	}
	if st := m.Status(); st.Store != KindFile || st.Health != HealthMissingKey {
		t.Fatalf("after failed use: %+v", st)
	}
	if err := m.Use(ctx, KindFilePlain, Options{Dir: dir}, commit); err != nil || !committed {
		t.Fatal(err)
	}
	if st := m.Status(); st.Store != KindFilePlain || st.Health != HealthMissingKey {
		t.Fatalf("after use: %+v", st)
	}
}

func TestManagerUseCommitUndo(t *testing.T) {
	ctx := context.Background()
	dir, dir2 := t.TempDir(), t.TempDir()
	m, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, false)
	key := m.Status().KeyID
	if err := m.Use(ctx, KindFilePlain, Options{Dir: dir2}, func() error { return errors.New("db down") }); err == nil {
		t.Fatal("commit error ignored")
	}
	if _, err := os.Stat(filepath.Join(dir2, "secrets.key")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the new store kept the key after an undo")
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets.key")); err != nil {
		t.Fatal("the old store lost the key")
	}
	// Same file, other kind: the undo writes the old bytes back.
	pass := []byte("operator passphrase 1")
	if err := m.Use(ctx, KindFile, Options{Dir: dir, Passphrase: pass}, func() error { return errors.New("db down") }); err == nil {
		t.Fatal("commit error ignored")
	}
	m2, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, true)
	if m2.Status().KeyID != key {
		t.Fatalf("plain key after undo: %+v", m2.Status())
	}
	if err := m.Use(ctx, SettingOff, Options{Dir: dir}, nil); err == nil {
		t.Fatal("off with a key accepted")
	}
}

func TestKeyringMade(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	k, err := NewKeyring(t0)
	if err != nil {
		t.Fatal(err)
	}
	if !k.Made().Equal(t0) || !k.Clone().Since.Equal(t0) {
		t.Fatalf("made %v", k.Made())
	}
	old := &Keyring{Format: ringFormat, Keys: []MasterKey{{ID: "a", Key: make([]byte, keySize), CreatedAt: t0.Add(-time.Hour)}}, Current: "a"}
	if !old.Made().Equal(t0.Add(-time.Hour)) {
		t.Fatal("made of a ring without since")
	}
	k.Merge(&Keyring{Since: t0.Add(-2 * time.Hour)})
	if !k.Since.Equal(t0.Add(-2 * time.Hour)) {
		t.Fatal("merge kept the later since")
	}
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	byKind := func(o Options) map[string]model.SecretsStoreOption {
		out := map[string]model.SecretsStoreOption{}
		for _, opt := range Probe(ctx, o) {
			out[opt.Kind] = opt
		}
		return out
	}
	setGOOS(t, "linux")
	oldEuid := geteuid
	geteuid = func() int { return 61234 }
	t.Cleanup(func() { geteuid = oldEuid })
	oldCg := readCgroup
	readCgroup = func() ([]byte, error) { return []byte("0::/system.slice/knoll-relay.service\n"), nil }
	t.Cleanup(func() { readCgroup = oldCg })
	oldSS := secretService
	secretService = func(context.Context, Options) string { return "No session bus." }
	t.Cleanup(func() { secretService = oldSS })

	run := &fakeRunner{path: map[string]bool{"systemd-creds": true}, respond: func(c fakeCall) (RunResult, error) {
		if len(c.Args) > 0 && c.Args[0] == "--version" {
			return RunResult{Stdout: []byte("systemd 255 (255.4-1ubuntu8)\n")}, nil
		}
		t.Errorf("probe ran %s %v", c.Name, c.Args)
		return RunResult{ExitCode: 1}, nil
	}}
	env := map[string]string{"INVOCATION_ID": "abc"}
	o := Options{Dir: t.TempDir(), Exec: run, Getenv: func(k string) string { return env[k] }}
	got := byKind(o)
	if len(got) != len(Kinds) {
		t.Fatalf("kinds %v", got)
	}
	if a := got[KindAuto]; a.Picks != KindFile || !a.Passphrase || !a.Available {
		t.Fatalf("auto %+v", a)
	}
	if f := got[KindFile]; !f.Available || !f.Passphrase {
		t.Fatalf("file %+v", f)
	}
	if k := got[KindKeychain]; k.Available || !strings.Contains(k.Reason, "macOS") {
		t.Fatalf("keychain %+v", k)
	}
	if s := got[KindSecretService]; s.Available || s.Reason == "" {
		t.Fatalf("secret-service %+v", s)
	}
	sc := got[KindSystemdCreds]
	if sc.Available || sc.HostSteps == nil || !strings.Contains(sc.Reason, "knoll-relay.service") || !strings.Contains(sc.Reason, "255") {
		t.Fatalf("systemd-creds %+v", sc)
	}
	for _, want := range []string{"systemd-creds encrypt --name=knoll-relay-wrap - /etc/credstore.encrypted/knoll-relay-secrets-wrap",
		"LoadCredentialEncrypted=knoll-relay-wrap:/etc/credstore.encrypted/knoll-relay-secrets-wrap",
		"/etc/systemd/system/knoll-relay.service.d/knoll-secrets.conf", "sudo systemctl restart knoll-relay.service"} {
		if !strings.Contains(sc.HostSteps.Commands, want) {
			t.Errorf("host steps lack %q:\n%s", want, sc.HostSteps.Commands)
		}
	}

	// With the wrap credential from the unit: available, and auto picks it.
	creds := t.TempDir()
	os.WriteFile(filepath.Join(creds, WrapCredName), []byte("cmFuZG9tIHdyYXAga2V5\n"), 0o600)
	env["CREDENTIALS_DIRECTORY"] = creds
	got = byKind(o)
	if sc := got[KindSystemdCreds]; !sc.Available || sc.HostSteps != nil {
		t.Fatalf("systemd-creds with the credential %+v", sc)
	}
	if a := got[KindAuto]; a.Picks != KindSystemdCreds || a.Passphrase {
		t.Fatalf("auto with the credential %+v", a)
	}

	// The wrap store keeps the ring in a sealed file, without systemd-creds runs.
	m, _ := newTestManager(t, KindSystemdCreds, o, false)
	st := m.Status()
	if !m.Enabled() || st.Store != KindSystemdCreds || !strings.Contains(st.Location, "secrets.key.wrapped") || st.Unlock {
		t.Fatalf("wrap store %+v", st)
	}
	if err := m.Rotate(ctx, func(*Keyring) error { return nil }); err != nil {
		t.Fatal(err)
	}
	m2, _ := newTestManager(t, KindAuto, o, true)
	if m2.Status().KeyID != m.Status().KeyID {
		t.Fatalf("restart with the wrap store: %+v", m2.Status())
	}

	// Not under systemd: no host steps.
	delete(env, "INVOCATION_ID")
	delete(env, "CREDENTIALS_DIRECTORY")
	if sc := byKind(o)[KindSystemdCreds]; sc.Available || sc.HostSteps != nil {
		t.Fatalf("not under systemd %+v", sc)
	}
}
