package totp

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B: 8 digits, period 30.
func TestRFC6238(t *testing.T) {
	seeds := map[string]string{
		"SHA1":   "12345678901234567890",
		"SHA256": "12345678901234567890123456789012",
		"SHA512": "1234567890123456789012345678901234567890123456789012345678901234",
	}
	for _, c := range []struct {
		unix int64
		want map[string]string
	}{
		{59, map[string]string{"SHA1": "94287082", "SHA256": "46119246", "SHA512": "90693936"}},
		{1111111109, map[string]string{"SHA1": "07081804", "SHA256": "68084774", "SHA512": "25091201"}},
		{1111111111, map[string]string{"SHA1": "14050471", "SHA256": "67062674", "SHA512": "99943326"}},
		{1234567890, map[string]string{"SHA1": "89005924", "SHA256": "91819424", "SHA512": "93441116"}},
		{2000000000, map[string]string{"SHA1": "69279037", "SHA256": "90698825", "SHA512": "38618901"}},
		{20000000000, map[string]string{"SHA1": "65353130", "SHA256": "77737706", "SHA512": "47863826"}},
	} {
		for alg, want := range c.want {
			k := Key{Seed: []byte(seeds[alg]), Algorithm: alg, Digits: 8, Period: 30}
			got, exp := k.Code(time.Unix(c.unix, 0))
			if got != want {
				t.Errorf("%s at %d = %s, want %s", alg, c.unix, got, want)
			}
			if exp.Unix() != (c.unix/30+1)*30 {
				t.Errorf("%s at %d expires %d", alg, c.unix, exp.Unix())
			}
		}
	}
}

// RFC 4226 appendix D.
func TestRFC4226(t *testing.T) {
	want := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for i, w := range want {
		if got := HOTP([]byte("12345678901234567890"), uint64(i), 6, "SHA1"); got != w {
			t.Errorf("counter %d = %s, want %s", i, got, w)
		}
	}
}

func TestParse(t *testing.T) {
	// "12345678901234567890" in base32.
	const seed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for _, c := range []struct {
		in   string
		want Key
		uri  string
	}{
		{seed, Key{Algorithm: "SHA1", Digits: 6, Period: 30},
			"otpauth://totp/?secret=" + seed + "&algorithm=SHA1&digits=6&period=30"},
		{" gezd gnbv-gy3t qojq gezd gnbv gy3t qojq====\n", Key{Algorithm: "SHA1", Digits: 6, Period: 30},
			"otpauth://totp/?secret=" + seed + "&algorithm=SHA1&digits=6&period=30"},
		{"otpauth://totp/ACME%20Co:jane@example.com?secret=" + seed + "&issuer=ACME%20Co&algorithm=sha256&digits=8&period=60",
			Key{Issuer: "ACME Co", Account: "jane@example.com", Algorithm: "SHA256", Digits: 8, Period: 60},
			"otpauth://totp/ACME%20Co:jane@example.com?secret=" + seed + "&issuer=ACME%20Co&algorithm=SHA256&digits=8&period=60"},
		// The label separator as %3A, the issuer from the label only.
		{"OTPAUTH://TOTP/Example%3Aalice?secret=" + strings.ToLower(seed),
			Key{Issuer: "Example", Account: "alice", Algorithm: "SHA1", Digits: 6, Period: 30},
			"otpauth://totp/Example:alice?secret=" + seed + "&issuer=Example&algorithm=SHA1&digits=6&period=30"},
		// The issuer parameter wins; a colon and a plus in the parts survive.
		{"otpauth://totp/Old:bob%3Ax+y?secret=" + seed + "&issuer=New%3AOne",
			Key{Issuer: "New:One", Account: "bob:x+y", Algorithm: "SHA1", Digits: 6, Period: 30},
			"otpauth://totp/New%3AOne:bob%3Ax+y?secret=" + seed + "&issuer=New%3AOne&algorithm=SHA1&digits=6&period=30"},
		{"otpauth://totp/plain?secret=" + seed, Key{Account: "plain", Algorithm: "SHA1", Digits: 6, Period: 30},
			"otpauth://totp/plain?secret=" + seed + "&algorithm=SHA1&digits=6&period=30"},
	} {
		k, err := Parse(c.in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.in, err)
		}
		if string(k.Seed) != "12345678901234567890" || k.Issuer != c.want.Issuer || k.Account != c.want.Account ||
			k.Algorithm != c.want.Algorithm || k.Digits != c.want.Digits || k.Period != c.want.Period {
			t.Errorf("Parse(%q) = %+v", c.in, k)
		}
		if got := k.URI(); got != c.uri {
			t.Errorf("URI of %q = %s, want %s", c.in, got, c.uri)
		}
		// The normalized URI reads back the same.
		k2, err := Parse(k.URI())
		if err != nil || k2.URI() != k.URI() {
			t.Errorf("round trip of %s = %s %v", k.URI(), k2.URI(), err)
		}
	}
}

func TestParseErrors(t *testing.T) {
	const seed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for in, want := range map[string]string{
		"":                         "empty",
		"not base32 !":             "not valid base32",
		"GEZDGNBV1":                "not valid base32",
		"GEZDGNBV":                 "too short",
		"====":                     "seed is empty",
		"otpauth://totp/a":         "no secret",
		"otpauth://totp/a?secret=": "no secret",
		"otpauth://hotp/a?secret=" + seed + "&counter=1":                 "HOTP",
		"otpauth://other/a?secret=" + seed:                               "otpauth://totp/",
		"otpauth://totp/a?secret=" + seed + "&algorithm=MD5":             "algorithm",
		"otpauth://totp/a?secret=" + seed + "&digits=7":                  "digits must be 6 or 8",
		"otpauth://totp/a?secret=" + seed + "&digits=x":                  "digits must be 6 or 8",
		"otpauth://totp/a?secret=" + seed + "&period=0":                  "period must be 1 to 300",
		"otpauth://totp/a?secret=" + seed + "&period=301":                "period must be 1 to 300",
		"otpauth://totp/a?secret=" + seed + "&issuer=%01x":               "control",
		"otpauth://totp/a?secret=" + seed + "&issuer=%zz":                "query",
		"otpauth://totp/a?secret=" + seed + "x%":                         "query",
		"otpauth://totp/" + strings.Repeat("a", 201) + "?secret=" + seed: "at most 200",
		"otpauth://totp/a?secret=" + strings.Repeat("A", 900):            "too long",
	} {
		_, err := Parse(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) = %v, want %q", in, err, want)
		}
		if err != nil && len(in) > 20 && strings.Contains(err.Error(), seed) {
			t.Errorf("error quotes the seed: %v", err)
		}
	}
}

func TestCodeDigits(t *testing.T) {
	k := Key{Seed: []byte("12345678901234567890"), Algorithm: "SHA1", Digits: 6, Period: 30}
	// RFC 6238 at 59 s is 94287082: the last 6 digits.
	if got, _ := k.Code(time.Unix(59, 0)); got != "287082" {
		t.Fatalf("6 digits = %s", got)
	}
	// A period of 60 s: the counter halves.
	k.Period = 60
	if got, exp := k.Code(time.Unix(59, 0)); got != HOTP(k.Seed, 0, 6, "SHA1") || exp.Unix() != 60 {
		t.Fatalf("period 60 = %s %v", got, exp)
	}
}
