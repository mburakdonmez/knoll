package relay

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// releaseMirror serves a signed release v0.2.5 and the signed images release
// of images.Version in the KNOLL_UPDATE_BASE layout.
type releaseMirror struct {
	srv    *httptest.Server
	pub    ed25519.PublicKey
	files  map[string]string // served bodies; may differ from what SHA256SUMS says
	images map[string]string // the files of the images release
	sig    string            // replaces the good signature when set
	hits   atomic.Int32      // requests for release files (not SHA256SUMS)
}

// signedSums is SHA256SUMS of files and its signature.
func signedSums(priv ed25519.PrivateKey, files map[string]string) (sums, sig string) {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h := sha256.Sum256([]byte(files[name]))
		b.WriteString(hex.EncodeToString(h[:]) + "  " + name + "\n")
	}
	return b.String(), base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b.String())))
}

func newReleaseMirror(t *testing.T) *releaseMirror {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := &releaseMirror{pub: pub, files: map[string]string{
		"knoll_0.2.5_linux_amd64.tar.gz":      "linux archive",
		"Knoll-0.2.5-macos-universal.dmg":     "mac app",
		"knoll_0.2.5_windows_amd64.zip":       "windows archive",
		"Knoll-0.2.5-windows-amd64-setup.exe": "windows setup",
	}, images: map[string]string{
		"knoll-images-" + images.Version + ".json":                       `{"version": "` + images.Version + `"}`,
		"knoll-image-shell-" + images.Version + "-linux-amd64.tar.zst":   "shell image",
		"knoll-image-desktop-" + images.Version + "-linux-arm64.tar.zst": "desktop image",
	}}
	type release struct {
		files     map[string]string
		sums, sig string
	}
	releases := map[string]*release{"v0.2.5": {files: m.files}, update.ImagesTag(images.Version): {files: m.images}}
	for _, rel := range releases {
		rel.sums, rel.sig = signedSums(priv, rel.files)
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/download/"), "/")
		rel := releases[tag]
		switch {
		case rel == nil || !strings.HasPrefix(r.URL.Path, "/download/"):
			http.NotFound(w, r)
		case name == "SHA256SUMS":
			io.WriteString(w, rel.sums)
		case name == "SHA256SUMS.sig":
			if m.sig != "" {
				io.WriteString(w, m.sig)
				return
			}
			io.WriteString(w, rel.sig)
		default:
			body, ok := rel.files[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			m.hits.Add(1)
			io.WriteString(w, body)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *releaseMirror) source() *update.Source {
	return &update.Source{Mirror: m.srv.URL, Keys: []ed25519.PublicKey{m.pub}}
}

func (tr *testRelay) get(path string, header ...string) (int, string, http.Header) {
	tr.t.Helper()
	rq, _ := http.NewRequest("GET", tr.srv.URL+path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		rq.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		tr.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestInstallScripts(t *testing.T) {
	tr := newTestRelay(t, Config{})
	code, body, h := tr.get("/install.sh")
	if code != 200 || !strings.HasPrefix(body, "#!/bin/sh") || !strings.Contains(body, "--pair CODE") || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Fatalf("install.sh = %d %q %v", code, body[:min(len(body), 80)], h)
	}
	if code, body, _ := tr.get("/install.ps1"); code != 200 || !strings.Contains(body, "[switch]$Service") {
		t.Fatalf("install.ps1 = %d", code)
	}
}

func TestReleaseFiles(t *testing.T) {
	m := newReleaseMirror(t)
	home := t.TempDir()
	// An old version's cache goes when the new one loads.
	os.MkdirAll(filepath.Join(home, "release-cache", "v0.2.4"), 0o700)
	tr := newTestRelay(t, Config{Home: home, Version: "0.2.5", ReleaseSource: m.source})

	if code, body, _ := tr.get("/releases/latest/download/SHA256SUMS"); code != 200 || !strings.Contains(body, "knoll_0.2.5_linux_amd64.tar.gz") {
		t.Fatalf("SHA256SUMS = %d %q", code, body)
	}
	if code, body, _ := tr.get("/releases/download/v0.2.5/SHA256SUMS.sig"); code != 200 || len(strings.TrimSpace(body)) != 88 {
		t.Fatalf("SHA256SUMS.sig = %d %q", code, body)
	}
	for range 2 {
		if code, body, h := tr.get("/releases/download/v0.2.5/knoll_0.2.5_linux_amd64.tar.gz"); code != 200 || body != "linux archive" ||
			!strings.Contains(h.Get("Content-Disposition"), "knoll_0.2.5_linux_amd64.tar.gz") {
			t.Fatalf("archive = %d %q", code, body)
		}
	}
	if n := m.hits.Load(); n != 1 {
		t.Fatalf("mirror file requests = %d, want 1 (the second one comes from the cache)", n)
	}
	if code, body, _ := tr.get("/releases/latest/download/knoll_0.2.5_linux_amd64.tar.gz", "Range", "bytes=6-"); code != 206 || body != "archive" {
		t.Fatalf("range = %d %q", code, body)
	}
	if _, err := os.Stat(filepath.Join(home, "release-cache", "v0.2.4")); !os.IsNotExist(err) {
		t.Fatalf("old cache kept: %v", err)
	}

	for _, path := range []string{
		"/releases/download/v0.2.4/knoll_0.2.5_linux_amd64.tar.gz", // only the relay's version
		"/releases/download/v0.2.5/knoll_0.2.5_linux_arm64.tar.gz", // not in SHA256SUMS
		"/releases/download/v0.2.5/..%2F..%2Frelay.db",
		"/releases/download/v0.2.5/%2E%2E",
		"/releases/latest/download/..%2Fv0.2.5%2FSHA256SUMS",
	} {
		if code, body, _ := tr.get(path); code != 404 || strings.Contains(body, "SQLite") {
			t.Errorf("%s = %d %q, want 404", path, code, body)
		}
	}

	var info model.InstallInfo
	op := tr.signup("op@example.com")
	if code := tr.call("GET", "/api/v1/relay/install", op.Token, nil, &info); code != 200 || !info.Ready || info.Version != "0.2.5" ||
		info.ScriptURL != tr.srv.URL+"/install.sh" || info.ReleaseBase != tr.srv.URL+"/releases" || len(info.Files) != 4 {
		t.Fatalf("install info = %d %+v", code, info)
	}
	tr.want(401, model.ErrUnauthorized, req{method: "GET", path: "/api/v1/relay/install"})
}

// TestImagesReleaseFiles: the relay serves the images release of its
// images.Version, so a node with KNOLL_UPDATE_BASE=<relay>/releases
// prepares its den images. It serves no other images release.
func TestImagesReleaseFiles(t *testing.T) {
	m := newReleaseMirror(t)
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home, Version: "0.2.5", ReleaseSource: m.source})
	tag := update.ImagesTag(images.Version)
	tarball := "knoll-image-shell-" + images.Version + "-linux-amd64.tar.zst"
	if code, body, _ := tr.get("/releases/download/" + tag + "/SHA256SUMS"); code != 200 || !strings.Contains(body, tarball) || strings.Contains(body, "knoll_0.2.5") {
		t.Fatalf("images SHA256SUMS = %d %q", code, body)
	}
	// A node reads the relay like any mirror and checks the signature itself.
	src := &update.Source{Mirror: tr.srv.URL + "/releases", Keys: []ed25519.PublicKey{m.pub}}
	rel, err := src.ByTag(t.Context(), tag)
	if err != nil {
		t.Fatal(err)
	}
	sums, err := src.Sums(t.Context(), rel)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), tarball)
	if err := src.Download(t.Context(), rel, tarball, sums[tarball], dst, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "shell image" {
		t.Fatalf("tarball %q", b)
	}
	// The app release stays served next to it, and both caches stay.
	if code, body, _ := tr.get("/releases/download/v0.2.5/knoll_0.2.5_linux_amd64.tar.gz"); code != 200 || body != "linux archive" {
		t.Fatalf("app archive = %d %q", code, body)
	}
	for _, dir := range []string{tag, "v0.2.5"} {
		if _, err := os.Stat(filepath.Join(home, "release-cache", dir, "SHA256SUMS")); err != nil {
			t.Fatalf("cache %s: %v", dir, err)
		}
	}
	for _, path := range []string{
		"/releases/download/images-000000000000/SHA256SUMS", // only the relay's images
		"/releases/download/" + tag + "/knoll_0.2.5_linux_amd64.tar.gz",
		"/releases/latest/download/" + tarball,
	} {
		if code, _, _ := tr.get(path); code != 404 {
			t.Errorf("%s = %d, want 404", path, code)
		}
	}
	dev := newTestRelay(t, Config{Version: "dev", ReleaseSource: m.source})
	if code, _, _ := dev.get("/releases/download/" + tag + "/SHA256SUMS"); code != 404 {
		t.Fatalf("dev build serves images: %d", code)
	}
}

func TestReleaseFilesRefuseBadSignatureAndChecksum(t *testing.T) {
	m := newReleaseMirror(t)
	m.sig = base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	tr := newTestRelay(t, Config{Version: "0.2.5", ReleaseSource: m.source})
	if code, body, _ := tr.get("/releases/latest/download/SHA256SUMS"); code != 502 || !strings.Contains(body, "signature") {
		t.Fatalf("bad signature = %d %q", code, body)
	}
	var info model.InstallInfo
	op := tr.signup("op@example.com")
	if tr.call("GET", "/api/v1/relay/install", op.Token, nil, &info); info.Ready || !strings.Contains(info.Error, "signature") {
		t.Fatalf("install info = %+v", info)
	}

	m2 := newReleaseMirror(t)
	m2.files["knoll_0.2.5_linux_amd64.tar.gz"] = "tampered"
	home := t.TempDir()
	tr2 := newTestRelay(t, Config{Home: home, Version: "0.2.5", ReleaseSource: m2.source})
	if code, body, _ := tr2.get("/releases/latest/download/knoll_0.2.5_linux_amd64.tar.gz"); code != 502 || !strings.Contains(body, "checksum") {
		t.Fatalf("tampered file = %d %q", code, body)
	}
	if _, err := os.Stat(filepath.Join(home, "release-cache", "v0.2.5", "knoll_0.2.5_linux_amd64.tar.gz")); !os.IsNotExist(err) {
		t.Fatalf("a bad file is cached: %v", err)
	}
}

func TestReleaseFilesOfADevelopmentBuild(t *testing.T) {
	tr := newTestRelay(t, Config{Version: "dev"})
	if code, body, _ := tr.get("/releases/latest/download/SHA256SUMS"); code != 404 || !strings.Contains(body, "development build") {
		t.Fatalf("dev = %d %q", code, body)
	}
}

func TestPairingCodes(t *testing.T) {
	tr, op, owner := adminRelay(t, Config{})
	team := tr.firstTeam(owner.Token)
	member := tr.join(owner.Token, team.ID, "member@example.com", model.RoleMember)
	var p model.Pairing
	if code := tr.call("POST", "/api/v1/teams/"+team.ID+"/pairings", owner.Token, nil, &p); code != 200 || p.Code == "" || p.TeamID != team.ID {
		t.Fatalf("owner pairing = %d %+v", code, p)
	}
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/teams/" + team.ID + "/pairings", token: member.Token})
	// The operator is not in the team, so the team route hides it: the admin route makes the code.
	tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/teams/" + team.ID + "/pairings", token: op.Token})
	if code := tr.call("POST", "/api/v1/admin/teams/"+team.Slug+"/pairings", op.Token, nil, &p); code != 200 || p.Code == "" || p.TeamID != team.ID {
		t.Fatalf("operator pairing = %d %+v", code, p)
	}
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/admin/teams/" + team.ID + "/pairings", token: owner.Token})
	tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/admin/teams/nope/pairings", token: op.Token})
}
