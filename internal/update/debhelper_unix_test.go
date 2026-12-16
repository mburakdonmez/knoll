//go:build !windows

package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// helperSetup is a download folder with a signed .deb, and a helper with fake dpkg programs.
type helperSetup struct {
	dir, deb string
	priv     ed25519.PrivateKey
	pub      ed25519.PublicKey
	run      *fakeRunner
	pkg      string // Package field of the .deb
	newer    bool   // dpkg --compare-versions answer
}

func newHelperSetup(t *testing.T) *helperSetup {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	s := &helperSetup{dir: t.TempDir(), priv: priv, pub: pub, pkg: "knoll", newer: true}
	s.deb = filepath.Join(s.dir, "knoll_0.2.91_amd64.deb")
	s.write(t, "knoll_0.2.91_amd64.deb", []byte("!<arch>\ndebian-binary 2.0\n"))
	s.sign(t, priv)
	s.run = &fakeRunner{answer: func(c Command) ([]string, error) {
		switch c.Path {
		case dpkgDebPath:
			return []string{"Package: " + s.pkg, "Version: 0.2.91"}, nil
		case dpkgQueryPath:
			return []string{"0.2.90"}, nil
		case dpkgPath:
			if c.Args[0] == "--compare-versions" && !s.newer {
				return nil, exitErr(1)
			}
		case systemctlPath:
			return nil, exitErr(3) // no knoll user service runs
		}
		return nil, nil
	}}
	return s
}

func (s *helperSetup) write(t *testing.T, name string, b []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// sign writes SHA256SUMS of the .deb and its signature with key.
func (s *helperSetup) sign(t *testing.T, key ed25519.PrivateKey) {
	t.Helper()
	b, _ := os.ReadFile(s.deb)
	sum := sha256.Sum256(b)
	sums := []byte(fmt.Sprintf("%s  knoll_0.2.91_amd64.deb\n%s  knoll_0.2.91_linux_amd64.tar.gz\n", hex.EncodeToString(sum[:]), strings.Repeat("ab", 32)))
	s.write(t, "SHA256SUMS", sums)
	s.write(t, "SHA256SUMS.sig", []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, sums))+"\n"))
}

func (s *helperSetup) helper(t *testing.T) DebHelper {
	return DebHelper{Keys: []ed25519.PublicKey{s.pub}, CallerUID: os.Getuid(), WorkDir: t.TempDir(), Run: s.run.run, Log: &bytes.Buffer{}}
}

func helperCode(err error) int {
	var he *HelperError
	if errors.As(err, &he) {
		return he.Code
	}
	if err == nil {
		return 0
	}
	return -1
}

func TestDebHelperInstallsASignedNewerDeb(t *testing.T) {
	s := newHelperSetup(t)
	h := s.helper(t)
	if err := h.Install(context.Background(), []string{s.deb}); err != nil {
		t.Fatal(err)
	}
	cmds := s.run.commands()
	i := slices.IndexFunc(cmds, func(c string) bool { return strings.HasPrefix(c, "/usr/bin/dpkg -i ") })
	if i < 0 {
		t.Fatalf("no dpkg -i in %q", cmds)
	}
	// dpkg installs the checked copy in the root-owned work folder, not the file of the user.
	installed := strings.TrimPrefix(cmds[i], "/usr/bin/dpkg -i ")
	if installed == s.deb || !strings.HasPrefix(installed, h.WorkDir+string(filepath.Separator)+"knoll-update-") {
		t.Fatalf("dpkg installed %s", installed)
	}
	for _, c := range s.run.calls {
		if !slices.Equal(c.Env, helperEnv) {
			t.Fatalf("%s runs with env %q", c, c.Env)
		}
	}
	if left, _ := os.ReadDir(h.WorkDir); len(left) != 0 {
		t.Fatalf("work folder left: %v", left)
	}
}

func TestDebHelperRefuses(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		prep func(t *testing.T, s *helperSetup) []string
		code int
	}{
		{"no argument", func(*testing.T, *helperSetup) []string { return nil }, HelperUsage},
		{"two arguments", func(_ *testing.T, s *helperSetup) []string { return []string{s.deb, s.deb} }, HelperUsage},
		{"relative path", func(*testing.T, *helperSetup) []string { return []string{"knoll_0.2.91_amd64.deb"} }, HelperUsage},
		{"not a .deb", func(_ *testing.T, s *helperSetup) []string {
			return []string{filepath.Join(s.dir, "SHA256SUMS")}
		}, HelperUsage},
		{"another name", func(_ *testing.T, s *helperSetup) []string {
			return []string{filepath.Join(s.dir, "evil_1.0_amd64.deb")}
		}, HelperUsage},
		{"dot dot in the path", func(_ *testing.T, s *helperSetup) []string {
			return []string{s.dir + "/../" + filepath.Base(s.dir) + "/knoll_0.2.91_amd64.deb"}
		}, HelperUsage},
		{"symlink", func(t *testing.T, s *helperSetup) []string {
			real := filepath.Join(t.TempDir(), "real.deb")
			os.Rename(s.deb, real)
			if err := os.Symlink(real, s.deb); err != nil {
				t.Fatal(err)
			}
			return []string{s.deb}
		}, HelperFileRefused},
		{"symlinked SHA256SUMS", func(t *testing.T, s *helperSetup) []string {
			real := filepath.Join(t.TempDir(), "SHA256SUMS")
			os.Rename(filepath.Join(s.dir, "SHA256SUMS"), real)
			os.Symlink(real, filepath.Join(s.dir, "SHA256SUMS"))
			return []string{s.deb}
		}, HelperFileRefused},
		{"a folder", func(t *testing.T, s *helperSetup) []string {
			os.Remove(s.deb)
			os.Mkdir(s.deb, 0o755)
			return []string{s.deb}
		}, HelperFileRefused},
		{"unsigned", func(t *testing.T, s *helperSetup) []string {
			os.Remove(filepath.Join(s.dir, "SHA256SUMS.sig"))
			return []string{s.deb}
		}, HelperFileRefused},
		{"empty signature", func(t *testing.T, s *helperSetup) []string {
			s.write(t, "SHA256SUMS.sig", nil)
			return []string{s.deb}
		}, HelperSignatureRefused},
		{"tampered SHA256SUMS", func(t *testing.T, s *helperSetup) []string {
			b, _ := os.ReadFile(filepath.Join(s.dir, "SHA256SUMS"))
			b[0] ^= 1
			s.write(t, "SHA256SUMS", b)
			return []string{s.deb}
		}, HelperSignatureRefused},
		{"signed with another key", func(t *testing.T, s *helperSetup) []string {
			_, other, _ := ed25519.GenerateKey(rand.Reader)
			s.sign(t, other)
			return []string{s.deb}
		}, HelperSignatureRefused},
		{"tampered .deb", func(t *testing.T, s *helperSetup) []string {
			s.write(t, "knoll_0.2.91_amd64.deb", []byte("!<arch>\nsomething else\n"))
			return []string{s.deb}
		}, HelperSignatureRefused},
		{"a .deb that SHA256SUMS does not list", func(t *testing.T, s *helperSetup) []string {
			other := filepath.Join(s.dir, "knoll_0.2.92_amd64.deb")
			b, _ := os.ReadFile(s.deb)
			os.WriteFile(other, b, 0o644)
			return []string{other}
		}, HelperSignatureRefused},
		{"wrong package name", func(_ *testing.T, s *helperSetup) []string { s.pkg = "openssh-server"; return []string{s.deb} }, HelperPackageRefused},
		{"not newer", func(_ *testing.T, s *helperSetup) []string { s.newer = false; return []string{s.deb} }, HelperPackageRefused},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newHelperSetup(t)
			args := c.prep(t, s)
			err := s.helper(t).Install(ctx, args)
			if got := helperCode(err); got != c.code {
				t.Fatalf("exit code %d (%v), want %d", got, err, c.code)
			}
			for _, cmd := range s.run.commands() {
				if strings.HasPrefix(cmd, "/usr/bin/dpkg -i") {
					t.Fatalf("dpkg ran: %s", cmd)
				}
			}
		})
	}
}

// A file of another user is refused. Only root can make one, so this runs as root only.
func TestDebHelperRefusesAnotherOwner(t *testing.T) {
	s := newHelperSetup(t)
	h := s.helper(t)
	h.CallerUID = os.Getuid() + 1000 // the files belong to this user, not to the caller
	if os.Getuid() == 0 {
		h.CallerUID = 1000
		os.Chown(s.deb, 1001, 1001)
	}
	if code := helperCode(h.Install(context.Background(), []string{s.deb})); code != HelperFileRefused {
		t.Fatalf("exit code %d, want %d", code, HelperFileRefused)
	}
}
