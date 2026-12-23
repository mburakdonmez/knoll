package apiclienttest

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/mburakdonmez/knoll/internal/model"
)

// entranceState keeps the den entrances of the fake nodes (Node API).
type entranceState struct {
	list  []*fakeEntrance
	reqs  []model.EntranceRequest
	holds map[string]*fakeHold // entrance id -> open hold
	next  int
	keep  bool // KeepUnheldEntrances
}

// fakeHold is one hold WebSocket. A closed channel ends it.
type fakeHold struct {
	ended chan struct{} // the entrance ended: close with status 1000
	cut   chan struct{} // the connection is gone: no close status
}

type fakeEntrance struct {
	model.Entrance
	node string // id of the listen node
}

// Entrances returns the den entrances that listen on a node.
func (h *Hub) Entrances(node string) []model.Entrance {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []model.Entrance{}
	for _, e := range h.ent.list {
		if e.node == node {
			out = append(out, e.Entrance)
		}
	}
	return out
}

// EntranceRequests returns the POST .../entrances bodies received so far.
func (h *Hub) EntranceRequests() []model.EntranceRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ent.reqs)
}

// HeldEntrances returns the ids of the entrances with an open hold WebSocket.
func (h *Hub) HeldEntrances() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []string{}
	for id := range h.ent.holds {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// KeepUnheldEntrances keeps an ephemeral entrance whose hold ends, like a
// node that did not see the end of the hold yet.
func (h *Hub) KeepUnheldEntrances() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ent.keep = true
}

// CutHolds cuts the connection of each hold, like a relay or a network that
// goes away. The node then removes the entrances.
func (h *Hub) CutHolds() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, hold := range h.ent.holds {
		delete(h.ent.holds, id)
		h.ent.list = slices.DeleteFunc(h.ent.list, func(e *fakeEntrance) bool { return e.ID == id })
		close(hold.cut)
	}
}

// ForgetEntrances drops each entrance and leaves its hold open, like a node
// that restarted behind a proxy that did not see it.
func (h *Hub) ForgetEntrances() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ent.list = nil
}

// findEntrance returns the entrance eid that listens in den b, or nil.
func (h *Hub) findEntrance(b *model.Den, eid string) *fakeEntrance {
	for _, e := range h.ent.list {
		if e.ID == eid && e.ListenDen == b.ID {
			return e
		}
	}
	return nil
}

func (h *Hub) dropEntrance(e *fakeEntrance) {
	h.ent.list = slices.DeleteFunc(h.ent.list, func(x *fakeEntrance) bool { return x == e })
	if hold := h.ent.holds[e.ID]; hold != nil {
		delete(h.ent.holds, e.ID)
		close(hold.ended)
	}
}

// portTaken reports whether an entrance of den listens on port with proto.
func (h *Hub) portTaken(den string, port int, proto string) bool {
	return slices.ContainsFunc(h.ent.list, func(e *fakeEntrance) bool {
		return e.ListenDen == den && e.Port == port && e.Protocol == proto
	})
}

func (h *Hub) entranceRoutes(mux *http.ServeMux) {
	h.ent.holds = map[string]*fakeHold{}
	const base = "/api/v1/nodes/{node}/api/v1/dens/{id}/entrances"
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/entrances", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		node, known := h.nodeID(r.PathValue("node"))
		if !known {
			writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
			return
		}
		out := []model.Entrance{}
		for _, e := range h.ent.list {
			if e.node == node {
				out = append(out, e.Entrance)
			}
		}
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("GET "+base, h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		out := []model.Entrance{}
		for _, e := range h.ent.list {
			if e.ListenDen == b.ID {
				out = append(out, e.Entrance)
			}
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST "+base, h.withDen(h.createEntrance))
	mux.HandleFunc("PATCH "+base+"/{eid}", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		e := h.findEntrance(b, r.PathValue("eid"))
		if e == nil {
			writeError(w, 404, model.ErrNotFound, "no entrance "+r.PathValue("eid"))
			return
		}
		var p model.EntrancePatch
		if !decode(w, r, &p) {
			return
		}
		if p.Access != nil || p.Route != nil {
			writeError(w, 400, model.ErrBadRequest, "a den entrance takes no access or route")
			return
		}
		if p.Port != nil {
			e.Port = *p.Port
		}
		if p.Bind != nil {
			e.Bind = *p.Bind
		}
		if p.Mode != nil {
			e.Mode = *p.Mode
		}
		if p.IdleTimeoutSec != nil {
			e.IdleTimeoutSec = *p.IdleTimeoutSec
		}
		if p.Running != nil {
			e.State = model.ForwardStopped
			if *p.Running {
				e.State = model.ForwardListening
			}
		}
		writeJSON(w, 200, e.Entrance)
	}))
	mux.HandleFunc("DELETE "+base+"/{eid}", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		e := h.findEntrance(b, r.PathValue("eid"))
		if e == nil {
			writeError(w, 404, model.ErrNotFound, "no entrance "+r.PathValue("eid"))
			return
		}
		h.dropEntrance(e)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET "+base+"/{eid}/hold", h.holdEntrance)
}

// createEntrance makes an entrance in the listen den b. A target on
// another node (req.node set) is taken as granted by a relay.
func (h *Hub) createEntrance(w http.ResponseWriter, r *http.Request, b *model.Den) {
	var req model.EntranceRequest
	if !decode(w, r, &req) {
		return
	}
	h.ent.reqs = append(h.ent.reqs, req)
	node, _ := h.nodeID(r.PathValue("node"))
	targetNode := node
	if req.Node != "" {
		targetNode = req.Node
	}
	var target *model.Den
	for _, t := range h.dens[targetNode] {
		if t.ID == req.Den {
			target = t
		}
	}
	if target == nil && req.Node == "" {
		writeError(w, 400, model.ErrBadRequest, "den "+req.Den+" not found on this node")
		return
	}
	e := &fakeEntrance{node: node, Entrance: model.Entrance{
		Kind: model.EntranceDen, Node: req.Node, Den: req.Den, RemotePort: req.RemotePort, Protocol: req.Protocol,
		Bind: req.Bind, Port: req.Port, ListenDen: b.ID, ListenDenName: b.Name, Mode: req.Mode,
		IdleTimeoutSec: req.IdleTimeoutSec, CreatedBy: req.CreatedBy, CreatedAt: time.Now().UTC(),
	}}
	if target != nil {
		e.DenName = target.Name
	}
	def := func(v *string, d string) {
		if *v == "" {
			*v = d
		}
	}
	def(&e.Protocol, model.PortProtocolTCP)
	def(&e.Bind, model.DefaultForwardBind)
	def(&e.Mode, model.ForwardEphemeral)
	def(&e.CreatedBy, r.Header.Get(model.HeaderClient))
	def(&e.CreatedBy, "api")
	if e.Port == 0 {
		e.Port = req.RemotePort
		for h.portTaken(b.ID, e.Port, e.Protocol) {
			e.Port++
		}
	} else if h.portTaken(b.ID, e.Port, e.Protocol) {
		free := e.Port + 1
		for h.portTaken(b.ID, free, e.Protocol) {
			free++
		}
		writeErrorDetail(w, 409, model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailPortInUse, SuggestedPort: free,
			Message: fmt.Sprintf("port %d is in use in den %s", e.Port, b.Name)})
		return
	}
	if b.State != model.StateRunning && e.Mode == model.ForwardEphemeral {
		writeError(w, 409, model.ErrConflict, "den "+b.Name+" is "+string(b.State)+": start it first")
		return
	}
	h.ent.next++
	e.ID = fmt.Sprintf("be_%012x", h.ent.next)
	e.State = model.ForwardListening
	if b.State != model.StateRunning {
		e.State, e.Message = model.ForwardWaiting, "den "+b.Name+" is "+string(b.State)
	}
	h.ent.list = append(h.ent.list, e)
	writeJSON(w, 201, e.Entrance)
}

// holdEntrance keeps the hold WebSocket of an entrance open; its close
// removes an ephemeral entrance. Like the node, it registers the hold before
// it accepts the WebSocket.
func (h *Hub) holdEntrance(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	b, _ := h.lookup(r.PathValue("node"), r.PathValue("id"))
	var e *fakeEntrance
	if b != nil {
		e = h.findEntrance(b, r.PathValue("eid"))
	}
	if e == nil {
		h.mu.Unlock()
		writeError(w, 404, model.ErrNotFound, "no entrance "+r.PathValue("eid"))
		return
	}
	hold := &fakeHold{ended: make(chan struct{}), cut: make(chan struct{})}
	h.ent.holds[e.ID] = hold
	h.mu.Unlock()
	defer h.releaseHold(e, hold)
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx := c.CloseRead(r.Context())
	select {
	case <-ctx.Done():
	case <-hold.cut:
	case <-hold.ended:
		_ = c.Close(websocket.StatusNormalClosure, "the entrance ended")
	}
}

func (h *Hub) releaseHold(e *fakeEntrance, hold *fakeHold) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ent.holds[e.ID] != hold {
		return
	}
	delete(h.ent.holds, e.ID)
	if !h.ent.keep && e.Mode == model.ForwardEphemeral && slices.Contains(h.ent.list, e) {
		h.dropEntrance(e)
	}
}
