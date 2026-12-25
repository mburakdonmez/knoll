package hub

import (
	"context"
	"net/http"
	"strconv"

	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
)

func (h *Hub) entranceRoutes() {
	d := &entrance.Dispatcher{Machine: h.forwards, Den: hubDenEntrances{h}, Relay: hubRelayEntrances{h}}
	h.mux.HandleFunc("GET /api/v1/entrances", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f := entrance.FilterFromQuery(q)
		writeJSON(w, http.StatusOK, d.List(r.Context(), f))
	})
	h.mux.HandleFunc("POST /api/v1/entrances", func(w http.ResponseWriter, r *http.Request) {
		var req model.EntranceRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		ctx := withClient(r.Context(), r)
		e, err := d.Create(ctx, req)
		if err != nil {
			h.writeErr(w, err)
			return
		}
		if e.Kind == model.EntranceMachine {
			h.entranceEvent(ctx, "entrance.create", e)
		}
		writeJSON(w, http.StatusCreated, e)
	})
	h.mux.HandleFunc("GET /api/v1/entrances/{ref}", func(w http.ResponseWriter, r *http.Request) {
		h.respond(w, func() (any, error) { return d.Get(r.Context(), r.PathValue("ref")) })
	})
	h.mux.HandleFunc("PATCH /api/v1/entrances/{ref}", func(w http.ResponseWriter, r *http.Request) {
		var p model.EntrancePatch
		if !decodeJSON(w, r, &p) {
			return
		}
		h.respond(w, func() (any, error) {
			e, err := d.Update(withClient(r.Context(), r), r.PathValue("ref"), p)
			if err == nil && p.Running != nil && !*p.Running {
				h.portReleased(e)
			}
			return e, err
		})
	})
	h.mux.HandleFunc("DELETE /api/v1/entrances/{ref}", func(w http.ResponseWriter, r *http.Request) {
		ctx := withClient(r.Context(), r)
		e, err := d.Get(ctx, r.PathValue("ref"))
		if err == nil {
			err = d.Remove(ctx, r.PathValue("ref"))
		}
		if err != nil {
			h.writeErr(w, err)
			return
		}
		h.portReleased(e)
		if e.Kind == model.EntranceMachine {
			h.entranceEvent(ctx, "entrance.remove", e)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// portReleased tells the forwards that a user stopped or removed e, a den or relay entrance: a
// port that a forward added can go now. The end of a machine entrance removes the port itself.
func (h *Hub) portReleased(e model.Entrance) {
	if e.Kind != model.EntranceMachine {
		h.forwards.ReleasePort(e.Den, e.RemotePort, e.Protocol)
	}
}

// entranceEvent reports a machine entrance change to nodes with the entrances feature.
func (h *Hub) entranceEvent(ctx context.Context, action string, e model.Entrance) {
	details := map[string]any{"kind": e.Kind, "protocol": e.Protocol, "bind": e.Bind, "port": e.Port, "mode": e.Mode}
	h.reportIf(ctx, model.FeatureEntrances, e.Node, e.Den, model.ActivityReport{Action: action, Target: strconv.Itoa(e.RemotePort), Details: details})
}
