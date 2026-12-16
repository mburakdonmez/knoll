//go:build darwin

package secrets

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestKeychainReal uses /usr/bin/security with a temporary keychain file.
// It never touches the login keychain: every command names the file.
func TestKeychainReal(t *testing.T) {
	if _, err := os.Stat(securityBin); err != nil {
		t.Skip("security is not installed")
	}
	ctx := context.Background()
	kc := filepath.Join(t.TempDir(), "knoll-test.keychain-db")
	const pw = "knoll-test-keychain"
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(securityBin, args...).CombinedOutput(); err != nil {
			t.Fatalf("security %s: %v: %s", args[0], err, out)
		}
	}
	run("create-keychain", "-p", pw, kc)
	t.Cleanup(func() {
		if out, err := exec.Command(securityBin, "delete-keychain", kc).CombinedOutput(); err != nil {
			t.Errorf("delete-keychain: %v: %s", err, out)
		}
	})
	run("unlock-keychain", "-p", pw, kc)
	run("set-keychain-settings", kc) // no -t: no lock timeout

	o := Options{Dir: t.TempDir(), Keychain: kc}
	st, err := OpenStore(KindKeychain, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(ctx); !errors.Is(err, ErrNoKey) {
		t.Fatalf("empty keychain: %v", err)
	}
	r := newRing(t)
	for range 8 { // a bigger ring checks the line length of security -i
		r.Rotate(time.Now())
	}
	ring := r.Marshal()
	if err := st.Save(ctx, ring); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := st.Load(ctx)
	t.Logf("TIMING keychain Load (security find-generic-password): %v", time.Since(start))
	if err != nil || !bytes.Equal(got, ring) {
		t.Fatalf("load: %v", err)
	}
	// -U updates the item in place.
	ring2 := newRing(t).Marshal()
	if err := st.Save(ctx, ring2); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Load(ctx); err != nil || !bytes.Equal(got, ring2) {
		t.Fatalf("load after update: %v", err)
	}

	// The Manager on the real keychain: first start, then a second start.
	m, _ := newTestManager(t, KindKeychain, Options{Dir: t.TempDir(), Keychain: kc}, false)
	if s := m.Status(); !m.Enabled() || s.Store != KindKeychain {
		t.Fatalf("manager: %+v", s)
	}
	// A file store with a typed passphrase moves into the temporary keychain.
	fileDir := t.TempDir()
	fm, _ := newTestManager(t, KindFile, Options{Dir: fileDir}, false)
	if err := fm.Use(ctx, KindFile, Options{Dir: fileDir, Passphrase: []byte("keychain move passphrase")}, nil); err != nil {
		t.Fatal(err)
	}
	ko := Options{Dir: fileDir, Keychain: kc}
	if err := fm.Use(ctx, KindKeychain, ko, nil); err != nil || fm.Status().Store != KindKeychain {
		t.Fatalf("move into the keychain: %v %+v", err, fm.Status())
	}
	if _, err := os.Stat(filepath.Join(fileDir, "secrets.key")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the file store kept the key after the move")
	}
	for _, p := range Probe(ctx, ko) {
		if p.Kind == KindKeychain && !p.Available {
			t.Fatalf("probe of the temporary keychain: %+v", p)
		}
	}

	if err := st.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(ctx); !errors.Is(err, ErrNoKey) {
		t.Fatalf("after delete: %v", err)
	}
	if err := st.Delete(ctx); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}
