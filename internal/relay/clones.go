package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	// cloneGrantIdle ends a clone grant this long after its last use.
	cloneGrantIdle = 2 * time.Hour
	// maxCloneJSON bounds the manifest and the finish body of a clone.
	maxCloneJSON = 1 << 20
)

// cloneGrant lets SourceNode carry clone ID of Den to TargetNode as User.
// In memory only: after a relay restart the target node removes the partial clone by itself.
type cloneGrant struct {
	ID, Team                string
	SourceNode, Den         string
	TargetNode, User, Email string
	Tags                    []string // of the source den, for the clone
	Isolation               string   // of the clone request
	release                 func()   // the reserved den slot of the team
	lastUse                 time.Time
	active                  int  // node calls in flight: the grant does not expire during one
	finished                bool // the target node finished the clone: only the state is left
}

// cloneStart is the CloneGrant step of one POST /dens/{id}/clone.
type cloneStart struct {
	rl              *Relay
	team, node, den string
	user            string
	tags            []string
	grant           *cloneGrant // another node; nil on the same node
	release         func()
	kept            bool
}

// prepareCloneGrant is the CloneGrant step of handleProxy: create on the target, one slot,
// and for another node a grant in memory; node of the body becomes the target id ("" for the same node).
func (rl *Relay) prepareCloneGrant(w http.ResponseWriter, r *http.Request, acc access, n nodeRow, l *link, route authz.Route, meta denMeta) (*cloneStart, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxGrantBody+1))
	if err != nil || len(body) > maxGrantBody {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "cannot read the request body")
		return nil, false
	}
	var req model.CloneRequest
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &req) != nil || json.Unmarshal(body, &fields) != nil || fields == nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body")
		return nil, false
	}
	ctx := r.Context()
	tc := acc.tc
	target := n
	other := req.Node != "" && req.Node != n.NodeID
	if other {
		t, err := rl.store.node(ctx, tc.Team.ID, req.Node)
		if err == nil && !acc.can(nodeResource(t), model.ActionView) {
			err = errNotFound
		}
		if errors.Is(err, errNotFound) {
			entranceErr(w, http.StatusBadRequest, model.ErrBadRequest, model.DetailOtherTeam, "",
				fmt.Sprintf("node %s is not in team %s: a den clones only to nodes of its own team", req.Node, tc.Team.Name))
			return nil, false
		}
		if err != nil {
			rl.internal(w, err)
			return nil, false
		}
		target = t
	}
	if !acc.can(nodeResource(target), model.ActionCreate) {
		entranceErr(w, http.StatusForbidden, model.ErrForbidden, model.DetailMissingPermission, model.ActionCreate,
			fmt.Sprintf("you may not create dens on node %s (missing permission %s)", target.name(), model.ActionCreate))
		return nil, false
	}
	tl := l
	if other {
		if !nodeHasFeature(w, n, l, model.FeatureClone, "den clones") {
			return nil, false
		}
		if tl = rl.getLink(nodeKey{team: tc.Team.ID, node: target.NodeID}); tl == nil {
			writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "node "+target.name()+" is offline")
			return nil, false
		}
		if !nodeHasFeature(w, target, tl, model.FeatureClone, "den clones") {
			return nil, false
		}
	}
	if req.DeleteOnStop && !nodeHasFeature(w, target, tl, model.FeatureDeleteOnStop, "Delete when stopped") {
		return nil, false
	}
	release, err := rl.reserveDen(ctx, tc.Team)
	if errors.Is(err, errQuota) {
		writeError(w, http.StatusForbidden, model.ErrQuotaExceeded, "the team's den limit is reached")
		return nil, false
	}
	if err != nil {
		rl.internal(w, err)
		return nil, false
	}
	cs := &cloneStart{rl: rl, team: tc.Team.ID, node: n.NodeID, den: route.DenID, user: tc.user.ID, tags: meta.Tags, release: release}
	nodeField := ""
	if other {
		cs.grant = &cloneGrant{ID: randomHex(6), Team: tc.Team.ID, SourceNode: n.NodeID, Den: route.DenID,
			TargetNode: target.NodeID, User: tc.user.ID, Email: tc.user.Email, Tags: meta.Tags, Isolation: req.Isolation, release: release}
		rl.putCloneGrant(cs.grant)
		nodeField = target.NodeID
	}
	fields["node"], _ = json.Marshal(nodeField)
	body, _ = json.Marshal(fields)
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	return cs, true
}

// answered runs on a 2xx answer. Another node: the grant and slot stay until prepare.
// The same node: record creator and tags of the clone, then release the slot.
func (cs *cloneStart) answered(ctx context.Context, resp *http.Response) error {
	cs.kept = true
	if cs.grant != nil {
		return nil
	}
	defer cs.release()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCloneJSON))
	resp.Body.Close()
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	var out model.CloneResponse
	if err := json.Unmarshal(body, &out); err != nil || out.Clone.ID == "" {
		cs.rl.log.Warn("clone answer without a clone id", "node", cs.node, "den", cs.den, "err", err)
		return nil
	}
	if !out.Clone.Valid() {
		return errInvalidDen
	}
	cs.rl.recordClone(ctx, cs.team, cs.node, out.Clone.ID, cs.user, cs.tags)
	return nil
}

// end drops the grant and the slot of a clone call that the node refused or
// did not answer.
func (cs *cloneStart) end() {
	if cs.kept {
		return
	}
	if cs.grant != nil {
		cs.rl.dropCloneGrant(cs.grant.ID)
	}
	cs.release()
}

// recordClone records user as the creator of clone cloneID on node nodeID
// and gives it the tags of its source. The clone exists already: a store
// error is logged, and the den list sync records it without a creator.
func (rl *Relay) recordClone(ctx context.Context, teamID, nodeID, cloneID, userID string, tags []string) {
	ctx = context.WithoutCancel(ctx)
	err := rl.store.recordDen(ctx, teamID, nodeID, cloneID, userID)
	if err == nil && len(tags) > 0 {
		err = rl.store.setDenTags(ctx, teamID, nodeID, cloneID, tags)
	}
	if err != nil {
		rl.log.Warn("record a clone", "node", nodeID, "clone", cloneID, "err", err)
	}
}

func (rl *Relay) putCloneGrant(g *cloneGrant) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.clones == nil {
		rl.clones = map[string]*cloneGrant{}
	}
	g.lastUse = rl.cfg.Now()
	rl.clones[g.ID] = g
}

// dropCloneGrant ends the grant id and releases its slot. An unknown id is
// not an error.
func (rl *Relay) dropCloneGrant(id string) {
	rl.mu.Lock()
	g := rl.clones[id]
	delete(rl.clones, id)
	rl.mu.Unlock()
	if g != nil {
		g.release()
	}
}

// expireCloneGrants ends the grants unused for cloneGrantIdle.
func (rl *Relay) expireCloneGrants() {
	var gone []*cloneGrant
	rl.mu.Lock()
	now := rl.cfg.Now()
	for id, g := range rl.clones {
		if g.active == 0 && now.Sub(g.lastUse) > cloneGrantIdle {
			delete(rl.clones, id)
			gone = append(gone, g)
		}
	}
	rl.mu.Unlock()
	for _, g := range gone {
		g.release()
		rl.log.Info("clone grant expired", "clone", g.ID, "from", g.SourceNode, "to", g.TargetNode)
	}
}

// useCloneGrant finds the grant cid of source node nodeID of team teamID
// and marks it in use until done is called. It returns whether the target
// node finished the clone.
func (rl *Relay) useCloneGrant(teamID, nodeID, cid string) (g *cloneGrant, finished bool, done func(), err error) {
	rl.expireCloneGrants()
	rl.mu.Lock()
	defer rl.mu.Unlock()
	g = rl.clones[cid]
	if g == nil || g.Team != teamID || g.SourceNode != nodeID {
		return nil, false, nil, &apiclient.Error{Status: http.StatusNotFound, Code: model.ErrNotFound, Message: "the relay has no clone grant " + cid}
	}
	g.active++
	g.lastUse = rl.cfg.Now()
	return g, g.finished, func() {
		rl.mu.Lock()
		g.active--
		g.lastUse = rl.cfg.Now()
		rl.mu.Unlock()
	}, nil
}

// checkCloneGrant checks that the user of g is still an enabled member of
// the team with use on the source den and create on the target node.
func (rl *Relay) checkCloneGrant(ctx context.Context, g *cloneGrant) error {
	refuse := func(status int, code, msg string) error {
		return &apiclient.Error{Status: status, Code: code, Message: msg}
	}
	u, err := rl.store.userByID(ctx, g.User)
	if errors.Is(err, errNotFound) {
		return refuse(http.StatusForbidden, model.ErrForbidden, "the user who started this clone is gone")
	}
	if err != nil {
		return err
	}
	m, err := rl.store.memberOf(ctx, u.ID, g.Team)
	member := err == nil
	if err != nil && !errors.Is(err, errNotFound) {
		return err
	}
	if u.Disabled || !member {
		return refuse(http.StatusForbidden, model.ErrForbidden, u.Email+" is no longer a member of the team")
	}
	acc, err := rl.accessFor(ctx, &teamCaller{caller: &caller{user: u}, membership: m})
	if err != nil {
		return err
	}
	src, err := rl.store.node(ctx, g.Team, g.SourceNode)
	if err == nil {
		var meta denMeta
		meta, err = rl.store.denMeta(ctx, g.Team, src.NodeID, g.Den)
		if err != nil && !errors.Is(err, errNotFound) {
			return err
		}
		err = nil
		if !acc.can(denResource(src, g.Den, meta), model.ActionUse) {
			return refuse(http.StatusForbidden, model.ErrForbidden, fmt.Sprintf("%s may no longer use den %s (missing permission %s)",
				u.Email, rl.denLabel(ctx, g.Team, src.NodeID, g.Den), model.ActionUse))
		}
	}
	if err != nil {
		return err
	}
	dst, err := rl.store.node(ctx, g.Team, g.TargetNode)
	if errors.Is(err, errNotFound) {
		return refuse(http.StatusNotFound, model.ErrNotFound, "node "+g.TargetNode+" of the clone is no longer in the team")
	}
	if err != nil {
		return err
	}
	if !acc.can(nodeResource(dst), model.ActionCreate) {
		return refuse(http.StatusForbidden, model.ErrForbidden, fmt.Sprintf("%s may no longer create dens on node %s (missing permission %s)",
			u.Email, dst.name(), model.ActionCreate))
	}
	return nil
}

// cloneOp is one node-token call of a clone.
type cloneOp int

const (
	clonePrepare cloneOp = iota // POST .../prepare → target POST /api/v1/clones
	cloneSend                   // PUT .../sections/{name} → target PUT /api/v1/clones/{cid}/sections/{name}
	cloneFinish                 // POST .../finish → target POST /api/v1/clones/{cid}/finish
	cloneState                  // GET → target GET /api/v1/clones/{cid}
	cloneAbort                  // POST .../abort → target DELETE /api/v1/clones/{cid}
)

// countingReader counts the bytes read from r.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// cloneForward does call op of clone cid of source node nodeID on the grant's target node.
// The caller closes the answer's body. A relay refusal is an *apiclient.Error.
func (rl *Relay) cloneForward(ctx context.Context, teamID, nodeID, cid string, op cloneOp, section string, body io.Reader) (*http.Response, error) {
	g, finished, done, err := rl.useCloneGrant(teamID, nodeID, cid)
	if err != nil {
		return nil, err
	}
	defer done()
	if finished && op != cloneState {
		return nil, &apiclient.Error{Status: http.StatusConflict, Code: model.ErrConflict,
			Message: "clone " + cid + " is finished: it is a den of node " + g.TargetNode + " now"}
	}
	clonePath := "/api/v1/clones/" + url.PathEscape(cid)
	method, path, ctype := http.MethodGet, clonePath, ""
	switch op {
	case clonePrepare:
		if body, err = cloneManifest(body, g); err != nil {
			return nil, err
		}
		method, path, ctype = http.MethodPost, "/api/v1/clones", "application/json"
	case cloneSend:
		if section != model.CloneSectionRootFS && section != model.CloneSectionHome {
			return nil, &apiclient.Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest,
				Message: fmt.Sprintf("section %q: want %s or %s", section, model.CloneSectionRootFS, model.CloneSectionHome)}
		}
		method, path, ctype = http.MethodPut, clonePath+"/sections/"+section, "application/zstd"
	case cloneFinish:
		raw, err := readCloneJSON(body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
		method, path, ctype = http.MethodPost, clonePath+"/finish", "application/json"
	case cloneAbort:
		// The grant ends whatever the target answers: it removes a partial clone by itself.
		rl.dropCloneGrant(cid)
		method, body = http.MethodDelete, nil
	}
	if op == clonePrepare || op == cloneFinish {
		if err := rl.checkCloneGrant(ctx, g); err != nil {
			return nil, err
		}
	}
	if op == clonePrepare {
		defer g.release() // after the clone row below counts for the quota
	}
	tl := rl.getLink(nodeKey{team: g.Team, node: g.TargetNode})
	if tl == nil {
		return nil, &apiclient.Error{Status: http.StatusServiceUnavailable, Code: model.ErrUnavailable,
			Message: "node " + g.TargetNode + " of the clone is offline"}
	}
	var wire *countingReader
	if op == cloneSend {
		wire = &countingReader{r: body}
		body = wire
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://node"+path, body)
	if err != nil {
		return nil, err
	}
	setNodeHeaders(req.Header, g.User, g.Team)
	req.Header.Set(model.HeaderUserEmail, g.Email)
	req.Header.Set(model.CloneGrantHeader, cid)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	start := time.Now()
	resp, err := tl.transport.RoundTrip(req)
	if wire != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		rl.log.Debug("clone section", "clone", cid, "section", section, "from", g.SourceNode, "to", g.TargetNode,
			"wire_bytes", wire.n.Load(), "seconds", time.Since(start).Seconds(), "status", status)
	}
	if err != nil {
		if ctx.Err() == nil {
			rl.log.Debug("clone call to node failed", "node", g.TargetNode, "clone", cid, "err", err)
		}
		return nil, &apiclient.Error{Status: http.StatusBadGateway, Code: model.ErrUnavailable,
			Message: "node " + g.TargetNode + " of the clone did not answer"}
	}
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	switch {
	case op == clonePrepare && ok:
		// The creating clone counts for the quota now, and its creator sees it.
		rl.recordClone(ctx, g.Team, g.TargetNode, cid, g.User, g.Tags)
	case op == cloneFinish && ok:
		rl.recordClone(ctx, g.Team, g.TargetNode, cid, g.User, g.Tags)
		rl.mu.Lock()
		g.finished = true
		rl.mu.Unlock()
		g.release()
	case op == cloneAbort && (ok || resp.StatusCode == http.StatusNotFound):
		if err := rl.store.forgetDen(context.WithoutCancel(ctx), g.Team, g.TargetNode, cid); err != nil {
			rl.log.Warn("forget an aborted clone", "node", g.TargetNode, "clone", cid, "err", err)
		}
	}
	return resp, nil
}

// readCloneJSON reads a JSON object of at most maxCloneJSON bytes.
func readCloneJSON(body io.Reader) ([]byte, error) {
	if body == nil {
		body = http.NoBody
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxCloneJSON+1))
	if err != nil {
		return nil, &apiclient.Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: "cannot read the request body"}
	}
	if len(raw) > maxCloneJSON {
		return nil, &apiclient.Error{Status: http.StatusRequestEntityTooLarge, Code: model.ErrBadRequest, Message: "the request body is too large"}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, &apiclient.Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: "invalid JSON body"}
	}
	return raw, nil
}

// cloneManifest sets clone_id, source, source_node and isolation of a
// CloneManifest body to the values of the grant: the target node trusts
// the relay, not the source node, for them.
func cloneManifest(body io.Reader, g *cloneGrant) (io.Reader, error) {
	raw, err := readCloneJSON(body)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	fields["clone_id"], _ = json.Marshal(g.ID)
	fields["source"], _ = json.Marshal(g.Den)
	fields["source_node"], _ = json.Marshal(g.SourceNode)
	fields["isolation"], _ = json.Marshal(g.Isolation)
	raw, _ = json.Marshal(fields)
	return bytes.NewReader(raw), nil
}

// serveClone serves one node-token clone call: the answer of the target
// node passes through unchanged.
func (rl *Relay) serveClone(w http.ResponseWriter, r *http.Request, op cloneOp) {
	row, ok := rl.nodeCaller(w, r)
	if !ok {
		return
	}
	resp, err := rl.cloneForward(r.Context(), row.TeamID, row.NodeID, r.PathValue("cid"), op, r.PathValue("name"), r.Body)
	if err != nil {
		rl.writeGrantErr(w, err)
		return
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// handleClonePrepare is POST /api/v1/nodes/{id}/clones/{cid}/prepare.
func (rl *Relay) handleClonePrepare(w http.ResponseWriter, r *http.Request) {
	rl.serveClone(w, r, clonePrepare)
}

// handleCloneSection is PUT /api/v1/nodes/{id}/clones/{cid}/sections/{name}.
func (rl *Relay) handleCloneSection(w http.ResponseWriter, r *http.Request) {
	rl.serveClone(w, r, cloneSend)
}

// handleCloneFinish is POST /api/v1/nodes/{id}/clones/{cid}/finish.
func (rl *Relay) handleCloneFinish(w http.ResponseWriter, r *http.Request) {
	rl.serveClone(w, r, cloneFinish)
}

// handleCloneState is GET /api/v1/nodes/{id}/clones/{cid}.
func (rl *Relay) handleCloneState(w http.ResponseWriter, r *http.Request) {
	rl.serveClone(w, r, cloneState)
}

// handleCloneAbort is POST /api/v1/nodes/{id}/clones/{cid}/abort.
func (rl *Relay) handleCloneAbort(w http.ResponseWriter, r *http.Request) {
	rl.serveClone(w, r, cloneAbort)
}

// cloneLocal is a clone call of the host's own node nodeID. It decodes a
// 2xx answer into out (when not nil); another answer is an *apiclient.Error.
func (rl *Relay) cloneLocal(ctx context.Context, nodeID, cid string, op cloneOp, section string, body io.Reader, out any) error {
	key, err := rl.localNode(nodeID)
	if err != nil {
		return err
	}
	resp, err := rl.cloneForward(ctx, key.team, key.node, cid, op, section, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nodeAnswerError(resp)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxCloneJSON)).Decode(out); err != nil {
		return fmt.Errorf("decode the answer of node %s: %w", nodeID, err)
	}
	return nil
}

// nodeAnswerError is the error answer of a node as an *apiclient.Error.
func nodeAnswerError(resp *http.Response) error {
	e := &apiclient.Error{Status: resp.StatusCode, Code: model.ErrUnavailable, Message: fmt.Sprintf("the node answered %d", resp.StatusCode)}
	var eb model.ErrorBody
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&eb) == nil && eb.Error.Code != "" {
		d := eb.Error
		e.Code, e.Message, e.Detail, e.Kind, e.Engine, e.Permission = d.Code, d.Message, d.Detail, d.Kind, d.Engine, d.Permission
	}
	return e
}

func jsonBody(v any) io.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}

// PrepareCloneLocal is the prepare of clone cloneID that the host's own
// node nodeID sends: the target node makes the clone record from m.
func (rl *Relay) PrepareCloneLocal(ctx context.Context, nodeID, cloneID string, m model.CloneManifest) (model.Den, error) {
	var b model.Den
	err := rl.cloneLocal(ctx, nodeID, cloneID, clonePrepare, "", jsonBody(m), &b)
	return b, err
}

// SendCloneLocal streams section of clone cloneID (zstd) from the host's
// own node nodeID to the target node.
func (rl *Relay) SendCloneLocal(ctx context.Context, nodeID, cloneID, section string, body io.Reader) (model.CloneSection, error) {
	var s model.CloneSection
	err := rl.cloneLocal(ctx, nodeID, cloneID, cloneSend, section, body, &s)
	return s, err
}

// FinishCloneLocal finishes clone cloneID of the host's own node nodeID.
func (rl *Relay) FinishCloneLocal(ctx context.Context, nodeID, cloneID string, f model.CloneFinish) (model.Den, error) {
	var b model.Den
	err := rl.cloneLocal(ctx, nodeID, cloneID, cloneFinish, "", jsonBody(f), &b)
	return b, err
}

// CloneStateLocal is the state of clone cloneID on its target node.
func (rl *Relay) CloneStateLocal(ctx context.Context, nodeID, cloneID string) (model.CloneState, error) {
	var s model.CloneState
	err := rl.cloneLocal(ctx, nodeID, cloneID, cloneState, "", nil, &s)
	return s, err
}

// AbortCloneLocal ends clone cloneID: the target node removes the partial clone.
func (rl *Relay) AbortCloneLocal(ctx context.Context, nodeID, cloneID string) error {
	return rl.cloneLocal(ctx, nodeID, cloneID, cloneAbort, "", nil, nil)
}
