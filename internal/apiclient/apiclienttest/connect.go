package apiclienttest

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
)

// connectEntrance is a connect entrance of a team. Its connect WebSocket echoes.
type connectEntrance struct {
	team string
	e    model.Entrance
}

// AddConnectEntrance adds a connect entrance to team (an id or slug).
func (h *Hub) AddConnectEntrance(team string, e model.Entrance) {
	e.Kind = model.EntranceConnect
	h.AddTeamEntrance(team, e)
}

// AddTeamEntrance adds a relay entrance of e.Kind (route, relay_port, connect) to team (an id or slug).
func (h *Hub) AddTeamEntrance(team string, e model.Entrance) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.teamByRef(team)
	e.TeamID, e.Ref = t.ID, "r:"+e.ID
	h.connects = append(h.connects, connectEntrance{team: t.ID, e: e})
}

// TeamEntrancePatches returns the PATCH /api/v1/entrances/{ref} bodies received so far.
func (h *Hub) TeamEntrancePatches() []model.EntrancePatch {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.teamPatches)
}

// TeamEntranceRequests returns the POST /api/v1/entrances bodies of team entrances received so far.
func (h *Hub) TeamEntranceRequests() []model.EntranceRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.teamReqs)
}

// SetRelayFeatures sets the api_features of GET /api/v1/relay/info (nil: none reported).
func (h *Hub) SetRelayFeatures(features []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.relayFeatures = features
}

// SetRelayEntrances sets RelayInfo.entrances of GET /api/v1/relay/info: the modes and whether the relay has a routes host.
func (h *Hub) SetRelayEntrances(e *model.RelayEntrances) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.relayEntrances = e
}

// RefuseQuickRoutes makes a quick route (POST /api/v1/entrances with quick) answer 403, as for a member without expose.link.
func (h *Hub) RefuseQuickRoutes() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.quickStatus = http.StatusForbidden
}

// RejectQuickRoutes makes a quick route answer 400, as a relay before quick routes does: it reads a route without a name.
func (h *Hub) RejectQuickRoutes() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.quickStatus = http.StatusBadRequest
}

// teamConnectsLocked returns the connect entrances of the team of c, or nil and false without a team.
func (h *Hub) teamConnectsLocked(c *caller) ([]connectEntrance, bool) {
	if c == nil || c.teamHeader == "" {
		return nil, false
	}
	t := h.teamByRef(c.teamHeader)
	if t == nil {
		return nil, false
	}
	if _, member := t.members[c.user.ID]; !member {
		return nil, false
	}
	var out []connectEntrance
	for _, ce := range h.connects {
		if ce.team == t.ID {
			out = append(out, ce)
		}
	}
	return out, true
}

func (h *Hub) connectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/teams/{team}/entrances", func(w http.ResponseWriter, r *http.Request) {
		c := callerOf(r)
		h.mu.Lock()
		defer h.mu.Unlock()
		t := h.teamByRef(r.PathValue("team"))
		if c == nil || t == nil {
			writeError(w, 404, model.ErrNotFound, "no such team")
			return
		}
		out := model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}}
		for _, ce := range h.connects {
			if ce.team == t.ID {
				out.Entrances = append(out.Entrances, ce.e)
			}
		}
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("GET /api/v1/entrances", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		ces, ok := h.teamConnectsLocked(callerOf(r))
		if !ok {
			writeError(w, 404, model.ErrNotFound, "no such team")
			return
		}
		out := model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}}
		kind := r.URL.Query().Get("kind")
		for _, ce := range ces {
			if kind == "" || ce.e.Kind == kind {
				out.Entrances = append(out.Entrances, ce.e)
			}
		}
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("DELETE /api/v1/entrances/{ref}", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		ces, ok := h.teamConnectsLocked(callerOf(r))
		if !ok {
			writeError(w, 404, model.ErrNotFound, "no such team")
			return
		}
		for _, ce := range ces {
			if ce.e.Ref == r.PathValue("ref") {
				h.connects = slices.DeleteFunc(h.connects, func(x connectEntrance) bool { return x.e.Ref == ce.e.Ref })
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "no such entrance")
	})
	mux.HandleFunc("PATCH /api/v1/entrances/{ref}", func(w http.ResponseWriter, r *http.Request) {
		var p model.EntrancePatch
		if !decode(w, r, &p) {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.teamConnectsLocked(callerOf(r)); !ok {
			writeError(w, 404, model.ErrNotFound, "no such team")
			return
		}
		i := slices.IndexFunc(h.connects, func(ce connectEntrance) bool { return ce.e.Ref == r.PathValue("ref") })
		if i < 0 {
			writeError(w, 404, model.ErrNotFound, "no such entrance")
			return
		}
		h.teamPatches = append(h.teamPatches, p)
		e := &h.connects[i].e
		if p.Running != nil {
			e.State = model.ForwardStopped
			if *p.Running {
				e.State = model.ForwardListening
			}
		}
		if p.IdleTimeoutSec != nil {
			e.IdleTimeoutSec = *p.IdleTimeoutSec
		}
		if p.Route != nil {
			e.Route = p.Route
		}
		out := *e
		if p.Access != nil {
			acc := *p.Access
			acc.NewLink = false
			e.Access = &acc
			out.Access = &acc
			if p.Access.NewLink {
				link := acc
				link.Link = "https://relay.example/l/new-secret"
				out.Access = &link
			}
		}
		writeJSON(w, 200, out)
	})
	// create makes a team entrance; team is the X-Knoll-Team header or the {team} of the path.
	create := func(w http.ResponseWriter, r *http.Request, team string) {
		var req model.EntranceRequest
		if !decode(w, r, &req) {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		c := callerOf(r)
		if c != nil {
			cc := *c
			cc.teamHeader, c = team, &cc
		}
		if _, ok := h.teamConnectsLocked(c); !ok {
			writeError(w, 404, model.ErrNotFound, "no such team")
			return
		}
		h.teamReqs = append(h.teamReqs, req)
		t := h.teamByRef(team)
		if req.Quick {
			switch h.quickStatus {
			case http.StatusForbidden:
				writeError(w, 403, model.ErrForbidden, "You need the permission expose.link")
				return
			case http.StatusBadRequest:
				writeError(w, 400, model.ErrBadRequest, "name: 1 to 40 characters of a-z, 0-9 and -")
				return
			}
			// One quick route for each port: a new call gives it a new link, as the relay does.
			for i := range h.connects {
				ce := &h.connects[i]
				if ce.team == t.ID && ce.e.Kind == model.EntranceRoute && ce.e.Den == req.Den && ce.e.RemotePort == req.RemotePort &&
					ce.e.Access != nil && ce.e.Access.IdleExpirySec > 0 {
					if req.Route != nil {
						ce.e.Route = req.Route
					}
					out := ce.e
					acc := *ce.e.Access
					acc.Link = fmt.Sprintf("%s?knoll_link=secret-%d", out.URL, len(h.teamReqs))
					out.Access = &acc
					writeJSON(w, 200, out)
					return
				}
			}
			exp := time.Now().Add(24 * time.Hour).UTC()
			req.Name, req.Mode = fmt.Sprintf("app-%d", req.RemotePort), model.ForwardPersistent
			req.Access = &model.EntranceAccess{Who: model.AccessLink, IdleExpirySec: 86400, ExpiresAt: &exp}
		}
		taken := func(p int) bool {
			return slices.ContainsFunc(h.connects, func(ce connectEntrance) bool { return ce.e.Kind == model.EntranceRelayPort && ce.e.Port == p })
		}
		if req.Kind == model.EntranceRelayPort && req.Port != 0 && taken(req.Port) {
			free := req.Port + 1
			for taken(free) {
				free++
			}
			writeErrorDetail(w, 409, model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailPortInUse, SuggestedPort: free,
				Message: fmt.Sprintf("relay port %d is in use", req.Port)})
			return
		}
		e := model.Entrance{ID: fmt.Sprintf("re_%d", len(h.teamReqs)), Kind: req.Kind, Node: req.Node, Den: req.Den, RemotePort: req.RemotePort,
			Protocol: cmp.Or(req.Protocol, model.PortProtocolTCP), Port: req.Port, Name: req.Name, Mode: req.Mode, State: model.ForwardListening,
			IdleTimeoutSec: req.IdleTimeoutSec, Access: req.Access, Route: req.Route, TeamID: t.ID, CreatedBy: req.CreatedBy}
		e.Ref = "r:" + e.ID
		out := e
		if req.Quick {
			e.URL = h.URL() + "/f/" + t.Slug + "/" + e.Name + "/"
			acc := *e.Access
			acc.Link = e.URL + "?knoll_link=secret-1"
			out.URL, out.Access = e.URL, &acc
		}
		h.connects = append(h.connects, connectEntrance{team: t.ID, e: e})
		writeJSON(w, 201, out)
	}
	mux.HandleFunc("POST /api/v1/entrances", func(w http.ResponseWriter, r *http.Request) {
		team := ""
		if c := callerOf(r); c != nil {
			team = c.teamHeader
		}
		create(w, r, team)
	})
	mux.HandleFunc("POST /api/v1/teams/{team}/entrances", func(w http.ResponseWriter, r *http.Request) { create(w, r, r.PathValue("team")) })
	mux.HandleFunc("GET /api/v1/teams/{team}/entrances/{name}/connect", func(w http.ResponseWriter, r *http.Request) {
		c := callerOf(r)
		h.mu.Lock()
		t := h.teamByRef(r.PathValue("team"))
		found := false
		if c != nil && t != nil {
			if _, member := t.members[c.user.ID]; member {
				for _, ce := range h.connects {
					found = found || ce.team == t.ID && ce.e.Name == r.PathValue("name")
				}
			}
		}
		h.mu.Unlock()
		if !found {
			writeError(w, 404, model.ErrNotFound, "no connect entrance")
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if conn.Write(ctx, typ, data) != nil {
				return
			}
		}
	})
}
