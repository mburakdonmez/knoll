package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestParseAndCompareVersions(t *testing.T) {
	order := []string{"0.1.0", "0.2.0-rc.1", "0.2.0-rc.2", "0.2.0-rc.10", "0.2.0", "0.2.1", "0.10.0", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-beta", "1.0.0"}
	for i := range len(order) - 1 {
		a, okA := ParseVersion(order[i])
		b, okB := ParseVersion("v" + order[i+1])
		if !okA || !okB {
			t.Fatalf("parse %s or %s", order[i], order[i+1])
		}
		if a.Compare(b) != -1 || b.Compare(a) != 1 || a.Compare(a) != 0 {
			t.Errorf("%s < %s does not hold", a, b)
		}
	}
	for _, bad := range []string{"dev", "1.2", "1.2.3.4", "01.2.3", "1.2.3-", "x.y.z", ""} {
		if _, ok := ParseVersion(bad); ok {
			t.Errorf("ParseVersion(%q) ok", bad)
		}
	}
	for build, want := range map[string]bool{"v0.2.1": true, "v1.0.0-rc.1": true, "dev": false, "v0.2.1-3-gabc1234": false, "v0.2.1-dirty": false, "abc1234-dirty": false} {
		if _, ok := CurrentVersion(build); ok != want {
			t.Errorf("CurrentVersion(%q) release = %v, want %v", build, ok, want)
		}
	}
}

func TestChannelSelection(t *testing.T) {
	repo := newFakeRepo(t)
	repo.add(&fakeRelease{tag: "v0.2.0", prerelease: true})
	repo.add(&fakeRelease{tag: "v0.3.0-rc.1", prerelease: true})
	repo.add(&fakeRelease{tag: "v0.9.0", draft: true})
	ctx := context.Background()

	// No release that is not a pre-release: stable takes the newest pre-release.
	for _, ch := range []string{model.UpdateChannelStable, model.UpdateChannelBeta} {
		r, err := repo.source().Latest(ctx, ch)
		if err != nil || r == nil || r.Version.String() != "0.3.0-rc.1" {
			t.Fatalf("%s: got %v, %v; want 0.3.0-rc.1 (drafts never)", ch, r, err)
		}
	}
	repo.add(&fakeRelease{tag: "v0.2.5"})
	repo.add(&fakeRelease{tag: "v0.2.4"})
	r, err := repo.source().Latest(ctx, model.UpdateChannelStable)
	if err != nil || r.Version.String() != "0.2.5" || r.Prerelease {
		t.Fatalf("stable: got %v, %v; want 0.2.5", r, err)
	}
	if r.Notes != "notes of v0.2.5" || r.URL == "" || r.PublishedAt.IsZero() {
		t.Errorf("release fields: %+v", r)
	}
	r, err = repo.source().Latest(ctx, model.UpdateChannelBeta)
	if err != nil || r.Version.String() != "0.3.0-rc.1" {
		t.Fatalf("beta: got %v, %v; want 0.3.0-rc.1", r, err)
	}
	r, err = repo.source().ByVersion(ctx, Version{Major: 0, Minor: 2, Patch: 4})
	if err != nil || r.Version.String() != "0.2.4" {
		t.Fatalf("ByVersion: %v, %v", r, err)
	}
}

func TestMirrorAndAuth(t *testing.T) {
	repo := newFakeRepo(t)
	repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{"knoll_0.2.91_linux_amd64.tar.gz": []byte("x")}})
	r, err := repo.mirror().Latest(context.Background(), model.UpdateChannelStable)
	if err != nil || r.Version.String() != "0.2.91" {
		t.Fatalf("mirror latest: %v, %v", r, err)
	}
	if _, err := repo.mirror().Sums(context.Background(), r); err != nil {
		t.Fatalf("mirror sums: %v", err)
	}

	repo.token = "ghp_good"
	var ae *AuthError
	_, err = repo.source().Latest(context.Background(), model.UpdateChannelStable)
	if !errors.As(err, &ae) || ae.HasToken {
		t.Fatalf("private repo without token: %v, want AuthError without token", err)
	}
	src := repo.source()
	src.Token = "ghp_bad"
	if _, err = src.Latest(context.Background(), model.UpdateChannelStable); !errors.As(err, &ae) || !ae.HasToken {
		t.Fatalf("bad token: %v", err)
	}
	src.Token = "ghp_good"
	if r, err := src.Latest(context.Background(), model.UpdateChannelStable); err != nil || r.Version.String() != "0.2.91" {
		t.Fatalf("good token: %v, %v", r, err)
	}
}

// TestImagesRelease: ByTag reads the images release from GitHub and from a
// mirror, its signature verifies, Latest never picks it, and a missing one
// is ErrNotFound.
func TestImagesRelease(t *testing.T) {
	repo := newFakeRepo(t)
	repo.add(&fakeRelease{tag: "v0.2.6", prerelease: true, files: map[string][]byte{"knoll_0.2.6_linux_amd64.tar.gz": []byte("x")}})
	tag := ImagesTag("a89ac5c25aec")
	repo.add(&fakeRelease{tag: tag, prerelease: true, files: map[string][]byte{"knoll-images-a89ac5c25aec.json": []byte("{}")}})
	ctx := context.Background()
	for name, src := range map[string]*Source{"github": repo.source(), "mirror": repo.mirror()} {
		r, err := src.ByTag(ctx, tag)
		if err != nil || r.Name() != tag || r.Tag != tag || r.Asset("knoll-images-a89ac5c25aec.json") == "" {
			t.Fatalf("%s: ByTag = %+v, %v", name, r, err)
		}
		sums, err := src.Sums(ctx, r)
		if err != nil || sums["knoll-images-a89ac5c25aec.json"] == "" {
			t.Fatalf("%s: Sums = %v, %v", name, sums, err)
		}
		dst := filepath.Join(t.TempDir(), "m.json")
		if err := src.Download(ctx, r, "knoll-images-a89ac5c25aec.json", sums["knoll-images-a89ac5c25aec.json"], dst, nil); err != nil {
			t.Fatalf("%s: Download: %v", name, err)
		}
		if _, err := src.ByTag(ctx, ImagesTag("000000000000")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: missing images release: %v, want ErrNotFound", name, err)
		}
	}
	if r, err := repo.source().Latest(ctx, model.UpdateChannelBeta); err != nil || r.Name() != "v0.2.6" {
		t.Fatalf("Latest = %v, %v: want v0.2.6, never the images release", r, err)
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	src := repo.source()
	src.Keys = []ed25519.PublicKey{other}
	r, err := src.ByTag(ctx, tag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Sums(ctx, r); !errors.Is(err, ErrSignature) {
		t.Fatalf("images release with another key: %v, want ErrSignature", err)
	}
}

func TestEmbeddedKey(t *testing.T) {
	keys, err := ParseKeys(releasePubKeys)
	if err != nil || len(keys) == 0 {
		t.Fatalf("release_pub.key: %d keys, %v", len(keys), err)
	}
	if fp := Fingerprint(keys[0]); !strings.HasPrefix(fp, "SHA256:") || len(fp) != 7+64 {
		t.Errorf("fingerprint %q", fp)
	}
}

func TestSignatureAndChecksum(t *testing.T) {
	ctx := context.Background()
	asset := "knoll_0.2.91_linux_amd64.tar.gz"
	body := []byte(strings.Repeat("knoll", 1000))

	t.Run("good", func(t *testing.T) {
		repo := newFakeRepo(t)
		rel := repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{asset: body}})
		_ = rel
		r, _ := repo.source().ByVersion(ctx, Version{Patch: 91, Minor: 2})
		sums, err := repo.source().Sums(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(t.TempDir(), asset)
		if err := repo.source().Download(ctx, r, asset, sums[asset], dst, nil); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("tampered SHA256SUMS", func(t *testing.T) {
		repo := newFakeRepo(t)
		rel := repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{asset: body}})
		rel.sums = append([]byte(nil), rel.sums...)
		rel.sums[0] ^= 1 // the signature covers the original bytes
		r, _ := repo.source().ByVersion(ctx, Version{Patch: 91, Minor: 2})
		if _, err := repo.source().Sums(ctx, r); !errors.Is(err, ErrSignature) {
			t.Fatalf("tampered sums: %v, want ErrSignature", err)
		}
	})
	t.Run("wrong key", func(t *testing.T) {
		repo := newFakeRepo(t)
		repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{asset: body}})
		other, _, _ := ed25519.GenerateKey(rand.Reader)
		src := repo.source()
		src.Keys = []ed25519.PublicKey{other}
		r, _ := src.ByVersion(ctx, Version{Patch: 91, Minor: 2})
		if _, err := src.Sums(ctx, r); !errors.Is(err, ErrSignature) {
			t.Fatalf("wrong key: %v, want ErrSignature", err)
		}
		src.Keys = nil
		if _, err := src.Sums(ctx, r); !errors.Is(err, ErrSignature) {
			t.Fatalf("no key: %v, want ErrSignature", err)
		}
	})
	t.Run("no signature", func(t *testing.T) {
		repo := newFakeRepo(t)
		repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{asset: body}, noSig: true})
		r, _ := repo.source().ByVersion(ctx, Version{Patch: 91, Minor: 2})
		if _, err := repo.source().Sums(ctx, r); err == nil || !strings.Contains(err.Error(), "no signed SHA256SUMS") {
			t.Fatalf("unsigned release: %v", err)
		}
	})
	t.Run("tampered artifact", func(t *testing.T) {
		repo := newFakeRepo(t)
		rel := repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{asset: body}})
		r, _ := repo.source().ByVersion(ctx, Version{Patch: 91, Minor: 2})
		sums, err := repo.source().Sums(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		bad := append([]byte(nil), body...)
		bad[10] ^= 1
		rel.files[asset] = bad
		dst := filepath.Join(t.TempDir(), asset)
		if err := repo.source().Download(ctx, r, asset, sums[asset], dst, nil); !errors.Is(err, ErrChecksum) {
			t.Fatalf("tampered artifact: %v, want ErrChecksum", err)
		}
		for _, p := range []string{dst, dst + ".part"} {
			if _, err := os.Stat(p); err == nil {
				t.Errorf("%s kept after a checksum mismatch", p)
			}
		}
	})
}

func TestDownloadResumes(t *testing.T) {
	ctx := context.Background()
	asset := "knoll_0.2.91_linux_amd64.tar.gz"
	body := make([]byte, 3<<20)
	rand.Read(body)
	repo := newFakeRepo(t)
	repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{asset: body}})
	src := repo.source()
	r, _ := src.ByVersion(ctx, Version{Patch: 91, Minor: 2})
	sums, err := src.Sums(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), asset)
	half := len(body) / 2
	if err := os.WriteFile(dst+".part", body[:half], 0o600); err != nil {
		t.Fatal(err)
	}
	var first, last int64
	err = src.Download(ctx, r, asset, sums[asset], dst, func(done, total int64) {
		if first == 0 {
			first = done
		}
		last = done
		if total != int64(len(body)) {
			t.Errorf("total %d, want %d", total, len(body))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "bytes=" + strconv.Itoa(half) + "-"; len(repo.ranges) != 1 || repo.ranges[0] != want {
		t.Fatalf("range requests %v, want [%s]", repo.ranges, want)
	}
	if first != int64(half) || last != int64(len(body)) {
		t.Errorf("progress from %d to %d", first, last)
	}
	got, _ := os.ReadFile(dst)
	if len(got) != len(body) {
		t.Fatalf("file has %d bytes", len(got))
	}
	// A complete, verified file is not downloaded again.
	n := repo.requests.Load()
	if err := src.Download(ctx, r, asset, sums[asset], dst, nil); err != nil || repo.requests.Load() != n {
		t.Fatalf("second download: %v, %d requests", err, repo.requests.Load()-n)
	}
}
