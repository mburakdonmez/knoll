package secrets

import (
	"errors"
	"testing"
	"time"
)

func TestBackupRoundTrip(t *testing.T) {
	r := newRing(t)
	if _, err := r.Rotate(time.Now()); err != nil {
		t.Fatal(err)
	}
	pass := []byte("correct horse battery staple")
	b, err := SealBackup(r, pass, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if b.Format != backupFormat || b.KDF != "argon2id" || b.Time != 3 || b.MemoryKiB != 65536 || b.Threads != 4 {
		t.Fatalf("backup params: %+v", b)
	}
	if len(b.KeyIDs) != 2 || b.KeyIDs[0] != r.Current {
		t.Fatalf("key ids = %v", b.KeyIDs)
	}
	got, err := OpenBackup(b, pass)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Marshal()) != string(r.Marshal()) {
		t.Fatal("backup ring differs")
	}

	if _, err := OpenBackup(b, []byte("wrong passphrase!!")); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	b2 := b
	b2.KeyIDs = []string{"mk_other"}
	if _, err := OpenBackup(b2, pass); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("changed key ids: %v", err)
	}
	b3 := b
	b3.MemoryKiB = 1 << 30
	if _, err := OpenBackup(b3, pass); err == nil {
		t.Fatal("huge memory parameter accepted")
	}
}

func TestArgon2idTiming(t *testing.T) {
	p, err := newKDFParams()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	key, err := p.derive([]byte("a passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	Zero(key)
	t.Logf("TIMING argon2id derive (t=3, m=64MiB, p=4): %v", time.Since(start))
}
