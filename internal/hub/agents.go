package hub

import (
	"net/http"

	"github.com/mburakdonmez/knoll/internal/model"
)

// AgentsBackend sets up the AI agents of this machine (internal/agents). A
// Backend without it answers 404 on /api/v1/agents.
type AgentsBackend interface {
	AgentList() (model.AgentList, error)
	AgentInstall(id string, req model.AgentInstallRequest) (model.AgentResult, error)
	AgentRemove(id string) (model.AgentResult, error)
	AgentUpdate() (model.AgentResult, error)
}

func (h *Hub) agentRoutes() {
	h.mux.HandleFunc("GET /api/v1/agents", h.handleAgents(func(a AgentsBackend, _ *http.Request) (any, error) {
		return a.AgentList()
	}))
	h.mux.HandleFunc("POST /api/v1/agents/update", h.handleAgents(func(a AgentsBackend, _ *http.Request) (any, error) {
		return a.AgentUpdate()
	}))
	h.mux.HandleFunc("POST /api/v1/agents/{id}/install", func(w http.ResponseWriter, r *http.Request) {
		var req model.AgentInstallRequest
		if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
			return
		}
		h.handleAgents(func(a AgentsBackend, r *http.Request) (any, error) {
			return a.AgentInstall(r.PathValue("id"), req)
		})(w, r)
	})
	h.mux.HandleFunc("DELETE /api/v1/agents/{id}", h.handleAgents(func(a AgentsBackend, r *http.Request) (any, error) {
		return a.AgentRemove(r.PathValue("id"))
	}))
}

func (h *Hub) handleAgents(fn func(AgentsBackend, *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, ok := h.b.(AgentsBackend)
		if !ok {
			writeError(w, http.StatusNotFound, model.ErrNotFound, "this process does not set up AI agents")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		h.respond(w, func() (any, error) { return fn(a, r) })
	}
}
