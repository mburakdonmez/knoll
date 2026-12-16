package secrets

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func newRing(t *testing.T) *Keyring {
	t.Helper()
	r, err := NewKeyring(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSealBinding(t *testing.T) {
	r := newRing(t)
	b := Binding{TeamID: "team1", SecretID: "sec1", Version: 1}
	value := []byte("hunter2-value")
	s, err := r.Seal(b, value)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(s.Ciphertext, value) {
		t.Fatal("ciphertext holds the plaintext")
	}
	got, err := r.Open(b, s)
	if err != nil || !bytes.Equal(got, value) {
		t.Fatalf("open = %q, %v", got, err)
	}

	moved := map[string]Binding{
		"other team":    {TeamID: "team2", SecretID: "sec1", Version: 1},
		"other secret":  {TeamID: "team1", SecretID: "sec2", Version: 1},
		"other version": {TeamID: "team1", SecretID: "sec1", Version: 2},
	}
	for name, mb := range moved {
		if _, err := r.Open(mb, s); !errors.Is(err, ErrDecrypt) {
			t.Errorf("%s: err = %v, want ErrDecrypt", name, err)
		}
	}

	other := newRing(t)
	other.Keys[0].ID = r.Current
	other.Current = r.Current
	if _, err := other.Open(b, s); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong key: err = %v, want ErrDecrypt", err)
	}
	if _, err := newRing(t).Open(b, s); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown key: err = %v, want ErrUnknownKey", err)
	}

	for _, field := range []string{"ciphertext", "nonce", "wrapped"} {
		c := Sealed{KeyID: s.KeyID, WrappedKey: bytes.Clone(s.WrappedKey), Nonce: bytes.Clone(s.Nonce), Ciphertext: bytes.Clone(s.Ciphertext)}
		switch field {
		case "ciphertext":
			c.Ciphertext[0] ^= 1
		case "nonce":
			c.Nonce[0] ^= 1
		case "wrapped":
			c.WrappedKey[len(c.WrappedKey)-1] ^= 1
		}
		if _, err := r.Open(b, c); !errors.Is(err, ErrDecrypt) {
			t.Errorf("flipped %s: err = %v, want ErrDecrypt", field, err)
		}
	}
}

func TestKeyringRewrapKeep(t *testing.T) {
	r := newRing(t)
	old := r.Current
	b := Binding{TeamID: "t", SecretID: "s", Version: 3}
	s, err := r.Seal(b, []byte("v"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Rotate(time.Now()); err != nil {
		t.Fatal(err)
	}
	s2, err := r.Rewrap(b, s)
	if err != nil {
		t.Fatal(err)
	}
	if s2.KeyID != r.Current || !bytes.Equal(s2.Ciphertext, s.Ciphertext) {
		t.Fatal("rewrap must change only the wrapped key")
	}
	r.Keep()
	if len(r.Keys) != 1 || r.Keys[0].ID == old {
		t.Fatalf("keep left %v", r.IDs())
	}
	if got, err := r.Open(b, s2); err != nil || string(got) != "v" {
		t.Fatalf("open after keep = %q, %v", got, err)
	}
	if _, err := r.Open(b, s); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("old seal after keep: %v", err)
	}
	parsed, err := ParseKeyring(r.Marshal())
	if err != nil || parsed.Current != r.Current {
		t.Fatalf("parse: %v", err)
	}
}
