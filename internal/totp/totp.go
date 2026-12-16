// Package totp reads TOTP seeds (an otpauth://totp/ URI or a base32 seed)
// and makes their codes (RFC 6238 on RFC 4226).
package totp

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Seed limits in bytes. 80 bits is the shortest seed that services use.
const (
	MinSeed  = 10
	MaxSeed  = 512
	maxLabel = 200 // runes of the issuer and of the account
)

// Key is a parsed TOTP secret.
type Key struct {
	Seed      []byte
	Issuer    string
	Account   string
	Algorithm string // SHA1, SHA256 or SHA512
	Digits    int    // 6 or 8
	Period    int    // seconds
}

// Parse reads an otpauth://totp/ URI or a base32 seed. Errors never quote
// the seed.
func Parse(value string) (Key, error) {
	value = strings.TrimSpace(value)
	k := Key{Algorithm: model.TOTPDefaultAlgorithm, Digits: model.TOTPDefaultDigits, Period: model.TOTPDefaultPeriod}
	if value == "" {
		return k, errors.New("the value is empty: give an otpauth://totp/ URI or a base32 seed")
	}
	scheme, _, isURI := strings.Cut(value, "://")
	if !isURI || !strings.EqualFold(scheme, "otpauth") {
		seed, err := decodeSeed(value)
		k.Seed = seed
		return k, err
	}
	u, err := url.Parse(value)
	if err != nil {
		return k, errors.New("the otpauth URI does not parse: check its label and its query")
	}
	switch strings.ToLower(u.Host) {
	case "totp":
	case "hotp":
		return k, errors.New("HOTP (otpauth://hotp/) is not supported: give a TOTP URI (otpauth://totp/)")
	default:
		return k, errors.New("the URI must start with otpauth://totp/")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return k, errors.New("the query of the otpauth URI does not parse")
	}
	issuer, account, err := splitLabel(u.EscapedPath())
	if err != nil {
		return k, err
	}
	k.Issuer, k.Account = issuer, account
	if v := strings.TrimSpace(q.Get("issuer")); v != "" {
		k.Issuer = v
	}
	for _, s := range []string{k.Issuer, k.Account} {
		if utf8.RuneCountInString(s) > maxLabel || strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return k, fmt.Errorf("the issuer and the account have at most %d characters, without control characters", maxLabel)
		}
	}
	if v := q.Get("algorithm"); v != "" {
		switch a := strings.ToUpper(v); a {
		case "SHA1", "SHA256", "SHA512":
			k.Algorithm = a
		default:
			return k, errors.New("algorithm must be SHA1, SHA256 or SHA512")
		}
	}
	if v := q.Get("digits"); v != "" {
		if k.Digits, err = strconv.Atoi(v); err != nil || k.Digits != 6 && k.Digits != 8 {
			return k, errors.New("digits must be 6 or 8")
		}
	}
	if v := q.Get("period"); v != "" {
		if k.Period, err = strconv.Atoi(v); err != nil || k.Period < 1 || k.Period > model.TOTPMaxPeriod {
			return k, fmt.Errorf("period must be 1 to %d seconds", model.TOTPMaxPeriod)
		}
	}
	if !q.Has("secret") || strings.TrimSpace(q.Get("secret")) == "" {
		return k, errors.New("the otpauth URI has no secret parameter")
	}
	k.Seed, err = decodeSeed(q.Get("secret"))
	return k, err
}

// decodeSeed reads base32 without padding. It accepts lower case, blanks,
// dashes and padding.
func decodeSeed(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return unicode.ToUpper(r)
	}, s)
	s = strings.TrimRight(s, "=")
	if s == "" {
		return nil, errors.New("the seed is empty")
	}
	b, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s)
	switch {
	case err != nil:
		return nil, errors.New("the seed is not valid base32 (the letters A-Z and the digits 2-7)")
	case len(b) < MinSeed:
		return nil, fmt.Errorf("the seed is too short: a TOTP seed has at least %d bytes (16 base32 characters)", MinSeed)
	case len(b) > MaxSeed:
		return nil, fmt.Errorf("the seed is too long: at most %d bytes", MaxSeed)
	}
	return b, nil
}

// splitLabel reads the label "issuer:account" or "account" of a raw path.
// The separator is a literal colon, else the first %3A. A colon in a part
// is %3A.
func splitLabel(raw string) (string, string, error) {
	raw = strings.TrimPrefix(raw, "/")
	issuer, account, ok := strings.Cut(raw, ":")
	if !ok {
		if i := strings.Index(strings.ToUpper(raw), "%3A"); i >= 0 {
			issuer, account, ok = raw[:i], raw[i+3:], true
		}
	}
	if !ok {
		issuer, account = "", raw
	}
	bad := errors.New("the label of the otpauth URI is not valid URL encoding")
	i, err := url.PathUnescape(issuer)
	if err != nil {
		return "", "", bad
	}
	a, err := url.PathUnescape(account)
	if err != nil {
		return "", "", bad
	}
	return strings.TrimSpace(i), strings.TrimSpace(a), nil
}

// pathEscape escapes a label part: a blank is %20, and a colon is %3A.
func pathEscape(s string) string { return strings.ReplaceAll(url.PathEscape(s), ":", "%3A") }

// queryEscape escapes a query value with %20 for a blank, which every
// authenticator app reads.
func queryEscape(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

// URI is the normalized otpauth URI of k: the stored value of a TOTP secret.
func (k Key) URI() string {
	label := pathEscape(k.Account)
	if k.Issuer != "" {
		label = pathEscape(k.Issuer) + ":" + label
	}
	var b strings.Builder
	b.WriteString("otpauth://totp/" + label + "?secret=")
	b.WriteString(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(k.Seed))
	if k.Issuer != "" {
		b.WriteString("&issuer=" + queryEscape(k.Issuer))
	}
	fmt.Fprintf(&b, "&algorithm=%s&digits=%d&period=%d", k.Algorithm, k.Digits, k.Period)
	return b.String()
}

// Info is the public part of k.
func (k Key) Info() model.TOTPInfo {
	return model.TOTPInfo{Issuer: k.Issuer, Account: k.Account, Algorithm: k.Algorithm, Digits: k.Digits, Period: k.Period}
}

// Zero overwrites the seed.
func (k *Key) Zero() { clear(k.Seed) }

// Code is the code of k at t and the time it expires (the end of the period).
func (k Key) Code(t time.Time) (string, time.Time) {
	period := int64(k.Period)
	counter := t.Unix() / period
	if t.Unix() < 0 {
		counter = 0
	}
	return HOTP(k.Seed, uint64(counter), k.Digits, k.Algorithm), time.Unix((counter+1)*period, 0)
}

// HOTP is the RFC 4226 code of seed at counter with the hash algorithm
// (SHA1, SHA256 or SHA512; empty is SHA1).
func HOTP(seed []byte, counter uint64, digits int, algorithm string) string {
	var h func() hash.Hash
	switch algorithm {
	case "SHA256":
		h = sha256.New
	case "SHA512":
		h = sha512.New
	default:
		h = sha1.New
	}
	mac := hmac.New(h, seed)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, bin%mod)
}
