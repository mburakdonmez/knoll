package nodeapi

import (
	"mime"
	"net/http"
	"strconv"

	"github.com/mburakdonmez/knoll/internal/model"
)

// archiveRoutes mounts den export and import (docs/cli.md, "Export and import a den").
func (a *api) archiveRoutes(mux *http.ServeMux) {
	mux.Handle("/api/v1/dens/{id}/export", methods{http.MethodGet: a.exportDen})
	mux.Handle("/api/v1/imports", methods{http.MethodPost: a.importDen})
}

// exportDen streams a den archive. The node copies the den before the first byte: a
// running den stops for that copy unless live=true.
func (a *api) exportDen(w http.ResponseWriter, req *http.Request) {
	live := false
	if v := req.URL.Query().Get(model.ArchiveQueryLive); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "live must be true or false, got "+strconv.Quote(v))
			return
		}
		live = b
	}
	e, err := a.r.ExportDen(req.Context(), req.PathValue("id"), live)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	defer e.Close()
	h := w.Header()
	h.Set("Content-Type", "application/zstd")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": e.FileName}))
	w.WriteHeader(http.StatusOK)
	if n, err := e.WriteTo(w); err != nil {
		if req.Context().Err() == nil {
			a.log.Warn("den export cut", "den", req.PathValue("id"), "bytes", n, "err", err)
		}
		panic(http.ErrAbortHandler) // tell the client the archive is incomplete
	}
}

// importDen creates a den from the archive in the body.
func (a *api) importDen(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	b, err := a.r.ImportDen(req.Context(), req.Body, model.ImportDenRequest{
		Name: q.Get(model.ArchiveQueryName), Engine: q.Get(model.ArchiveQueryRuntime),
	})
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}
