package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

func validNodeID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (rl *Relay) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req model.RegisterNodeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.NodeID = strings.TrimSpace(req.NodeID)
	if !validNodeID(req.NodeID) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "node_id must be 1-64 characters of [a-zA-Z0-9_-]")
		return
	}
	if req.Name == "" {
		req.Name = req.NodeID
	}
	if len(req.Name) > 100 || len(req.OS) > 32 || len(req.Arch) > 32 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name, os or arch is too long")
		return
	}
	if len(req.NodeTokens) > 32 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "send at most 32 node tokens")
		return
	}
	ctx := r.Context()
	var team teamRow
	var owner string
	switch {
	case requestToken(r) != "":
		c, ok := rl.authenticate(w, r)
		if !ok {
			return
		}
		if rl.cfg.RequireEmailVerification && !c.user.EmailVerified {
			writeError(w, http.StatusForbidden, codeEmailUnverify, "confirm your email address first")
			return
		}
		if req.TeamID != "" {
			r.Header.Set("X-Knoll-Team", req.TeamID)
		}
		m, ok := rl.resolveTeam(w, r, c)
		if !ok {
			return
		}
		if !isManager(m.Role) {
			writeError(w, http.StatusForbidden, model.ErrForbidden, "only team owners and managers may add nodes")
			return
		}
		team, owner = m.Team, c.user.ID
	case req.Code != "":
		if wait, ok := rl.limiter.allow(clientIP(r)); !ok {
			w.Header().Set("Retry-After", retryAfter(wait))
			writeError(w, http.StatusTooManyRequests, model.ErrUnavailable, "too many attempts, try again later")
			return
		}
		// The creator of the code owns the registration, as the user of a session does.
		id, creator, err := rl.store.consumePairing(ctx, req.Code)
		if errors.Is(err, errNotFound) {
			writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "pairing code is invalid, used or expired")
			return
		}
		if err == nil {
			team, err = rl.store.team(ctx, id)
		}
		if err != nil {
			rl.internal(w, err)
			return
		}
		owner = creator
	default:
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "send a session token or a pairing code")
		return
	}

	token, err := rl.store.registerNode(ctx, team.ID, owner, req, rl.planFor(team).MaxNodes, false)
	if errors.Is(err, errQuota) {
		writeError(w, http.StatusForbidden, model.ErrQuotaExceeded, "the team's node limit is reached")
		return
	}
	if errors.Is(err, errNodeTaken) {
		writeError(w, http.StatusConflict, model.ErrConflict, errNodeTaken.Error())
		return
	}
	if err != nil {
		rl.internal(w, err)
		return
	}
	// The old token of a re-registered node is dead: drop its tunnel.
	if l := rl.getLink(nodeKey{team: team.ID, node: req.NodeID}); l != nil && !l.local {
		rl.removeLink(l)
	}
	rl.log.Info("node registered", "team", team.ID, "node", req.NodeID)
	writeJSON(w, http.StatusOK, model.RegisterNodeResponse{NodeID: req.NodeID, NodeToken: token, TeamID: team.ID, TeamName: team.Name, OwnerID: owner})
}

func (rl *Relay) handleTunnel(w http.ResponseWriter, r *http.Request) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "node token required")
		return
	}
	row, err := rl.store.nodeByToken(r.Context(), strings.TrimSpace(tok))
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "node token is invalid")
		return
	}
	if err != nil {
		rl.internal(w, err)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		rl.log.Debug("tunnel upgrade failed", "node", row.NodeID, "err", err)
		return
	}
	nc := websocket.NetConn(rl.ctx, c, websocket.MessageBinary)
	sess, err := yamux.Client(nc, tunnel.YamuxConfig(rl.log))
	if err != nil {
		nc.Close()
		rl.log.Warn("tunnel session failed", "node", row.NodeID, "err", err)
		return
	}
	open := func(ctx context.Context) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return sess.Open()
	}
	l := newLink(nodeKey{team: row.TeamID, node: row.NodeID}, open, sess.Close, sess.CloseChan())
	if err := rl.addLink(l); err != nil {
		return
	}
	select {
	case <-sess.CloseChan():
	case <-rl.ctx.Done():
		sess.Close()
	}
}

// access is what the permission engine needs about a caller in a team.
type access struct {
	tc    *teamCaller
	rules []model.Rule
}

func (rl *Relay) accessFor(ctx context.Context, tc *teamCaller) (access, error) {
	rules, err := rl.store.rules(ctx, tc.Team.ID)
	return access{tc: tc, rules: rules}, err
}

func (a access) input(res authz.Resource, action string) authz.Input {
	return authz.Input{
		Settings: a.tc.Team.Settings, Rules: a.rules, Resource: res, Action: action,
		Subject: authz.Subject{UserID: a.tc.user.ID, Role: a.tc.Role, Groups: a.tc.Groups},
	}
}

func nodeResource(n nodeRow) authz.Resource {
	return authz.Resource{Kind: authz.KindNode, NodeID: n.NodeID, NodeTags: n.Tags}
}

func denResource(n nodeRow, denID string, m denMeta) authz.Resource {
	return authz.Resource{Kind: authz.KindDen, NodeID: n.NodeID, NodeTags: n.Tags, DenID: denID, DenTags: m.Tags, CreatorID: m.CreatorID}
}

func (a access) can(res authz.Resource, action string) bool {
	return authz.Decide(a.input(res, action))
}

func (a access) allowed(res authz.Resource) []string { return authz.Allowed(a.input(res, "")) }

// isHostNode reports whether node of team is the node of the relay process: its upgrade is the relay upgrade.
func (rl *Relay) isHostNode(team, node string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return rl.localKey != nil && *rl.localKey == nodeKey{team: team, node: node}
}

// nodeAllowed is the caller's actions on n. On the node of the relay process, upgrade needs the relay
// operator role too, because it restarts the relay.
func (rl *Relay) nodeAllowed(ctx context.Context, acc access, n nodeRow) ([]string, error) {
	allowed := acc.allowed(nodeResource(n))
	if !slices.Contains(allowed, model.ActionUpgrade) || !rl.isHostNode(n.TeamID, n.NodeID) {
		return allowed, nil
	}
	op, err := rl.isOperator(ctx, acc.tc.user.ID)
	if err != nil || op {
		return allowed, err
	}
	return slices.DeleteFunc(slices.Clone(allowed), func(a string) bool { return a == model.ActionUpgrade }), nil
}

// hostUpgradeRefusal is the 403 of an upgrade action on the node of the relay process for a caller who is not the operator.
const hostUpgradeRefusal = "This node also runs the relay: upgrading it restarts the relay, so it needs the relay operator role"

func (rl *Relay) summary(n nodeRow, team teamRow, allowed []string) model.NodeSummary {
	s := model.NodeSummary{
		ID: n.NodeID, Ref: n.NodeID, TeamID: team.ID, TeamName: team.Name, Tags: n.Tags, Allowed: allowed,
		Name: n.name(), OS: n.OS, Arch: n.Arch, Via: "relay", LastSeen: n.LastSeen,
	}
	s.Normalize()
	if l := rl.getLink(nodeKey{team: n.TeamID, node: n.NodeID}); l != nil {
		s.Online = true
		s.LastSeen = rl.cfg.Now().UTC()
		if info, _ := l.snapshot(); info != nil {
			if n.DisplayName == "" && info.Name != "" {
				s.Name = info.Name
			}
			s.CopyInfo(*info)
		}
	}
	return s
}

func (rl *Relay) handleNodes(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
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
	out := []model.NodeSummary{}
	for _, n := range rows {
		allowed, err := rl.nodeAllowed(ctx, acc, n)
		if err != nil {
			rl.internal(w, err)
			return
		}
		if !slices.Contains(allowed, model.ActionView) {
			continue
		}
		s := rl.summary(n, tc.Team, allowed)
		if !s.Online {
			if s.Dens.Total, err = rl.store.countDensOn(ctx, n.TeamID, n.NodeID); err != nil {
				rl.internal(w, err)
				return
			}
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Online && !out[j].Online })
	writeJSON(w, http.StatusOK, out)
}

// nodeFor loads a node of the caller's team and checks action on it. Nodes
// the caller may not view answer 404.
func (rl *Relay) nodeFor(w http.ResponseWriter, r *http.Request, tc *teamCaller, action string) (nodeRow, access, bool) {
	acc, err := rl.accessFor(r.Context(), tc)
	if err != nil {
		rl.internal(w, err)
		return nodeRow{}, acc, false
	}
	n, err := rl.store.node(r.Context(), tc.Team.ID, r.PathValue("id"))
	if err == nil && !acc.can(nodeResource(n), model.ActionView) {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no such node")
		return nodeRow{}, acc, false
	}
	if !acc.can(nodeResource(n), action) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not "+action+" this node")
		return nodeRow{}, acc, false
	}
	return n, acc, true
}

func cleanTags(tags []string) ([]string, string) {
	if len(tags) > 16 {
		return nil, "at most 16 tags"
	}
	out := []string{}
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if !authz.ValidTag(t) {
			return nil, "tag " + strconv.Quote(t) + ": 1-32 characters of a-z, 0-9 and -"
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return out, ""
}

func (rl *Relay) handleNodePatch(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	n, acc, ok := rl.nodeFor(w, r, tc, model.ActionManage)
	if !ok {
		return
	}
	var req model.TagsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if len(name) > 100 || strings.ContainsAny(name, "\r\n") {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have at most 100 characters")
			return
		}
		req.Name = &name
		n.DisplayName = name
	}
	if req.Tags != nil {
		tags, msg := cleanTags(*req.Tags)
		if msg != "" {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
			return
		}
		req.Tags = &tags
		n.Tags = tags
	}
	if err := rl.store.updateNode(r.Context(), tc.Team.ID, n.NodeID, req.Name, req.Tags); err != nil {
		rl.internal(w, err)
		return
	}
	allowed, err := rl.nodeAllowed(r.Context(), acc, n)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rl.summary(n, tc.Team, allowed))
}

// handleNodeDelete forgets a registration: with the node token of that
// registration (the node unregisters itself), or as a user with manage.
func (rl *Relay) handleNodeDelete(w http.ResponseWriter, r *http.Request) {
	tok := requestToken(r)
	if tok != "" && !strings.HasPrefix(tok, prefixSession) && !strings.HasPrefix(tok, prefixAPI) {
		row, err := rl.store.nodeByToken(r.Context(), tok)
		if err == nil {
			if row.NodeID != r.PathValue("id") {
				writeError(w, http.StatusForbidden, model.ErrForbidden, "this node token belongs to another node")
				return
			}
			rl.deleteRegistration(w, r, row.TeamID, row.NodeID, "")
			return
		}
		if !errors.Is(err, errNotFound) {
			rl.internal(w, err)
			return
		}
	}
	rl.inTeam(roleAny, func(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
		if n, _, ok := rl.nodeFor(w, r, tc, model.ActionManage); ok {
			rl.deleteRegistration(w, r, tc.Team.ID, n.NodeID, tc.user.ID)
		}
	})(w, r)
}

// deleteRegistration forgets a registration and closes its tunnel. by is
// the user who asked, "" for the node itself.
func (rl *Relay) deleteRegistration(w http.ResponseWriter, r *http.Request, teamID, nodeID, by string) {
	if err := rl.store.deleteNode(r.Context(), teamID, nodeID); err != nil {
		rl.fail(w, err, "no such node")
		return
	}
	key := nodeKey{team: teamID, node: nodeID}
	rl.mu.Lock()
	if rl.localKey != nil && *rl.localKey == key {
		rl.local = nil
	}
	rl.mu.Unlock()
	rl.closeRegistration(key)
	rl.dropEntrancesOf(func(e entranceRow) bool { return e.TeamID == teamID && e.NodeID == nodeID })
	rl.log.Info("node removed", "team", teamID, "node", nodeID, "by", by)
	w.WriteHeader(http.StatusNoContent)
}

// errInvalidDen refuses the answer of a node with a den that is not valid.
var errInvalidDen = errors.New(model.InvalidDen)

// denLookup fetches one den from the node over its link.
func (rl *Relay) denLookup(ctx context.Context, l *link, teamID, denID string) (model.Den, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node/api/v1/dens/"+url.PathEscape(denID), nil)
	if err != nil {
		return model.Den{}, 0, err
	}
	req.Header.Set("X-Knoll-Team", teamID)
	resp, err := l.transport.RoundTrip(req)
	if err != nil {
		return model.Den{}, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return model.Den{}, resp.StatusCode, nil
	}
	var b model.Den
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&b)
	if err == nil && !b.Valid() {
		err = errInvalidDen
	}
	return b, resp.StatusCode, err
}

func (rl *Relay) handleDenPatch(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	n, acc, ok := rl.nodeFor(w, r, tc, model.ActionView)
	if !ok {
		return
	}
	var req model.TagsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Name != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "dens are renamed on their node, not here")
		return
	}
	ctx := r.Context()
	denID := r.PathValue("den")
	meta, err := rl.store.denMeta(ctx, tc.Team.ID, n.NodeID, denID)
	if err != nil && !errors.Is(err, errNotFound) {
		rl.internal(w, err)
		return
	}
	res := denResource(n, denID, meta)
	if !acc.can(res, model.ActionView) {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such den")
		return
	}
	if !acc.can(res, model.ActionManage) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not manage this den")
		return
	}
	l := rl.getLink(nodeKey{team: tc.Team.ID, node: n.NodeID})
	if l == nil {
		writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "node is offline")
		return
	}
	b, status, err := rl.denLookup(ctx, l, tc.Team.ID, denID)
	if err != nil {
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, "node did not answer")
		return
	}
	if status == http.StatusNotFound {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such den")
		return
	}
	if status != http.StatusOK {
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, fmt.Sprintf("node answered %d", status))
		return
	}
	if req.Tags != nil {
		tags, msg := cleanTags(*req.Tags)
		if msg != "" {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
			return
		}
		if err := rl.store.setDenTags(ctx, tc.Team.ID, n.NodeID, denID, tags); err != nil {
			rl.internal(w, err)
			return
		}
		if before := meta.Tags; !slices.Equal(before, tags) {
			if before == nil {
				before = []string{}
			}
			rl.reportActivity(r, tc, model.FeatureActivity, n.NodeID, denID, model.ActivityReport{Action: "den.tags",
				Details: map[string]any{"before": before, "after": tags}})
		}
		meta.Tags = tags
	}
	users, err := rl.store.usersByID(ctx, []string{meta.CreatorID})
	if err != nil {
		rl.internal(w, err)
		return
	}
	enrichDen(&b, acc, n, meta, users)
	writeJSON(w, http.StatusOK, b)
}

func enrichDen(b *model.Den, acc access, n nodeRow, m denMeta, users map[string]model.User) {
	b.Tags = m.Tags
	if b.Tags == nil {
		b.Tags = []string{}
	}
	b.CreatedBy = nil
	if u, ok := users[m.CreatorID]; ok {
		b.CreatedBy = &u
	}
	b.Allowed = acc.allowed(denResource(n, b.ID, m))
}

// reserveDen takes one den slot of the team, or fails with errQuota.
// Reservations are serialized per team, so concurrent creates cannot
// overshoot the limit. release must be called once the create settled.
func (rl *Relay) reserveDen(ctx context.Context, team teamRow) (func(), error) {
	max := rl.planFor(team).MaxDens
	mu := rl.teamLock(team.ID)
	mu.Lock()
	defer mu.Unlock()
	if max > 0 {
		count := func() (int, error) {
			n, err := rl.store.countDens(ctx, team.ID)
			rl.mu.Lock()
			n += rl.inflight[team.ID]
			rl.mu.Unlock()
			return n, err
		}
		n, err := count()
		if err != nil {
			return nil, err
		}
		if n >= max {
			// den_meta can be stale after deletes on the node: ask the nodes once more.
			var wg sync.WaitGroup
			for _, l := range rl.teamLinks(team.ID) {
				wg.Add(1)
				go func() { defer wg.Done(); rl.refresh(ctx, l) }()
			}
			wg.Wait()
			if n, err = count(); err != nil {
				return nil, err
			}
		}
		if n >= max {
			return nil, errQuota
		}
	}
	rl.mu.Lock()
	rl.inflight[team.ID]++
	rl.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			rl.mu.Lock()
			rl.inflight[team.ID]--
			rl.mu.Unlock()
		})
	}, nil
}

// handleProxy serves /api/v1/nodes/{id}/api/v1/... after the permission
// check of docs/ARCHITECTURE.md (Teams, permissions and plans).
func (rl *Relay) handleProxy(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	ctx := r.Context()
	id := r.PathValue("id")
	rest := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/nodes/"+url.PathEscape(id))
	if !strings.HasPrefix(rest, "/api/v1/") {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such endpoint")
		return
	}
	path, err := url.PathUnescape(rest)
	if err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "bad path")
		return
	}
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return
	}
	n, err := rl.store.node(ctx, tc.Team.ID, id)
	if err == nil && !acc.can(nodeResource(n), model.ActionView) {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no such node")
		return
	}

	route := authz.RouteFor(r.Method, path+"?"+r.URL.RawQuery)
	res := nodeResource(n)
	var meta denMeta
	if route.Kind == authz.KindDen {
		meta, err = rl.store.denMeta(ctx, tc.Team.ID, n.NodeID, route.DenID)
		if err != nil && !errors.Is(err, errNotFound) {
			rl.internal(w, err)
			return
		}
		res = denResource(n, route.DenID, meta)
	}
	// The node of the relay process: its upgrade is the relay upgrade, for the relay operator only.
	if route.Kind == authz.KindNode && route.Action == model.ActionUpgrade && rl.isHostNode(tc.Team.ID, n.NodeID) {
		op, err := rl.isOperator(ctx, tc.user.ID)
		if err != nil {
			rl.internal(w, err)
			return
		}
		if !op {
			writeError(w, http.StatusForbidden, model.ErrForbidden, hostUpgradeRefusal)
			return
		}
		if r.Method == http.MethodPost && strings.TrimSuffix(path, "/") == "/api/v1/upgrade" && rl.updateStatus() != nil {
			var req model.UpgradeRequest
			if !decodeOptionalJSON(w, r, &req) {
				return
			}
			rl.upgradeHost(w, r, req, tc.user.ID, "node")
			return
		}
	}
	viewOnly := false
	if !acc.can(res, route.Action) {
		if route.ViewOnlyVNC && acc.can(res, model.ActionView) {
			viewOnly = true
		} else {
			writeError(w, http.StatusForbidden, model.ErrForbidden, fmt.Sprintf("you may not %s this %s", route.Action, route.Kind))
			return
		}
	}
	// A registration without an owner (before schema 3, or a pairing code
	// before 0.2.25): the node knows its owner.
	if route.LinkOwner && (n.RegisteredBy != tc.user.ID && (n.RegisteredBy != "" || !isManager(tc.Role))) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "only the owner of this node (the user who shared it with the team) may do this")
		return
	}

	l := rl.getLink(nodeKey{team: tc.Team.ID, node: n.NodeID})
	if l == nil {
		writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "node is offline")
		return
	}
	if viewOnly {
		rl.serveViewOnlyVNC(w, r, l, tc, rest)
		return
	}

	// Only the create itself: POST /api/v1/clones/check needs create too, but makes nothing.
	creating := r.Method == http.MethodPost && route.Kind == authz.KindNode && route.Action == model.ActionCreate &&
		strings.TrimSuffix(path, "/") == "/api/v1/dens"
	if !deleteOnStopAllowed(w, r, acc, n, l, res, path, creating) {
		return
	}
	att, ok := rl.prepareAttach(w, r, acc, n, l, route, path, creating)
	if !ok {
		return
	}
	if att != nil {
		defer att.finish(ctx)
	}
	var use *useGrant
	if route.SecretUse {
		if use, ok = rl.prepareUse(w, r, acc, n, l, route); !ok {
			return
		}
		defer rl.dropUseGrant(use.id)
	}
	var grant *entranceGrant
	grantKept := false
	if route.EntranceGrant {
		if grant, ok = rl.prepareEntranceGrant(w, r, acc, n, l, route); !ok {
			return
		}
		// A create that the node refused or did not answer leaves no grant.
		defer func() {
			if !grantKept {
				_ = rl.store.deleteEntranceGrant(context.WithoutCancel(ctx), tc.Team.ID, n.NodeID, grant.ID)
			}
		}()
	}
	var clone *cloneStart
	if route.CloneGrant {
		if clone, ok = rl.prepareCloneGrant(w, r, acc, n, l, route, meta); !ok {
			return
		}
		defer clone.end()
	}
	dropEntrance := entranceIDOf(r.Method, path)
	release := func() {}
	// An import creates a den too; its body is the archive, so the JSON checks of a create skip it.
	created := creating || route.Import
	if created {
		rel, err := rl.reserveDen(ctx, tc.Team)
		if errors.Is(err, errQuota) {
			writeError(w, http.StatusForbidden, model.ErrQuotaExceeded, "the team's den limit is reached")
			return
		}
		if err != nil {
			rl.internal(w, err)
			return
		}
		release = rel
		defer release()
	}

	single := route.Kind == authz.KindDen &&
		(r.Method == http.MethodGet && strings.Count(strings.Trim(path, "/"), "/") == 3 ||
			r.Method == http.MethodPost && (strings.HasSuffix(path, "/start") || strings.HasSuffix(path, "/stop") || strings.HasSuffix(path, "/restart")) ||
			r.Method == http.MethodPatch && strings.Count(strings.Trim(path, "/"), "/") == 3)
	rewrite := route.FilterList || route.FilterMetrics || route.FilterEntrances || created || single
	deleting := r.Method == http.MethodDelete && route.Kind == authz.KindDen && route.Action == model.ActionDelete

	modify := func(resp *http.Response) error {
		ok := resp.StatusCode >= 200 && resp.StatusCode < 300
		if deleting && (ok || resp.StatusCode == http.StatusNotFound) {
			if err := rl.forgetDen(ctx, tc.Team.ID, n.NodeID, route.DenID); err != nil {
				return err
			}
		}
		if dropEntrance != "" && (ok || resp.StatusCode == http.StatusNotFound) {
			if err := rl.store.deleteEntranceGrant(ctx, tc.Team.ID, n.NodeID, dropEntrance); err != nil {
				return err
			}
		}
		if grant != nil && ok {
			grantKept = true
		}
		if clone != nil && ok {
			if err := clone.answered(ctx, resp); err != nil {
				return err
			}
		}
		if att != nil && ok && !creating {
			if err := att.apply(ctx, ""); err != nil {
				return err
			}
		}
		if !rewrite || !ok {
			return nil
		}
		if resp.Header.Get("Content-Encoding") != "" {
			return errors.New("node sent an encoded body")
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if err != nil {
			return err
		}
		if (created || single) && invalidDen(body) {
			return errInvalidDen
		}
		if att != nil && creating {
			if err := att.apply(ctx, createdID(body)); err != nil {
				return err
			}
		}
		problem := ""
		switch {
		case route.FilterList:
			var dens []model.Den
			if dens, problem, err = rl.filterList(ctx, acc, n, body); err == nil {
				body, err = json.Marshal(dens)
			}
		case route.FilterMetrics:
			var cur model.MetricsCurrent
			if cur, problem, err = rl.filterMetrics(ctx, acc, n, body); err == nil {
				body, err = json.Marshal(cur)
			}
		case route.FilterEntrances:
			body, err = rl.filterEntrances(ctx, acc, n, body)
		default:
			if r.Method == http.MethodPost && strings.HasSuffix(path, "/stop") && stopDeleted(body) {
				// The node deleted the den when it stopped (delete_on_stop).
				if err := rl.forgetDen(ctx, tc.Team.ID, n.NodeID, route.DenID); err != nil {
					return err
				}
			}
			body, err = rl.enrichOne(ctx, acc, n, body, created)
			if created {
				release()
			}
		}
		if err != nil {
			return err
		}
		resp.Header.Del(model.InvalidDensHeader) // only the relay sets it
		if problem != "" {
			resp.Header.Set(model.InvalidDensHeader, "1")
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}

	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "node"
			pr.Out.URL.Path = path
			pr.Out.URL.RawPath = rest
			byToken := r.Context().Value(portCapKey{}) != nil
			q := pr.Out.URL.Query()
			if !byToken && (q.Has("token") || q.Has("team")) {
				q.Del("token")
				q.Del("team")
				pr.Out.URL.RawQuery = q.Encode()
			}
			rl.nodeHeaders(pr.Out.Header, r, tc)
			setLinkHeaders(pr.Out.Header, tc, n)
			if att != nil {
				pr.Out.Header.Set(secretsGrantHeader, att.grant.ID)
			}
			if use != nil {
				pr.Out.Header.Set(model.SecretUseHeader, use.id)
			}
			if grant != nil {
				pr.Out.Header.Set(model.EntranceGrantHeader, grant.ID)
			}
			if route.PortHTTP {
				keepAppHeaders(pr.Out.Header, pr.In.Header, byToken)
			}
			if clone != nil && clone.grant != nil {
				pr.Out.Header.Set(model.CloneGrantHeader, clone.grant.ID)
			}
			if rewrite || clone != nil {
				pr.Out.Header.Del("Accept-Encoding")
			}
			pr.SetXForwarded()
		},
		Transport:      l.transport,
		FlushInterval:  -1,
		ModifyResponse: modify,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				rl.log.Debug("proxy to node failed", "node", n.NodeID, "err", err)
			}
			msg := "node did not answer"
			if errors.Is(err, errInvalidDen) {
				msg = model.InvalidDen
			}
			writeError(w, http.StatusBadGateway, model.ErrUnavailable, msg)
		},
	}
	rp.ServeHTTP(w, r)
}

// setNodeHeaders drops the caller's credentials and every X-Knoll-*
// header, then sets the relay's own identity headers.
func setNodeHeaders(h http.Header, userID, teamID string) {
	for k := range h {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Knoll-") {
			h.Del(k)
		}
	}
	h.Del("Authorization")
	h.Del("Cookie")
	// The relay authenticated the caller; the node checks no origin.
	h.Del("Origin")
	h.Set("X-Knoll-User", userID)
	h.Set("X-Knoll-Team", teamID)
}

// setLinkHeaders tells the node the caller's role in the team and the owner
// of the node's registration, for GET/POST/DELETE /api/v1/links.
func setLinkHeaders(h http.Header, tc *teamCaller, n nodeRow) {
	h.Set("X-Knoll-Role", string(tc.Role))
	if n.RegisteredBy != "" {
		h.Set("X-Knoll-Link-Owner", n.RegisteredBy)
	}
}

// keepAppHeaders puts back the app's cookies (no relay auth uses them), and
// its Authorization when a port token, not that header, authorized the call.
func keepAppHeaders(out, in http.Header, byToken bool) {
	if c := in.Values("Cookie"); len(c) > 0 {
		out["Cookie"] = c
	}
	if a := in.Get("Authorization"); byToken && a != "" {
		out.Set("Authorization", a)
	}
}

// filterList drops the dens the caller may not view and adds tags,
// creator and allowed actions. It also drops the dens that are not valid:
// problem says so (model.ValidDens).
func (rl *Relay) filterList(ctx context.Context, acc access, n nodeRow, body []byte) (out []model.Den, problem string, err error) {
	var list []model.Den
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, "", fmt.Errorf("decode den list: %w", err)
	}
	list, problem = model.ValidDens(list)
	metas, err := rl.store.denMetas(ctx, acc.tc.Team.ID, n.NodeID)
	if err != nil {
		return nil, "", err
	}
	var creators []string
	for _, m := range metas {
		creators = append(creators, m.CreatorID)
	}
	users, err := rl.store.usersByID(ctx, creators)
	if err != nil {
		return nil, "", err
	}
	out = make([]model.Den, 0, len(list))
	for _, b := range list {
		m, known := metas[b.ID]
		if !known {
			m = denMeta{Tags: []string{}}
			if err := rl.store.recordDen(ctx, acc.tc.Team.ID, n.NodeID, b.ID, ""); err != nil {
				return nil, "", err
			}
		}
		if !acc.can(denResource(n, b.ID, m), model.ActionView) {
			continue
		}
		enrichDen(&b, acc, n, m, users)
		out = append(out, b)
	}
	return out, problem, nil
}

// invalidDen reports whether body is a den that is not valid. An answer without a
// den id is no den.
func invalidDen(body []byte) bool {
	var b model.Den
	return json.Unmarshal(body, &b) == nil && b.ID != "" && !b.Valid()
}

// enrichOne adds tags, creator and allowed actions to one den; on a
// create it first records the caller as the creator.
func (rl *Relay) enrichOne(ctx context.Context, acc access, n nodeRow, body []byte, created bool) ([]byte, error) {
	var b model.Den
	if err := json.Unmarshal(body, &b); err != nil || b.ID == "" {
		if created {
			return nil, fmt.Errorf("decode created den: %v", err)
		}
		return body, nil
	}
	teamID := acc.tc.Team.ID
	if created {
		if err := rl.store.recordDen(ctx, teamID, n.NodeID, b.ID, acc.tc.user.ID); err != nil {
			return nil, err
		}
	}
	m, err := rl.store.denMeta(ctx, teamID, n.NodeID, b.ID)
	if err != nil && !errors.Is(err, errNotFound) {
		return nil, err
	}
	users, err := rl.store.usersByID(ctx, []string{m.CreatorID})
	if err != nil {
		return nil, err
	}
	enrichDen(&b, acc, n, m, users)
	return json.Marshal(b)
}
