// Package secrets is the envelope encryption of team secrets and the stores
// of the relay master key. Each secret version is sealed with its own data
// key (AES-256-GCM); the master key wraps the data keys. The relay database
// keeps only ciphertext and wrapped keys.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
)

const keySize = 32

var (
	// ErrDecrypt hides why a value did not open: wrong key, moved ciphertext or a changed byte.
	ErrDecrypt = errors.New("secret does not decrypt with this master key")
	// ErrUnknownKey means the wrapped key names a master key that the key ring does not have.
	ErrUnknownKey = errors.New("the master key of this secret is not in the key ring")
)

// Binding is the place of a sealed value. It is the additional data of both
// AES-GCM seals, so a ciphertext moved to another team, secret or version
// does not open.
type Binding struct {
	TeamID   string
	SecretID string
	Version  int
}

func (b Binding) aad(purpose, keyID string) []byte {
	return []byte(purpose + "\x00" + keyID + "\x00" + b.TeamID + "\x00" + b.SecretID + "\x00" + strconv.Itoa(b.Version))
}

// Sealed is one encrypted value with its wrapped data key.
type Sealed struct {
	KeyID      string // the master key that wraps WrappedKey
	WrappedKey []byte // nonce + AES-GCM(data key)
	Nonce      []byte
	Ciphertext []byte
}

// MasterKey is one key of the ring.
type MasterKey struct {
	ID        string    `json:"id"`
	Key       []byte    `json:"key"`
	CreatedAt time.Time `json:"created_at"`
}

// Keyring holds the master keys. Current wraps new data keys; older keys
// open data keys that a rotation did not rewrap yet.
type Keyring struct {
	Format  string      `json:"format"`
	Current string      `json:"current"`
	Keys    []MasterKey `json:"keys"`
	// Since is when the relay made its first master key. Rings of 0.2.4 lack it.
	Since time.Time `json:"since,omitzero"`
	// Rotated is the time of the last rotation of Manager.Rotate.
	Rotated time.Time `json:"rotated,omitzero"`
}

const ringFormat = "knoll-secrets-keyring-1"

// NewKeyring returns a ring with one new random key.
func NewKeyring(now time.Time) (*Keyring, error) {
	k := &Keyring{Format: ringFormat, Since: now.UTC().Truncate(time.Second)}
	if _, err := k.Rotate(now); err != nil {
		return nil, err
	}
	return k, nil
}

// ParseKeyring reads a ring written by Marshal.
func ParseKeyring(data []byte) (*Keyring, error) {
	var k Keyring
	if err := json.Unmarshal(data, &k); err != nil {
		return nil, fmt.Errorf("read master key ring: %w", err)
	}
	if k.Format != ringFormat {
		return nil, fmt.Errorf("read master key ring: unknown format %q", k.Format)
	}
	if _, err := k.key(k.Current); err != nil {
		return nil, fmt.Errorf("read master key ring: %w", err)
	}
	for _, m := range k.Keys {
		if len(m.Key) != keySize || m.ID == "" {
			return nil, errors.New("read master key ring: a key has a bad size or no id")
		}
	}
	return &k, nil
}

// Marshal encodes the ring. The caller wipes the result after use.
func (k *Keyring) Marshal() []byte {
	b, _ := json.Marshal(k)
	return b
}

// Clone returns a deep copy.
func (k *Keyring) Clone() *Keyring {
	c := &Keyring{Format: k.Format, Current: k.Current, Keys: make([]MasterKey, len(k.Keys)), Since: k.Since, Rotated: k.Rotated}
	for i, m := range k.Keys {
		c.Keys[i] = MasterKey{ID: m.ID, Key: slices.Clone(m.Key), CreatedAt: m.CreatedAt}
	}
	return c
}

// Wipe zeroes every key.
func (k *Keyring) Wipe() {
	for _, m := range k.Keys {
		Zero(m.Key)
	}
}

// Rotate adds a new key and makes it current.
func (k *Keyring) Rotate(now time.Time) (MasterKey, error) {
	m := MasterKey{ID: randomID(), Key: make([]byte, keySize), CreatedAt: now.UTC().Truncate(time.Second)}
	if _, err := rand.Read(m.Key); err != nil {
		return MasterKey{}, err
	}
	k.Keys = append(k.Keys, m)
	k.Current = m.ID
	return m, nil
}

// Keep removes every key except the current one and the ids in keep.
func (k *Keyring) Keep(keep ...string) {
	out := k.Keys[:0]
	for _, m := range k.Keys {
		if m.ID == k.Current || slices.Contains(keep, m.ID) {
			out = append(out, m)
		} else {
			Zero(m.Key)
		}
	}
	k.Keys = out
}

// Merge adds the keys of o that k lacks. The current key stays.
func (k *Keyring) Merge(o *Keyring) {
	if !o.Since.IsZero() && (k.Since.IsZero() || o.Since.Before(k.Since)) {
		k.Since = o.Since
	}
	if o.Rotated.After(k.Rotated) {
		k.Rotated = o.Rotated
	}
	for _, m := range o.Keys {
		if _, err := k.key(m.ID); err != nil {
			k.Keys = append(k.Keys, MasterKey{ID: m.ID, Key: slices.Clone(m.Key), CreatedAt: m.CreatedAt})
		}
	}
}

// CurrentKey is the key that wraps new data keys.
func (k *Keyring) CurrentKey() MasterKey {
	m, _ := k.key(k.Current)
	return m
}

// Made is when the relay made its first master key: Since, else the
// oldest key of the ring.
func (k *Keyring) Made() time.Time {
	t := k.Since
	for _, m := range k.Keys {
		if !m.CreatedAt.IsZero() && (t.IsZero() || m.CreatedAt.Before(t)) {
			t = m.CreatedAt
		}
	}
	return t
}

// IDs are the key ids of the ring, current first.
func (k *Keyring) IDs() []string {
	out := []string{k.Current}
	for _, m := range k.Keys {
		if m.ID != k.Current {
			out = append(out, m.ID)
		}
	}
	return out
}

func (k *Keyring) key(id string) (MasterKey, error) {
	for _, m := range k.Keys {
		if m.ID == id {
			if len(m.Key) != keySize {
				return MasterKey{}, errors.New("master key has a bad size")
			}
			return m, nil
		}
	}
	return MasterKey{}, ErrUnknownKey
}

// Seal encrypts plaintext for b with a new data key wrapped by the current key.
func (k *Keyring) Seal(b Binding, plaintext []byte) (Sealed, error) {
	mk, err := k.key(k.Current)
	if err != nil {
		return Sealed{}, err
	}
	dek := make([]byte, keySize)
	defer Zero(dek)
	if _, err := rand.Read(dek); err != nil {
		return Sealed{}, err
	}
	nonce, ct, err := seal(dek, plaintext, b.aad("value", ""))
	if err != nil {
		return Sealed{}, err
	}
	wrapped, err := wrap(mk, b, dek)
	if err != nil {
		return Sealed{}, err
	}
	return Sealed{KeyID: mk.ID, WrappedKey: wrapped, Nonce: nonce, Ciphertext: ct}, nil
}

// Open decrypts s. The caller zeroes the result after use.
func (k *Keyring) Open(b Binding, s Sealed) ([]byte, error) {
	dek, err := k.unwrap(b, s)
	if err != nil {
		return nil, err
	}
	defer Zero(dek)
	pt, err := open(dek, s.Nonce, s.Ciphertext, b.aad("value", ""))
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

// Rewrap wraps the data key of s with the current key. The value
// ciphertext does not change.
func (k *Keyring) Rewrap(b Binding, s Sealed) (Sealed, error) {
	if s.KeyID == k.Current {
		return s, nil
	}
	dek, err := k.unwrap(b, s)
	if err != nil {
		return Sealed{}, err
	}
	defer Zero(dek)
	mk, err := k.key(k.Current)
	if err != nil {
		return Sealed{}, err
	}
	wrapped, err := wrap(mk, b, dek)
	if err != nil {
		return Sealed{}, err
	}
	s.KeyID, s.WrappedKey = mk.ID, wrapped
	return s, nil
}

func (k *Keyring) unwrap(b Binding, s Sealed) ([]byte, error) {
	mk, err := k.key(s.KeyID)
	if err != nil {
		return nil, err
	}
	if len(s.WrappedKey) < 12 {
		return nil, ErrDecrypt
	}
	dek, err := open(mk.Key, s.WrappedKey[:12], s.WrappedKey[12:], b.aad("data-key", mk.ID))
	if err != nil || len(dek) != keySize {
		return nil, ErrDecrypt
	}
	return dek, nil
}

func wrap(mk MasterKey, b Binding, dek []byte) ([]byte, error) {
	nonce, ct, err := seal(mk.Key, dek, b.aad("data-key", mk.ID))
	if err != nil {
		return nil, err
	}
	return append(nonce, ct...), nil
}

func seal(key, plaintext, aad []byte) (nonce, ct []byte, err error) {
	g, err := gcm(key)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, g.Seal(nil, nonce, plaintext, aad), nil
}

func open(key, nonce, ct, aad []byte) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != g.NonceSize() {
		return nil, ErrDecrypt
	}
	return g.Open(nil, nonce, ct, aad)
}

func gcm(key []byte) (cipher.AEAD, error) {
	if len(key) != keySize {
		return nil, errors.New("key must be 32 bytes")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// Zero overwrites b with zeros.
func Zero(b []byte) { clear(b) }

func randomID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return "mk_" + hex.EncodeToString(b)
}
