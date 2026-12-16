package apiclienttest

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// metricState is the usage the fake nodes report.
type metricState struct {
	nodes     map[string]model.NodeUsage     // by node id
	dens      map[string]model.DenUsage      // by den id
	history   map[string]model.MetricHistory // by den id, "" for the node
	processes map[string]model.ProcessList   // by den id
	queries   []string                       // raw queries of history calls
}

func (h *Hub) metrics() *metricState {
	if h.met.nodes == nil {
		h.met = metricState{
			nodes: map[string]model.NodeUsage{}, dens: map[string]model.DenUsage{},
			history: map[string]model.MetricHistory{}, processes: map[string]model.ProcessList{},
		}
	}
	return &h.met
}

// SetNodeUsage sets the node part of GET /api/v1/metrics/current of a node.
func (h *Hub) SetNodeUsage(node string, u model.NodeUsage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.metrics().nodes[node] = u
}

// SetDenUsage sets the usage of a den. Dens without one report
// their name and state with zero usage.
func (h *Hub) SetDenUsage(den string, u model.DenUsage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.metrics().dens[den] = u
}

// SetHistory sets the history of a den, or of the node when den is "".
func (h *Hub) SetHistory(den string, m model.MetricHistory) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.metrics().history[den] = m
}

// SetProcesses sets the process list of a den.
func (h *Hub) SetProcesses(den string, p model.ProcessList) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.metrics().processes[den] = p
}

// HistoryQueries returns the raw queries of the history calls so far.
func (h *Hub) HistoryQueries() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.metrics().queries...)
}

// noMetrics answers like a node older than the metrics feature (set with
// SetNodeVersion) and reports whether it did.
func (h *Hub) noMetrics(w http.ResponseWriter, r *http.Request) bool {
	node, _ := h.nodeID(r.PathValue("node"))
	v, ok := h.rec.versions[node]
	if !ok || model.HasFeature(v, nil, model.FeatureMetrics) {
		return false
	}
	_, nodePath, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/"), "/")
	writeError(w, 404, model.ErrNotFound, "no such endpoint: "+r.Method+" /"+nodePath)
	return true
}

// current is GET /api/v1/metrics/current of one node, with the lock held.
func (h *Hub) current(node string) model.MetricsCurrent {
	m := h.metrics()
	cur := model.MetricsCurrent{Node: m.nodes[node], Dens: []model.DenUsage{}}
	if cur.Node.NodeID == "" {
		cur.Node.NodeID = node
	}
	for _, b := range h.dens[node] {
		u, ok := m.dens[b.ID]
		if !ok {
			u = model.DenUsage{Kind: b.Kind}
		}
		u.DenID, u.Name, u.State = b.ID, b.Name, b.State
		if b.State != model.StateRunning {
			u.At = time.Time{}
		}
		cur.Dens = append(cur.Dens, u)
	}
	return cur
}

func (h *Hub) metricRoutes(mux *http.ServeMux) {
	const base = "/api/v1/nodes/{node}/api/v1/metrics"
	mux.HandleFunc("GET /api/v1/metrics/current", h.metricsAll)
	mux.HandleFunc("GET "+base+"/current", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.noMetrics(w, r) {
			return
		}
		node, known := h.nodeID(r.PathValue("node"))
		if !known {
			writeError(w, 404, model.ErrNotFound, "node "+r.PathValue("node")+" not found")
			return
		}
		writeJSON(w, 200, h.current(node))
	})
	mux.HandleFunc("GET "+base+"/node", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.noMetrics(w, r) {
			return
		}
		node, _ := h.nodeID(r.PathValue("node"))
		m := h.metrics()
		m.queries = append(m.queries, r.URL.RawQuery)
		out := m.history[""]
		out.NodeID = node
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("GET "+base+"/dens/{id}", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if h.noMetrics(w, r) {
			return
		}
		m := h.metrics()
		m.queries = append(m.queries, r.URL.RawQuery)
		out := m.history[b.ID]
		out.DenID, out.NodeID = b.ID, b.NodeID
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("GET "+base+"/dens/{id}/processes", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if h.noMetrics(w, r) {
			return
		}
		if b.State != model.StateRunning {
			writeError(w, 409, model.ErrConflict, "den "+b.Name+" does not run")
			return
		}
		out := h.metrics().processes[b.ID]
		if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n < len(out.Processes) {
			out.Processes = out.Processes[:n]
		}
		writeJSON(w, 200, out)
	}))
}

// metricsAll is GET /api/v1/metrics/current of the hub: offline nodes and
// nodes set to an old version add an error.
func (h *Hub) metricsAll(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	filter := r.URL.Query().Get("node")
	c := callerOf(r)
	out := model.MetricsList{Nodes: []model.NodeUsageEntry{}, Dens: []model.DenUsageEntry{}, Errors: []model.MetricsListError{}}
	for _, n := range h.nodes {
		if c != nil && n.TeamID != "" && (c.team == nil || n.TeamID != c.team.ID) {
			continue
		}
		ref := n.Ref
		if ref == "" {
			ref = n.ID
		}
		if filter != "" && filter != ref {
			continue
		}
		if !n.Online && !n.Local {
			out.Errors = append(out.Errors, model.MetricsListError{NodeRef: ref, NodeName: n.Name, Error: "node is offline"})
			continue
		}
		if v, ok := h.rec.versions[n.ID]; ok && !model.HasFeature(v, nil, model.FeatureMetrics) {
			since := model.NodeFeatureSince[model.FeatureMetrics]
			out.Errors = append(out.Errors, model.MetricsListError{NodeRef: ref, NodeName: n.Name,
				Error: "Needs Knoll v" + since + " on the node", NeedsVersion: since})
			continue
		}
		via := n.Via
		if via == "" && n.Local {
			via = "local"
		}
		cur := h.current(n.ID)
		out.Nodes = append(out.Nodes, model.NodeUsageEntry{Node: cur.Node, NodeRef: ref, NodeName: n.Name,
			Profile: n.Profile, TeamID: n.TeamID, TeamName: n.TeamName, Via: via})
		for _, u := range cur.Dens {
			out.Dens = append(out.Dens, model.DenUsageEntry{Usage: u, NodeRef: ref, NodeID: n.ID, NodeName: n.Name,
				Profile: n.Profile, TeamID: n.TeamID, TeamName: n.TeamName, Via: via})
		}
	}
	writeJSON(w, 200, out)
}
