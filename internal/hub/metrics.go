package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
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
	nodes := h.filteredNodes(ctx, r.URL.Query().Get("node"))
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
		cur model.MetricsCurrent
		err error
	}
	results := make([]result, len(nodes))
	localID, local := h.b.LocalNode()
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
			wg.Go(func() { results[i].cur, results[i].err = h.relayMetrics(ctx, e, n) })
		}
	}
	wg.Wait()

	// A den of this node seen through a relay shows once, with its team.
	viaSelf := map[string]bool{}
	for i, n := range nodes {
		if n.Via == "self" && n.ID == localID && results[i].err == nil {
			for _, b := range results[i].cur.Dens {
				viaSelf[b.DenID] = true
			}
		}
	}
	needs := model.NodeFeatureSince[model.FeatureMetrics]
	out := model.MetricsList{Nodes: []model.NodeUsageEntry{}, Dens: []model.DenUsageEntry{}, Errors: []model.MetricsListError{}}
	seenNode := map[string]bool{}
	seen := map[string]bool{}
	for i, n := range nodes {
		if err := results[i].err; err != nil {
			e := model.MetricsListError{NodeRef: n.Ref, NodeName: n.Name, Error: listError(err, h.denTimeout)}
			if errors.Is(err, errNeedsMetrics) {
				e.NeedsVersion, e.Error = needs, fmt.Sprintf("Needs Knoll v%s on the node", needs)
			}
			out.Errors = append(out.Errors, e)
			continue
		}
		relayURL := ""
		if n.Profile != "" {
			relayURL = strings.TrimRight(relayOf[n.Profile].RelayURL, "/")
		}
		nodeKey := relayURL + "\x00" + n.TeamID + "\x00" + n.ID
		// Profiles on one relay in one team see the same node: keep the first.
		if n.Profile == "" || !seenNode[nodeKey] {
			seenNode[nodeKey] = true
			out.Nodes = append(out.Nodes, model.NodeUsageEntry{
				Node: results[i].cur.Node, NodeRef: n.Ref, NodeName: n.Name,
				Profile: n.Profile, TeamID: n.TeamID, TeamName: n.TeamName, Via: n.Via,
			})
		}
		for _, b := range results[i].cur.Dens {
			if n.Via == "local" && viaSelf[b.DenID] {
				continue
			}
			if n.Profile != "" {
				key := nodeKey + "\x00" + b.DenID
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			out.Dens = append(out.Dens, model.DenUsageEntry{
				Usage: b, NodeRef: n.Ref, NodeID: n.ID, NodeName: n.Name,
				Profile: n.Profile, TeamID: n.TeamID, TeamName: n.TeamName, Via: n.Via,
			})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// relayMetrics reads GET /api/v1/metrics/current of one relay node through
// its profile. A 404 means a node without the feature.
func (h *Hub) relayMetrics(ctx context.Context, e profiles.Entry, n model.NodeSummary) (model.MetricsCurrent, error) {
	api, err := h.api(e.RelayURL, e.Session)
	if err != nil {
		return model.MetricsCurrent{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, h.denTimeout)
	defer cancel()
	cur, err := api.WithTeam(n.TeamID).NodeMetricsCurrent(ctx, n.ID)
	var ae *tunnel.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return cur, errNeedsMetrics
	}
	return cur, err
}
