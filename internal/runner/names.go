package runner

import (
	"crypto/rand"
	"encoding/hex"
	"math/big"
	"regexp"
	"strings"
)

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	denIDRE  = regexp.MustCompile(`^[0-9a-f]{12}$`)
	envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ValidName reports whether name is a valid den name.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// ValidID reports whether id looks like a den id.
func ValidID(id string) bool { return denIDRE.MatchString(id) }

func newID() string { return randomHex(6) }

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b)
}

const passwordAlphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// newVNCPassword returns 8 characters: VncAuth uses only the first 8.
func newVNCPassword() string {
	var sb strings.Builder
	for range 8 {
		sb.WriteByte(passwordAlphabet[randInt(len(passwordAlphabet))])
	}
	return sb.String()
}

func randInt(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic("crypto/rand: " + err.Error())
	}
	return int(v.Int64())
}

var adjectives = []string{
	"amber", "bold", "brave", "bright", "calm", "clever", "cosy", "crisp", "curious", "dapper",
	"eager", "fancy", "fluffy", "gentle", "glad", "golden", "happy", "humble", "jolly", "keen",
	"kind", "lively", "lucky", "merry", "mellow", "nimble", "noble", "plucky", "proud", "quick",
	"quiet", "rapid", "rosy", "shy", "silver", "snug", "sunny", "swift", "tidy", "witty",
}

var animals = []string{
	"badger", "beaver", "bunny", "chipmunk", "coyote", "ferret", "fox", "gopher", "hamster", "hare",
	"hedgehog", "lemming", "marmot", "meerkat", "mole", "mouse", "otter", "pika", "platypus", "prairie-dog",
	"puffin", "rabbit", "raccoon", "shrew", "skunk", "squirrel", "stoat", "vole", "weasel", "wombat",
	"wolverine", "armadillo", "aardvark", "dormouse", "jerboa", "mink", "numbat", "pangolin", "tortoise", "kiwi",
}

// generateName returns a random "<adjective>-<animal>" name.
func generateName() string {
	return adjectives[randInt(len(adjectives))] + "-" + animals[randInt(len(animals))]
}

// hostname turns a den name into a valid host name (no leading or trailing hyphen).
func hostname(name string) string {
	h := strings.Trim(name, "-")
	if h == "" {
		return "den"
	}
	return h
}
