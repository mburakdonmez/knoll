package apiclienttest

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// fakeEntry is one path of a den file system.
type fakeEntry struct {
	typ    string // model.FileType*
	data   []byte
	mode   uint32
	mtime  time.Time
	target string // link target
}

// FSCall is one file call the hub received.
type FSCall struct {
	Method   string
	Endpoint string // for example "fs/list" or "files"
	Query    url.Values
	Body     string // JSON body of POST calls
}

// fakeEpoch is the first modification time of the fake file system; each write adds a second.
var fakeEpoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func fsKey(node, den, p string) string { return node + "/" + den + "/" + p }

// fsView is the file system of one den. Callers hold h.mu.
type fsView struct {
	h      *Hub
	prefix string // node/den/
}

func (h *Hub) view(node, den string) fsView {
	return fsView{h: h, prefix: fsKey(node, den, "")}
}

func (h *Hub) tick() time.Time {
	h.fsClock++
	return fakeEpoch.Add(time.Duration(h.fsClock) * time.Second)
}

func (v fsView) get(p string) (*fakeEntry, bool) {
	if p == "/" {
		return &fakeEntry{typ: model.FileTypeDir, mode: 0o755, mtime: fakeEpoch}, true
	}
	e, ok := v.h.fs[v.prefix+p]
	return e, ok
}

func (v fsView) put(p string, e *fakeEntry) {
	v.mkParents(p)
	if e.mtime.IsZero() {
		e.mtime = v.h.tick()
	}
	v.h.fs[v.prefix+p] = e
}

func (v fsView) mkParents(p string) {
	for d := path.Dir(p); d != "/"; d = path.Dir(d) {
		if _, ok := v.h.fs[v.prefix+d]; !ok {
			v.h.fs[v.prefix+d] = &fakeEntry{typ: model.FileTypeDir, mode: 0o755, mtime: v.h.tick()}
		}
	}
}

// tree returns p and every path under it, sorted.
func (v fsView) tree(p string) []string {
	var out []string
	under := strings.TrimSuffix(p, "/") + "/"
	for k := range v.h.fs {
		if !strings.HasPrefix(k, v.prefix) {
			continue
		}
		if q := k[len(v.prefix):]; q == p || strings.HasPrefix(q, under) {
			out = append(out, q)
		}
	}
	slices.Sort(out)
	return out
}

func (v fsView) children(dir string) []string {
	var out []string
	for _, q := range v.tree(dir) {
		if q != dir && path.Dir(q) == dir {
			out = append(out, q)
		}
	}
	return out
}

func (v fsView) remove(p string) {
	for _, q := range v.tree(p) {
		delete(v.h.fs, v.prefix+q)
	}
}

// denied reports whether p is under a root-only path and the call is not as root.
func (v fsView) denied(p string, root bool) bool {
	if root {
		return false
	}
	for q := p; ; q = path.Dir(q) {
		if v.h.rootOnly[v.prefix+q] {
			return true
		}
		if q == "/" {
			return false
		}
	}
}

func (v fsView) entry(p string, e *fakeEntry) model.FileEntry {
	out := model.FileEntry{
		Name: path.Base(p), Type: e.typ, Mode: fmt.Sprintf("%04o", e.mode),
		UID: 1000, GID: 1000, User: "knoll", MTime: e.mtime, LinkTarget: e.target,
	}
	switch e.typ {
	case model.FileTypeFile:
		out.Size = int64(len(e.data))
	case model.FileTypeDir:
		out.Size = 4096
	case model.FileTypeLink:
		out.Size = int64(len(e.target))
		t := e.target
		if !path.IsAbs(t) {
			t = path.Join(path.Dir(p), t)
		}
		if te, ok := v.get(t); ok {
			out.LinkType = te.typ
		}
	}
	return out
}

func (v fsView) stat(p string, e *fakeEntry) model.FileStat {
	return model.FileStat{Path: p, FileEntry: v.entry(p, e)}
}

// SetFile stores a file in a den, with missing parent folders.
func (h *Hub) SetFile(node, den, p string, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.view(node, den).put(p, &fakeEntry{typ: model.FileTypeFile, data: bytes.Clone(data), mode: 0o644})
}

// SetDir makes a folder in a den, with missing parent folders.
func (h *Hub) SetDir(node, den, p string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.view(node, den).put(p, &fakeEntry{typ: model.FileTypeDir, mode: 0o755})
}

// SetLink makes a symbolic link in a den.
func (h *Hub) SetLink(node, den, p, target string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.view(node, den).put(p, &fakeEntry{typ: model.FileTypeLink, mode: 0o777, target: target})
}

// SetRootOnly makes p and everything under it answer 403 permission_denied unless the call is as root.
func (h *Hub) SetRootOnly(node, den, p string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rootOnly[fsKey(node, den, p)] = true
}

// ServeArchive makes GET fs/archive answer data instead of a real archive (nil: real archives).
func (h *Hub) ServeArchive(data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.archive = data
}

// File returns a file of a den.
func (h *Hub) File(node, den, p string) ([]byte, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	e, ok := h.view(node, den).get(p)
	if !ok || e.typ != model.FileTypeFile {
		return nil, false
	}
	return bytes.Clone(e.data), true
}

// Stat returns a path of a den.
func (h *Hub) Stat(node, den, p string) (model.FileStat, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v := h.view(node, den)
	e, ok := v.get(p)
	if !ok {
		return model.FileStat{}, false
	}
	return v.stat(p, e), true
}

// FSCalls returns the file calls received so far.
func (h *Hub) FSCalls() []FSCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.fsCalls)
}

// cleanAbs cleans an absolute path like the Node API. ok is false for a relative path or a NUL.
func cleanAbs(p string) (string, bool) {
	if !strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) {
		return "", false
	}
	return path.Clean(p), true
}

func writePermission(w http.ResponseWriter, p string) {
	writeErrorDetail(w, 403, model.ErrorDetail{Code: model.ErrForbidden, Message: "permission denied: " + p, Detail: model.DetailPermission})
}

// fsCall is one parsed file call.
type fsCall struct {
	v    fsView
	root bool
	q    url.Values
	body []byte
	// rangeHeader is the Range header of GET files.
	rangeHeader string
}

// fsHandle reads the body, then runs f under the lock with the den file system.
func (h *Hub) fsHandle(endpoint string, f func(http.ResponseWriter, *fsCall)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, 400, model.ErrBadRequest, err.Error())
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		b, known := h.lookup(r.PathValue("node"), r.PathValue("id"))
		if b == nil {
			if !known {
				writeError(w, 404, model.ErrNotFound, "node "+r.PathValue("node")+" not found")
			} else {
				writeError(w, 404, model.ErrNotFound, "den "+r.PathValue("id")+" not found")
			}
			return
		}
		q := r.URL.Query()
		rec := FSCall{Method: r.Method, Endpoint: endpoint, Query: q}
		if r.Method == http.MethodPost {
			rec.Body = string(body)
		}
		h.fsCalls = append(h.fsCalls, rec)
		root := q.Get("as") == model.AsRoot
		if a := q.Get("as"); a != "" && !root {
			writeError(w, 400, model.ErrBadRequest, "as must be root")
			return
		}
		f(w, &fsCall{v: h.view(b.NodeID, b.ID), root: root, q: q, body: body, rangeHeader: r.Header.Get("Range")})
	}
}

// path reads and checks the path query parameter.
func (c *fsCall) path(w http.ResponseWriter, p string) (string, bool) {
	cp, ok := cleanAbs(p)
	if !ok {
		writeError(w, 400, model.ErrBadRequest, "path must be absolute: "+p)
		return "", false
	}
	if c.v.denied(cp, c.root) {
		writePermission(w, cp)
		return "", false
	}
	return cp, true
}

// existing reads a path that must exist.
func (c *fsCall) existing(w http.ResponseWriter, p string) (string, *fakeEntry, bool) {
	cp, ok := c.path(w, p)
	if !ok {
		return "", nil, false
	}
	e, ok := c.v.get(cp)
	if !ok {
		writeError(w, 404, model.ErrNotFound, "no such file or folder: "+cp)
		return "", nil, false
	}
	return cp, e, true
}

func (c *fsCall) decode(w http.ResponseWriter, v any) bool {
	if err := json.Unmarshal(c.body, v); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return false
	}
	return true
}

func (h *Hub) fsRoutes(mux *http.ServeMux) {
	const base = "/api/v1/nodes/{node}/api/v1/dens/{id}/"
	mux.HandleFunc("GET "+base+"fs/list", h.fsHandle("fs/list", fsList))
	mux.HandleFunc("GET "+base+"fs/stat", h.fsHandle("fs/stat", func(w http.ResponseWriter, c *fsCall) {
		if p, e, ok := c.existing(w, c.q.Get("path")); ok {
			writeJSON(w, 200, c.v.stat(p, e))
		}
	}))
	mux.HandleFunc("POST "+base+"fs/mkdir", h.fsHandle("fs/mkdir", fsMkdir))
	mux.HandleFunc("POST "+base+"fs/move", h.fsHandle("fs/move", func(w http.ResponseWriter, c *fsCall) { fsMoveCopy(w, c, true) }))
	mux.HandleFunc("POST "+base+"fs/copy", h.fsHandle("fs/copy", func(w http.ResponseWriter, c *fsCall) { fsMoveCopy(w, c, false) }))
	mux.HandleFunc("POST "+base+"fs/delete", h.fsHandle("fs/delete", fsDelete))
	mux.HandleFunc("POST "+base+"fs/chmod", h.fsHandle("fs/chmod", fsChmod))
	mux.HandleFunc("GET "+base+"fs/du", h.fsHandle("fs/du", func(w http.ResponseWriter, c *fsCall) {
		p, _, ok := c.existing(w, c.q.Get("path"))
		if !ok {
			return
		}
		var n int64
		for _, q := range c.v.tree(p) {
			if e, _ := c.v.get(q); e.typ == model.FileTypeFile {
				n += int64(len(e.data))
			}
		}
		writeJSON(w, 200, model.DiskUsage{Path: p, Bytes: n})
	}))
	mux.HandleFunc("GET "+base+"fs/archive", h.streamAfter(h.fsHandle("fs/archive", h.fsGetArchive)))
	mux.HandleFunc("PUT "+base+"fs/archive", h.fsHandle("fs/archive", fsPutArchive))
	mux.HandleFunc("GET "+base+"files", h.streamAfter(h.fsHandle("files", fsGetFile)))
	mux.HandleFunc("PUT "+base+"files", h.fsHandle("files", fsPutFile))
}

// streamAfter buffers the answer of next and sends it after the hub lock is
// released, so a client can stream it into another call to this hub.
func (h *Hub) streamAfter(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := &bufferedResponse{header: http.Header{}, status: 200}
		next(rec, r)
		for k, v := range rec.header {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.status)
		_, _ = w.Write(rec.body.Bytes())
	}
}

type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) WriteHeader(status int)      { b.status = status }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }

func fsList(w http.ResponseWriter, c *fsCall) {
	p, e, ok := c.existing(w, c.q.Get("path"))
	if !ok {
		return
	}
	if e.typ != model.FileTypeDir {
		writeError(w, 400, model.ErrBadRequest, p+" is not a folder")
		return
	}
	out := model.FileList{Path: p, Entries: []model.FileEntry{}}
	for _, q := range c.v.children(p) {
		if c.q.Get("hidden") != "1" && strings.HasPrefix(path.Base(q), ".") {
			continue
		}
		ce, _ := c.v.get(q)
		out.Entries = append(out.Entries, c.v.entry(q, ce))
	}
	slices.SortStableFunc(out.Entries, func(a, b model.FileEntry) int {
		ad, bd := a.Type == model.FileTypeDir, b.Type == model.FileTypeDir
		switch {
		case ad && !bd:
			return -1
		case bd && !ad:
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	writeJSON(w, 200, out)
}

func fsMkdir(w http.ResponseWriter, c *fsCall) {
	var in model.MkdirRequest
	if !c.decode(w, &in) {
		return
	}
	p, ok := c.path(w, in.Path)
	if !ok {
		return
	}
	if _, exists := c.v.get(p); exists {
		writeErrorDetail(w, 409, model.ErrorDetail{Code: model.ErrConflict, Message: p + " exists", Detail: model.DetailExists})
		return
	}
	e := &fakeEntry{typ: model.FileTypeDir, mode: 0o755}
	c.v.put(p, e)
	writeJSON(w, 200, c.v.stat(p, e))
}

func fsMoveCopy(w http.ResponseWriter, c *fsCall, move bool) {
	var in model.MoveRequest
	if !c.decode(w, &in) {
		return
	}
	from, _, ok := c.existing(w, in.From)
	if !ok {
		return
	}
	to, ok := c.path(w, in.To)
	if !ok {
		return
	}
	if to == from || strings.HasPrefix(to, strings.TrimSuffix(from, "/")+"/") {
		writeError(w, 400, model.ErrBadRequest, to+" is inside "+from)
		return
	}
	if _, exists := c.v.get(to); exists {
		if !in.Overwrite {
			writeErrorDetail(w, 409, model.ErrorDetail{Code: model.ErrConflict, Message: to + " exists", Detail: model.DetailExists})
			return
		}
		c.v.remove(to)
	}
	if parent, ok := c.v.get(path.Dir(to)); !ok || parent.typ != model.FileTypeDir {
		writeError(w, 404, model.ErrNotFound, "no folder "+path.Dir(to))
		return
	}
	for _, q := range c.v.tree(from) {
		e, _ := c.v.get(q)
		cp := *e
		cp.data = bytes.Clone(e.data)
		c.v.h.fs[c.v.prefix+to+strings.TrimPrefix(q, from)] = &cp
	}
	if move {
		c.v.remove(from)
	}
	e, _ := c.v.get(to)
	writeJSON(w, 200, c.v.stat(to, e))
}

func fsDelete(w http.ResponseWriter, c *fsCall) {
	var in model.DeleteRequest
	if !c.decode(w, &in) {
		return
	}
	for _, raw := range in.Paths {
		p, e, ok := c.existing(w, raw)
		if !ok {
			return
		}
		if p == "/" {
			writeError(w, 400, model.ErrBadRequest, "cannot delete /")
			return
		}
		if e.typ == model.FileTypeDir && !in.Recursive && len(c.v.children(p)) > 0 {
			writeErrorDetail(w, 409, model.ErrorDetail{Code: model.ErrConflict, Message: p + " is not empty", Detail: model.DetailNotEmpty})
			return
		}
		c.v.remove(p)
	}
	w.WriteHeader(204)
}

func fsChmod(w http.ResponseWriter, c *fsCall) {
	var in model.ChmodRequest
	if !c.decode(w, &in) {
		return
	}
	p, e, ok := c.existing(w, in.Path)
	if !ok {
		return
	}
	m, err := strconv.ParseUint(in.Mode, 8, 32)
	if err != nil || m > 0o7777 {
		writeError(w, 400, model.ErrBadRequest, "mode must be octal, for example 644")
		return
	}
	e.mode = uint32(m)
	writeJSON(w, 200, c.v.stat(p, e))
}

func (h *Hub) fsGetArchive(w http.ResponseWriter, c *fsCall) {
	if h.archive != nil {
		w.Header().Set("Content-Disposition", `attachment; filename="test.tar.gz"`)
		_, _ = w.Write(h.archive)
		return
	}
	if f := c.q.Get("format"); f != "" && f != model.ArchiveTarGz {
		writeError(w, 400, model.ErrBadRequest, "the fake hub makes tar.gz only")
		return
	}
	paths := c.q["path"]
	if len(paths) == 0 {
		writeError(w, 400, model.ErrBadRequest, "path is required")
		return
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	parent := ""
	for _, raw := range paths {
		p, _, ok := c.existing(w, raw)
		if !ok {
			return
		}
		if parent != "" && path.Dir(p) != parent {
			writeError(w, 400, model.ErrBadRequest, "paths must share one folder")
			return
		}
		parent = path.Dir(p)
		for _, q := range c.v.tree(p) {
			e, _ := c.v.get(q)
			hdr := &tar.Header{Name: path.Base(p) + strings.TrimPrefix(q, p), Mode: int64(e.mode), ModTime: e.mtime}
			switch e.typ {
			case model.FileTypeDir:
				hdr.Typeflag, hdr.Name = tar.TypeDir, hdr.Name+"/"
			case model.FileTypeLink:
				hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, e.target
			default:
				hdr.Typeflag, hdr.Size = tar.TypeReg, int64(len(e.data))
			}
			_ = tw.WriteHeader(hdr)
			_, _ = tw.Write(e.data)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	name := path.Base(paths[0])
	if len(paths) > 1 {
		name = path.Base(parent)
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+".tar.gz"))
	_, _ = w.Write(buf.Bytes())
}

func fsPutArchive(w http.ResponseWriter, c *fsCall) {
	dir, ok := c.path(w, c.q.Get("path"))
	if !ok {
		return
	}
	var r io.Reader = bytes.NewReader(c.body)
	if bytes.HasPrefix(c.body, []byte{0x1f, 0x8b}) {
		gz, err := gzip.NewReader(r)
		if err != nil {
			writeError(w, 400, model.ErrBadRequest, err.Error())
			return
		}
		r = gz
	}
	if _, ok := c.v.get(dir); !ok {
		c.v.put(dir, &fakeEntry{typ: model.FileTypeDir, mode: 0o755})
	}
	tr := tar.NewReader(bufio.NewReader(r))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeError(w, 400, model.ErrBadRequest, err.Error())
			return
		}
		name := path.Clean(hdr.Name)
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			writeError(w, 400, model.ErrBadRequest, "unsafe archive member "+hdr.Name)
			return
		}
		p := path.Join(dir, name)
		e := &fakeEntry{mode: uint32(hdr.Mode) & 0o7777, mtime: hdr.ModTime.UTC()}
		switch hdr.Typeflag {
		case tar.TypeDir:
			e.typ = model.FileTypeDir
		case tar.TypeSymlink:
			e.typ, e.target = model.FileTypeLink, hdr.Linkname
		case tar.TypeReg:
			e.typ = model.FileTypeFile
			if e.data, err = io.ReadAll(tr); err != nil {
				writeError(w, 400, model.ErrBadRequest, err.Error())
				return
			}
		default:
			continue
		}
		c.v.put(p, e)
	}
	w.WriteHeader(204)
}

func fsGetFile(w http.ResponseWriter, c *fsCall) {
	p, e, ok := c.existing(w, c.q.Get("path"))
	if !ok {
		return
	}
	if e.typ == model.FileTypeLink {
		t := e.target
		if !path.IsAbs(t) {
			t = path.Join(path.Dir(p), t)
		}
		if e, ok = c.v.get(t); !ok {
			writeError(w, 404, model.ErrNotFound, "broken link: "+p)
			return
		}
	}
	if e.typ != model.FileTypeFile {
		writeError(w, 400, model.ErrBadRequest, p+" is not a file")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Accept-Ranges", "bytes")
	h.Set("Last-Modified", e.mtime.Format(http.TimeFormat))
	h.Set("X-Knoll-Mtime", e.mtime.Format(time.RFC3339Nano))
	data := e.data
	rng := c.rangeHeader
	if rng == "" {
		h.Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
		return
	}
	var start, end int64 = 0, int64(len(data)) - 1
	spec, ok := strings.CutPrefix(rng, "bytes=")
	a, b, ok2 := strings.Cut(spec, "-")
	var err error
	if start, err = strconv.ParseInt(a, 10, 64); !ok || !ok2 || err != nil || start >= int64(len(data)) {
		h.Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
		writeError(w, 416, model.ErrBadRequest, "bad range "+rng)
		return
	}
	if b != "" {
		if end, err = strconv.ParseInt(b, 10, 64); err != nil || end < start {
			writeError(w, 416, model.ErrBadRequest, "bad range "+rng)
			return
		}
		end = min(end, int64(len(data))-1)
	}
	h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
	w.WriteHeader(206)
	_, _ = w.Write(data[start : end+1])
}

func fsPutFile(w http.ResponseWriter, c *fsCall) {
	p, ok := c.path(w, c.q.Get("path"))
	if !ok {
		return
	}
	old, exists := c.v.get(p)
	if raw := c.q.Get("if_mtime"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			writeError(w, 400, model.ErrBadRequest, "if_mtime: "+err.Error())
			return
		}
		if !exists || !old.mtime.Equal(t) {
			writeErrorDetail(w, 412, model.ErrorDetail{Code: model.ErrConflict, Message: p + " changed", Detail: model.DetailModified})
			return
		}
	}
	if exists && old.typ == model.FileTypeDir {
		writeError(w, 400, model.ErrBadRequest, p+" is a folder")
		return
	}
	for d := path.Dir(p); d != "/"; d = path.Dir(d) {
		if e, ok := c.v.get(d); ok && e.typ != model.FileTypeDir {
			writeError(w, 400, model.ErrBadRequest, d+" is not a folder")
			return
		}
	}
	e := &fakeEntry{typ: model.FileTypeFile, data: c.body, mode: 0o644}
	if exists {
		e.mode = old.mode
	}
	c.v.put(p, e)
	w.WriteHeader(204)
}
