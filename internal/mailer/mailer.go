// Package mailer sends the relay's emails (team invites, sign-in links,
// email verification) over SMTP. Without an SMTP URL it is "not configured":
// it sends nothing and makes no network calls, and the relay shows links to
// team managers instead.
package mailer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"strings"
	"text/template"
	"time"
)

// Mail is one rendered message.
type Mail struct {
	To      string
	Subject string
	Text    string
}

// Sender delivers a rendered message. The SMTP sender is the real one;
// tests pass their own.
type Sender interface {
	Send(ctx context.Context, m Mail) error
}

// Mailer renders the relay's emails and hands them to a Sender.
type Mailer struct {
	sender Sender
	log    *slog.Logger
}

// New returns a mailer for smtpURL ("smtp://user:pass@host:587" with
// STARTTLS, or "smtps://user:pass@host:465" with implicit TLS). An empty
// URL gives a mailer that is not configured.
func New(smtpURL, from string, log *slog.Logger) (*Mailer, error) {
	if log == nil {
		log = slog.Default()
	}
	if smtpURL == "" {
		return &Mailer{log: log}, nil
	}
	s, err := NewSMTP(smtpURL, from)
	if err != nil {
		return nil, err
	}
	return &Mailer{sender: s, log: log}, nil
}

// WithSender returns a configured mailer that delivers through s.
func WithSender(s Sender, log *slog.Logger) *Mailer {
	if log == nil {
		log = slog.Default()
	}
	return &Mailer{sender: s, log: log}
}

// Configured reports whether emails are sent.
func (m *Mailer) Configured() bool { return m != nil && m.sender != nil }

// ErrNotConfigured is returned by the send methods without SMTP.
var ErrNotConfigured = errors.New("mail is not configured on this relay")

// Invite is the data of an invite email.
type Invite struct {
	TeamName  string
	Inviter   string // name or email of the inviting user
	Role      string
	Link      string
	ExpiresAt time.Time
	RelayName string
}

// SendInvite sends a team invite.
func (m *Mailer) SendInvite(ctx context.Context, to string, d Invite) error {
	return m.send(ctx, to, inviteTmpl, d)
}

// Link is the data of a sign-in or verification email.
type Link struct {
	Link      string
	ExpiresIn time.Duration
	RelayName string
}

// SendLoginLink sends a one-time sign-in link.
func (m *Mailer) SendLoginLink(ctx context.Context, to string, d Link) error {
	return m.send(ctx, to, loginTmpl, d)
}

// SendVerification sends an email address confirmation link.
func (m *Mailer) SendVerification(ctx context.Context, to string, d Link) error {
	return m.send(ctx, to, verifyTmpl, d)
}

func (m *Mailer) send(ctx context.Context, to string, t *template.Template, data any) error {
	if !m.Configured() {
		m.log.Info("mail not sent: no SMTP configured", "to", to, "template", t.Name())
		return ErrNotConfigured
	}
	if _, err := mail.ParseAddress(to); err != nil || strings.ContainsAny(to, "\r\n") {
		return fmt.Errorf("invalid recipient %q", to)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return fmt.Errorf("render %s: %w", t.Name(), err)
	}
	subject, body, _ := strings.Cut(buf.String(), "\n")
	return m.sender.Send(ctx, Mail{To: to, Subject: strings.TrimPrefix(subject, "Subject: "), Text: strings.TrimLeft(body, "\n")})
}

var funcs = template.FuncMap{
	"minutes": func(d time.Duration) int { return int(d / time.Minute) },
	"date":    func(t time.Time) string { return t.UTC().Format("2 Jan 2006 15:04 MST") },
}

// Each template starts with "Subject: ..." on its first line.
var (
	inviteTmpl = template.Must(template.New("invite").Funcs(funcs).Parse(`Subject: {{.Inviter}} invited you to {{.TeamName}} on {{.RelayName}}
{{.Inviter}} invited you to join the team "{{.TeamName}}" as {{.Role}} on {{.RelayName}}.

Open this link to accept the invite:
{{.Link}}

The link works until {{date .ExpiresAt}}. If you do not know the sender, ignore this email.
`))
	loginTmpl = template.Must(template.New("login").Funcs(funcs).Parse(`Subject: Your sign-in link for {{.RelayName}}
Open this link to sign in to {{.RelayName}}:
{{.Link}}

The link works once, for {{minutes .ExpiresIn}} minutes. If you did not ask for it, ignore this email.
`))
	verifyTmpl = template.Must(template.New("verify").Funcs(funcs).Parse(`Subject: Confirm your email address for {{.RelayName}}
Open this link to confirm your email address on {{.RelayName}}:
{{.Link}}

The link works for {{minutes .ExpiresIn}} minutes. If you did not create an account, ignore this email.
`))
)

// SMTP sends mail through one SMTP server.
type SMTP struct {
	host, port string
	implicit   bool // smtps: TLS from the first byte
	user, pass string
	from       *mail.Address
	tlsConfig  *tls.Config // nil: system roots, ServerName = host
	timeout    time.Duration
}

// NewSMTP parses an smtp:// or smtps:// URL.
func NewSMTP(rawURL, from string) (*SMTP, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("smtp url: %w", err)
	}
	s := &SMTP{host: u.Hostname(), port: u.Port(), timeout: 30 * time.Second}
	switch u.Scheme {
	case "smtp":
		if s.port == "" {
			s.port = "587"
		}
	case "smtps":
		s.implicit = true
		if s.port == "" {
			s.port = "465"
		}
	default:
		return nil, fmt.Errorf("smtp url: scheme must be smtp or smtps, got %q", u.Scheme)
	}
	if s.host == "" {
		return nil, errors.New("smtp url: host is missing")
	}
	if u.User != nil {
		s.user = u.User.Username()
		s.pass, _ = u.User.Password()
	}
	if from == "" {
		return nil, errors.New("smtp: a sender address (KNOLL_SMTP_FROM) is required")
	}
	addr, err := mail.ParseAddress(from)
	if err != nil {
		return nil, fmt.Errorf("smtp from %q: %w", from, err)
	}
	s.from = addr
	return s, nil
}

// SetTLSConfig replaces the TLS settings (tests: a private CA).
func (s *SMTP) SetTLSConfig(c *tls.Config) { s.tlsConfig = c }

func (s *SMTP) tlsConf() *tls.Config {
	if s.tlsConfig != nil {
		c := s.tlsConfig.Clone()
		if c.ServerName == "" {
			c.ServerName = s.host
		}
		return c
	}
	return &tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12}
}

// Send delivers m. Plain smtp:// upgrades with STARTTLS when the server
// offers it; credentials are never sent without TLS (except to loopback).
func (s *SMTP) Send(ctx context.Context, m Mail) error {
	d := net.Dialer{Timeout: s.timeout}
	addr := net.JoinHostPort(s.host, s.port)
	var conn net.Conn
	var err error
	if s.implicit {
		conn, err = (&tls.Dialer{NetDialer: &d, Config: s.tlsConf()}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("smtp dial %s: %w", addr, err)
	}
	deadline := time.Now().Add(s.timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, s.host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("smtp: %w", err)
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return fmt.Errorf("smtp hello: %w", err)
	}
	if !s.implicit {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(s.tlsConf()); err != nil {
				return fmt.Errorf("smtp starttls: %w", err)
			}
		}
	}
	if s.user != "" {
		// PlainAuth refuses to send credentials without TLS unless the
		// server is on loopback.
		if err := c.Auth(smtp.PlainAuth("", s.user, s.pass, s.host)); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := c.Mail(s.from.Address); err != nil {
		return fmt.Errorf("smtp mail from: %w", err)
	}
	if err := c.Rcpt(m.To); err != nil {
		return fmt.Errorf("smtp rcpt: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	if _, err := w.Write(s.message(m)); err != nil {
		w.Close()
		return fmt.Errorf("smtp write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp data end: %w", err)
	}
	return c.Quit()
}

func (s *SMTP) message(m Mail) []byte {
	var b bytes.Buffer
	id := make([]byte, 12)
	rand.Read(id)
	domain := s.from.Address[strings.LastIndexByte(s.from.Address, '@')+1:]
	fmt.Fprintf(&b, "From: %s\r\n", s.from.String())
	fmt.Fprintf(&b, "To: %s\r\n", m.To)
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", oneLine(m.Subject)))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", hex.EncodeToString(id), domain)
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("Content-Transfer-Encoding: 8bit\r\n\r\n")
	// net/smtp's Data writer does the dot-stuffing.
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(m.Text, "\r\n", "\n"), "\n", "\r\n"))
	return b.Bytes()
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
