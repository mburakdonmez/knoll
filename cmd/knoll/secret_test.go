package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// secretCLI signs in ann on a fake relay and returns a runner of knoll commands.
func secretCLI(t *testing.T) (func(stdin string, args ...string) result, string) {
	hub := relay(t)
	home := tempDir(t)
	must(t, runCLI(t, home, "password1\n", "login", "--relay", hub.URL(), "--password", "--email", "ann@example.com"))
	team := profilesOf(t, home)[0].Team
	return func(stdin string, args ...string) result { return runCLI(t, home, stdin, args...) }, team
}

func TestSecretSetRefusesValueArgument(t *testing.T) {
	w, _ := secretCLI(t)
	r := w("", "secret", "set", "db-password", "hunter2-value")
	if r.err == nil || !strings.Contains(r.err.Error(), "no value argument") || strings.Contains(r.err.Error(), "hunter2-value") {
		t.Fatalf("set with a value argument = %v", r.err)
	}
}

func TestSecretSetGetRm(t *testing.T) {
	w, _ := secretCLI(t)
	r := must(t, w("s3cret-value\n", "secret", "set", "db-password", "--tag", "prod", "--expires", "30d"))
	if !strings.Contains(r.stdout, "Created secret db-password (version 1, 12 bytes)") || strings.Contains(r.stdout+r.stderr, "s3cret-value") {
		t.Fatalf("set output: %s %s", r.stdout, r.stderr)
	}
	r = must(t, w("", "secret", "ls"))
	if !strings.Contains(r.stdout, "db-password") || strings.Contains(r.stdout, "s3cret-value") {
		t.Fatalf("ls: %s", r.stdout)
	}
	r = w("", "secret", "get", "db-password")
	if r.err == nil || !strings.Contains(r.err.Error(), "--reveal") || strings.Contains(r.stdout, "s3cret-value") {
		t.Fatalf("get without --reveal = %v %q", r.err, r.stdout)
	}
	r = must(t, w("", "secret", "get", "db-password", "--reveal"))
	if r.stdout != "s3cret-value" {
		t.Fatalf("get --reveal = %q", r.stdout)
	}
	must(t, w("v2\n", "secret", "set", "db-password"))
	out := filepath.Join(tempDir(t), "v1")
	must(t, w("", "secret", "get", "db-password", "--reveal", "--version", "1", "--out", out))
	if b, err := os.ReadFile(out); err != nil || string(b) != "s3cret-value" {
		t.Fatalf("--out = %q %v", b, err)
	}
	if st, _ := os.Stat(out); st.Mode().Perm() != 0o600 {
		t.Fatalf("--out mode = %v", st.Mode())
	}
	r = must(t, w("", "secret", "set", "api-token", "--generate", "--length", "40"))
	if !strings.Contains(r.stdout, "random 40-character value") {
		t.Fatalf("generate: %s", r.stdout)
	}
	r = must(t, w("", "secret", "get", "api-token", "--reveal"))
	if len(r.stdout) != 40 || strings.Contains(r.stdout, "\n") {
		t.Fatalf("generated value = %q", r.stdout)
	}
	r = must(t, w("", "secret", "versions", "db-password"))
	if !strings.Contains(r.stdout, "VERSION") {
		t.Fatalf("versions: %s", r.stdout)
	}
	must(t, w("", "secret", "restore", "db-password", "1"))
	r = must(t, w("", "secret", "access", "db-password", "--allow", "use", "--subject", "everyone"))
	if !strings.Contains(r.stdout, "everyone: allow use on secret:db-password") {
		t.Fatalf("access add: %s", r.stdout)
	}
	if r := w("", "secret", "access", "db-password", "--allow", "view", "--subject", "everyone"); r.err == nil {
		t.Fatal("access accepts a node action")
	}
	r = must(t, w("", "secret", "audit", "db-password"))
	if !strings.Contains(r.stdout, "reveal") || !strings.Contains(r.stdout, "restore") {
		t.Fatalf("audit: %s", r.stdout)
	}
	if r := w("", "secret", "rm", "db-password"); r.err == nil || !strings.Contains(r.err.Error(), "--yes") {
		t.Fatalf("rm without --yes = %v", r.err)
	}
	must(t, w("", "secret", "rm", "db-password", "--yes"))
	if r := w("", "secret", "show", "db-password"); r.err == nil {
		t.Fatal("show after rm works")
	}
}

func TestSecretRuleAndDefaults(t *testing.T) {
	w, _ := secretCLI(t)
	r := must(t, w("", "rule", "add", "--subject", "everyone", "--resource", "secret-tag:prod", "--allow", "use,read"))
	if !strings.Contains(r.stdout, "on secret-tag:prod") {
		t.Fatalf("rule add: %s", r.stdout)
	}
	if r := w("", "rule", "add", "--subject", "everyone", "--resource", "secret:*", "--allow", "create"); r.err == nil {
		t.Fatal("rule add takes a node action on a secret")
	}
	r = must(t, w("", "team", "defaults", "--secret-actions", "list"))
	if !strings.Contains(r.stdout, "list on secrets") {
		t.Fatalf("defaults: %s", r.stdout)
	}
}

func TestAdminSecretsBackup(t *testing.T) {
	w, _ := secretCLI(t)
	r := must(t, w("", "admin", "secrets", "status"))
	if !strings.Contains(r.stdout, "Health:   ok") {
		t.Fatalf("status: %s", r.stdout)
	}
	dir := tempDir(t)
	pass := filepath.Join(dir, "pass")
	if err := os.WriteFile(pass, []byte("correct horse battery\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := w("", "admin", "secrets", "export-backup", "--out", filepath.Join(dir, "b")); r.err == nil || !strings.Contains(r.err.Error(), "--passphrase-file") {
		t.Fatalf("export without a terminal or file = %v", r.err)
	}
	backup := filepath.Join(dir, "backup.json")
	r = must(t, w("", "admin", "secrets", "export-backup", "--out", backup, "--passphrase-file", pass))
	if !strings.Contains(r.stdout, "Keep this file and its passphrase apart") {
		t.Fatalf("export: %s", r.stdout)
	}
	if st, err := os.Stat(backup); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("backup file: %v %v", st, err)
	}
	if r := w("", "admin", "secrets", "export-backup", "--out", backup, "--passphrase-file", pass); r.err == nil {
		t.Fatal("export replaces a file without --force")
	}
	must(t, w("", "admin", "secrets", "import-backup", backup, "--passphrase-file", pass))
	r = must(t, w("", "admin", "secrets", "rotate-key", "--yes"))
	if !strings.Contains(r.stdout, "k2") {
		t.Fatalf("rotate: %s", r.stdout)
	}
	r = must(t, w("", "admin", "secrets", "migrate", "--to", "file:plain"))
	if !strings.Contains(r.stdout, "Store:    file:plain (setting file:plain, stored on the relay") {
		t.Fatalf("migrate: %s", r.stdout)
	}
}

func TestAdminSecretsStoreCommands(t *testing.T) {
	w, _ := secretCLI(t)
	r := must(t, w("", "admin", "secrets", "stores"))
	for _, want := range []string{"systemd-creds", "systemd 255 needs root.", "sudo systemctl daemon-reload"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("stores lacks %q: %s", want, r.stdout)
		}
	}
	if r := w("", "admin", "secrets", "use", "systemd-creds", "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "does not work") {
		t.Fatalf("use an unavailable store = %v", r.err)
	}
	if r := w("", "admin", "secrets", "use", "file"); r.err == nil || !strings.Contains(r.err.Error(), "--yes") {
		t.Fatalf("use without confirmation = %v", r.err)
	}
	if r := w("", "admin", "secrets", "use"); r.err == nil {
		t.Fatal("use without a store or --flag works")
	}
	if r := w("short\n", "admin", "secrets", "use", "file", "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "12 characters") {
		t.Fatalf("short passphrase = %v", r.err)
	}
	r = must(t, w("store passphrase 1\n", "admin", "secrets", "use", "file", "--yes"))
	if !strings.Contains(r.stdout, "Store:    file (setting file, stored on the relay") {
		t.Fatalf("use file: %s", r.stdout)
	}
	must(t, w("", "admin", "secrets", "lock", "--yes"))
	if r := w("a wrong passphrase\n", "admin", "secrets", "unlock"); r.err == nil || !strings.Contains(r.err.Error(), "not correct") {
		t.Fatalf("wrong unlock = %v", r.err)
	}
	r = must(t, w("store passphrase 1\n", "admin", "secrets", "unlock"))
	if !strings.Contains(r.stdout, "Unlocked.") || !strings.Contains(r.stdout, "Health:   ok") {
		t.Fatalf("unlock: %s", r.stdout)
	}
	r = must(t, w("store passphrase 1\n", "admin", "secrets", "use", "--flag", "--yes"))
	if !strings.Contains(r.stdout, "the --secrets-store flag") {
		t.Fatalf("use --flag: %s", r.stdout)
	}
}

func TestDenSecretFlags(t *testing.T) {
	refs, err := parseSecretRefs([]string{"DB_PASSWORD=db-password@3"}, []string{"tls-key", "ca@2:ca.pem"})
	want := []model.SecretRef{{Secret: "db-password", Version: 3, Env: "DB_PASSWORD"}, {Secret: "tls-key", File: "tls-key"}, {Secret: "ca", Version: 2, File: "ca.pem"}}
	if err != nil || !slices.Equal(refs, want) {
		t.Fatalf("refs = %+v %v", refs, err)
	}
	for _, bad := range [][2][]string{
		{{"NOEQUALS"}, nil}, {{"A=x@zero"}, nil}, {{"KNOLL_X=a"}, nil}, {{"A=a", "A=b"}, nil}, {nil, {"a:../x"}}, {nil, {"a:f", "b:f"}},
	} {
		if _, err := parseSecretRefs(bad[0], bad[1]); err == nil {
			t.Errorf("parseSecretRefs(%v) works", bad)
		}
	}

	hub := newHub(t)
	r := run(t, hub, "", "create", "--kind", "shell", "--name", "s", "--secret-env", "DB=db-password", "--secret-file", "tls@2:server.key", "--json")
	if r.err != nil || !strings.Contains(r.stdout, `"env": "DB"`) || !strings.Contains(r.stdout, `"file": "server.key"`) {
		t.Fatalf("create with secrets = %v %s", r.err, r.stdout)
	}
}

func TestParseExpiry(t *testing.T) {
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	if got, err := parseExpiry("30d", now); err != nil || !got.Equal(now.Add(30*24*time.Hour)) {
		t.Fatalf("30d = %v %v", got, err)
	}
	if _, err := parseExpiry("2027-01-01", now); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"2020-01-01", "x", "0d", "tomorrow"} {
		if _, err := parseExpiry(bad, now); err == nil {
			t.Errorf("parseExpiry(%q) works", bad)
		}
	}
}

func TestSecretTOTP(t *testing.T) {
	w, _ := secretCLI(t)
	if r := w("JBSWY3DPEHPK3PXP\n", "secret", "set", "gh-otp", "--totp", "--plain"); r.err == nil || !strings.Contains(r.err.Error(), "--totp or --plain") {
		t.Fatalf("--totp --plain = %v", r.err)
	}
	if r := w("", "secret", "set", "gh-otp", "--totp", "--generate"); r.err == nil || !strings.Contains(r.err.Error(), "--generate") {
		t.Fatalf("--totp --generate = %v", r.err)
	}
	if r := w("not base32!\n", "secret", "set", "gh-otp", "--totp"); r.err == nil || !strings.Contains(r.err.Error(), "base32") {
		t.Fatalf("bad seed = %v", r.err)
	}
	r := must(t, w("otpauth://totp/GitHub:ann?secret=jbswy3dpehpk3pxp&issuer=GitHub\n", "secret", "set", "gh-otp", "--totp"))
	if !strings.Contains(r.stdout, "Created TOTP secret gh-otp") {
		t.Fatalf("set --totp: %s", r.stdout)
	}
	r = must(t, w("", "secret", "ls"))
	if !strings.Contains(r.stdout, "TOTP (GitHub: ann, 6 digits, 30 s)") {
		t.Fatalf("ls: %s", r.stdout)
	}
	r = must(t, w("", "secret", "show", "gh-otp"))
	if !strings.Contains(r.stdout, "Kind:        TOTP (GitHub: ann") {
		t.Fatalf("show: %s", r.stdout)
	}
	r = must(t, w("", "secret", "otp", "gh-otp"))
	if r.stdout != "123456\n" || !strings.Contains(r.stderr, "valid for 20 s") {
		t.Fatalf("otp stdout %q stderr %q", r.stdout, r.stderr)
	}
	r = must(t, w("", "secret", "otp", "gh-otp", "--json"))
	if !strings.Contains(r.stdout, `"code": "123456"`) || !strings.Contains(r.stdout, `"expires_in": 20`) {
		t.Fatalf("otp --json: %s", r.stdout)
	}
	r = must(t, w("", "secret", "audit", "gh-otp"))
	if !strings.Contains(r.stdout, model.AuditOTPShow) {
		t.Fatalf("audit: %s", r.stdout)
	}
	// A new value keeps the kind. --plain makes it plain and needs a value.
	must(t, w("JBSWY3DPEHPK3PXQ\n", "secret", "set", "gh-otp"))
	if r := must(t, w("", "secret", "show", "gh-otp")); !strings.Contains(r.stdout, "Kind:        TOTP") {
		t.Fatalf("kept kind: %s", r.stdout)
	}
	if r := w("", "secret", "set", "gh-otp", "--plain", "--description", "x"); r.err == nil {
		t.Fatal("--plain without a value works")
	}
	must(t, w("hunter2\n", "secret", "set", "gh-otp", "--plain"))
	if r := must(t, w("", "secret", "show", "gh-otp")); !strings.Contains(r.stdout, "Kind:        plain") {
		t.Fatalf("plain again: %s", r.stdout)
	}
	if r := w("", "secret", "otp", "gh-otp"); r.err == nil || !strings.Contains(r.err.Error(), "not a TOTP secret") {
		t.Fatalf("otp of a plain secret = %v", r.err)
	}
}
