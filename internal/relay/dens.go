package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// nodeDensTimeout bounds the den list of one node in GET /api/v1/dens.
const nodeDensTimeout = 5 * time.Second

// handleDens serves GET /api/v1/dens: the dens of the current
// team's nodes that the caller may view, each filtered as in GET
// /api/v1/nodes/{id}/api/v1/dens. ?node=<id> keeps one node.
func (rl *Relay) handleDens(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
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
	type result struct {
		name    string
		dens    []model.Den
		problem string // why dens does not have every den that the node sent
		err     error
	}
	results := make([]result, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		results[i].name = rl.summary(n, tc.Team, nil).Name
		l := rl.getLink(nodeKey{team: n.TeamID, node: n.NodeID})
		if l == nil {
			results[i].err = errors.New("node is offline")
			continue
		}
		wg.Go(func() { results[i].dens, results[i].problem, results[i].err = rl.nodeDens(ctx, l, acc, n) })
	}
	wg.Wait()

	base := rl.publicURL(r)
	out := model.DenList{Dens: []model.DenEntry{}, Errors: []model.DenListError{}}
	for i, n := range nodes {
		res := results[i]
		if res.err != nil {
			msg := res.err.Error()
			if errors.Is(res.err, context.DeadlineExceeded) {
				msg = fmt.Sprintf("the node did not answer in %s", nodeDensTimeout)
			}
			out.Errors = append(out.Errors, model.DenListError{NodeRef: n.NodeID, NodeName: res.name, Error: msg})
			continue
		}
		if res.problem != "" {
			out.Errors = append(out.Errors, model.DenListError{NodeRef: n.NodeID, NodeName: res.name, Error: res.problem, Listed: true})
		}
		for _, b := range res.dens {
			out.Dens = append(out.Dens, model.DenEntry{
				Den: b, NodeRef: n.NodeID, NodeID: n.NodeID, NodeName: res.name,
				TeamID: tc.Team.ID, TeamName: tc.Team.Name, RelayURL: base, Via: "relay",
			})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// nodeDens fetches the dens of the link and keeps those the caller may
// view, with tags, creator and allowed actions. problem: see filterList.
func (rl *Relay) nodeDens(ctx context.Context, l *link, acc access, n nodeRow) (dens []model.Den, problem string, err error) {
	ctx, cancel := context.WithTimeout(ctx, nodeDensTimeout)
	defer cancel()
	body, err := nodeGet(ctx, l, acc, "/api/v1/dens")
	if err != nil {
		return nil, "", err
	}
	return rl.filterList(ctx, acc, n, body)
}

// errNodeNotFound is a 404 of the node: an older node has no such call.
var errNodeNotFound = errors.New("node answered 404")

// nodeGet sends GET path to the node of the link as the caller and returns
// the body of a 200.
func nodeGet(ctx context.Context, l *link, acc access, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node"+path, nil)
	if err != nil {
		return nil, err
	}
	setNodeHeaders(req.Header, acc.tc.user.ID, acc.tc.Team.ID)
	resp, err := l.transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("node did not answer")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNodeNotFound
	}
	if resp.StatusCode != http.StatusOK {
		var eb model.ErrorBody
		if json.Unmarshal(body, &eb) == nil && eb.Error.Message != "" {
			return nil, errors.New(eb.Error.Message)
		}
		return nil, fmt.Errorf("node answered %d", resp.StatusCode)
	}
	return body, nil
}
