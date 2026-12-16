package mailer

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"math/big"
	mrand "math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func listenTest(t *testing.T) net.Listener {
	t.Helper()
	start := mrand.IntN(1000)
	for i := range 1000 {
		if ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(17000+(start+i)%1000)); err == nil {
			return ln
		}
	}
	t.Fatal("no free port in 17000-17999")
	return nil
}

func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// fakeSMTP is a minimal SMTP server: STARTTLS, AUTH PLAIN, one message.
type fakeSMTP struct {
	cert     tls.Certificate
	implicit bool
	mu       sync.Mutex
	got      []string // DATA bodies
	auth     string
	tlsUsed  bool
}

func (f *fakeSMTP) serve(t *testing.T, ln net.Listener) {
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handle(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
}

func (f *fakeSMTP) handle(c net.Conn) {
	defer c.Close()
	isTLS := false
	if f.implicit {
		c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{f.cert}})
		isTLS = true
	}
	r := bufio.NewReader(c)
	say := func(s string) { io.WriteString(c, s+"\r\n") }
	say("220 fake")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimSpace(line)
		switch up := strings.ToUpper(cmd); {
		case strings.HasPrefix(up, "EHLO"):
			if isTLS {
				say("250-fake\r\n250 AUTH PLAIN")
			} else {
				say("250-fake\r\n250 STARTTLS")
			}
		case up == "STARTTLS":
			say("220 go")
			c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{f.cert}})
			r = bufio.NewReader(c)
			isTLS = true
		case strings.HasPrefix(up, "AUTH PLAIN"):
			b, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(cmd[len("AUTH PLAIN"):]))
			f.mu.Lock()
			f.auth = string(b)
			f.mu.Unlock()
			say("235 ok")
		case strings.HasPrefix(up, "MAIL"), strings.HasPrefix(up, "RCPT"):
			say("250 ok")
		case up == "DATA":
			say("354 go")
			var sb strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				sb.WriteString(l)
			}
			f.mu.Lock()
			f.got = append(f.got, sb.String())
			f.tlsUsed = isTLS
			f.mu.Unlock()
			say("250 queued")
		case up == "QUIT":
			say("221 bye")
			return
		default:
			say("502 no")
		}
	}
}

func TestNotConfiguredSendsNothing(t *testing.T) {
	m, err := New("", "", quiet())
	if err != nil || m.Configured() {
		t.Fatalf("New = %v, configured %v", err, m.Configured())
	}
	err = m.SendLoginLink(context.Background(), "a@example.com", Link{Link: "https://x/login", ExpiresIn: 15 * time.Minute})
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("send = %v", err)
	}
}

func TestBadURLs(t *testing.T) {
	for _, u := range []string{"http://x", "smtp://", "smtp://host"} {
		from := "relay@example.com"
		if u == "smtp://host" {
			from = ""
		}
		if _, err := New(u, from, quiet()); err == nil {
			t.Errorf("%q from %q: no error", u, from)
		}
	}
}

func TestSTARTTLSWithAuth(t *testing.T) {
	cert, pool := selfSigned(t)
	f := &fakeSMTP{cert: cert}
	ln := listenTest(t)
	f.serve(t, ln)
	s, err := NewSMTP("smtp://bob:s3cret@"+ln.Addr().String(), "Knoll <relay@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	s.SetTLSConfig(&tls.Config{RootCAs: pool})
	m := WithSender(s, quiet())
	exp := time.Date(2026, 1, 8, 12, 0, 0, 0, time.UTC)
	if err := m.SendInvite(context.Background(), "carol@example.com", Invite{
		TeamName: "Acme", Inviter: "bob@example.com", Role: "member", Link: "https://relay.example/invite?token=wi_x", ExpiresAt: exp, RelayName: "Relay",
	}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.got) != 1 || !f.tlsUsed || f.auth != "\x00bob\x00s3cret" {
		t.Fatalf("got %d mails, tls %v, auth %q", len(f.got), f.tlsUsed, f.auth)
	}
	body := f.got[0]
	for _, want := range []string{"To: carol@example.com", "Subject: bob@example.com invited you to Acme on Relay", "https://relay.example/invite?token=wi_x", "8 Jan 2026 12:00 UTC"} {
		if !strings.Contains(body, want) {
			t.Errorf("mail lacks %q:\n%s", want, body)
		}
	}
}

func TestImplicitTLS(t *testing.T) {
	cert, pool := selfSigned(t)
	f := &fakeSMTP{cert: cert, implicit: true}
	ln := listenTest(t)
	f.serve(t, ln)
	s, err := NewSMTP("smtps://"+ln.Addr().String(), "relay@example.com")
	if err != nil {
		t.Fatal(err)
	}
	s.SetTLSConfig(&tls.Config{RootCAs: pool})
	if err := WithSender(s, quiet()).SendVerification(context.Background(), "d@example.com", Link{Link: "https://r/verify-email?token=wv_1", ExpiresIn: 24 * time.Hour, RelayName: "R"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.got) != 1 || !strings.Contains(f.got[0], "works for 1440 minutes") {
		t.Fatalf("mail = %q", f.got)
	}
}

func TestRecipientHeaderInjectionRefused(t *testing.T) {
	m := WithSender(senderFunc(func(context.Context, Mail) error { t.Fatal("sent"); return nil }), quiet())
	if err := m.SendLoginLink(context.Background(), "a@example.com\r\nBcc: x@evil.example", Link{}); err == nil {
		t.Fatal("no error")
	}
}

type senderFunc func(context.Context, Mail) error

func (f senderFunc) Send(ctx context.Context, m Mail) error { return f(ctx, m) }
