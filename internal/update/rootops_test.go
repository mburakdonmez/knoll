//go:build !windows

package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// signedRelease is a release folder: the CLI archive of v with a knoll that has the release mark,
// SHA256SUMS and its signature.
type signedRelease struct {
	dir, archive string
	priv         ed25519.PrivateKey
	pub          ed25519.PublicKey
}

func newSignedRelease(t *testing.T, v string) *signedRelease {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	r := &signedRelease{dir: t.TempDir(), priv: priv, pub: pub}
	r.archive = filepath.Join(r.dir, "knoll_"+v+"_linux_amd64.tar.gz")
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	bin := []byte("#!/bin/sh\n# knoll-release-version:v" + v + ";\n")
	tw.WriteHeader(&tar.Header{Name: "knoll_" + v + "/knoll", Mode: 0o755, Size: int64(len(bin)), Typeflag: tar.TypeReg})
	tw.Write(bin)
	tw.Close()
	gz.Close()
	os.WriteFile(r.archive, b.Bytes(), 0o644)
	r.sign(t, priv)
	return r
}

func (r *signedRelease) sign(t *testing.T, key ed25519.PrivateKey) {
	t.Helper()
	b, _ := os.ReadFile(r.archive)
	sum := sha256.Sum256(b)
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), filepath.Base(r.archive)))
	os.WriteFile(filepath.Join(r.dir, "SHA256SUMS"), sums, 0o644)
	os.WriteFile(filepath.Join(r.dir, "SHA256SUMS.sig"), []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, sums))+"\n"), 0o644)
}

func rootOpsFor(t *testing.T, r *signedRelease) RootOps {
	return RootOps{Keys: []ed25519.PublicKey{r.pub}, WorkDir: t.TempDir(), GOOS: "linux", GOARCH: "amd64"}
}

func rootHandlers(o RootOps) roothelper.Handlers {
	h := roothelper.Handlers{}
	o.Add(h)
	return h
}

// binary.install checks the signature itself, installs only at a binary of its config, and refuses
// another file, a bad signature and an older version. backup, restore and drop-backup undo it.
func TestRootOpsBinaryInstall(t *testing.T) {
	ctx := context.Background()
	rel := newSignedRelease(t, "0.2.91")
	target := filepath.Join(t.TempDir(), "knoll")
	os.WriteFile(target, []byte("old knoll-release-version:v0.2.90;"), 0o751)
	cfg := &roothelper.Config{Service: "knoll-root.service", Exe: "/usr/local/lib/knoll/knoll-root", Binaries: []string{target}}
	c := serveRoot(t, cfg, rootHandlers(rootOpsFor(t, rel)))
	install := roothelper.BinaryArgs{Target: target, Archive: rel.archive, Version: "0.2.91"}

	if err := c.Call(ctx, roothelper.OpBinaryBackup, roothelper.BinaryArgs{Target: target}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := c.Call(ctx, roothelper.OpBinaryInstall, install, nil, func(s string) { lines = append(lines, s) }); err != nil {
		t.Fatal(err)
	}
	if v, _ := BinaryVersion(target); v != "v0.2.91" || !strings.Contains(strings.Join(lines, "\n"), "signature and the checksum") {
		t.Fatalf("target %s, lines %q", v, lines)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o751 {
		t.Fatalf("mode %v: the mode of the old target stays", fi.Mode())
	}
	if err := c.Call(ctx, roothelper.OpBinaryRestore, roothelper.BinaryArgs{Target: target}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if v, _ := BinaryVersion(target); v != "v0.2.90" {
		t.Fatalf("after restore %s", v)
	}
	c.Call(ctx, roothelper.OpBinaryBackup, roothelper.BinaryArgs{Target: target}, nil, nil)
	if err := c.Call(ctx, roothelper.OpBinaryDropBackup, roothelper.BinaryArgs{Target: target}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target + rootBackupSuffix); !os.IsNotExist(err) {
		t.Fatal("the backup stays")
	}

	refused := []struct {
		name string
		args roothelper.BinaryArgs
		code string
	}{
		{"a path outside the config", roothelper.BinaryArgs{Target: "/usr/bin/sudo", Archive: rel.archive, Version: "0.2.91"}, roothelper.CodeRefused},
		{"the helper itself", roothelper.BinaryArgs{Target: cfg.Exe, Archive: rel.archive, Version: "0.2.91"}, roothelper.CodeRefused},
		{"another version", roothelper.BinaryArgs{Target: target, Archive: rel.archive, Version: "0.2.92"}, roothelper.CodeRefused},
		{"a relative archive", roothelper.BinaryArgs{Target: target, Archive: "knoll_0.2.91_linux_amd64.tar.gz", Version: "0.2.91"}, roothelper.CodeRefused},
	}
	for _, r := range refused {
		if err := c.Call(ctx, roothelper.OpBinaryInstall, r.args, nil, nil); !roothelper.IsCode(err, r.code) {
			t.Errorf("%s: %v", r.name, err)
		}
	}

	// A signature of another key: refused, the target stays.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	rel.sign(t, other)
	if err := c.Call(ctx, roothelper.OpBinaryInstall, install, nil, nil); !roothelper.IsCode(err, roothelper.CodeSignature) {
		t.Fatalf("bad signature: %v", err)
	}
	// A changed archive: the checksum does not match.
	rel.sign(t, rel.priv)
	b, _ := os.ReadFile(rel.archive)
	os.WriteFile(rel.archive, append(b, 0), 0o644)
	if err := c.Call(ctx, roothelper.OpBinaryInstall, install, nil, nil); !roothelper.IsCode(err, roothelper.CodeSignature) {
		t.Fatalf("changed archive: %v", err)
	}
	// A link in place of the archive: refused, not followed.
	os.WriteFile(rel.archive, b, 0o644)
	link := filepath.Join(t.TempDir(), filepath.Base(rel.archive))
	os.Symlink(rel.archive, link)
	for _, n := range []string{"SHA256SUMS", "SHA256SUMS.sig"} {
		os.Symlink(filepath.Join(rel.dir, n), filepath.Join(filepath.Dir(link), n))
	}
	if err := c.Call(ctx, roothelper.OpBinaryInstall, roothelper.BinaryArgs{Target: target, Archive: link, Version: "0.2.91"}, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
		t.Fatalf("link: %v", err)
	}
	if v, _ := BinaryVersion(target); v != "v0.2.90" {
		t.Fatalf("a refused install changed the target: %s", v)
	}
	// An older release: refused (a rollback uses binary.restore).
	older := newSignedRelease(t, "0.2.89")
	o := rootOpsFor(t, older)
	c2 := serveRoot(t, &roothelper.Config{Service: "s", Exe: "/x/knoll-root", Binaries: []string{target}}, rootHandlers(o))
	if err := c2.Call(ctx, roothelper.OpBinaryInstall, roothelper.BinaryArgs{Target: target, Archive: older.archive, Version: "0.2.89"}, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
		t.Fatalf("older: %v", err)
	}
}

// helper.update replaces the helper binary with the knoll of a signed release, then asks for a restart.
func TestRootOpsHelperUpdate(t *testing.T) {
	rel := newSignedRelease(t, "0.2.91")
	exe := filepath.Join(t.TempDir(), "knoll-root")
	os.WriteFile(exe, []byte("knoll-release-version:v0.2.90;"), 0o755)
	cfg := &roothelper.Config{Socket: rootSocket(t), Service: "knoll-root.service", Exe: exe, Users: []roothelper.User{{UID: os.Getuid()}}}
	l, err := roothelper.Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var restarted sync.WaitGroup
	restarted.Add(1)
	s := &roothelper.Server{Config: cfg, Handlers: rootHandlers(rootOpsFor(t, rel)), AfterReply: func() { restarted.Done(); cancel() }}
	go s.Serve(ctx, l)
	c := &roothelper.Client{Path: cfg.Socket}
	if err := c.Call(context.Background(), roothelper.OpHelperUpdate, roothelper.BinaryArgs{Archive: rel.archive, Version: "0.2.91"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	restarted.Wait()
	if v, _ := BinaryVersion(exe); v != "v0.2.91" {
		t.Fatalf("helper %s", v)
	}
}
