// Command signtool makes and uses the ed25519 key that signs SHA256SUMS of a
// release. scripts/release-key.sh runs it; private keys pass on stdin only.
//
//	signtool keygen               prints the private key (base64 seed), then the public key
//	signtool public < priv        prints the public key of a private key
//	signtool sign FILE < priv     prints the base64 signature of FILE
//	signtool verify KEYS FILE SIG checks SIG over FILE with a release_pub.key file
//	signtool fingerprint KEYS     prints the fingerprint of each key in a release_pub.key file
package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mburakdonmez/knoll/internal/update"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "signtool:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: signtool keygen | public | sign FILE | verify KEYS FILE SIG | fingerprint KEYS")
	}
	b64 := base64.StdEncoding
	switch cmd := args[0]; {
	case cmd == "keygen" && len(args) == 1:
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		fmt.Println(b64.EncodeToString(priv.Seed()))
		fmt.Println(b64.EncodeToString(pub))
	case cmd == "public" && len(args) == 1:
		priv, err := readPrivate()
		if err != nil {
			return err
		}
		fmt.Println(b64.EncodeToString(priv.Public().(ed25519.PublicKey)))
	case cmd == "sign" && len(args) == 2:
		priv, err := readPrivate()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		fmt.Println(b64.EncodeToString(ed25519.Sign(priv, data)))
	case cmd == "verify" && len(args) == 4:
		keys, err := readKeys(args[1])
		if err != nil {
			return err
		}
		data, err := os.ReadFile(args[2])
		if err != nil {
			return err
		}
		sig, err := os.ReadFile(args[3])
		if err != nil {
			return err
		}
		if _, err := update.VerifySums(data, sig, keys); err != nil {
			return err
		}
		fmt.Println("signature OK")
	case cmd == "fingerprint" && len(args) == 2:
		keys, err := readKeys(args[1])
		if err != nil {
			return err
		}
		for _, k := range keys {
			fmt.Println(update.Fingerprint(k))
		}
	default:
		return fmt.Errorf("unknown command or arguments: %s", strings.Join(args, " "))
	}
	return nil
}

func readPrivate() (ed25519.PrivateKey, error) {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return nil, errors.New("no private key on stdin")
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the private key on stdin is not a base64 ed25519 seed")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func readKeys(path string) ([]ed25519.PublicKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	keys, err := update.ParseKeys(b)
	if err == nil && len(keys) == 0 {
		err = fmt.Errorf("%s has no key", path)
	}
	return keys, err
}
