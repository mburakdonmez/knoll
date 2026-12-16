package nodeapi

import (
	"context"
	"net/http"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// entranceRunner is what the entrance endpoints need from the runner.
type entranceRunner interface {
	Entrances(ctx context.Context) ([]model.Entrance, error)
	DenEntrances(ctx context.Context, id string) ([]model.Entrance, error)
	CreateEntrance(ctx context.Context, listenID string, req model.EntranceRequest, grant string) (model.Entrance, error)
	UpdateEntrance(ctx context.Context, listenID, eid string, p model.EntrancePatch) (model.Entrance, error)
	DeleteEntrance(ctx context.Context, listenID, eid string) error
	HoldEntrance(ctx context.Context, listenID, eid string) (ended <-chan struct{}, release func(), err error)
}

// entrances serves the den entrances of the node: a port in a listen
// den that goes to a port of a target den.
type entrances struct {
	r    entranceRunner
	fail func(w http.ResponseWriter, req *http.Request, err error)
}

func (e *entrances) mount(mux *http.ServeMux) {
	mux.Handle("/api/v1/entrances", methods{http.MethodGet: e.listAll})
	mux.Handle("/api/v1/dens/{id}/entrances", methods{http.MethodGet: e.list, http.MethodPost: e.create})
	mux.Handle("/api/v1/dens/{id}/entrances/{eid}", methods{http.MethodPatch: e.update, http.MethodDelete: e.delete})
	mux.Handle("/api/v1/dens/{id}/entrances/{eid}/hold", methods{http.MethodGet: e.hold})
}

func (e *entrances) listAll(w http.ResponseWriter, req *http.Request) {
	out, err := e.r.Entrances(req.Context())
	if err != nil {
		e.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (e *entrances) list(w http.ResponseWriter, req *http.Request) {
	out, err := e.r.DenEntrances(req.Context(), req.PathValue("id"))
	if err != nil {
		e.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// create takes the relay grant only on a request through a link: the relay
// sets model.EntranceGrantHeader and drops client copies. A local request
// never has a grant, and the node makes the id.
func (e *entrances) create(w http.ResponseWriter, req *http.Request) {
	grant := ""
	if _, linked := runner.LinkFromContext(req.Context()); linked {
		if grant = req.Header.Get(model.EntranceGrantHeader); grant == "" {
			e.fail(w, req, runner.EntranceGrantMissing())
			return
		}
	}
	var body model.EntranceRequest
	if err := decode(w, req, &body); err != nil {
		e.fail(w, req, err)
		return
	}
	out, err := e.r.CreateEntrance(req.Context(), req.PathValue("id"), body, grant)
	if err != nil {
		e.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (e *entrances) update(w http.ResponseWriter, req *http.Request) {
	var body model.EntrancePatch
	if err := decode(w, req, &body); err != nil {
		e.fail(w, req, err)
		return
	}
	out, err := e.r.UpdateEntrance(req.Context(), req.PathValue("id"), req.PathValue("eid"), body)
	if err != nil {
		e.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (e *entrances) delete(w http.ResponseWriter, req *http.Request) {
	if err := e.r.DeleteEntrance(req.Context(), req.PathValue("id"), req.PathValue("eid")); err != nil {
		e.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// hold keeps an entrance made with hold while the WebSocket is open. The
// node sends nothing. The close of the client ends the entrance; the end
// of the entrance closes the WebSocket.
func (e *entrances) hold(w http.ResponseWriter, req *http.Request) {
	// The hold starts before the upgrade so errors are plain HTTP errors.
	ended, release, err := e.r.HoldEntrance(req.Context(), req.PathValue("id"), req.PathValue("eid"))
	if err != nil {
		e.fail(w, req, err)
		return
	}
	defer release()
	c, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx := c.CloseRead(req.Context())
	select {
	case <-ctx.Done():
	case <-ended:
		c.Close(websocket.StatusNormalClosure, "the entrance ended")
	}
}
