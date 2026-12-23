package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mburakdonmez/knoll/internal/model"
)

const indexHTML = `<!doctype html><html><head><script type="module" src="/assets/index-abc.js"></script></head><body><div id="root"></div></body></html>`

var bigJS = strings.Repeat("console.log('knoll');\n", 200)

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":          {Data: []byte(indexHTML)},
		"favicon.svg":         {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
		"assets/index-abc.js": {Data: []byte(bigJS)},
		"assets/app-def.css":  {Data: []byte("body{}")},
		".keep":               {Data: nil},
	}
}

func get(t *testing.T, h http.Handler, method, target string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSPAFallbackServesIndex(t *testing.T) {
	h := newHandler(testFS())
	for _, p := range []string{"/", "/dens/x", "/nodes/n1/dens/abc123def456", "/dens/n1/abc123def456/ports", "/dens/me@relay.example.org:t1:n9/abc123def456/ports", "/settings", "/nodes/host.example"} {
		rec := get(t, h, http.MethodGet, p, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", p, rec.Code)
		}
		if got := rec.Body.String(); got != indexHTML {
			t.Fatalf("%s: body %q", p, got)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("%s: content type %q", p, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("%s: cache control %q", p, cc)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "connect-src 'self' ws://example.com wss://example.com") {
			t.Fatalf("%s: csp %q", p, csp)
		}
		// The PDF preview of the file browser is a blob: URL in an iframe.
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-src 'self' blob:") {
			t.Fatalf("%s: csp %q blocks the PDF preview", p, csp)
		}
		// No other page may frame the UI (clickjacking of the /device approval).
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("%s: csp %q, X-Frame-Options %q", p, csp, rec.Header().Get("X-Frame-Options"))
		}
	}
}

func TestAPIPathsAreNotSwallowed(t *testing.T) {
	h := newHandler(testFS())
	for _, p := range []string{"/api/v1/unknown", "/api", "/api/"} {
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			rec := get(t, h, m, p, nil)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s: status %d", m, p, rec.Code)
			}
			var body model.ErrorBody
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s %s: body is not an error envelope: %q", m, p, rec.Body.String())
			}
			if body.Error.Code != model.ErrNotFound {
				t.Fatalf("%s %s: code %q", m, p, body.Error.Code)
			}
		}
	}
	// A path that only starts with "api" is a client route.
	if rec := get(t, h, http.MethodGet, "/apiary", nil); rec.Code != http.StatusOK || rec.Body.String() != indexHTML {
		t.Fatalf("/apiary: status %d", rec.Code)
	}
}

func TestHashedAssetsAreCachedLong(t *testing.T) {
	h := newHandler(testFS())
	rec := get(t, h, http.MethodGet, "/assets/app-def.css", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "body{}" {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/css; charset=utf-8" {
		t.Fatalf("content type %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("cache control %q", cc)
	}
	if rec.Header().Get("Content-Security-Policy") != "" {
		t.Fatal("assets need no CSP header")
	}
	svg := get(t, h, http.MethodGet, "/favicon.svg", nil)
	if svg.Header().Get("Content-Type") != "image/svg+xml" || svg.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("favicon headers %v", svg.Header())
	}
}

func TestMissingAssetIs404NotHTML(t *testing.T) {
	h := newHandler(testFS())
	for _, p := range []string{"/assets/index-old.js", "/assets/x", "/missing.js", "/logo.png", "/.keep"} {
		rec := get(t, h, http.MethodGet, p, nil)
		if p == "/.keep" {
			// .keep is not an asset; without a static extension it is a client route.
			if rec.Body.String() != indexHTML {
				t.Fatalf("/.keep: body %q", rec.Body.String())
			}
			continue
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status %d", p, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "<html") {
			t.Fatalf("%s: served HTML for a missing asset", p)
		}
	}
}

func TestGzipAndConditionalRequests(t *testing.T) {
	h := newHandler(testFS())
	rec := get(t, h, http.MethodGet, "/assets/index-abc.js", map[string]string{"Accept-Encoding": "br, gzip"})
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("no gzip: %v", rec.Header())
	}
	zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if string(plain) != bigJS {
		t.Fatal("gzip body differs from the asset")
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Fatalf("content type %q", ct)
	}
	gzTag := rec.Header().Get("ETag")

	identity := get(t, h, http.MethodGet, "/assets/index-abc.js", map[string]string{"Accept-Encoding": "gzip;q=0"})
	if identity.Header().Get("Content-Encoding") != "" || identity.Body.String() != bigJS {
		t.Fatal("gzip;q=0 must get the identity body")
	}
	tag := identity.Header().Get("ETag")
	if tag == "" || tag == gzTag {
		t.Fatalf("etags: identity %q gzip %q", tag, gzTag)
	}
	if rec := get(t, h, http.MethodGet, "/assets/index-abc.js", map[string]string{"If-None-Match": tag}); rec.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match: status %d", rec.Code)
	}
	head := get(t, h, http.MethodHead, "/assets/index-abc.js", nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") == "" {
		t.Fatalf("HEAD: status %d len %d", head.Code, head.Body.Len())
	}
}

func TestMethodsOtherThanGetAreRefused(t *testing.T) {
	h := newHandler(testFS())
	rec := get(t, h, http.MethodPost, "/dens/x", nil)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("status %d allow %q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestUnbuiltUIExplainsItself(t *testing.T) {
	h := newHandler(fstest.MapFS{".keep": {Data: nil}})
	rec := get(t, h, http.MethodGet, "/", nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "bun run build") {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	if rec := get(t, h, http.MethodGet, "/api/v1/unknown", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("api status %d", rec.Code)
	}
}

func TestEmbeddedHandler(t *testing.T) {
	h := Handler()
	if rec := get(t, h, http.MethodGet, "/api/v1/unknown", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("api status %d", rec.Code)
	}
	rec := get(t, h, http.MethodGet, "/dens/x", nil)
	switch rec.Code {
	case http.StatusOK:
		if !strings.Contains(rec.Body.String(), `<div id="root">`) {
			t.Fatalf("embedded index.html: %q", rec.Body.String())
		}
	case http.StatusServiceUnavailable:
		t.Log("UI not built: dist holds only .keep")
	default:
		t.Fatalf("status %d", rec.Code)
	}
}
