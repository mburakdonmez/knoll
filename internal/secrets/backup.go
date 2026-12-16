package secrets

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ErrBadPassphrase means that the passphrase does not open the sealed key.
var ErrBadPassphrase = errors.New("the passphrase is not correct, or the data was changed")

// Argon2id parameters of new seals: t=3, m=64 MiB, p=4.
const (
	kdfArgon2id     = "argon2id"
	argonTime       = 3
	argonMemoryKiB  = 64 * 1024
	argonThreads    = 4
	argonSaltSize   = 16
	backupFormat    = "knoll-secrets-backup-1"
	maxArgonTime    = 16
	maxArgonMemory  = 1024 * 1024 // KiB: 1 GiB
	maxArgonThreads = 64
)

// kdfParams are the Argon2id settings stored next to a passphrase seal.
type kdfParams struct {
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
	Salt      []byte
}

func newKDFParams() (kdfParams, error) {
	p := kdfParams{Time: argonTime, MemoryKiB: argonMemoryKiB, Threads: argonThreads, Salt: make([]byte, argonSaltSize)}
	_, err := rand.Read(p.Salt)
	return p, err
}

// derive returns the AES key. It refuses parameters that a changed file
// could use to make the relay spend too much time or memory.
func (p kdfParams) derive(passphrase []byte) ([]byte, error) {
	if p.Time == 0 || p.Time > maxArgonTime || p.MemoryKiB < 8*uint32(max(p.Threads, 1)) ||
		p.MemoryKiB > maxArgonMemory || p.Threads == 0 || p.Threads > maxArgonThreads || len(p.Salt) < 8 {
		return nil, errors.New("the Argon2id parameters are not in the allowed range")
	}
	if len(passphrase) == 0 {
		return nil, errors.New("the passphrase is empty")
	}
	return argon2.IDKey(passphrase, p.Salt, p.Time, p.MemoryKiB, p.Threads, keySize), nil
}

// sealWithPassphrase encrypts plaintext with AES-256-GCM under the Argon2id
// key of passphrase. aad binds the ciphertext to its format.
func sealWithPassphrase(p kdfParams, passphrase, plaintext, aad []byte) (nonce, ct []byte, err error) {
	key, err := p.derive(passphrase)
	if err != nil {
		return nil, nil, err
	}
	defer Zero(key)
	return seal(key, plaintext, aad)
}

func openWithPassphrase(p kdfParams, passphrase, nonce, ct, aad []byte) ([]byte, error) {
	key, err := p.derive(passphrase)
	if err != nil {
		return nil, err
	}
	defer Zero(key)
	pt, err := open(key, nonce, ct, aad)
	if err != nil {
		return nil, ErrBadPassphrase
	}
	return pt, nil
}

func backupAAD(b model.SecretsBackup) []byte {
	return []byte(b.Format + "\x00" + strings.Join(b.KeyIDs, ","))
}

// SealBackup seals the ring with a passphrase (format knoll-secrets-backup-1,
// Argon2id t=3 m=64MiB p=4, AES-256-GCM).
func SealBackup(r *Keyring, passphrase []byte, now time.Time) (model.SecretsBackup, error) {
	if r == nil || len(r.Keys) == 0 {
		return model.SecretsBackup{}, errors.New("there is no master key to back up")
	}
	p, err := newKDFParams()
	if err != nil {
		return model.SecretsBackup{}, err
	}
	b := model.SecretsBackup{
		Format: backupFormat, CreatedAt: now.UTC().Truncate(time.Second), KeyIDs: r.IDs(),
		KDF: kdfArgon2id, Time: p.Time, MemoryKiB: p.MemoryKiB, Threads: p.Threads, Salt: p.Salt,
	}
	data := r.Marshal()
	defer Zero(data)
	b.Nonce, b.Ciphertext, err = sealWithPassphrase(p, passphrase, data, backupAAD(b))
	if err != nil {
		return model.SecretsBackup{}, fmt.Errorf("seal the backup: %w", err)
	}
	return b, nil
}

// OpenBackup opens a backup of SealBackup. A wrong passphrase gives ErrBadPassphrase.
func OpenBackup(b model.SecretsBackup, passphrase []byte) (*Keyring, error) {
	if b.Format != backupFormat {
		return nil, fmt.Errorf("unknown backup format %q", b.Format)
	}
	if b.KDF != kdfArgon2id {
		return nil, fmt.Errorf("unknown key derivation %q", b.KDF)
	}
	p := kdfParams{Time: b.Time, MemoryKiB: b.MemoryKiB, Threads: b.Threads, Salt: b.Salt}
	data, err := openWithPassphrase(p, passphrase, b.Nonce, b.Ciphertext, backupAAD(b))
	if err != nil {
		return nil, err
	}
	defer Zero(data)
	return ParseKeyring(data)
}
