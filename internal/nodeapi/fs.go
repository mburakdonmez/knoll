package nodeapi

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// archiveErrorsName is the archive member that lists the files tar could not read.
const archiveErrorsName = "knoll-archive-errors.txt"

func (a *api) fsRoutes(mux *http.ServeMux) {
	const fs = "/api/v1/dens/{id}/fs/"
	mux.Handle(fs+"list", methods{http.MethodGet: a.fsList})
	mux.Handle(fs+"stat", methods{http.MethodGet: a.fsStat})
	mux.Handle(fs+"du", methods{http.MethodGet: a.fsDu})
	mux.Handle(fs+"archive", methods{http.MethodGet: a.fsArchive, http.MethodPut: a.fsUnpack})
	mux.Handle(fs+"mkdir", methods{http.MethodPost: a.fsMkdir})
	mux.Handle(fs+"move", methods{http.MethodPost: a.fsMove("move")})
	mux.Handle(fs+"copy", methods{http.MethodPost: a.fsMove("copy")})
	mux.Handle(fs+"delete", methods{http.MethodPost: a.fsDelete})
	mux.Handle(fs+"chmod", methods{http.MethodPost: a.fsChmod})
}

// asRoot reads ?as=root. Any other value of "as" is a bad request.
func asRoot(req *http.Request) (bool, error) {
	q := req.URL.Query()
	if !q.Has("as") {
		return false, nil
	}
	if q.Get("as") != model.AsRoot {
		return false, &runner.Error{Code: model.ErrBadRequest, Message: `as must be "root"`}
	}
	return true, nil
}

// fsHandler runs h with the id and the as-root flag, and answers its error.
func (a *api) fsHandler(h func(ctx context.Context, id string, root bool) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		root, err := asRoot(req)
		if err == nil {
			var out any
			if out, err = h(req.Context(), req.PathValue("id"), root); err == nil {
				if out == nil {
					w.WriteHeader(http.StatusNoContent)
				} else {
					writeJSON(w, http.StatusOK, out)
				}
				return
			}
		}
		a.fail(w, req, err)
	}
}

func (a *api) fsList(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	hidden := q.Get("hidden") == "1" || q.Get("hidden") == "true"
	a.fsHandler(func(ctx context.Context, id string, root bool) (any, error) {
		return a.r.ListFiles(ctx, id, q.Get("path"), hidden, root)
	})(w, req)
}

func (a *api) fsStat(w http.ResponseWriter, req *http.Request) {
	a.fsHandler(func(ctx context.Context, id string, root bool) (any, error) {
		return a.r.StatFile(ctx, id, req.URL.Query().Get("path"), false, root)
	})(w, req)
}

func (a *api) fsDu(w http.ResponseWriter, req *http.Request) {
	a.fsHandler(func(ctx context.Context, id string, root bool) (any, error) {
		return a.r.DiskUsage(ctx, id, req.URL.Query().Get("path"), root)
	})(w, req)
}

func (a *api) fsMkdir(w http.ResponseWriter, req *http.Request) {
	var body model.MkdirRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	a.fsHandler(func(ctx context.Context, id string, root bool) (any, error) {
		st, err := a.r.Mkdir(ctx, id, body.Path, root)
		a.done(fsEvent(req, id, "file.mkdir", body.Path, "Made the folder "+body.Path, nil, root), err)
		return st, err
	})(w, req)
}

func (a *api) fsMove(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var body model.MoveRequest
		if err := decode(w, req, &body); err != nil {
			a.fail(w, req, err)
			return
		}
		a.fsHandler(func(ctx context.Context, id string, root bool) (any, error) {
			st, err := a.r.MovePath(ctx, id, op, body, root)
			verb := "Moved "
			if op == "copy" {
				verb = "Copied "
			}
			a.done(fsEvent(req, id, "file."+op, body.From, verb+body.From+" to "+body.To,
				map[string]any{"from": body.From, "to": body.To, "overwrite": body.Overwrite}, root), err)
			return st, err
		})(w, req)
	}
}

func (a *api) fsDelete(w http.ResponseWriter, req *http.Request) {
	var body model.DeleteRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	a.fsHandler(func(ctx context.Context, id string, root bool) (any, error) {
		err := a.r.DeletePaths(ctx, id, body, root)
		target := strings.Join(body.Paths, ", ")
		a.done(fsEvent(req, id, "file.delete", target, "Deleted "+clip(target, 160),
			map[string]any{"paths": body.Paths, "recursive": body.Recursive}, root), err)
		return nil, err
	})(w, req)
}

func (a *api) fsChmod(w http.ResponseWriter, req *http.Request) {
	var body model.ChmodRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	a.fsHandler(func(ctx context.Context, id string, root bool) (any, error) {
		st, err := a.r.Chmod(ctx, id, body, root)
		a.done(fsEvent(req, id, "file.chmod", body.Path, "Changed the mode of "+body.Path+" to "+body.Mode,
			map[string]any{"mode": body.Mode}, root), err)
		return st, err
	})(w, req)
}

// fsEvent is an entry of a file action.
func fsEvent(req *http.Request, id, action, target, text string, details map[string]any, root bool) model.ActivityEvent {
	e := event(req, id, model.ActivityGroupFiles, action)
	e.Target, e.Text, e.Details = target, text, details
	if root {
		if e.Details == nil {
			e.Details = map[string]any{}
		}
		e.Details["as_root"] = true
	}
	return e
}

// countReader counts the bytes read through it.
type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// parseRange reads a single "bytes=" range of a file of size bytes. ok is
// false when the header asks for no single range (serve the whole file).
func parseRange(h string, size int64) (off, n int64, ok bool, err error) {
	spec, found := strings.CutPrefix(h, "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, false, nil
	}
	first, last, found := strings.Cut(strings.TrimSpace(spec), "-")
	if !found {
		return 0, 0, false, nil
	}
	unsatisfiable := errors.New("range not satisfiable")
	if first == "" {
		k, err := strconv.ParseInt(last, 10, 64)
		if err != nil || k < 0 {
			return 0, 0, false, nil
		}
		if k == 0 || size == 0 {
			return 0, 0, false, unsatisfiable
		}
		k = min(k, size)
		return size - k, k, true, nil
	}
	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false, nil
	}
	if start >= size {
		return 0, 0, false, unsatisfiable
	}
	end := size - 1
	if last != "" {
		e, err := strconv.ParseInt(last, 10, 64)
		if err != nil || e < start {
			return 0, 0, false, nil
		}
		end = min(e, size-1)
	}
	return start, end - start + 1, true, nil
}

func attachment(name string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": name})
}

func (a *api) readFile(w http.ResponseWriter, req *http.Request) {
	root, err := asRoot(req)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	ctx := req.Context()
	f, err := a.r.Open(ctx, req.PathValue("id"), req.URL.Query().Get("path"), root)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Accept-Ranges", "bytes")
	h.Set("Last-Modified", f.MTime.UTC().Format(http.TimeFormat))
	h.Set("X-Knoll-Mtime", f.MTime.Format(time.RFC3339Nano))
	h.Set("Content-Disposition", attachment(f.Name))
	off, n, status := int64(0), f.Size, http.StatusOK
	if rg := req.Header.Get("Range"); rg != "" {
		o, k, ok, err := parseRange(rg, f.Size)
		if err != nil {
			h.Set("Content-Range", fmt.Sprintf("bytes */%d", f.Size))
			writeError(w, http.StatusRequestedRangeNotSatisfiable, model.ErrBadRequest, fmt.Sprintf("range %q is outside the file (%d bytes)", rg, f.Size))
			return
		}
		if ok {
			off, n, status = o, k, http.StatusPartialContent
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", o, o+k-1, f.Size))
		}
	}
	h.Set("Content-Length", strconv.FormatInt(n, 10))
	w.WriteHeader(status)
	if req.Method == http.MethodHead || n == 0 {
		return
	}
	rc := f.Read(ctx, off, n)
	defer rc.Close()
	got, err := io.Copy(w, rc)
	if err == nil && got != n {
		err = io.ErrUnexpectedEOF
	}
	if off == 0 {
		a.done(fsEvent(req, req.PathValue("id"), "file.download", f.Path, "Downloaded "+f.Path,
			map[string]any{"bytes": got, "size": f.Size}, root), err)
	}
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("file download cut", "path", f.Path, "bytes", got, "want", n, "err", err)
		}
		panic(http.ErrAbortHandler) // tell the client the body is incomplete
	}
}

func (a *api) writeFile(w http.ResponseWriter, req *http.Request) {
	root, err := asRoot(req)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	if req.ContentLength > maxFileBody {
		writeError(w, http.StatusRequestEntityTooLarge, model.ErrBadRequest, fmt.Sprintf("file is larger than %d bytes", maxFileBody))
		return
	}
	var ifMTime *time.Time
	if s := req.URL.Query().Get("if_mtime"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "if_mtime must be an RFC 3339 time: "+err.Error())
			return
		}
		ifMTime = &t
	}
	body := &countReader{r: http.MaxBytesReader(w, req.Body, maxFileBody)}
	id, p := req.PathValue("id"), req.URL.Query().Get("path")
	err = a.r.WriteFile(req.Context(), id, p, body, ifMTime, root)
	action, text := "file.upload", "Uploaded "+p
	if ifMTime != nil {
		action, text = "file.edit", "Saved "+p
	}
	a.done(fsEvent(req, id, action, p, text, map[string]any{"bytes": body.n}, root), err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fsArchive streams a tar.gz or zip of one or more paths of one folder.
func (a *api) fsArchive(w http.ResponseWriter, req *http.Request) {
	root, err := asRoot(req)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	q := req.URL.Query()
	format := q.Get("format")
	if format == "" {
		format = model.ArchiveTarGz
	}
	if format != model.ArchiveTarGz && format != model.ArchiveZip {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, `format must be "tar.gz" or "zip"`)
		return
	}
	paths := q["path"]
	_, _, name, err := runner.ArchiveSource(paths)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	pr, pw := io.Pipe()
	warn := make(chan string, 1)
	go func() {
		msg, err := a.r.Archive(ctx, req.PathValue("id"), paths, root, pw)
		warn <- msg
		pw.CloseWithError(err)
	}()
	defer pr.Close()
	tr := tar.NewReader(pr)
	first, err := tr.Next()
	if err != nil && err != io.EOF {
		a.fail(w, req, err)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if format == model.ArchiveZip {
		h.Set("Content-Type", "application/zip")
	} else {
		h.Set("Content-Type", "application/gzip")
	}
	h.Set("Content-Disposition", attachment(name+"."+format))
	w.WriteHeader(http.StatusOK)
	if req.Method == http.MethodHead {
		return
	}
	var conv archiveWriter
	if format == model.ArchiveZip {
		conv = newZipConv(w)
	} else {
		conv = newTarGzConv(w)
	}
	err = convertArchive(conv, tr, first, pr, warn)
	a.done(fsEvent(req, req.PathValue("id"), "file.archive.download", strings.Join(paths, ", "),
		"Downloaded an archive of "+clip(strings.Join(paths, ", "), 160), map[string]any{"paths": paths, "format": format}, root), err)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("archive download cut", "paths", paths, "err", err)
		}
		panic(http.ErrAbortHandler)
	}
}

// archiveWriter writes one archive format.
type archiveWriter interface {
	add(h *tar.Header, r io.Reader) error
	close() error
}

// convertArchive copies the tar members (first already read) into w, with
// "./" cut from the names, then adds the read errors of tar when there are any.
// src is the stream under tr: tar pads its end, and the writer waits until that is read.
func convertArchive(w archiveWriter, tr *tar.Reader, first *tar.Header, src io.Reader, warn <-chan string) error {
	for h := first; h != nil; {
		name := strings.TrimPrefix(h.Name, "./")
		if name != "" && name != "." {
			h.Name = name
			if h.Typeflag == tar.TypeLink {
				h.Linkname = strings.TrimPrefix(h.Linkname, "./")
			}
			if err := w.add(h, tr); err != nil {
				return err
			}
		}
		next, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		h = next
	}
	if _, err := io.Copy(io.Discard, src); err != nil {
		return err
	}
	if msg := <-warn; msg != "" {
		body := "Knoll could not read some files:\n" + msg + "\n"
		h := &tar.Header{Typeflag: tar.TypeReg, Name: archiveErrorsName, Mode: 0o644, Size: int64(len(body)), ModTime: time.Now()}
		if err := w.add(h, strings.NewReader(body)); err != nil {
			return err
		}
	}
	return w.close()
}

type tarGzConv struct {
	gz *gzip.Writer
	tw *tar.Writer
}

func newTarGzConv(w io.Writer) *tarGzConv {
	gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	return &tarGzConv{gz: gz, tw: tar.NewWriter(gz)}
}

func (c *tarGzConv) add(h *tar.Header, r io.Reader) error {
	h.Format = tar.FormatUnknown
	h.PAXRecords = nil
	if err := c.tw.WriteHeader(h); err != nil {
		return err
	}
	if h.Typeflag == tar.TypeReg {
		_, err := io.Copy(c.tw, r)
		return err
	}
	return nil
}

func (c *tarGzConv) close() error {
	if err := c.tw.Close(); err != nil {
		return err
	}
	return c.gz.Close()
}

type zipConv struct {
	zw *zip.Writer
}

func newZipConv(w io.Writer) *zipConv {
	zw := zip.NewWriter(w)
	zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestSpeed)
	})
	return &zipConv{zw: zw}
}

func (c *zipConv) add(h *tar.Header, r io.Reader) error {
	fi := h.FileInfo()
	zh := &zip.FileHeader{Name: h.Name, Modified: h.ModTime, Method: zip.Deflate}
	zh.SetMode(fi.Mode())
	switch h.Typeflag {
	case tar.TypeDir:
		zh.Name = strings.TrimSuffix(zh.Name, "/") + "/"
		zh.Method = zip.Store
		_, err := c.zw.CreateHeader(zh)
		return err
	case tar.TypeSymlink:
		zh.Method = zip.Store
		w, err := c.zw.CreateHeader(zh)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, h.Linkname)
		return err
	case tar.TypeReg:
		w, err := c.zw.CreateHeader(zh)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, r)
		return err
	}
	return nil
}

func (c *zipConv) close() error { return c.zw.Close() }

// fsUnpack unpacks a tar or tar.gz body into a folder.
func (a *api) fsUnpack(w http.ResponseWriter, req *http.Request) {
	root, err := asRoot(req)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	if req.ContentLength > maxFileBody {
		writeError(w, http.StatusRequestEntityTooLarge, model.ErrBadRequest, fmt.Sprintf("archive is larger than %d bytes", maxFileBody))
		return
	}
	cr := &countReader{r: http.MaxBytesReader(w, req.Body, maxFileBody)}
	br := bufio.NewReader(cr)
	var src io.Reader = br
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "body is not a valid gzip stream: "+err.Error())
			return
		}
		defer gz.Close()
		src = gz
	}
	id, dir := req.PathValue("id"), req.URL.Query().Get("path")
	err = a.r.Unpack(req.Context(), id, dir, tar.NewReader(src), root)
	a.done(fsEvent(req, id, "file.archive.upload", dir, "Uploaded an archive into "+dir, map[string]any{"bytes": cr.n}, root), err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
