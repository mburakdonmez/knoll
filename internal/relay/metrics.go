package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/mburakdonmez/knoll/internal/model"
)

// handleMetrics serves GET /api/v1/metrics/current: the latest usage of the
// current team's nodes that the caller may view, and of the dens on them
// that the caller may view. ?node=<id> keeps one node.
func (rl *Relay) handleMetrics(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	ctx := r.Context()
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return
	}
	rows, err := rl.store.nodes(ctx, tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	filter := r.URL.Query().Get("node")
	var nodes []nodeRow
	for _, n := range rows {
		if (filter == "" || n.NodeID == filter) && acc.can(nodeResource(n), model.ActionView) {
			nodes = append(nodes, n)
		}
	}
	needs := model.NodeFeatureSince[model.FeatureMetrics]
	type result struct {
		name    string
		cur     model.MetricsCurrent
		problem string // as in handleDens
		err     error
		needs   bool
	}
	results := make([]result, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		s := rl.summary(n, tc.Team, nil)
		results[i].name = s.Name
		l := rl.getLink(nodeKey{team: n.TeamID, node: n.NodeID})
		if l == nil {
			results[i].err = errors.New("node is offline")
			continue
		}
		if info, _ := l.snapshot(); info != nil && !model.HasFeature(info.Version, info.APIFeatures, model.FeatureMetrics) {
			results[i].needs = true
			continue
		}
		wg.Go(func() {
			results[i].cur, results[i].problem, results[i].err = rl.nodeMetrics(ctx, l, acc, n)
			results[i].needs = errors.Is(results[i].err, errNodeNotFound)
		})
	}
	wg.Wait()

	out := model.MetricsList{Nodes: []model.NodeUsageEntry{}, Dens: []model.DenUsageEntry{}, Errors: []model.MetricsListError{}}
	for i, n := range nodes {
		res := results[i]
		if res.needs {
			out.Errors = append(out.Errors, model.MetricsListError{
				NodeRef: n.NodeID, NodeName: res.name, NeedsVersion: needs,
				Error: fmt.Sprintf("Needs Knoll v%s on the node", needs),
			})
			continue
		}
		if res.err != nil {
			msg := res.err.Error()
			if errors.Is(res.err, context.DeadlineExceeded) {
				msg = fmt.Sprintf("the node did not answer in %s", nodeDensTimeout)
			}
			out.Errors = append(out.Errors, model.MetricsListError{NodeRef: n.NodeID, NodeName: res.name, Error: msg})
			continue
		}
		if res.problem != "" {
			out.Errors = append(out.Errors, model.MetricsListError{NodeRef: n.NodeID, NodeName: res.name, Error: res.problem})
		}
		out.Nodes = append(out.Nodes, model.NodeUsageEntry{
			Node: res.cur.Node, NodeRef: n.NodeID, NodeName: res.name,
			TeamID: tc.Team.ID, TeamName: tc.Team.Name, Via: "relay",
		})
		for _, b := range res.cur.Dens {
			out.Dens = append(out.Dens, model.DenUsageEntry{
				Usage: b, NodeRef: n.NodeID, NodeID: n.NodeID, NodeName: res.name,
				TeamID: tc.Team.ID, TeamName: tc.Team.Name, Via: "relay",
			})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// nodeMetrics fetches GET /api/v1/metrics/current of the link and keeps the
// dens the caller may view. problem: see filterMetrics.
func (rl *Relay) nodeMetrics(ctx context.Context, l *link, acc access, n nodeRow) (cur model.MetricsCurrent, problem string, err error) {
	ctx, cancel := context.WithTimeout(ctx, nodeDensTimeout)
	defer cancel()
	body, err := nodeGet(ctx, l, acc, "/api/v1/metrics/current")
	if err != nil {
		return cur, "", err
	}
	return rl.filterMetrics(ctx, acc, n, body)
}

// filterMetrics keeps the node usage and the dens the caller may view in
// a model.MetricsCurrent body. problem is as in filterList.
func (rl *Relay) filterMetrics(ctx context.Context, acc access, n nodeRow, body []byte) (cur model.MetricsCurrent, problem string, err error) {
	if err := json.Unmarshal(body, &cur); err != nil {
		return cur, "", fmt.Errorf("decode metrics: %w", err)
	}
	metas, err := rl.store.denMetas(ctx, acc.tc.Team.ID, n.NodeID)
	if err != nil {
		return cur, "", err
	}
	kept := make([]model.DenUsage, 0, len(cur.Dens))
	for _, b := range cur.Dens {
		if !b.Valid() {
			problem = model.InvalidDen
			continue
		}
		m, known := metas[b.DenID]
		if !known {
			m = denMeta{Tags: []string{}}
		}
		if acc.can(denResource(n, b.DenID, m), model.ActionView) {
			kept = append(kept, b)
		}
	}
	cur.Dens = kept
	return cur, problem, nil
}
