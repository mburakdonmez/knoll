package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeRelease struct {
	tag        string
	prerelease bool
	draft      bool
	files      map[string][]byte
	sums       []byte // nil: computed and signed from files
	sig        []byte // nil: signature of sums with the repo key
	noSig      bool
}

// fakeRepo serves the GitHub releases API and a mirror layout.
type fakeRepo struct {
	t        *testing.T
	priv     ed25519.PrivateKey
	pub      ed25519.PublicKey
	srv      *httptest.Server
	requests atomic.Int64
	token    string // required bearer token; "" = public

	mu       sync.Mutex
	releases []*fakeRelease
	ranges   []string // Range headers of asset requests
	stall    string   // asset that sends half its bytes, then waits until the client goes
}

func newFakeRepo(t *testing.T) *fakeRepo {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeRepo{t: t, priv: priv, pub: pub}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *fakeRepo) add(rel *fakeRelease) *fakeRelease {
	if rel.sums == nil {
		var names []string
		for n := range rel.files {
			names = append(names, n)
		}
		sort.Strings(names)
		var b bytes.Buffer
		for _, n := range names {
			sum := sha256.Sum256(rel.files[n])
			fmt.Fprintf(&b, "%s  %s\n", hex.EncodeToString(sum[:]), n)
		}
		rel.sums = b.Bytes()
	}
	if rel.sig == nil {
		rel.sig = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(r.priv, rel.sums)) + "\n")
	}
	r.mu.Lock()
	r.releases = append(r.releases, rel)
	r.mu.Unlock()
	return rel
}

func (r *fakeRepo) source() *Source {
	return &Source{API: r.srv.URL + "/repos/o/w", Keys: []ed25519.PublicKey{r.pub}}
}

func (r *fakeRepo) mirror() *Source {
	return &Source{Mirror: r.srv.URL + "/mirror", Keys: []ed25519.PublicKey{r.pub}}
}

func (r *fakeRepo) file(rel *fakeRelease, name string) ([]byte, bool) {
	switch name {
	case "SHA256SUMS":
		return rel.sums, true
	case "SHA256SUMS.sig":
		return rel.sig, !rel.noSig
	}
	b, ok := rel.files[name]
	return b, ok
}

func (r *fakeRepo) find(tag string) *fakeRelease {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rel := range r.releases {
		if rel.tag == tag {
			return rel
		}
	}
	return nil
}

func (r *fakeRepo) serve(w http.ResponseWriter, req *http.Request) {
	r.requests.Add(1)
	if r.token != "" && req.Header.Get("Authorization") != "Bearer "+r.token {
		if req.Header.Get("Authorization") != "" {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		http.NotFound(w, req) // GitHub hides private repositories
		return
	}
	p := req.URL.Path
	switch {
	case p == "/repos/o/w/releases":
		r.mu.Lock()
		var list []map[string]any
		for _, rel := range r.releases {
			list = append(list, r.ghJSON(rel))
		}
		r.mu.Unlock()
		json.NewEncoder(w).Encode(list)
	case strings.HasPrefix(p, "/repos/o/w/releases/tags/"):
		rel := r.find(strings.TrimPrefix(p, "/repos/o/w/releases/tags/"))
		if rel == nil || rel.draft {
			http.NotFound(w, req)
			return
		}
		json.NewEncoder(w).Encode(r.ghJSON(rel))
	case strings.HasPrefix(p, "/assets/"):
		parts := strings.SplitN(strings.TrimPrefix(p, "/assets/"), "/", 2)
		r.serveFile(w, req, r.find(parts[0]), parts[1])
	case strings.HasPrefix(p, "/mirror/latest/download/"):
		r.mu.Lock()
		var latest *fakeRelease
		for _, rel := range r.releases {
			if !rel.draft && !rel.prerelease {
				latest = rel
			}
		}
		r.mu.Unlock()
		r.serveFile(w, req, latest, strings.TrimPrefix(p, "/mirror/latest/download/"))
	case strings.HasPrefix(p, "/mirror/download/"):
		parts := strings.SplitN(strings.TrimPrefix(p, "/mirror/download/"), "/", 2)
		r.serveFile(w, req, r.find(parts[0]), parts[1])
	default:
		http.NotFound(w, req)
	}
}

func (r *fakeRepo) serveFile(w http.ResponseWriter, req *http.Request, rel *fakeRelease, name string) {
	if rel == nil {
		http.NotFound(w, req)
		return
	}
	b, ok := r.file(rel, name)
	if !ok {
		http.NotFound(w, req)
		return
	}
	if rg := req.Header.Get("Range"); rg != "" {
		r.mu.Lock()
		r.ranges = append(r.ranges, rg)
		r.mu.Unlock()
	}
	r.mu.Lock()
	stall := r.stall == name
	r.mu.Unlock()
	if stall && req.Header.Get("Range") == "" {
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		w.Write(b[:len(b)/2])
		w.(http.Flusher).Flush()
		<-req.Context().Done()
		return
	}
	http.ServeContent(w, req, name, time.Time{}, bytes.NewReader(b))
}

func (r *fakeRepo) ghJSON(rel *fakeRelease) map[string]any {
	var assets []map[string]any
	names := []string{"SHA256SUMS"}
	if !rel.noSig {
		names = append(names, "SHA256SUMS.sig")
	}
	for n := range rel.files {
		names = append(names, n)
	}
	for _, n := range names {
		assets = append(assets, map[string]any{"name": n, "url": r.srv.URL + "/assets/" + rel.tag + "/" + n})
	}
	return map[string]any{
		"tag_name": rel.tag, "draft": rel.draft, "prerelease": rel.prerelease, "body": "notes of " + rel.tag,
		"html_url": "https://example.test/releases/" + rel.tag, "published_at": "2026-10-20T10:00:00Z", "assets": assets,
	}
}

// cliArchive is a .tar.gz with a knoll script that prints its version.
func cliArchive(t *testing.T, version string) []byte {
	return knollArchive(t, version, []byte("#!/bin/sh\necho 'knoll version v"+version+"'\n"))
}

// knollArchive is a CLI archive with script as its knoll.
func knollArchive(t *testing.T, version string, script []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	dir := "knoll_" + version + "_test/"
	for name, body := range map[string][]byte{dir + "knoll": script, dir + "LICENSE": []byte("license")} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(body)
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}
