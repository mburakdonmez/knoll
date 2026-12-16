//go:build integration

// Real-engine test of the file scripts, skipped without DOCKER_HOST. Env:
// KNOLL_TEST_FS_IMAGES (default ubuntu:24.04,alpine:latest), KNOLL_TEST_RUNTIME,
// KNOLL_TEST_FS_FIXTURES (a folder: save raw listings as parser fixtures).
package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/model"
)

func TestFSIntegration(t *testing.T) {
	if os.Getenv("DOCKER_HOST") == "" {
		t.Skip("DOCKER_HOST is not set")
	}
	be, err := docker.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	images := strings.Split(envOr("KNOLL_TEST_FS_IMAGES", "ubuntu:24.04,alpine:latest"), ",")
	for _, image := range images {
		t.Run(strings.ReplaceAll(image, "/", "_"), func(t *testing.T) { testFSImage(t, be, image) })
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func testFSImage(t *testing.T, be backend.Backend, image string) {
	ctx := context.Background()
	if ok, _ := be.ImageExists(ctx, image); !ok {
		if err := be.PullImage(ctx, image, nil); err != nil {
			t.Fatal(err)
		}
	}
	id, err := be.Create(ctx, backend.Spec{
		Name: "knoll-fs-it-" + strings.ToLower(rand.Text()[:8]), Image: image, Cmd: []string{"sleep", "infinity"},
		Runtime: os.Getenv("KNOLL_TEST_RUNTIME"), Labels: map[string]string{"knoll.fs-it": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer be.Remove(context.Background(), id)
	if err := be.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	ct, _ := be.Inspect(ctx, id)
	t.Logf("%s: runtime %s", image, ct.Runtime)
	sh := func(script string) string {
		t.Helper()
		var out, errb bytes.Buffer
		res, err := be.Exec(ctx, id, backend.ExecOptions{Cmd: []string{"/bin/sh", "-c", script}, User: "0", Stdout: &out, Stderr: &errb})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%s: exit %d %v: %s", script, res.ExitCode, err, errb.String())
		}
		return out.String()
	}
	sh(fsTreeScript)
	root := &fsCall{be: be, cid: id, user: "0", who: "root", root: true}
	nobody := &fsCall{be: be, cid: id, user: "nobody", who: "nobody"}

	chains := []string{fsChainStat, fsChainLs}
	if res, _ := be.Exec(ctx, id, backend.ExecOptions{Cmd: []string{"find", "/", "-maxdepth", "0", "-printf", ""}}); res.ExitCode == 0 {
		chains = append([]string{fsChainGNU}, chains...)
	}
	for _, chain := range chains {
		t.Run("list-"+chain, func(t *testing.T) {
			c := *root
			c.chain = chain
			saveFixture(t, &c, image, chain)
			entries, err := c.list(ctx, "/t")
			if err != nil {
				t.Fatal(err)
			}
			checkTree(t, entries, chain, time.Now())
			e, err := c.stat(ctx, "/t/link", false)
			if err != nil || e.Type != model.FileTypeLink || e.LinkTarget != "a b" || e.LinkType != model.FileTypeFile || e.Name != "link" {
				t.Fatalf("stat link: %+v %v", e, err)
			}
			e, err = c.stat(ctx, "/t/link", true)
			if err != nil || e.Type != model.FileTypeFile || e.Size != 5 {
				t.Fatalf("follow link: %+v %v", e, err)
			}
			if _, err := c.list(ctx, "/t/nope"); Code(err) != model.ErrNotFound {
				t.Fatalf("missing folder: %v", err)
			}
			if _, err := c.list(ctx, "/t/a b"); Code(err) != model.ErrBadRequest {
				t.Fatalf("list a file: %v", err)
			}
		})
	}
	t.Run("ops", func(t *testing.T) { testFSOps(t, root, nobody, sh) })
	t.Run("5000", func(t *testing.T) {
		sh(`mkdir /many && cd /many && i=0; while [ $i -lt 5000 ]; do : > "file-$i.txt"; i=$((i+1)); done`)
		for _, chain := range chains {
			c := *root
			c.chain = chain
			start := time.Now()
			entries, err := c.list(ctx, "/many")
			if err != nil || len(entries) != 5000 {
				t.Fatalf("%s: %d entries, %v", chain, len(entries), err)
			}
			t.Logf("MEASURE list 5000 entries, %s chain, %s: %s", chain, image, time.Since(start).Round(time.Millisecond))
		}
	})
}

func saveFixture(t *testing.T, c *fsCall, image, chain string) {
	dir := os.Getenv("KNOLL_TEST_FS_FIXTURES")
	if dir == "" {
		return
	}
	name := strings.NewReplacer(":", "-", "/", "-").Replace(image)
	for _, op := range [][2]string{{"/t", "list"}, {"/t/link", "stat"}} {
		var out bytes.Buffer
		if _, _, err := c.exec(context.Background(), fsListScript, []string{op[0], op[1], chain}, nil, &out, time.Minute); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(dir, name+"-"+chain+"-"+op[1]+".bin")
		if err := os.WriteFile(f, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	args := []string{"/t", "./link", "./dirlink", "./broken", "./oddlink"}
	if _, _, err := c.exec(context.Background(), fsLinksScript, args, nil, &out, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+"-links.bin"), out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func testFSOps(t *testing.T, root, nobody *fsCall, sh func(string) string) {
	ctx := context.Background()
	data := make([]byte, 3<<20+17)
	_, _ = rand.Read(data)
	if err := root.write(ctx, "/t/own/deep/new.bin", bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if got := sh(`stat -c %u /t/own/deep /t/own/deep/new.bin`); got != "1000\n1000\n" {
		t.Errorf("as root, new files take the owner of the folder: %q", got)
	}
	read := func(c *fsCall, p string, off, n int64) []byte {
		t.Helper()
		rc := c.open(ctx, p, off, n, n < 0)
		defer rc.Close()
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		return b
	}
	if got := read(root, "/t/own/deep/new.bin", 0, -1); !bytes.Equal(got, data) {
		t.Fatalf("round trip: %d bytes", len(got))
	}
	if got := read(root, "/t/own/deep/new.bin", 1000, 4096); !bytes.Equal(got, data[1000:5096]) {
		t.Fatalf("range: %d bytes", len(got))
	}
	if got := read(root, "/t/own/deep/new.bin", int64(len(data))-10, -1); !bytes.Equal(got, data[len(data)-10:]) {
		t.Fatalf("tail range: %d bytes", len(got))
	}
	// A failed upload keeps the old file and leaves no temp file.
	failing := io.MultiReader(strings.NewReader("partial"), &failReader{})
	if err := root.write(ctx, "/t/a b", failing); err == nil {
		t.Fatal("failed upload must fail")
	}
	if got := sh(`cat '/t/a b'; ls -a /t | grep -c knoll- || true`); got != "hello0\n" {
		t.Fatalf("after a failed upload: %q", got)
	}
	if err := root.write(ctx, "/t/link", strings.NewReader("through")); err != nil {
		t.Fatal(err)
	}
	if got := sh(`cat '/t/a b'; [ -L /t/link ] && echo link`); got != "throughlink\n" {
		t.Fatalf("write through a link: %q", got)
	}
	if err := root.mkdir(ctx, "/t/m/n"); err != nil {
		t.Fatal(err)
	}
	if err := root.mkdir(ctx, "/t/m/n"); Code(err) != model.ErrConflict {
		t.Fatalf("mkdir twice: %v", err)
	}
	if err := root.move(ctx, "move", model.MoveRequest{From: "/t/own/deep/new.bin", To: "/t/m/n/x.bin"}); err != nil {
		t.Fatal(err)
	}
	if err := root.move(ctx, "copy", model.MoveRequest{From: "/t/sub", To: "/t/sub2"}); err != nil {
		t.Fatal(err)
	}
	var e *Error
	if err := root.move(ctx, "copy", model.MoveRequest{From: "/t/sub", To: "/t/sub2"}); !errors.As(err, &e) || e.Detail != model.DetailExists {
		t.Fatalf("copy onto an existing folder: %v", err)
	}
	if err := root.move(ctx, "copy", model.MoveRequest{From: "/t/m", To: "/t/sub2", Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if got := sh(`ls /t/sub2/n; ls /t | grep -c knoll-old || true`); got != "x.bin\n0\n" {
		t.Fatalf("overwrite copy: %q", got)
	}
	if err := root.delete(ctx, []string{"/t/sub2"}, false); !errors.As(err, &e) || e.Detail != model.DetailNotEmpty {
		t.Fatalf("delete a full folder: %v", err)
	}
	if err := root.delete(ctx, []string{"/t/emptydir", "/t/nope"}, false); Code(err) != model.ErrNotFound {
		t.Fatalf("delete a missing path: %v", err)
	}
	if err := root.delete(ctx, []string{"/t/emptydir", "/t/sub2", "/t/broken"}, true); err != nil {
		t.Fatal(err)
	}
	if got := sh(`ls -d /t/emptydir /t/sub2 /t/broken 2>/dev/null | wc -l`); strings.TrimSpace(got) != "0" {
		t.Fatalf("after delete: %q", got)
	}
	if err := root.chmod(ctx, "/t/m/n/x.bin", "0600"); err != nil {
		t.Fatal(err)
	}
	if st, err := root.stat(ctx, "/t/m/n/x.bin", false); err != nil || st.Mode != "0600" {
		t.Fatalf("after chmod: %+v %v", st, err)
	}
	du, err := root.du(ctx, "/t")
	if err != nil || du.Bytes < int64(len(data)) {
		t.Fatalf("du: %+v %v", du, err)
	}
	var tb bytes.Buffer
	if warn, err := root.tar(ctx, "/t", []string{"sub", "a b"}, &tb); err != nil || warn != "" {
		t.Fatalf("tar: %q %v", warn, err)
	}
	var members []string
	tr := tar.NewReader(bytes.NewReader(tb.Bytes()))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, h.Name)
	}
	if !slices.Contains(members, "./sub/inner") || !slices.Contains(members, "./a b") {
		t.Fatalf("tar members %q", members)
	}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(copyTar(tar.NewWriter(pw), tar.NewReader(bytes.NewReader(tb.Bytes())), 1000, 1000))
	}()
	if err := root.untar(ctx, "/t/un/pack", pr); err != nil {
		t.Fatal(err)
	}
	if got := sh(`cat /t/un/pack/sub/inner; stat -c %u /t/un/pack/sub/inner`); got != "s1000\n" {
		t.Fatalf("untar: %q", got)
	}
	if _, err := root.tar(ctx, "/t", []string{"nope"}, io.Discard); Code(err) != model.ErrNotFound {
		t.Fatalf("tar of a missing path: %v", err)
	}

	sh(`mkdir -p /t/closed && chmod 700 /t/closed && touch /t/closed/f`)
	if _, err := nobody.list(ctx, "/t/closed"); !errors.As(err, &e) || e.Detail != model.DetailPermission {
		t.Fatalf("list as nobody: %v", err)
	}
	if err := nobody.write(ctx, "/etc/knoll-x", strings.NewReader("x")); !errors.As(err, &e) || e.Detail != model.DetailPermission {
		t.Fatalf("write as nobody: %v", err)
	}
	if err := nobody.delete(ctx, []string{"/t/closed/f"}, false); !errors.As(err, &e) || e.Detail != model.DetailPermission {
		t.Fatalf("delete as nobody: %v", err)
	}
	if err := nobody.mkdir(ctx, "/t/closed/x"); !errors.As(err, &e) || e.Detail != model.DetailPermission {
		t.Fatalf("mkdir as nobody: %v", err)
	}
	rc := nobody.open(ctx, "/t/closed/f", 0, -1, true)
	if _, err := io.ReadAll(rc); !errors.As(err, &e) || e.Detail != model.DetailPermission {
		t.Fatalf("read as nobody: %v", err)
	}
	rc.Close()
}

type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("client went away") }
