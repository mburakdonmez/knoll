//go:build linux

package secrets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSystemdCredsReal runs the real systemd-creds. It runs only with
// KNOLL_TEST_SYSTEMD_CREDS set to a folder that the two phases share:
//
//	save: encrypt a new ring into <dir>/secrets.key.cred, decrypt it, store its hash
//	unit: under a unit with LoadCredentialEncrypted=, Load must read
//	      $CREDENTIALS_DIRECTORY without running systemd-creds
func TestSystemdCredsReal(t *testing.T) {
	dir := os.Getenv("KNOLL_TEST_SYSTEMD_CREDS")
	if dir == "" {
		t.Skip("set KNOLL_TEST_SYSTEMD_CREDS=<dir> (and KNOLL_TEST_SYSTEMD_PHASE=save|unit)")
	}
	ctx := context.Background()
	o := Options{Dir: dir, CredName: "knoll-test-creds"}
	switch os.Getenv("KNOLL_TEST_SYSTEMD_PHASE") {
	case "save":
		st, err := OpenStore(KindSystemdCreds, o)
		if err != nil {
			t.Fatal(err)
		}
		ring := newRing(t).Marshal()
		start := time.Now()
		if err := st.Save(ctx, ring); err != nil {
			t.Fatal(err)
		}
		t.Logf("systemd-creds encrypt: %s", time.Since(start).Round(time.Millisecond))
		start = time.Now()
		got, err := st.Load(ctx)
		if err != nil || !bytes.Equal(got, ring) {
			t.Fatalf("load: %v", err)
		}
		t.Logf("systemd-creds decrypt: %s", time.Since(start).Round(time.Millisecond))
		blob, _ := os.ReadFile(filepath.Join(dir, "secrets.key.cred"))
		if bytes.Contains(blob, ring) || len(blob) == 0 {
			t.Fatal("the credential file holds the plain ring")
		}
		sum := sha256.Sum256(ring)
		if err := os.WriteFile(filepath.Join(dir, "ring.sha256"), []byte(hex.EncodeToString(sum[:])), 0o600); err != nil {
			t.Fatal(err)
		}
	case "unit":
		if os.Getenv("CREDENTIALS_DIRECTORY") == "" {
			t.Fatal("no CREDENTIALS_DIRECTORY: run under a unit with LoadCredentialEncrypted=")
		}
		f := &fakeRunner{}
		o.Exec = f
		st, err := OpenStore(KindSystemdCreds, o)
		if err != nil {
			t.Fatal(err)
		}
		got, err := st.Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range f.calls {
			if c.Args[0] != "--version" {
				t.Fatalf("Load ran systemd-creds %v", c.Args)
			}
		}
		want, _ := os.ReadFile(filepath.Join(dir, "ring.sha256"))
		sum := sha256.Sum256(got)
		if hex.EncodeToString(sum[:]) != strings.TrimSpace(string(want)) {
			t.Fatal("the ring from $CREDENTIALS_DIRECTORY differs from the saved ring")
		}
		if _, err := ParseKeyring(got); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("KNOLL_TEST_SYSTEMD_PHASE must be save or unit")
	}
}
