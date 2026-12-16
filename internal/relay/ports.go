package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/portlink"
)

// portGrant is what one port token allows: the HTTP proxy of one den
// port, as its user. Permissions are checked again on every request.
type portGrant struct {
	userID, teamID, nodeID, denID string
	port                          int
}

// portCapKey marks a request that a port token authorized: the app's own
// Authorization header and query then pass to the node.
type portCapKey struct{}

// handlePortURL serves POST /api/v1/port-urls: a link to the HTTP proxy of
// a den port that the caller may use.
func (rl *Relay) handlePortURL(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var req model.PortURLRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Port < 1 || req.Port > 65535 || req.Node == "" || req.Den == "" || strings.ContainsAny(req.Node+req.Den, "/?#") {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "node, den and a port from 1 to 65535 are required")
		return
	}
	if !rl.mayUseDen(w, r.Context(), tc, req.Node, req.Den) {
		return
	}
	g := portGrant{userID: tc.user.ID, teamID: tc.Team.ID, nodeID: req.Node, denID: req.Den, port: req.Port}
	key := strings.Join([]string{g.userID, g.teamID, g.nodeID, g.denID, strconv.Itoa(g.port)}, "/")
	token, expires := rl.ports.Mint(key, g, time.Now())
	u := rl.publicURL(r) + "/p/" + token + "/"
	writeJSON(w, http.StatusOK, model.PortURL{URL: u, BrowserURL: u, ExpiresAt: expires.UTC()})
	rl.reportActivity(r, tc, model.FeatureActivity, req.Node, req.Den, model.ActivityReport{Action: "port_link.create", Target: strconv.Itoa(req.Port),
		Details: map[string]any{"port": req.Port, "expires_at": expires.UTC()}})
}

// mayUseDen answers 404 or 403 and returns false when tc may not use the den.
func (rl *Relay) mayUseDen(w http.ResponseWriter, ctx context.Context, tc *teamCaller, nodeID, denID string) bool {
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return false
	}
	n, err := rl.store.node(ctx, tc.Team.ID, nodeID)
	if err == nil && !acc.can(nodeResource(n), model.ActionView) {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no such node")
		return false
	}
	meta, err := rl.store.denMeta(ctx, tc.Team.ID, n.NodeID, denID)
	if err != nil && !errors.Is(err, errNotFound) {
		rl.internal(w, err)
		return false
	}
	if !acc.can(denResource(n, denID, meta), model.ActionUse) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not use this den")
		return false
	}
	return true
}

// handlePortPath serves /p/<token>/...: the HTTP proxy of one den port,
// authorized by the token, with the permission check of its user.
func (rl *Relay) handlePortPath(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	prefix := "/p/" + token
	if r.URL.Path == prefix {
		portlink.Redirect(w, token)
		return
	}
	g, ok := rl.ports.Use(token, time.Now())
	if !ok {
		portlink.Expired(w)
		return
	}
	user, err := rl.store.userByID(r.Context(), g.userID)
	if err == nil && user.Disabled {
		err = errNotFound
	}
	var m membership
	if err == nil {
		m, err = rl.store.memberOf(r.Context(), g.userID, g.teamID)
	}
	if errors.Is(err, errNotFound) {
		http.Error(w, "This port link is no longer valid.", http.StatusForbidden)
		return
	}
	if err != nil {
		rl.internal(w, err)
		return
	}
	rest := strings.TrimPrefix(r.URL.EscapedPath(), prefix)
	nodePath := fmt.Sprintf("/api/v1/nodes/%s/api/v1/dens/%s/ports/%d/http", url.PathEscape(g.nodeID), url.PathEscape(g.denID), g.port)
	r2 := r.Clone(context.WithValue(r.Context(), portCapKey{}, true))
	r2.URL.RawPath = nodePath + rest
	if r2.URL.Path, err = url.PathUnescape(r2.URL.RawPath); err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "bad path")
		return
	}
	r2.SetPathValue("id", g.nodeID)
	r2.Header.Set("X-Forwarded-Prefix", prefix)
	rl.handleProxy(portlink.Sandboxed(w, r.Header.Get("Origin")), r2, &teamCaller{caller: &caller{user: user}, membership: m})
}
