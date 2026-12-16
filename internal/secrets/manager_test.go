package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestManager(t *testing.T, setting string, o Options, hasData bool) (*Manager, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	m := NewManager(context.Background(), ManagerConfig{
		Setting: setting, Options: o,
		Logger:  slog.New(slog.NewTextHandler(&logs, nil)),
		HasData: func(context.Context) (bool, error) { return hasData, nil },
	})
	return m, &logs
}

func TestManagerFirstStart(t *testing.T) {
	dir := t.TempDir()
	m, logs := newTestManager(t, KindFilePlain, Options{Dir: dir}, false)
	st := m.Status()
	if !m.Enabled() || st.Health != HealthOK || st.Store != KindFilePlain || st.Keys != 1 || st.KeyID == "" || st.Created == nil {
		t.Fatalf("status %+v", st)
	}
	if !strings.HasPrefix(st.Detail, "WARNING: the master key is stored without encryption") {
		t.Fatalf("detail %q", st.Detail)
	}
	if !strings.Contains(logs.String(), "health=ok") {
		t.Fatalf("log: %s", logs)
	}
	// Second start loads the same ring.
	m2, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, true)
	if m2.Status().KeyID != st.KeyID {
		t.Fatal("second start made another key")
	}
	b := Binding{TeamID: "t", SecretID: "s", Version: 1}
	s, err := m.Seal(b, []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m2.Open(b, s); err != nil || string(got) != "value" {
		t.Fatalf("open: %q %v", got, err)
	}
	ring, _ := ParseKeyring(readPlainKey(t, filepath.Join(dir, "secrets.key")))
	for _, k := range ring.Keys {
		if strings.Contains(logs.String(), base64.StdEncoding.EncodeToString(k.Key)) {
			t.Fatal("key bytes in the log")
		}
	}
}

func readPlainKey(t *testing.T, path string) []byte {
	t.Helper()
	st := &fileStore{path: path, plain: true}
	data, err := st.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestManagerMissingKey(t *testing.T) {
	dir := t.TempDir()
	m, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, true)
	st := m.Status()
	if m.Enabled() || st.Health != HealthMissingKey || !strings.Contains(st.Detail, "import-backup") {
		t.Fatalf("status %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets.key")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a missing key was replaced")
	}
	if _, err := m.Seal(Binding{}, []byte("x")); !errors.Is(err, ErrDisabled) {
		t.Fatalf("seal: %v", err)
	}

	// Import a backup of another relay ring: the manager comes back.
	src := newRing(t)
	b := Binding{TeamID: "t", SecretID: "s", Version: 1}
	sealed, _ := src.Seal(b, []byte("kept"))
	backup, err := SealBackup(src, []byte("a long passphrase"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Import(context.Background(), backup, []byte("wrong passphrase"), nil); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	verifyErr := errors.New("row x does not open")
	if err := m.Import(context.Background(), backup, []byte("a long passphrase"), func(*Keyring) error { return verifyErr }); !errors.Is(err, verifyErr) {
		t.Fatalf("verify: %v", err)
	}
	if m.Enabled() {
		t.Fatal("enabled after a failed verify")
	}
	err = m.Import(context.Background(), backup, []byte("a long passphrase"), func(r *Keyring) error {
		_, err := r.Open(b, sealed)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.Open(b, sealed); !m.Enabled() || err != nil || string(got) != "kept" {
		t.Fatalf("after import: %q %v", got, err)
	}
	m2, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, true)
	if m2.Status().KeyID != src.Current {
		t.Fatal("import was not saved")
	}
}

func TestManagerImportMerges(t *testing.T) {
	m, _ := newTestManager(t, KindFilePlain, Options{Dir: t.TempDir()}, false)
	cur := m.Status().KeyID
	other := newRing(t)
	backup, _ := SealBackup(other, []byte("a long passphrase"), time.Now())
	var seen []string
	if err := m.Import(context.Background(), backup, []byte("a long passphrase"), func(r *Keyring) error { seen = r.IDs(); return nil }); err != nil {
		t.Fatal(err)
	}
	st := m.Status()
	if st.KeyID != cur || st.Keys != 2 || len(seen) != 2 || seen[0] != cur {
		t.Fatalf("merge: %+v %v", st, seen)
	}
}

func TestManagerErrors(t *testing.T) {
	m, logs := newTestManager(t, "vault", Options{Dir: t.TempDir()}, false)
	if st := m.Status(); m.Enabled() || st.Health != HealthError || !strings.Contains(st.Detail, "unknown secrets store") {
		t.Fatalf("status %+v", st)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("log: %s", logs)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "secrets.key"), []byte("not json"), 0o600)
	m, _ = newTestManager(t, KindFilePlain, Options{Dir: dir}, false)
	if st := m.Status(); st.Health != HealthError {
		t.Fatalf("broken file: %+v", st)
	}
	m, _ = newTestManager(t, SettingOff, Options{}, false)
	if st := m.Status(); st.Health != HealthOff || m.Enabled() {
		t.Fatalf("off: %+v", st)
	}
	var nilM *Manager
	if nilM.Enabled() || nilM.Status().Health != HealthOff {
		t.Fatal("nil manager")
	}
	m, _ = newTestManager(t, KindFile, Options{Dir: t.TempDir()}, false)
	if st := m.Status(); st.Health != HealthError || !strings.Contains(st.Detail, "needs a passphrase") || !st.Unlock {
		t.Fatalf("file without passphrase: %+v", st)
	}
}

func TestManagerRotate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, false)
	old := m.Status().KeyID
	type row struct {
		b Binding
		s Sealed
	}
	var rows []row
	for i, v := range []string{"one", "two", "three"} {
		b := Binding{TeamID: "t", SecretID: "s", Version: i + 1}
		s, err := m.Seal(b, []byte(v))
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row{b, s})
	}

	// A failed rewrap keeps a store that opens the old rows.
	if err := m.Rotate(ctx, func(*Keyring) error { return errors.New("db is busy") }); err == nil {
		t.Fatal("rotate ignored the rewrap error")
	}
	m2, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, true)
	if got, err := m2.Open(rows[0].b, rows[0].s); err != nil || string(got) != "one" {
		t.Fatalf("after failed rotate: %v", err)
	}

	var stored []byte
	err := m.Rotate(ctx, func(r *Keyring) error {
		stored = readPlainKey(t, filepath.Join(dir, "secrets.key"))
		for i := range rows {
			s, err := r.Rewrap(rows[i].b, rows[i].s)
			if err != nil {
				return err
			}
			rows[i].s = s
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	during, _ := ParseKeyring(stored)
	if len(during.Keys) < 2 {
		t.Fatalf("store during rewrap has %d keys", len(during.Keys))
	}
	st := m.Status()
	if st.KeyID == old || st.Keys != 1 {
		t.Fatalf("after rotate: %+v", st)
	}
	for i, v := range []string{"one", "two", "three"} {
		if rows[i].s.KeyID != st.KeyID {
			t.Fatal("row not rewrapped")
		}
		if got, err := m.Open(rows[i].b, rows[i].s); err != nil || string(got) != v {
			t.Fatalf("open %d: %q %v", i, got, err)
		}
	}
	m3, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, true)
	if s := m3.Status(); s.Keys != 1 || s.KeyID != st.KeyID {
		t.Fatalf("saved ring %+v", s)
	}
}

func TestManagerUseMoves(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pf := writePassphrase(t, t.TempDir(), "migrate passphrase")
	fileOpts := Options{Dir: dir, PassphraseFile: pf}
	m, _ := newTestManager(t, KindFile, fileOpts, false)
	if !m.Enabled() {
		t.Fatalf("status %+v", m.Status())
	}
	key := m.Status().KeyID
	b := Binding{TeamID: "t", SecretID: "s", Version: 1}
	s, _ := m.Seal(b, []byte("value"))

	if err := m.Use(ctx, KindFile, fileOpts, nil); err != nil || m.Status().KeyID != key {
		t.Fatalf("same store: %v %+v", err, m.Status())
	}
	if err := m.Use(ctx, KindFilePlain, Options{Dir: dir}, nil); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.Store != KindFilePlain || st.Setting != KindFilePlain || !strings.HasPrefix(st.Detail, "WARNING") {
		t.Fatalf("after migrate to plain: %+v", st)
	}
	m2, _ := newTestManager(t, KindFilePlain, Options{Dir: dir}, true)
	if m2.Status().KeyID != key {
		t.Fatalf("plain store: %+v", m2.Status())
	}
	if err := m.Use(ctx, KindFile, fileOpts, nil); err != nil {
		t.Fatal(err)
	}
	m3, _ := newTestManager(t, KindFile, fileOpts, true)
	if got, err := m3.Open(b, s); err != nil || string(got) != "value" {
		t.Fatalf("after migrate back: %v", err)
	}

	// Another directory: the old file goes only after success.
	dir2 := t.TempDir()
	if err := m.Use(ctx, KindFilePlain, Options{Dir: dir2}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets.key")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old store kept the key after a migrate")
	}

	// A failure in the new store keeps the old one.
	bad := filepath.Join(t.TempDir(), "not-a-dir")
	os.WriteFile(bad, nil, 0o600)
	if err := m.Use(ctx, KindFilePlain, Options{Dir: bad}, nil); err == nil {
		t.Fatal("migrate into a broken store worked")
	}
	if err := m.Use(ctx, KindFile, Options{Dir: t.TempDir()}, nil); err == nil {
		t.Fatal("migrate to file without a passphrase worked")
	}
	if st := m.Status(); st.Store != KindFilePlain || !m.Enabled() {
		t.Fatalf("after failed migrate: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir2, "secrets.key")); err != nil {
		t.Fatal("old store lost the key after a failed migrate")
	}
	if got, err := m.Open(b, s); err != nil || string(got) != "value" {
		t.Fatalf("open after failed migrate: %v", err)
	}

	// A target that holds another key is refused.
	dir3 := t.TempDir()
	newTestManager(t, KindFilePlain, Options{Dir: dir3}, false)
	if err := m.Use(ctx, KindFilePlain, Options{Dir: dir3}, nil); err == nil || !strings.Contains(err.Error(), "another master key") {
		t.Fatalf("target with another key: %v", err)
	}
}

func TestManagerExport(t *testing.T) {
	m, _ := newTestManager(t, KindFilePlain, Options{Dir: t.TempDir()}, false)
	b, err := m.Export([]byte("a long passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := OpenBackup(b, []byte("a long passphrase"))
	if err != nil || r.Current != m.Status().KeyID {
		t.Fatalf("export: %v", err)
	}
}
