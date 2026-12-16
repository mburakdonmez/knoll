package scripts

import (
	"archive/tar"
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/update"
)

// fakeImage writes a zstd docker save archive with the tag of kind into dir.
func fakeImage(t *testing.T, dir, kind, arch string) {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	body := fmt.Sprintf(`[{"RepoTags":["knoll/%s:%s"]}]`, kind, images.Version)
	_ = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(body))})
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	cmd := exec.Command("zstd", "-q", "-o", filepath.Join(dir, fmt.Sprintf("knoll-image-%s-%s-linux-%s.tar.zst", kind, images.Version, arch)))
	cmd.Stdin = &b
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("zstd: %v\n%s", err, out)
	}
}

// TestTestMirrorLayouts: test-mirror.sh makes the images release
// download/images-<imgver>/ (new layout) or puts the images in
// download/v<version>/ (--old-layout), signed, and a node source reads both.
func TestTestMirrorLayouts(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("no zstd")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	from := t.TempDir()
	for _, kind := range images.Kinds() {
		fakeImage(t, from, kind, "amd64")
	}
	manifest := "knoll-images-" + images.Version + ".json"
	tarball := "knoll-image-shell-" + images.Version + "-linux-amd64.tar.zst"
	v := update.Version{Major: 0, Minor: 2, Patch: 90}
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprintf("old=%v", old), func(t *testing.T) {
			mirror := t.TempDir()
			args := []string{"test-mirror.sh", "--from", from}
			if old {
				args = append(args, "--old-layout")
			}
			cmd := exec.Command("bash", append(args, v.String(), mirror)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("test-mirror.sh: %v\n%s", err, out)
			}
			key, err := os.ReadFile(filepath.Join(mirror, "test.key"))
			if err != nil {
				t.Fatal(err)
			}
			pub, _ := base64.StdEncoding.DecodeString(strings.Split(strings.TrimSpace(string(key)), "\n")[1])
			srv := httptest.NewServer(http.FileServer(http.Dir(mirror)))
			defer srv.Close()
			src := &update.Source{Mirror: srv.URL, Keys: []ed25519.PublicKey{pub}}
			ctx := t.Context()
			rel, err := src.ByTag(ctx, update.ImagesTag(images.Version))
			if old {
				if err == nil {
					t.Fatalf("old layout has an images release")
				}
				if rel, err = src.ByVersion(ctx, v); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			sums, err := src.Sums(ctx, rel)
			if err != nil {
				t.Fatalf("%s: %v", rel.Name(), err)
			}
			for _, name := range []string{manifest, tarball} {
				if err := src.Download(ctx, rel, name, sums[name], filepath.Join(t.TempDir(), name), nil); err != nil {
					t.Fatalf("%s %s: %v", rel.Name(), name, err)
				}
			}
		})
	}
}
