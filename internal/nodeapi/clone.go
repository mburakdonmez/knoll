package nodeapi

import (
	"context"
	"net/http"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// cloneRoutes mounts the den clone endpoints (docs/ARCHITECTURE.md).
func (a *api) cloneRoutes(mux *http.ServeMux) {
	mux.Handle("/api/v1/dens/{id}/clone/source", methods{http.MethodGet: a.cloneSource})
	mux.Handle("/api/v1/dens/{id}/clone", methods{http.MethodPost: a.clone})
	mux.Handle("/api/v1/clones/check", methods{http.MethodPost: a.checkClone})
	mux.Handle("/api/v1/clones", methods{http.MethodPost: a.prepareClone})
	mux.Handle("/api/v1/clones/{cid}", methods{http.MethodGet: a.cloneState, http.MethodDelete: a.abortClone})
	mux.Handle("/api/v1/clones/{cid}/sections/{name}", methods{http.MethodPut: a.cloneSection})
	mux.Handle("/api/v1/clones/{cid}/finish", methods{http.MethodPost: a.finishClone})
}

// cloneContext carries the relay clone grant of a link-scoped request.
func cloneContext(req *http.Request) context.Context {
	ctx := req.Context()
	if _, linked := runner.LinkFromContext(ctx); !linked {
		return ctx
	}
	return runner.WithCloneGrant(ctx, req.Header.Get(model.CloneGrantHeader))
}

func (a *api) cloneSource(w http.ResponseWriter, req *http.Request) {
	src, err := a.r.CloneSource(req.Context(), req.PathValue("id"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, src)
}

func (a *api) clone(w http.ResponseWriter, req *http.Request) {
	var body model.CloneRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	res, err := a.r.Clone(cloneContext(req), req.PathValue("id"), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (a *api) checkClone(w http.ResponseWriter, req *http.Request) {
	var body model.CloneCheckRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	p, err := a.r.CheckClone(req.Context(), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (a *api) prepareClone(w http.ResponseWriter, req *http.Request) {
	var body model.CloneManifest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	b, err := a.r.PrepareCloneIn(cloneContext(req), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

// cloneSection takes a zstd body of any size (docs/self-hosting.md: no proxy body limit).
func (a *api) cloneSection(w http.ResponseWriter, req *http.Request) {
	s, err := a.r.ReceiveCloneSection(cloneContext(req), req.PathValue("cid"), req.PathValue("name"), req.Body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (a *api) finishClone(w http.ResponseWriter, req *http.Request) {
	var body model.CloneFinish
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	b, err := a.r.FinishCloneIn(cloneContext(req), req.PathValue("cid"), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (a *api) cloneState(w http.ResponseWriter, req *http.Request) {
	st, err := a.r.CloneStateIn(cloneContext(req), req.PathValue("cid"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *api) abortClone(w http.ResponseWriter, req *http.Request) {
	if err := a.r.AbortCloneIn(cloneContext(req), req.PathValue("cid")); err != nil {
		a.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
