package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// defaultDenTimeout bounds the den list of one node in GET /api/v1/dens.
const defaultDenTimeout = 5 * time.Second

// handleDens lists the dens of every node of GET /api/v1/nodes, in
// parallel. A node that fails or is offline adds an entry to errors and does
// not fail the answer, and so does a profile or a team whose nodes are not known.
// ?node=<ref> keeps one node.
func (h *Hub) handleDens(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	filter := r.URL.Query().Get("node")
	nodes, missing := h.filteredNodes(ctx, filter)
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
		dens    []model.Den
		problem string // why dens does not have every den that the node sent
		err     error
	}
	results := make([]result, len(nodes))
	_, local := h.b.LocalNode()
	var wg sync.WaitGroup
	for i, n := range nodes {
		switch {
		case local != nil && n.Local && n.Via == "local":
			wg.Go(func() { results[i].dens, results[i].err = h.localDens(ctx, local) })
		case !n.Online:
			results[i].err = errors.New("node is offline")
		default:
			e, ok := relayOf[n.Profile]
			if !ok {
				results[i].err = errors.New("no profile " + n.Profile)
				continue
			}
			wg.Go(func() { results[i].dens, results[i].problem, results[i].err = h.relayDens(ctx, e, n) })
		}
	}
	wg.Wait()

	// The local list has every den of this node, also those created
	// through a link. Such a den shows once: with its team, through the
	// relay, when that answered.
	var own []model.Den
	for i, n := range nodes {
		dens, problem := model.ValidDens(results[i].dens)
		results[i].dens, results[i].problem = dens, cmp.Or(results[i].problem, problem)
		if n.Via == "local" {
			own = dens
		}
	}
	shown := h.listCopies(ctx, nodes, own, func(i int, yield func(id, den string)) {
		for _, b := range results[i].dens {
			yield(b.ID, b.ID)
		}
	})
	out := model.DenList{Dens: []model.DenEntry{}, Errors: []model.DenListError{}, Missing: missing}
	// Two profiles can see the same dens: keep the one with the most rights at the first URL.
	seen := map[string]int{}
	for _, i := range shown.order {
		n := nodes[i]
		if err := results[i].err; err != nil {
			out.Errors = append(out.Errors, model.DenListError{NodeRef: n.Ref, NodeName: n.Name, Error: listError(err, h.denTimeout)})
			continue
		}
		if p := results[i].problem; p != "" {
			out.Errors = append(out.Errors, model.DenListError{NodeRef: n.Ref, NodeName: n.Name, Error: p, Listed: true})
		}
		for _, b := range results[i].dens {
			key, ok := shown.key(i, b.ID)
			if !ok {
				continue
			}
			e := model.DenEntry{
				Den: b, NodeRef: n.Ref, NodeID: n.ID, NodeName: n.Name,
				Profile: n.Profile, TeamID: n.TeamID, TeamName: n.TeamName, Via: n.Via,
			}
			if n.Profile != "" {
				e.RelayURL = relayOf[n.Profile].RelayURL
			}
			if j, dup := seen[key]; dup {
				if len(b.Allowed) > len(out.Dens[j].Den.Allowed) && tunnel.SameRelay(e.RelayURL, out.Dens[j].RelayURL) {
					out.Dens[j] = e
				}
				continue
			}
			seen[key] = len(out.Dens)
			out.Dens = append(out.Dens, e)
		}
	}
	if filter == "" {
		for _, m := range missing {
			out.Errors = append(out.Errors, model.DenListError{NodeRef: m.Ref, NodeName: m.Name(), Error: m.Error, Profile: m.Profile})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// filteredNodes is nodeList, with the nodes cut to one node when filter is set.
func (h *Hub) filteredNodes(ctx context.Context, filter string) ([]model.NodeSummary, []model.MissingNodes) {
	nodes, missing := h.nodeList(ctx)
	if filter == "" {
		return nodes, missing
	}
	// This machine seen through a relay ("self") is the same node as the
	// local one: keep the local list too, so its dens that no team can
	// see (made here, not through a link) show on its node page as well.
	self := false
	for _, n := range nodes {
		if sameRef(n.Ref, filter) && n.Via == "self" {
			self = true
		}
	}
	kept := nodes[:0]
	for _, n := range nodes {
		if sameRef(n.Ref, filter) || (self && n.Via == "local") {
			kept = append(kept, n)
		}
	}
	return kept, missing
}

// sameRef compares a NodeSummary.Ref (path-escaped) with a ref from a query.
func sameRef(ref, q string) bool {
	if ref == q {
		return true
	}
	u, err := url.PathUnescape(ref)
	return err == nil && u == q
}

// localDens asks the local Node API for GET /api/v1/dens.
func (h *Hub) localDens(ctx context.Context, local http.Handler) ([]model.Den, error) {
	var list []model.Den
	return list, h.localGet(ctx, local, "/api/v1/dens", &list)
}

// errLocalNotFound is a 404 of the local Node API.
var errLocalNotFound = errors.New("status 404")

// localGet sends GET path to the local Node API and decodes a 200 into out.
func (h *Hub) localGet(ctx context.Context, local http.Handler, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, h.denTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	local.ServeHTTP(rec, req)
	if rec.status != http.StatusOK {
		var eb model.ErrorBody
		if json.Unmarshal(rec.body.Bytes(), &eb) == nil && eb.Error.Message != "" {
			return errors.New(eb.Error.Message)
		}
		if rec.status == http.StatusNotFound {
			return errLocalNotFound
		}
		return fmt.Errorf("status %d", rec.status)
	}
	if err := json.Unmarshal(rec.body.Bytes(), out); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

// relayDens lists the dens of one relay node through its profile. problem: the relay left
// out dens that are not valid.
func (h *Hub) relayDens(ctx context.Context, e profiles.Entry, n model.NodeSummary) (dens []model.Den, problem string, err error) {
	api, err := h.api(e.RelayURL, e.Session)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, h.denTimeout)
	defer cancel()
	return api.WithTeam(n.TeamID).NodeDens(ctx, n.ID)
}

// listError is the short text of a node error in GET /api/v1/dens.
func listError(err error, timeout time.Duration) string {
	var ae *tunnel.APIError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("the node did not answer in %s", timeout)
	case errors.As(err, &ae) && ae.Message != "":
		return ae.Message
	}
	return strings.TrimPrefix(err.Error(), "relay: ")
}
