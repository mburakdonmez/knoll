package hub

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/recording"
)

func (h *Hub) recordingRoutes() {
	h.mux.HandleFunc("GET /api/v1/local/recordings", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, h.local.List())
	})
	h.mux.HandleFunc("POST /api/v1/local/recordings", func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalRecordingRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		rc, err := h.local.Start(r.Context(), req)
		if err != nil {
			h.writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, rc)
		h.reportActivity(withClient(r.Context(), r), req.Node, req.Den, model.ActivityReport{Action: "recording.local.start",
			Target: rc.Path, Details: map[string]any{"node": req.Node, "recording": rc.ID, "path": rc.Path}})
	})
	h.mux.HandleFunc("POST /api/v1/local/recordings/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		rc, err := h.local.Stop(r.Context(), r.PathValue("id"))
		if err != nil {
			h.writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rc)
		h.reportActivity(withClient(r.Context(), r), rc.NodeRef, rc.DenID, model.ActivityReport{Action: "recording.local.stop",
			Target: rc.Path, Details: map[string]any{"node": rc.NodeRef, "recording": rc.ID, "path": rc.Path, "bytes": rc.Bytes, "duration_sec": rc.DurationSec}})
	})
	h.mux.HandleFunc("DELETE /api/v1/local/recordings/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := h.local.Delete(r.PathValue("id")); err != nil {
			h.writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	h.mux.HandleFunc("POST /api/v1/local/recordings/{id}/reveal", func(w http.ResponseWriter, r *http.Request) {
		if err := h.local.Reveal(r.PathValue("id")); err != nil {
			h.writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	h.mux.HandleFunc("GET /api/v1/local/folders", func(w http.ResponseWriter, r *http.Request) {
		h.respond(w, func() (any, error) { return recording.LocalFolders(r.URL.Query().Get("path")) })
	})
	h.mux.HandleFunc("POST /api/v1/local/screenshot", func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalScreenshotRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		saved, err := h.local.Screenshot(r.Context(), req)
		if err != nil {
			h.writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
		h.reportActivity(withClient(r.Context(), r), req.Node, req.Den, model.ActivityReport{Action: "screenshot.local",
			Target: saved.Path, Details: map[string]any{"node": req.Node, "path": saved.Path, "bytes": saved.Bytes}})
	})
	h.mux.HandleFunc("POST /api/v1/local/downloads", func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalDownloadRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		h.respond(w, func() (any, error) { return h.local.Download(r.Context(), req) })
	})
	h.mux.HandleFunc("POST /api/v1/local/file-downloads", func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalFileDownloadRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		saved, err := h.local.DownloadFiles(r.Context(), req)
		if err != nil {
			h.writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
		h.reportActivity(withClient(r.Context(), r), req.Node, req.Den, model.ActivityReport{Action: "file.download.local",
			Target: strings.Join(req.Paths, ", "), Details: map[string]any{"node": req.Node, "paths": req.Paths, "format": req.Format,
				"as_root": req.AsRoot, "path": saved.Path, "bytes": saved.Bytes}})
	})
	h.mux.HandleFunc("POST /api/v1/local/activity-exports", func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalActivityExportRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		h.respond(w, func() (any, error) { return h.local.ExportActivity(withClient(r.Context(), r), req) })
	})
	h.mux.HandleFunc("POST /api/v1/local/den-exports", func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalDenExportRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		h.respond(w, func() (any, error) { return h.local.ExportDen(withClient(r.Context(), r), req) })
	})
}

// Close stops the local recordings (their files stay complete) and the
// local forwards (persistent ones start again with the next hub).
func (h *Hub) Close() {
	h.local.Close()
	h.forwards.Close()
	h.reports.Wait()
}

// nodeDo calls the Node API of a hub node ref through this hub
// (the local Node API or the relay of the ref), in the process.
func (h *Hub) nodeDo(ctx context.Context, method, node, path string) (*http.Response, error) {
	return h.nodeSend(ctx, method, node, path, nil, 0)
}

// nodeSend is nodeDo with a request body of size bytes.
func (h *Hub) nodeSend(ctx context.Context, method, node, path string, body io.Reader, size int64) (*http.Response, error) {
	if u, err := url.PathUnescape(node); err == nil {
		node = u
	}
	return h.selfSend(ctx, method, "/api/v1/nodes/"+url.PathEscape(node)+path, body, size)
}

// selfSend sends one request to this hub (target: an escaped path with its query), in the process.
func (h *Hub) selfSend(ctx context.Context, method, target string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	setClientHeaders(ctx, req.Header)
	req.RequestURI = target
	pr, pw := io.Pipe()
	rw := &pipeResponse{header: http.Header{}, pw: pw, ready: make(chan struct{})}
	go func() {
		defer func() {
			// No server recovers a panic here. http.ErrAbortHandler (a cut file or den archive) tells the
			// client that the body is incomplete; another panic is a bug, logged as net/http does. In both
			// cases the reader gets an error, and the process lives.
			if v := recover(); v != nil {
				code := http.StatusBadGateway
				if v != http.ErrAbortHandler {
					h.log.Error("panic in a local request", "target", target, "panic", v, "stack", string(debug.Stack()))
					code = http.StatusInternalServerError
				}
				rw.WriteHeader(code)
				pw.CloseWithError(io.ErrUnexpectedEOF)
			}
		}()
		h.ServeHTTP(rw, req)
		rw.WriteHeader(http.StatusOK)
		pw.Close()
	}()
	select {
	case <-rw.ready:
	case <-ctx.Done():
		pr.CloseWithError(ctx.Err())
		return nil, ctx.Err()
	}
	resp := rw.status
	resp.Body = pr
	return resp, nil
}

// pipeResponse is a ResponseWriter whose body is read from a pipe.
type pipeResponse struct {
	header http.Header
	pw     *io.PipeWriter
	once   sync.Once
	ready  chan struct{}
	status *http.Response
}

func (p *pipeResponse) Header() http.Header { return p.header }

func (p *pipeResponse) WriteHeader(code int) {
	p.once.Do(func() {
		p.status = &http.Response{StatusCode: code, Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), Header: p.header.Clone()}
		close(p.ready)
	})
}

func (p *pipeResponse) Write(b []byte) (int, error) {
	p.WriteHeader(http.StatusOK)
	return p.pw.Write(b)
}

func (p *pipeResponse) Flush() {}
