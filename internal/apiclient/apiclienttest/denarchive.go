package apiclienttest

import (
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ImportCall is a POST /api/v1/imports received by the hub.
type ImportCall struct {
	Node    string // node id
	Team    string // X-Knoll-Team of a relay call
	Name    string
	Runtime string
	Body    string
}

// Imports returns the den archives received so far.
func (h *Hub) Imports() []ImportCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.imports)
}

func (h *Hub) archiveRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/imports", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, 400, model.ErrBadRequest, err.Error())
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		node, known := h.nodeID(r.PathValue("node"))
		if !known {
			writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
			return
		}
		q := r.URL.Query()
		call := ImportCall{Node: node, Team: r.Header.Get("X-Knoll-Team"), Name: q.Get(model.ArchiveQueryName),
			Runtime: q.Get(model.ArchiveQueryRuntime), Body: string(body)}
		h.imports = append(h.imports, call)
		name := call.Name
		if name == "" {
			name = "imported"
		}
		b := &model.Den{ID: fmt.Sprintf("%012x", len(h.imports)), Name: name, NodeID: node, Kind: model.KindShell,
			State: model.StateRunning, Engine: "docker", Isolation: "runc"}
		h.dens[node] = append(h.dens[node], b)
		writeJSON(w, 201, b)
	})
}
