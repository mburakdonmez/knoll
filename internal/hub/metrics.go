package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// errNeedsMetrics marks a node older than the metrics feature.
var errNeedsMetrics = errors.New("the node is older than the metrics feature")

// handleMetrics serves GET /api/v1/metrics/current with the node and dedupe rules of GET /api/v1/dens.
// A node without the metrics feature gets no call and adds an error with needs_version.
func (h *Hub) handleMetrics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	nodes, _ := h.filteredNodes(ctx, r.URL.Query().Get("node"))
	entries, err := h.profiles.List()
	if err != nil {
		h.writeErr(w, err)
		return
	}
	relayOf := make(map[string]profiles.Entry, len(entries))
	for _, e := range entries {
		relayOf[e.Name] = e
	}

	type result struct {
		cur     model.MetricsCurrent
		problem string // as in handleDens
		err     error
	}
	results := make([]result, len(nodes))
	_, local := h.b.LocalNode()
	var wg sync.WaitGroup
	for i, n := range nodes {
		switch {
		case local != nil && n.Local && n.Via == "local":
			wg.Go(func() {
				results[i].err = h.localGet(ctx, local, "/api/v1/metrics/current", &results[i].cur)
				if errors.Is(results[i].err, errLocalNotFound) {
					results[i].err = errNeedsMetrics
				}
			})
		case !n.Online:
			results[i].err = errors.New("node is offline")
		case !model.HasFeature(n.Version, n.APIFeatures, model.FeatureMetrics):
			results[i].err = errNeedsMetrics
		default:
			e, ok := relayOf[n.Profile]
			if !ok {
				results[i].err = errors.New("no profile " + n.Profile)
				continue
			}
			wg.Go(func() { results[i].cur, results[i].problem, results[i].err = h.relayMetrics(ctx, e, n) })
		}
	}
	wg.Wait()

	// A den of this node seen through a relay shows once, with its team.
	shown := h.listCopies(ctx, nodes, h.ownDens(ctx, nodes), func(i int, yield func(id, den string)) {
		for _, b := range results[i].cur.Dens {
			yield(b.DenID, b.DenID)
		}
	})
	needs := model.NodeFeatureSince[model.FeatureMetrics]
	out := model.MetricsList{Nodes: []model.NodeUsageEntry{}, Dens: []model.DenUsageEntry{}, Errors: []model.MetricsListError{}}
	seenNode := map[string]bool{}
	seen := map[string]bool{}
	for _, i := range shown.order {
		n := nodes[i]
		if err := results[i].err; err != nil {
			e := model.MetricsListError{NodeRef: n.Ref, NodeName: n.Name, Error: listError(err, h.denTimeout)}
			if errors.Is(err, errNeedsMetrics) {
				e.NeedsVersion, e.Error = needs, fmt.Sprintf("Needs Knoll v%s on the node", needs)
			}
			out.Errors = append(out.Errors, e)
			continue
		}
		// Two profiles can see the same node: keep the first.
		if place := shown.place[i]; !seenNode[place] {
			seenNode[place] = true
			out.Nodes = append(out.Nodes, model.NodeUsageEntry{
				Node: results[i].cur.Node, NodeRef: n.Ref, NodeName: n.Name,
				Profile: n.Profile, TeamID: n.TeamID, TeamName: n.TeamName, Via: n.Via,
			})
		}
		problem := results[i].problem
		for _, b := range results[i].cur.Dens {
			if !b.Valid() {
				problem = model.InvalidDen
				continue
			}
			key, ok := shown.key(i, b.DenID)
			if !ok || seen[key] {
				continue
			}
			seen[key] = true
			out.Dens = append(out.Dens, model.DenUsageEntry{
				Usage: b, NodeRef: n.Ref, NodeID: n.ID, NodeName: n.Name,
				Profile: n.Profile, TeamID: n.TeamID, TeamName: n.TeamName, Via: n.Via,
			})
		}
		if problem != "" {
			out.Errors = append(out.Errors, model.MetricsListError{NodeRef: n.Ref, NodeName: n.Name, Error: problem})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// relayMetrics reads GET /api/v1/metrics/current of one relay node through
// its profile. A 404 means a node without the feature. problem: see relayDens.
func (h *Hub) relayMetrics(ctx context.Context, e profiles.Entry, n model.NodeSummary) (cur model.MetricsCurrent, problem string, err error) {
	api, err := h.api(e.RelayURL, e.Session)
	if err != nil {
		return cur, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, h.denTimeout)
	defer cancel()
	cur, problem, err = api.WithTeam(n.TeamID).NodeMetricsCurrent(ctx, n.ID)
	var ae *tunnel.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		err = errNeedsMetrics
	}
	return cur, problem, err
}
