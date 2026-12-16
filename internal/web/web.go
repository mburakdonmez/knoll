// Package web serves the built web UI (ui/ → internal/web/dist).
package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

//go:embed all:dist
var embedded embed.FS

var handlerOnce = sync.OnceValue(func() http.Handler {
	dist, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic(err) // dist is embedded at compile time.
	}
	return newHandler(dist)
})

// Handler serves the built SPA. Unknown paths outside /api/ fall back to index.html.
func Handler() http.Handler { return handlerOnce() }

type asset struct {
	body        []byte
	gz          []byte // nil when gzip does not help
	contentType string
	etag        string
	immutable   bool
}

type handler struct {
	assets map[string]*asset // key: clean path without leading "/"
	index  *asset
}

var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json",
	".map":   "application/json",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".webp":  "image/webp",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".wasm":  "application/wasm",
	".txt":   "text/plain; charset=utf-8",
}

func newHandler(dist fs.FS) http.Handler {
	h := &handler{assets: map[string]*asset{}}
	_ = fs.WalkDir(dist, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Base(p) == ".keep" {
			return nil
		}
		body, err := fs.ReadFile(dist, p)
		if err != nil {
			return nil
		}
		ext := path.Ext(p)
		ct := contentTypes[ext]
		if ct == "" {
			ct = mime.TypeByExtension(ext)
		}
		if ct == "" {
			ct = "application/octet-stream"
		}
		sum := sha256.Sum256(body)
		a := &asset{
			body:        body,
			contentType: ct,
			etag:        `"` + hex.EncodeToString(sum[:8]) + `"`,
			immutable:   strings.HasPrefix(p, "assets/"),
		}
		if compressible(ct) && len(body) > 1024 {
			var buf bytes.Buffer
			zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
			_, _ = zw.Write(body)
			_ = zw.Close()
			if buf.Len() < len(body)*9/10 {
				a.gz = buf.Bytes()
			}
		}
		h.assets[p] = a
		return nil
	})
	h.index = h.assets["index.html"]
	return h
}

func compressible(ct string) bool {
	return strings.HasPrefix(ct, "text/") || strings.Contains(ct, "javascript") ||
		strings.Contains(ct, "json") || strings.Contains(ct, "svg") || ct == "application/wasm"
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p == "/api" || strings.HasPrefix(p, "/api/") {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no API route "+r.Method+" "+p)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, model.ErrBadRequest, "method not allowed")
		return
	}
	clean := strings.TrimPrefix(path.Clean("/"+p), "/")
	if a, ok := h.assets[clean]; ok && clean != "index.html" {
		h.serve(w, r, a)
		return
	}
	// A missing asset is a real 404: answering with HTML would hide a stale
	// bundle behind a MIME error. Other paths are client-side routes.
	if _, static := contentTypes[path.Ext(clean)]; strings.HasPrefix(clean, "assets/") || (static && clean != "index.html") {
		http.Error(w, "404 page not found", http.StatusNotFound)
		return
	}
	if h.index == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("The Knoll web UI is not built into this binary. Run `bun run build` in ui/, then rebuild knoll.\n"))
		return
	}
	h.serve(w, r, h.index)
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request, a *asset) {
	hd := w.Header()
	hd.Set("Content-Type", a.contentType)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Vary", "Accept-Encoding")
	if a.immutable {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	if a == h.index {
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("Content-Security-Policy", csp(r))
		// Old browsers without frame-ancestors: no page may frame the UI (clickjacking of /device approvals).
		hd.Set("X-Frame-Options", "DENY")
	}
	body, etag := a.body, a.etag
	if a.gz != nil && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		body, etag = a.gz, strings.TrimSuffix(a.etag, `"`)+`-gz"`
		hd.Set("Content-Encoding", "gzip")
	}
	hd.Set("ETag", etag)
	// ServeContent answers If-None-Match (304), HEAD and Range.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// csp allows WebSockets to this host explicitly: older WebKit webviews do
// not match ws:/wss: against 'self'. frame-src blob: lets the file browser
// show a PDF preview (a blob: URL in an iframe). frame-ancestors 'none': no page frames the UI.
func csp(r *http.Request) string {
	host := r.Host
	connect := "'self'"
	if host != "" && !strings.ContainsAny(host, " ;'\",") {
		connect += " ws://" + host + " wss://" + host
	}
	return "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; font-src 'self' data:; frame-src 'self' blob:; connect-src " + connect + "; " +
		"object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
}

func acceptsGzip(header string) bool {
	for part := range strings.SplitSeq(header, ",") {
		enc, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		for param := range strings.SplitSeq(params, ";") {
			k, v, _ := strings.Cut(strings.TrimSpace(param), "=")
			if strings.EqualFold(k, "q") {
				q, err := strconv.ParseFloat(v, 64)
				return err == nil && q > 0
			}
		}
		return true
	}
	return false
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: code, Message: msg}})
}
