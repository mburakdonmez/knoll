package update

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// releasePubKeys signs SHA256SUMS: one base64 ed25519 key per line (scripts/release-key.sh).
//
//go:embed release_pub.key
var releasePubKeys []byte

// testKeys replaces the embedded keys in builds with the updatetest tag
// (keys_updatetest.go). Release builds do not have that file.
var testKeys func() []ed25519.PublicKey

// testBroken is set in updatetest builds: a version that refuses to start (the rollback test).
var testBroken func(version string) bool

// BrokenForTest reports whether this updatetest build of version must not start its server.
func BrokenForTest(version string) bool { return testBroken != nil && testBroken(version) }

// testBrokenUpdater and testMark are set in updatetest builds: an updater that exits at once, and step labels with the updater version.
var (
	testBrokenUpdater func(version string) bool
	testMark          func() bool
)

// BrokenUpdaterForTest reports whether this updatetest build of version must exit before it takes a run.
func BrokenUpdaterForTest(version string) bool {
	return testBrokenUpdater != nil && testBrokenUpdater(version)
}

// ParseKeys reads a release_pub.key file.
func ParseKeys(b []byte) ([]ed25519.PublicKey, error) {
	var keys []ed25519.PublicKey
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(line)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("release key %q is not a base64 ed25519 public key", line)
		}
		keys = append(keys, ed25519.PublicKey(raw))
	}
	return keys, sc.Err()
}

// TrustedKeys are the keys this build accepts.
func TrustedKeys() []ed25519.PublicKey {
	if testKeys != nil {
		if k := testKeys(); len(k) > 0 {
			return k
		}
	}
	keys, err := ParseKeys(releasePubKeys)
	if err != nil {
		panic(err) // the embedded file is checked by TestEmbeddedKey
	}
	return keys
}

// Fingerprint is "SHA256:" and the hex SHA-256 of a public key.
func Fingerprint(k ed25519.PublicKey) string {
	sum := sha256.Sum256(k)
	return "SHA256:" + hex.EncodeToString(sum[:])
}

// ErrSignature means SHA256SUMS is not signed by a trusted key.
var ErrSignature = errors.New("the signature of SHA256SUMS does not verify with the Knoll release key")

// VerifySums checks sig (base64 ed25519 over sums) with keys and returns the
// SHA-256 of each file in sums.
func VerifySums(sums, sig []byte, keys []ed25519.PublicKey) (map[string]string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return nil, fmt.Errorf("%w: SHA256SUMS.sig is not a base64 ed25519 signature", ErrSignature)
	}
	ok := false
	for _, k := range keys {
		if ed25519.Verify(k, sums, raw) {
			ok = true
			break
		}
	}
	if !ok {
		return nil, ErrSignature
	}
	return ParseSums(sums)
}

// ParseSums reads "<sha256>  <name>" lines (shasum and sha256sum format).
func ParseSums(b []byte) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 || len(f[0]) != 64 {
			return nil, fmt.Errorf("SHA256SUMS: bad line %q", line)
		}
		if _, err := hex.DecodeString(f[0]); err != nil {
			return nil, fmt.Errorf("SHA256SUMS: bad line %q", line)
		}
		out[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
	}
	if len(out) == 0 {
		return nil, errors.New("SHA256SUMS is empty")
	}
	return out, nil
}

// ErrChecksum means a downloaded file does not match SHA256SUMS.
var ErrChecksum = errors.New("checksum mismatch")

// VerifyFile checks the SHA-256 of the file at path.
func VerifyFile(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != strings.ToLower(want) {
		return fmt.Errorf("%w: %s has %s, SHA256SUMS says %s", ErrChecksum, path, got, want)
	}
	return nil
}
