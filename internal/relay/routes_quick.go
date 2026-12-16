package relay

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
)

// quickRoute prepares a quick create (req.Quick): the one-click relay link
// of a port, a route with Who link and an idle expiry of one day. done is
// true when it answered: an error, or a new link for the quick route that an
// earlier call of the same user made for the same port.
func (rl *Relay) quickRoute(w http.ResponseWriter, r *http.Request, tc *teamCaller, req model.EntranceRequest) (model.EntranceRequest, bool) {
	if req.Kind != model.EntranceRoute {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "quick needs kind route")
		return req, true
	}
	acc := model.EntranceAccess{}
	if req.Access != nil {
		acc = *req.Access
	}
	acc.Who, acc.IdleExpirySec = model.AccessLink, entrance.QuickIdleExpirySec
	req.Access, req.Mode = &acc, model.ForwardPersistent
	ctx := r.Context()
	t, ok := rl.targetFor(w, ctx, tc, req.Node, req.Den)
	if !ok || !mayExpose(w, t, req.Den, req.Kind, acc.Who) || !rl.entranceAllowed(w, req.Kind, acc.Who) {
		return req, true
	}
	req.Node = t.node.NodeID
	list, err := rl.teamEntrances(ctx, tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return req, true
	}
	for _, e := range list {
		// Only a route that a quick request made: a link route that the user made himself stays as it is.
		if e.Quick && e.Kind == model.EntranceRoute && e.CreatedBy == tc.user.ID && e.NodeID == req.Node && e.DenID == req.Den &&
			e.Port == req.RemotePort && e.Access.Who == model.AccessLink && e.Access.IdleExpirySec > 0 {
			rl.renewQuick(w, r, tc, e, req.Route)
			return req, true
		}
	}
	if req.Name == "" {
		name, ok := rl.denName(w, ctx, tc.Team.ID, req.Node, req.Den)
		if !ok {
			return req, true
		}
		req.Name = quickName(name, req.RemotePort, list)
	}
	return req, false
}

// quickName is "<den>-<port>", with a random end when a route of the
// team has the name.
func quickName(den string, port int, taken []entranceRow) string {
	var b strings.Builder
	for _, c := range strings.ToLower(den) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "app"
	}
	suffix := "-" + strconv.Itoa(port)
	base = strings.TrimRight(base[:min(len(base), 40-len(suffix)-5)], "-") + suffix
	for _, e := range taken {
		if e.Name == base {
			return base + "-" + randomHex(2)
		}
	}
	return base
}

// renewQuick gives the quick route e a new link: it runs again, its idle
// expiry starts again, and route replaces its options when not nil. The
// caller checked the permissions.
func (rl *Relay) renewQuick(w http.ResponseWriter, r *http.Request, tc *teamCaller, e entranceRow, route *model.RouteOptions) {
	ctx := r.Context()
	old := e
	if route != nil {
		opts := entrance.RouteDefaults(route)
		if err := entrance.ValidateRoute(opts); err != nil {
			rl.writeEntranceErr(w, err)
			return
		}
		e.Options, e.IdleTimeoutSec = opts, opts.IdleTimeoutSec
	}
	e.Running = true
	exp := rl.cfg.Now().Add(idleExpiry(e.Access))
	e.Access.ExpiresAt = &exp
	link := randomHex(16)
	e.LinkHash = hashToken(link)
	if err := rl.ensurePort(ctx, e); err != nil {
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, err.Error())
		return
	}
	if err := rl.saveEntrance(ctx, old, e, nil); err != nil {
		rl.writeEntranceErr(w, err)
		return
	}
	rl.resetRun(e.ID)
	rl.dropSessions(e.ID)
	rl.reportEntrance(r, tc, "entrance.access", e)
	out := rl.entranceModel(e, tc.Team, &tc.user.User)
	if out.URL != "" {
		out.Access.Link = out.URL + "?" + routeLinkParam + "=" + link
	}
	writeJSON(w, http.StatusOK, out)
}

func idleExpiry(a model.EntranceAccess) time.Duration {
	return time.Duration(a.IdleExpirySec) * time.Second
}

// touchIdleExpiry moves the expiry of e with an idle expiry to now + the
// idle expiry. It writes at most once in 1/24 of the idle expiry.
func (rl *Relay) touchIdleExpiry(ctx context.Context, e entranceRow) {
	idle := idleExpiry(e.Access)
	if idle <= 0 || e.Ephemeral {
		return
	}
	next := rl.cfg.Now().Add(idle)
	if e.Access.ExpiresAt != nil && next.Sub(*e.Access.ExpiresAt) < idle/24 {
		return
	}
	if err := rl.store.moveExpiry(ctx, e.ID, e.Access, next); err != nil {
		rl.log.Error("idle expiry update failed", "entrance", e.ID, "err", err)
	}
}
