package relay

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
)

// holdGrace is how long an ephemeral entrance waits for its first hold
// WebSocket (docker.forwardHandshake: "the client must show up").
const holdGrace = 30 * time.Second

// Keys of relay_settings for entrances.
const (
	settingRoutesURL     = "routes_url"
	settingEntranceModes = "entrance_modes"
)

// entranceRuntime is the in-memory state of the relay entrances: the
// ephemeral rows, their holds, and the counters and transports of all rows.
type entranceRuntime struct {
	mu    sync.Mutex
	mem   map[string]*entranceRow  // ephemeral entrances by id
	holds map[string]*entranceHold // open holds by entrance id
	grace map[string]*time.Timer
	run   map[string]*entranceRun
}

// entranceHold is the open hold WebSockets of one entrance. The entrance can
// become persistent while they are open.
type entranceHold struct {
	row   entranceRow // as it was at the first hold: only the ids stay true
	n     int
	ended chan struct{} // closes when the entrance is gone
}

// initLocked makes the maps of the ephemeral entrances. rt.mu is held.
func (rt *entranceRuntime) initLocked() {
	if rt.mem == nil {
		rt.mem, rt.holds, rt.grace = map[string]*entranceRow{}, map[string]*entranceHold{}, map[string]*time.Timer{}
	}
}

func (rt *entranceRuntime) stopGraceLocked(id string) {
	if t := rt.grace[id]; t != nil {
		t.Stop()
		delete(rt.grace, id)
	}
}

// forgetLocked drops the memory of entrance id and ends its holds. rt.mu is held.
func (rt *entranceRuntime) forgetLocked(id string) {
	delete(rt.mem, id)
	rt.stopGraceLocked(id)
	if h := rt.holds[id]; h != nil {
		delete(rt.holds, id)
		close(h.ended)
	}
}

// forgetAllLocked does forgetLocked for the ephemeral and the held entrances
// that match, and returns their ids. gone may read only the ids of a row.
// rt.mu is held.
func (rt *entranceRuntime) forgetAllLocked(gone func(entranceRow) bool) (ids []string) {
	for id, h := range rt.holds {
		if gone(h.row) {
			ids = append(ids, id)
		}
	}
	for id, e := range rt.mem {
		if rt.holds[id] == nil && gone(*e) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		rt.forgetLocked(id)
	}
	return ids
}

// releaseLocked ends one hold of h. When it was the last hold of an ephemeral
// entrance, it forgets the entrance in the same step and reports true. rt.mu is held.
func (rt *entranceRuntime) releaseLocked(id string, h *entranceHold) bool {
	h.n--
	if h.n > 0 || rt.holds[id] != h {
		return false
	}
	delete(rt.holds, id)
	if rt.mem[id] == nil {
		return false
	}
	rt.forgetLocked(id)
	return true
}

// entranceRun is the live state of one entrance.
type entranceRun struct {
	transport *http.Transport // routes: built on first use, dropped on change
	inflight  atomic.Int64
	bytesIn   atomic.Int64 // to the app
	bytesOut  atomic.Int64 // from the app
	flows     atomic.Int64 // UDP flows of relay ports and connect
	mu        sync.Mutex
	errMsg    string                  // the last owner check failure ("" = ok)
	listenErr string                  // relay ports: why the port does not listen
	limit     *model.EntranceLimitHit // the last block of a team limit
}

func (er *entranceRun) setListenError(msg string) {
	er.mu.Lock()
	er.listenErr = msg
	er.mu.Unlock()
}

func (er *entranceRun) setError(msg string) {
	er.mu.Lock()
	er.errMsg = msg
	er.mu.Unlock()
}

func (er *entranceRun) errorMessage() string {
	er.mu.Lock()
	defer er.mu.Unlock()
	if er.errMsg != "" {
		return er.errMsg
	}
	return er.listenErr
}

// runOf returns the live state of id, made on first use.
func (rl *Relay) runOf(id string) *entranceRun {
	rl.entr.mu.Lock()
	defer rl.entr.mu.Unlock()
	if rl.entr.run == nil {
		rl.entr.run = map[string]*entranceRun{}
	}
	er := rl.entr.run[id]
	if er == nil {
		er = &entranceRun{}
		rl.entr.run[id] = er
	}
	return er
}

// resetRun drops the transport of id (its options or target changed).
func (rl *Relay) resetRun(id string) {
	rl.entr.mu.Lock()
	er := rl.entr.run[id]
	rl.entr.mu.Unlock()
	if er == nil {
		return
	}
	er.mu.Lock()
	t := er.transport
	er.transport = nil
	er.mu.Unlock()
	if t != nil {
		t.CloseIdleConnections()
	}
}

// routesURL is the routes host that applies: the stored value, else the flag.
func (rl *Relay) routesURL() string {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.routesStored != "" {
		return rl.routesStored
	}
	return rl.cfg.RoutesURL
}

// entranceModes are the modes the operator allows now.
func (rl *Relay) entranceModes() []string {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.modesStored != nil {
		return slices.Clone(rl.modesStored)
	}
	return slices.Clone(model.DefaultEntranceModes)
}

func (rl *Relay) modeAllowed(kind, who string) bool {
	return slices.Contains(rl.entranceModes(), entranceMode(kind, who))
}

// entranceMode is the operator mode of an entrance: port, connect, or the mode of its Who.
func entranceMode(kind, who string) string {
	switch kind {
	case model.EntranceRelayPort:
		return model.EntranceModePort
	case model.EntranceConnect:
		return model.EntranceModeConnect
	}
	return entrance.AccessMode(who)
}

// exposeAction is the permission that sharing an entrance needs: expose.port
// for a relay port (D4), else the action of its Who.
func exposeAction(kind, who string) string {
	if kind == model.EntranceRelayPort {
		return model.ActionExposePort
	}
	return entrance.AccessAction(who)
}

// hostKey is host:port with the default port of scheme removed, lower case.
func hostKey(scheme, host string) string {
	host = strings.ToLower(host)
	switch {
	case scheme == "http" && strings.HasSuffix(host, ":80"):
		host = strings.TrimSuffix(host, ":80")
	case scheme == "https" && strings.HasSuffix(host, ":443"):
		host = strings.TrimSuffix(host, ":443")
	}
	return host
}

// loadEntranceSettings reads the stored routes URL and modes.
func loadEntranceSettings(st *store) (routes string, modes []string, err error) {
	ctx := context.Background()
	routes, _, err = st.setting(ctx, settingRoutesURL)
	if err != nil {
		return "", nil, err
	}
	v, ok, err := st.setting(ctx, settingEntranceModes)
	if err != nil || !ok {
		return routes, nil, err
	}
	if json.Unmarshal([]byte(v), &modes) != nil {
		modes = nil
	}
	if modes != nil {
		modes = slices.DeleteFunc(modes, func(m string) bool { return !slices.Contains(model.EntranceModes, m) })
	}
	return routes, modes, nil
}

// entranceByID finds an entrance in memory or relay.db.
func (rl *Relay) entranceByID(ctx context.Context, id string) (entranceRow, error) {
	rl.entr.mu.Lock()
	if e := rl.entr.mem[id]; e != nil {
		cp := *e
		rl.entr.mu.Unlock()
		return cp, nil
	}
	rl.entr.mu.Unlock()
	return rl.store.entrance(ctx, id)
}

// entranceNamed finds an entrance of a team by name.
func (rl *Relay) entranceNamed(ctx context.Context, teamID, name string) (entranceRow, error) {
	rl.entr.mu.Lock()
	for _, e := range rl.entr.mem {
		if e.TeamID == teamID && e.Name == name {
			cp := *e
			rl.entr.mu.Unlock()
			return cp, nil
		}
	}
	rl.entr.mu.Unlock()
	return rl.store.entranceByName(ctx, teamID, name)
}

// teamEntrances lists the entrances of a team, stored and in memory, by name.
func (rl *Relay) teamEntrances(ctx context.Context, teamID string) ([]entranceRow, error) {
	out, err := rl.store.entrances(ctx, teamID)
	if err != nil {
		return nil, err
	}
	rl.entr.mu.Lock()
	for _, e := range rl.entr.mem {
		if e.TeamID == teamID {
			out = append(out, *e)
		}
	}
	rl.entr.mu.Unlock()
	slices.SortFunc(out, func(a, b entranceRow) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// routePrefix is the public path of a route, without the trailing slash.
func routePrefix(teamSlug, name string) string { return "/f/" + teamSlug + "/" + name }

// entranceModel is the API view of e.
func (rl *Relay) entranceModel(e entranceRow, team teamRow, owner *model.User) model.Entrance {
	acc := e.Access
	acc.Link, acc.NewLink = "", false
	out := model.Entrance{
		Ref: "r:" + e.ID, ID: e.ID, Kind: e.Kind, Node: e.NodeID, Den: e.DenID, RemotePort: e.Port, Protocol: e.Protocol,
		TeamID: e.TeamID, Name: e.Name, Mode: model.ForwardPersistent, IdleTimeoutSec: e.IdleTimeoutSec,
		Access: &acc, CreatedBy: e.Client, Owner: owner, CreatedAt: e.CreatedAt.UTC(),
	}
	if e.Ephemeral {
		out.Mode = model.ForwardEphemeral
	}
	switch e.Kind {
	case model.EntranceRelayPort:
		out.Port = e.RelayPort
		out.URL = e.Protocol + "://" + net.JoinHostPort(rl.relayPortHost(), strconv.Itoa(e.RelayPort))
	case model.EntranceConnect:
		out.URL = "knoll connect " + team.Slug + "/" + e.Name
	default:
		opts := entrance.RouteDefaults(&e.Options)
		out.Route = &opts
		if origin := rl.routesSpec().origin(e, team.Slug); origin != "" {
			out.URL = origin + routePrefix(team.Slug, e.Name) + "/"
		}
	}
	er := rl.runOf(e.ID)
	out.Flows = int(er.flows.Load())
	out.Limit = er.limitHitShown(rl.cfg.Now())
	out.Connections = int(er.inflight.Load())
	out.BytesIn, out.BytesOut = er.bytesIn.Load(), er.bytesOut.Load()
	out.State, out.Message = rl.entranceState(e, er)
	return out
}

func (rl *Relay) entranceState(e entranceRow, er *entranceRun) (string, string) {
	switch {
	case !e.Running:
		return model.ForwardStopped, ""
	case e.Access.ExpiresAt != nil && !rl.cfg.Now().Before(*e.Access.ExpiresAt):
		return model.ForwardStopped, "expired at " + e.Access.ExpiresAt.UTC().Format(time.RFC3339)
	case !rl.modeAllowed(e.Kind, e.Access.Who):
		return model.ForwardError, modeOffMessage(e.Kind, e.Access.Who)
	}
	if e.Kind == model.EntranceRoute {
		if msg := rl.routeProblem(e); msg != "" {
			return model.ForwardError, msg
		}
	}
	if msg := er.errorMessage(); msg != "" {
		return model.ForwardError, msg
	}
	if rl.getLink(nodeKey{team: e.TeamID, node: e.NodeID}) == nil {
		return model.ForwardWaiting, "node is offline"
	}
	return model.ForwardListening, ""
}

const noRoutesHost = "this relay has no routes host: the relay operator sets one with --routes-url"

// routeProblem is why route e cannot run now: no routes, a shared origin of
// several teams, or no port. "" when it can.
func (rl *Relay) routeProblem(e entranceRow) string {
	off, err := rl.routesOff(context.Background())
	if err != nil {
		return "the relay could not check the routes: " + err.Error()
	}
	if s := rl.routesSpec(); off == "" && s.mode == routesPorts && !s.inRange(e.RelayPort) {
		return noRoutePort(s)
	}
	return off
}

func modeOffMessage(kind, who string) string {
	return "The relay operator turned " + entranceMode(kind, who) + " off"
}

// entranceErr writes an API error with a detail.
func entranceErr(w http.ResponseWriter, status int, code, detail, permission, msg string) {
	writeJSON(w, status, model.ErrorBody{Error: model.ErrorDetail{Code: code, Message: msg, Detail: detail, Permission: permission}})
}

// entranceTarget is the node and den of an entrance, checked for the caller.
type entranceTarget struct {
	acc  access
	node nodeRow
	meta denMeta
}

// targetFor loads the node and den of an entrance for tc. It answers 404
// when tc may not view the den.
func (rl *Relay) targetFor(w http.ResponseWriter, ctx context.Context, tc *teamCaller, nodeID, denID string) (entranceTarget, bool) {
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return entranceTarget{}, false
	}
	n, err := rl.store.node(ctx, tc.Team.ID, nodeID)
	if err == nil && !acc.can(nodeResource(n), model.ActionView) {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no such node")
		return entranceTarget{}, false
	}
	meta, err := rl.store.denMeta(ctx, tc.Team.ID, n.NodeID, denID)
	if err != nil && !errors.Is(err, errNotFound) {
		rl.internal(w, err)
		return entranceTarget{}, false
	}
	t := entranceTarget{acc: acc, node: n, meta: meta}
	if !acc.can(denResource(n, denID, meta), model.ActionView) {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such den")
		return entranceTarget{}, false
	}
	return t, true
}

// mayExpose answers 403 and returns false unless the target allows forward
// and the expose action of the kind and who.
func mayExpose(w http.ResponseWriter, t entranceTarget, denID, kind, who string) bool {
	res := denResource(t.node, denID, t.meta)
	for _, a := range []string{model.ActionForward, exposeAction(kind, who)} {
		if !t.acc.can(res, a) {
			entranceErr(w, http.StatusForbidden, model.ErrForbidden, model.DetailMissingPermission, a,
				fmt.Sprintf("you may not share ports of den %s this way (missing permission %s)", denID, a))
			return false
		}
	}
	return true
}

// resolveAccess turns emails into user ids, and checks users and groups
// against the team.
func (rl *Relay) resolveAccess(ctx context.Context, teamID string, a *model.EntranceAccess) error {
	ids := make([]string, 0, len(a.Users))
	for _, u := range a.Users {
		id := u
		if strings.Contains(u, "@") {
			row, _, err := rl.store.userByEmail(ctx, normalizeEmail(u))
			if errors.Is(err, errNotFound) {
				return badRequestf("no user %s in the team", u)
			}
			if err != nil {
				return err
			}
			id = row.ID
		}
		if _, err := rl.store.memberRole(ctx, rl.store.db, teamID, id); errors.Is(err, errNotFound) {
			return badRequestf("no user %s in the team", u)
		} else if err != nil {
			return err
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	a.Users = ids
	for _, g := range a.Groups {
		if _, err := rl.store.group(ctx, teamID, g); errors.Is(err, errNotFound) {
			return badRequestf("no group %s in the team", g)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// apiErr is a 400 that the entrance handlers write as is.
type apiErr struct{ msg string }

func (e *apiErr) Error() string { return e.msg }

func badRequestf(format string, args ...any) error { return &apiErr{msg: fmt.Sprintf(format, args...)} }

// writeEntranceErr writes err of the entrance package, a 400, or a 500.
func (rl *Relay) writeEntranceErr(w http.ResponseWriter, err error) {
	var ee *entrance.Error
	var ae *apiErr
	switch {
	case errors.As(err, &ee):
		writeJSON(w, ee.Status, model.ErrorBody{Error: ee.ErrorDetail})
	case errors.As(err, &ae):
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, ae.msg)
	case errors.Is(err, errEntranceTaken):
		writeError(w, http.StatusConflict, model.ErrConflict, err.Error())
	default:
		rl.fail(w, err, "no such entrance")
	}
}

// denName asks the node for the name of a den. It answers 503 or 404
// and returns false when the node is offline or has no such den.
func (rl *Relay) denName(w http.ResponseWriter, ctx context.Context, teamID, nodeID, denID string) (string, bool) {
	l := rl.getLink(nodeKey{team: teamID, node: nodeID})
	if l == nil {
		writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "node is offline: the relay needs it to check the den name")
		return "", false
	}
	b, status, err := rl.denLookup(ctx, l, teamID, denID)
	switch {
	case err != nil:
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, "node did not answer")
		return "", false
	case status == http.StatusNotFound:
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such den")
		return "", false
	case status != http.StatusOK:
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, fmt.Sprintf("node answered %d", status))
		return "", false
	}
	return b.Name, true
}

// ensurePort enables the target port (TCP or UDP) on the node as the owner
// when it is not enabled. An offline node is skipped: the entrance waits for it.
func (rl *Relay) ensurePort(ctx context.Context, e entranceRow) error {
	l := rl.getLink(nodeKey{team: e.TeamID, node: e.NodeID})
	if l == nil {
		return nil
	}
	if e.Protocol == model.PortProtocolUDP {
		// An old node ignores ?protocol=udp and enables TCP (C5).
		if info, _ := l.snapshot(); info != nil && !model.HasFeature(info.Version, info.APIFeatures, model.FeatureUDP) {
			return fmt.Errorf("the node needs Knoll v%s for UDP", model.NodeFeatureSince[model.FeatureUDP])
		}
	}
	base := "http://node/api/v1/dens/" + url.PathEscape(e.DenID) + "/ports"
	call := func(method, u string, body io.Reader) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, u, body)
		if err != nil {
			return nil, err
		}
		setNodeHeaders(req.Header, e.CreatedBy, e.TeamID)
		req.Header.Set(model.HeaderClient, e.Kind)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return l.transport.RoundTrip(req)
	}
	resp, err := call(http.MethodGet, base, nil)
	if err != nil {
		return err
	}
	var ports []model.Port
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ports)
	resp.Body.Close()
	if err == nil && resp.StatusCode == http.StatusOK {
		for _, p := range ports {
			proto := p.Protocol
			if proto == "" {
				proto = model.PortProtocolTCP
			}
			if p.Port == e.Port && p.Enabled && proto == e.Protocol {
				return nil
			}
		}
	}
	put := base + "/" + strconv.Itoa(e.Port)
	if e.Protocol == model.PortProtocolUDP {
		put += "?protocol=udp"
	}
	resp, err = call(http.MethodPut, put, strings.NewReader(`{}`))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var eb model.ErrorBody
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&eb)
		return fmt.Errorf("enable port %d/%s on the node: %d %s", e.Port, e.Protocol, resp.StatusCode, eb.Error.Message)
	}
	return nil
}

// handleEntrances is GET /api/v1/teams/{team}/entrances.
func (rl *Relay) handleEntrances(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	q := r.URL.Query()
	f := entrance.FilterFromQuery(q)
	list, err := rl.listEntrances(r.Context(), tc, f)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// listEntrances is the entrances of the team of tc whose den tc may view.
func (rl *Relay) listEntrances(ctx context.Context, tc *teamCaller, f entrance.Filter) (model.EntranceList, error) {
	out := model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}}
	rows, err := rl.teamEntrances(ctx, tc.Team.ID)
	if err != nil {
		return out, err
	}
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		return out, err
	}
	nodes := map[string]*nodeRow{}
	var userIDs []string
	for _, e := range rows {
		userIDs = append(userIDs, e.CreatedBy)
	}
	users, err := rl.store.usersByID(ctx, userIDs)
	if err != nil {
		return out, err
	}
	for _, e := range rows {
		n, seen := nodes[e.NodeID]
		if !seen {
			if row, err := rl.store.node(ctx, tc.Team.ID, e.NodeID); err == nil && acc.can(nodeResource(row), model.ActionView) {
				n = &row
			}
			nodes[e.NodeID] = n
		}
		if n == nil {
			continue
		}
		meta, err := rl.store.denMeta(ctx, tc.Team.ID, e.NodeID, e.DenID)
		if err != nil && !errors.Is(err, errNotFound) {
			return out, err
		}
		if !acc.can(denResource(*n, e.DenID, meta), model.ActionView) {
			continue
		}
		var owner *model.User
		if u, ok := users[e.CreatedBy]; ok {
			owner = &u
		}
		out.Entrances = append(out.Entrances, rl.entranceModel(e, tc.Team, owner))
	}
	out.Entrances = f.Apply(out.Entrances)
	return out, nil
}

// handleEntranceCreate is POST /api/v1/teams/{team}/entrances.
func (rl *Relay) handleEntranceCreate(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var req model.EntranceRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	rl.createEntrance(w, r, tc, req)
}

func (rl *Relay) createEntrance(w http.ResponseWriter, r *http.Request, tc *teamCaller, req model.EntranceRequest) {
	ctx := r.Context()
	if req.Quick {
		var done bool
		if req, done = rl.quickRoute(w, r, tc, req); done {
			return
		}
	}
	entrance.Defaults(&req)
	if err := entrance.Validate(req); err != nil {
		rl.writeEntranceErr(w, err)
		return
	}
	acc, ok := createAccess(w, req)
	if !ok {
		return
	}
	var opts model.RouteOptions
	idle := req.IdleTimeoutSec
	if req.Kind == model.EntranceRoute {
		opts = entrance.RouteDefaults(req.Route)
		if req.IdleTimeoutSec != 0 && (req.Route == nil || req.Route.IdleTimeoutSec == 0) {
			opts.IdleTimeoutSec = req.IdleTimeoutSec
		}
		if err := entrance.ValidateRoute(opts); err != nil {
			rl.writeEntranceErr(w, err)
			return
		}
		idle = opts.IdleTimeoutSec
	} else if idle == 0 {
		idle = relayTCPIdle
		if req.Protocol == model.PortProtocolUDP {
			idle = relayUDPIdle
		}
	}
	if idle < 0 || idle > 86400 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "idle_timeout_sec: want 1 to 86400")
		return
	}
	if err := entrance.ValidateAccess(acc, rl.cfg.Now()); err != nil {
		rl.writeEntranceErr(w, err)
		return
	}
	if acc.IdleExpirySec > 0 {
		exp := rl.cfg.Now().Add(idleExpiry(acc))
		acc.ExpiresAt = &exp
	}
	if err := rl.resolveAccess(ctx, tc.Team.ID, &acc); err != nil {
		rl.writeEntranceErr(w, err)
		return
	}
	t, ok := rl.targetFor(w, ctx, tc, req.Node, req.Den)
	if !ok || !mayExpose(w, t, req.Den, req.Kind, acc.Who) || !rl.entranceAllowed(w, req.Kind, acc.Who) {
		return
	}
	if acc.Who == model.AccessPublic {
		name, ok := rl.denName(w, ctx, tc.Team.ID, t.node.NodeID, req.Den)
		if !ok {
			return
		}
		if req.Confirm != name {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "type the den name to make it public")
			return
		}
	}
	e := entranceRow{
		ID: "re_" + randomHex(6), TeamID: tc.Team.ID, Kind: req.Kind, Name: req.Name, NodeID: t.node.NodeID, DenID: req.Den,
		Port: req.RemotePort, Protocol: req.Protocol, RelayPort: req.Port, Running: true, IdleTimeoutSec: idle, Access: acc, Options: opts,
		CreatedBy: tc.user.ID, Client: entranceClient(req.CreatedBy, r), CreatedAt: rl.cfg.Now(), Ephemeral: req.Mode == model.ForwardEphemeral,
		Quick: req.Quick,
	}
	link := ""
	if acc.Who == model.AccessLink {
		link = randomHex(16)
		e.LinkHash = hashToken(link)
	}
	if err := rl.ensurePort(ctx, e); err != nil {
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, err.Error())
		return
	}
	if e.Kind == model.EntranceRelayPort {
		if _, _, err := rl.allocRelayPort(ctx, &e); err != nil {
			rl.writeEntranceErr(w, err)
			return
		}
		if e.Name == "" {
			e.Name = "port-" + strconv.Itoa(e.RelayPort)
		}
	}
	if err := rl.saveNewEntrance(ctx, e); err != nil {
		rl.forgetRelayPort(e.ID)
		rl.writeEntranceErr(w, err)
		return
	}
	rl.syncRelayPort(e)
	if err := rl.assignRoutePort(ctx, &e); err != nil {
		rl.log.Error("routes port", "entrance", e.ID, "err", err)
	}
	out := rl.entranceModel(e, tc.Team, &tc.user.User)
	if link != "" && out.URL != "" {
		out.Access.Link = out.URL + "?knoll_link=" + link
	}
	rl.reportEntrance(r, tc, "entrance.create", e)
	writeJSON(w, http.StatusCreated, out)
}

// kindAccessError is why who does not fit an entrance of kind, or "".
func kindAccessError(kind, who string) string {
	switch {
	case kind == model.EntranceRelayPort && who != model.AccessPublic:
		return "a relay port is public: it carries raw TCP or UDP with no login. Use allow_ips and expires_at, or a connect entrance"
	case kind == model.EntranceConnect && who != model.AccessTeam && who != model.AccessUsers:
		return "a connect entrance is for team members after login: who must be team or users"
	}
	return ""
}

// createAccess checks the kind-specific fields of a create and returns its
// access: a route takes team, users, link or public; a relay port public
// only (C2); connect team or users only.
func createAccess(w http.ResponseWriter, req model.EntranceRequest) (model.EntranceAccess, bool) {
	fail := func(msg string) (model.EntranceAccess, bool) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return model.EntranceAccess{}, false
	}
	if req.Name == "" && req.Kind != model.EntranceRelayPort {
		return fail("a " + req.Kind + " entrance needs a name: 1 to 40 characters of a-z, 0-9 and -")
	}
	if req.Bind != "" || req.ListenNode != "" || req.ListenDen != "" || req.OwnerPID != 0 {
		return fail("a relay entrance takes no bind, listen den or owner_pid")
	}
	acc := model.EntranceAccess{Who: model.AccessTeam}
	if req.Kind == model.EntranceRelayPort {
		acc.Who = model.AccessPublic
	}
	if req.Access != nil {
		acc = *req.Access
		acc.Link, acc.NewLink = "", false
	}
	switch req.Kind {
	case model.EntranceRoute:
		if req.Protocol != model.PortProtocolTCP {
			return fail("a route needs a TCP port")
		}
		if req.Port != 0 {
			return fail("a route takes no port")
		}
	case model.EntranceRelayPort:
		if req.Route != nil {
			return fail("a relay port takes no route options")
		}
	case model.EntranceConnect:
		if req.Port != 0 || req.Route != nil {
			return fail("a connect entrance takes no port or route options")
		}
	default:
		return fail(fmt.Sprintf("kind %s needs a newer Knoll on the relay", req.Kind))
	}
	if msg := kindAccessError(req.Kind, acc.Who); msg != "" {
		return fail(msg)
	}
	return acc, true
}

// entranceClient is the client of a create: created_by of the request
// (ui, cli, mcp), else the X-Knoll-Client header.
func entranceClient(v string, r *http.Request) string {
	if c := cleanClientName(v); c != "" {
		return c
	}
	if c := cleanClientName(r.Header.Get(model.HeaderClient)); c != "" {
		return c
	}
	return "api"
}

// entranceAllowed answers 409 for a route without a routes host and 403
// when the operator turned the mode of the entrance off.
func (rl *Relay) entranceAllowed(w http.ResponseWriter, kind, who string) bool {
	if kind == model.EntranceRoute {
		off, err := rl.routesOff(context.Background())
		if err != nil {
			rl.internal(w, err)
			return false
		}
		if off != "" {
			writeError(w, http.StatusConflict, model.ErrConflict, off)
			return false
		}
	}
	if !rl.modeAllowed(kind, who) {
		entranceErr(w, http.StatusForbidden, model.ErrForbidden, model.DetailModeOff, "", modeOffMessage(kind, who))
		return false
	}
	return true
}

// saveNewEntrance stores e, or keeps it in memory with the hold grace when
// it is ephemeral. A taken name (stored or in memory) is errEntranceTaken.
func (rl *Relay) saveNewEntrance(ctx context.Context, e entranceRow) error {
	rl.entr.mu.Lock()
	defer rl.entr.mu.Unlock()
	for _, m := range rl.entr.mem {
		if m.TeamID == e.TeamID && m.Name == e.Name {
			return errEntranceTaken
		}
	}
	if !e.Ephemeral {
		return rl.store.insertEntrance(ctx, e)
	}
	if _, err := rl.store.entranceByName(ctx, e.TeamID, e.Name); err == nil {
		return errEntranceTaken
	} else if !errors.Is(err, errNotFound) {
		return err
	}
	rl.entr.initLocked()
	cp := e
	rl.entr.mem[e.ID] = &cp
	rl.startGraceLocked(e.ID)
	return nil
}

// startGraceLocked removes the ephemeral entrance id when no hold comes
// within holdGrace. rl.entr.mu is held.
func (rl *Relay) startGraceLocked(id string) {
	rl.entr.stopGraceLocked(id)
	rl.entr.grace[id] = time.AfterFunc(holdGrace, func() { rl.dropUnheld(id) })
}

// dropEntrance forgets an entrance: relay.db or memory, its holds, its
// sessions and its transport.
func (rl *Relay) dropEntrance(ctx context.Context, id string) error {
	rl.entr.mu.Lock()
	if rl.entr.mem[id] == nil {
		if err := rl.store.deleteEntrance(ctx, id); err != nil {
			rl.entr.mu.Unlock()
			return err
		}
	}
	rl.entr.forgetLocked(id)
	rl.entr.mu.Unlock()
	rl.stopEntrance(id)
	return nil
}

// dropUnheld forgets the ephemeral entrance id when it has no hold.
func (rl *Relay) dropUnheld(id string) {
	rl.entr.mu.Lock()
	if rl.entr.mem[id] == nil || rl.entr.holds[id] != nil {
		rl.entr.mu.Unlock()
		return
	}
	rl.entr.forgetLocked(id)
	rl.entr.mu.Unlock()
	rl.stopEntrance(id)
}

// dropEntrancesOf forgets the ephemeral and the held entrances of a removed node, team
// or user. relay.db deletes the stored rows itself. gone may read only the ids of a row.
func (rl *Relay) dropEntrancesOf(gone func(entranceRow) bool) {
	rl.entr.mu.Lock()
	ids := rl.entr.forgetAllLocked(gone)
	rl.entr.mu.Unlock()
	for _, id := range ids {
		rl.stopEntrance(id)
	}
}

// forgetDen deletes what the relay keeps of a den: its entrances and its rows.
// It is one step under the lock: a mode change can move no entrance of the den
// between memory and relay.db meanwhile. The holds end also when the delete of
// the rows fails, because the den is gone.
func (rl *Relay) forgetDen(ctx context.Context, teamID, nodeID, denID string) error {
	rl.entr.mu.Lock()
	ids := rl.entr.forgetAllLocked(func(e entranceRow) bool {
		return e.TeamID == teamID && e.NodeID == nodeID && e.DenID == denID
	})
	err := rl.store.forgetDen(ctx, teamID, nodeID, denID)
	rl.entr.mu.Unlock()
	for _, id := range ids {
		rl.stopEntrance(id)
	}
	return err
}

// stopEntrance ends the live state of a forgotten entrance: its relay port,
// its transport and its sessions.
func (rl *Relay) stopEntrance(id string) {
	rl.stopRelayPort(id)
	rl.resetRun(id)
	rl.entr.mu.Lock()
	delete(rl.entr.run, id)
	rl.entr.mu.Unlock()
	rl.dropSessions(id)
}

// entranceOf finds the entrance id of the team of tc, with the caller's
// view check. It answers 404 and returns false when there is none.
func (rl *Relay) entranceOf(w http.ResponseWriter, r *http.Request, tc *teamCaller, id string) (entranceRow, entranceTarget, bool) {
	e, err := rl.entranceByID(r.Context(), id)
	if err == nil && e.TeamID != tc.Team.ID {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no such entrance")
		return entranceRow{}, entranceTarget{}, false
	}
	t, ok := rl.targetFor(w, r.Context(), tc, e.NodeID, e.DenID)
	return e, t, ok
}

// handleEntranceGet is GET /api/v1/teams/{team}/entrances/{id}.
func (rl *Relay) handleEntranceGet(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	rl.getEntrance(w, r, tc, r.PathValue("id"))
}

func (rl *Relay) getEntrance(w http.ResponseWriter, r *http.Request, tc *teamCaller, id string) {
	e, _, ok := rl.entranceOf(w, r, tc, id)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, rl.entranceModel(e, tc.Team, rl.ownerOf(r.Context(), e)))
}

func (rl *Relay) ownerOf(ctx context.Context, e entranceRow) *model.User {
	users, err := rl.store.usersByID(ctx, []string{e.CreatedBy})
	if u, ok := users[e.CreatedBy]; err == nil && ok {
		return &u
	}
	return nil
}

// handleEntrancePatch is PATCH /api/v1/teams/{team}/entrances/{id}.
func (rl *Relay) handleEntrancePatch(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var p model.EntrancePatch
	if !decodeJSON(w, r, &p) {
		return
	}
	rl.patchEntrance(w, r, tc, r.PathValue("id"), p)
}

func (rl *Relay) patchEntrance(w http.ResponseWriter, r *http.Request, tc *teamCaller, id string, p model.EntrancePatch) {
	ctx := r.Context()
	e, t, ok := rl.entranceOf(w, r, tc, id)
	if !ok || !mayExpose(w, t, e.DenID, e.Kind, e.Access.Who) {
		return
	}
	if p.Port != nil || p.Bind != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "a relay entrance takes no change of port or bind: remove it and make a new one")
		return
	}
	if p.Route != nil && e.Kind != model.EntranceRoute {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "only a route takes route options")
		return
	}
	if p.Mode != nil && *p.Mode != model.ForwardEphemeral && *p.Mode != model.ForwardPersistent {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "mode: want ephemeral or persistent")
		return
	}
	old := e
	if p.Running != nil {
		e.Running = *p.Running
	}
	link := ""
	accessChanged := false
	if p.Access != nil {
		acc := *p.Access
		acc.Link, acc.NewLink = "", false
		if err := entrance.ValidateAccess(acc, rl.cfg.Now()); err != nil {
			rl.writeEntranceErr(w, err)
			return
		}
		if err := rl.resolveAccess(ctx, tc.Team.ID, &acc); err != nil {
			rl.writeEntranceErr(w, err)
			return
		}
		if msg := kindAccessError(e.Kind, acc.Who); msg != "" {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
			return
		}
		if acc.Who != e.Access.Who && (!mayExpose(w, t, e.DenID, e.Kind, acc.Who) || !rl.entranceAllowed(w, e.Kind, acc.Who)) {
			return
		}
		if acc.Who == model.AccessPublic && e.Access.Who != model.AccessPublic {
			name, ok := rl.denName(w, ctx, tc.Team.ID, e.NodeID, e.DenID)
			if !ok {
				return
			}
			if p.Confirm != name {
				writeError(w, http.StatusBadRequest, model.ErrBadRequest, "type the den name to make it public")
				return
			}
		}
		switch {
		case acc.Who != model.AccessLink:
			e.LinkHash = ""
		case p.Access.NewLink || e.LinkHash == "":
			link = randomHex(16)
			e.LinkHash = hashToken(link)
		}
		e.Access = acc
		accessChanged = true
	}
	if e.Access.IdleExpirySec > 0 && (accessChanged || p.Running != nil && *p.Running) {
		exp := rl.cfg.Now().Add(idleExpiry(e.Access))
		e.Access.ExpiresAt = &exp
	}
	if p.Route != nil {
		opts := entrance.RouteDefaults(p.Route)
		if err := entrance.ValidateRoute(opts); err != nil {
			rl.writeEntranceErr(w, err)
			return
		}
		e.Options = opts
		e.IdleTimeoutSec = opts.IdleTimeoutSec
	}
	if p.IdleTimeoutSec != nil {
		if *p.IdleTimeoutSec < 1 || *p.IdleTimeoutSec > 86400 {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "idle_timeout_sec: want 1 to 86400")
			return
		}
		e.IdleTimeoutSec, e.Options.IdleTimeoutSec = *p.IdleTimeoutSec, *p.IdleTimeoutSec
	}
	if p.Mode != nil {
		e.Ephemeral = *p.Mode == model.ForwardEphemeral
	}
	if err := rl.saveEntrance(ctx, old, e); err != nil {
		rl.writeEntranceErr(w, err)
		return
	}
	rl.resetRun(e.ID)
	if accessChanged || !e.Running {
		rl.dropSessions(e.ID)
	}
	rl.syncRelayPort(e)
	if accessChanged {
		rl.reportEntrance(r, tc, "entrance.access", e)
	}
	if p.Running != nil && *p.Running != old.Running {
		action := "entrance.stop"
		if e.Running {
			action = "entrance.start"
		}
		rl.reportEntrance(r, tc, action, e)
	}
	out := rl.entranceModel(e, tc.Team, rl.ownerOf(ctx, e))
	if link != "" && out.URL != "" {
		out.Access.Link = out.URL + "?knoll_link=" + link
	}
	writeJSON(w, http.StatusOK, out)
}

// saveEntrance writes a changed entrance, and moves it between memory and
// relay.db when its mode changes.
func (rl *Relay) saveEntrance(ctx context.Context, old, e entranceRow) error {
	if !old.Ephemeral && !e.Ephemeral {
		return rl.store.updateEntrance(ctx, e)
	}
	// One step under the lock: a removal at the same time sees the entrance in one place.
	rl.entr.mu.Lock()
	defer rl.entr.mu.Unlock()
	if old.Ephemeral && rl.entr.mem[e.ID] == nil {
		return errNotFound
	}
	if !e.Ephemeral {
		// Its holds stay open, but they no longer keep it.
		if err := rl.store.insertEntrance(ctx, e); err != nil {
			return err
		}
		delete(rl.entr.mem, e.ID)
		rl.entr.stopGraceLocked(e.ID)
		return nil
	}
	if !old.Ephemeral {
		if err := rl.store.deleteEntrance(ctx, e.ID); err != nil {
			return err
		}
		rl.entr.initLocked()
		if rl.entr.holds[e.ID] == nil {
			rl.startGraceLocked(e.ID)
		}
	}
	cp := e
	rl.entr.mem[e.ID] = &cp
	return nil
}

// handleEntranceDelete is DELETE /api/v1/teams/{team}/entrances/{id}.
func (rl *Relay) handleEntranceDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	rl.deleteEntrance(w, r, tc, r.PathValue("id"))
}

func (rl *Relay) deleteEntrance(w http.ResponseWriter, r *http.Request, tc *teamCaller, id string) {
	e, t, ok := rl.entranceOf(w, r, tc, id)
	if !ok || !mayExpose(w, t, e.DenID, e.Kind, e.Access.Who) {
		return
	}
	if err := rl.dropEntrance(r.Context(), e.ID); err != nil {
		rl.fail(w, err, "no such entrance")
		return
	}
	rl.reportEntrance(r, tc, "entrance.remove", e)
	w.WriteHeader(http.StatusNoContent)
}

// handleEntranceHold is GET /api/v1/teams/{team}/entrances/{id}/hold: a
// WebSocket that keeps an ephemeral entrance until the last hold closes. When the
// entrance goes in another way, each hold closes with status 1000, as on a node.
func (rl *Relay) handleEntranceHold(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	e, _, ok := rl.entranceOf(w, r, tc, r.PathValue("id"))
	if !ok {
		return
	}
	if !e.Ephemeral {
		writeError(w, http.StatusConflict, model.ErrConflict, "this entrance is persistent: it needs no hold")
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	const reason = "the entrance ended"
	h := rl.openHold(rl.ctx, e)
	if h == nil {
		c.Close(websocket.StatusNormalClosure, reason)
		return
	}
	ctx := c.CloseRead(rl.ctx)
	select {
	case <-ctx.Done():
	case <-h.ended:
		c.Close(websocket.StatusNormalClosure, reason)
	}
	if rl.releaseHold(e.ID, h) {
		rl.reportEntrance(r, tc, "entrance.remove", e)
	}
}

// openHold adds a hold to entrance e. It returns nil when e is gone.
func (rl *Relay) openHold(ctx context.Context, e entranceRow) *entranceHold {
	rl.entr.mu.Lock()
	defer rl.entr.mu.Unlock()
	if rl.entr.mem[e.ID] == nil {
		// Gone, or persistent since the caller read it.
		if _, err := rl.store.entrance(ctx, e.ID); errors.Is(err, errNotFound) {
			return nil
		}
	}
	rl.entr.stopGraceLocked(e.ID)
	h := rl.entr.holds[e.ID]
	if h == nil {
		h = &entranceHold{row: e, ended: make(chan struct{})}
		rl.entr.holds[e.ID] = h
	}
	h.n++
	return h
}

// releaseHold ends one hold of h. It reports whether the entrance went with
// it: h was the last hold of an ephemeral entrance.
func (rl *Relay) releaseHold(id string, h *entranceHold) bool {
	rl.entr.mu.Lock()
	gone := rl.entr.releaseLocked(id, h)
	rl.entr.mu.Unlock()
	if gone {
		rl.stopEntrance(id)
	}
	return gone
}

// reportEntrance sends an entrance.* action to the activity log of the
// target den, on nodes with the entrances feature.
func (rl *Relay) reportEntrance(r *http.Request, tc *teamCaller, action string, e entranceRow) {
	details := map[string]any{"kind": e.Kind, "protocol": e.Protocol, "name": e.Name, "who": e.Access.Who, "running": e.Running}
	rl.reportActivity(r, tc, model.FeatureEntrances, e.NodeID, e.DenID,
		model.ActivityReport{Action: action, Target: strconv.Itoa(e.Port), Details: details})
}

// The relay listener side of /api/v1/entrances: the relay entrances of the
// team (X-Knoll-Team, else the first team) with refs r:<id>, and the den
// entrances of its nodes with refs n:<node id>:<id>.

// anyRef splits a ref of the relay listener. nodeID is "" for r:<id>.
func anyRef(w http.ResponseWriter, ref string) (nodeID, id string, ok bool) {
	kind, id, err := entrance.ParseRef(ref)
	if err == nil && kind == model.EntranceDen {
		if nodeID, id, ok = strings.Cut(id, ":"); !ok || nodeID == "" || id == "" {
			err = &entrance.Error{Status: http.StatusBadRequest, ErrorDetail: model.ErrorDetail{Code: model.ErrBadRequest,
				Message: fmt.Sprintf("entrance ref %q: want n:<node id>:<id>", ref)}}
		}
	} else if err == nil && kind != model.EntranceRoute {
		err = &entrance.Error{Status: http.StatusBadRequest, ErrorDetail: model.ErrorDetail{Code: model.ErrBadRequest,
			Message: "the relay has relay entrances (r:<id>) and den entrances (n:<node id>:<id>) only"}}
	}
	if err != nil {
		var ee *entrance.Error
		errors.As(err, &ee)
		writeJSON(w, ee.Status, model.ErrorBody{Error: ee.ErrorDetail})
		return "", "", false
	}
	return nodeID, id, true
}

// handleAnyEntrances is GET /api/v1/entrances.
func (rl *Relay) handleAnyEntrances(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	q := r.URL.Query()
	f := entrance.FilterFromQuery(q)
	list := model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}}
	if f.ListenDen == "" {
		var err error
		if list, err = rl.listEntrances(r.Context(), tc, f); err != nil {
			rl.internal(w, err)
			return
		}
	}
	if f.WantsKind(model.EntranceDen) {
		dens, errs, err := rl.nodeEntrances(r, tc)
		if err != nil {
			rl.internal(w, err)
			return
		}
		list.Entrances = append(list.Entrances, f.Apply(dens)...)
		list.Errors = append(list.Errors, errs...)
	}
	writeJSON(w, http.StatusOK, list)
}

// nodeEntrances lists the den entrances of the team nodes that are online
// and have the entrances feature, as the caller may view them. An offline node
// adds an error, and so does a node that did not answer its first poll: its version is not known.
func (rl *Relay) nodeEntrances(r *http.Request, tc *teamCaller) ([]model.Entrance, []model.EntranceListError, error) {
	ctx := r.Context()
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		return nil, nil, err
	}
	nodes, err := rl.store.nodes(ctx, tc.Team.ID)
	if err != nil {
		return nil, nil, err
	}
	type result struct {
		list []model.Entrance
		err  error
	}
	results := make([]*result, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		l := rl.getLink(nodeKey{team: tc.Team.ID, node: n.NodeID})
		if !acc.can(nodeResource(n), model.ActionView) {
			continue
		}
		if l == nil {
			results[i] = &result{err: errors.New("node is offline")}
			continue
		}
		info, _ := l.snapshot()
		if info == nil {
			results[i] = &result{err: errors.New("the version of the node is not known yet")}
			continue
		}
		if !model.HasFeature(info.Version, info.APIFeatures, model.FeatureEntrances) {
			continue
		}
		results[i] = &result{}
		wg.Go(func() { results[i].list, results[i].err = rl.fetchNodeEntrances(r, tc, acc, n, l) })
	}
	wg.Wait()
	out := []model.Entrance{}
	errs := []model.EntranceListError{}
	for i, res := range results {
		switch {
		case res == nil:
		case res.err != nil:
			errs = append(errs, model.EntranceListError{Where: nodes[i].NodeID, Name: nodes[i].name(), Error: res.err.Error()})
		default:
			out = append(out, res.list...)
		}
	}
	return out, errs, nil
}

// fetchNodeEntrances is GET /api/v1/entrances of node n as the caller, with
// relay refs and node ids.
func (rl *Relay) fetchNodeEntrances(r *http.Request, tc *teamCaller, acc access, n nodeRow, l *link) ([]model.Entrance, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node/api/v1/entrances", nil)
	if err != nil {
		return nil, err
	}
	rl.nodeHeaders(req.Header, r, tc)
	resp, err := l.transport.RoundTrip(req)
	if err != nil {
		return nil, errors.New("node did not answer")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, errors.New("node did not answer")
	}
	if resp.StatusCode != http.StatusOK {
		var eb model.ErrorBody
		if json.Unmarshal(body, &eb) == nil && eb.Error.Message != "" {
			return nil, errors.New(eb.Error.Message)
		}
		return nil, fmt.Errorf("node answered %d", resp.StatusCode)
	}
	list, err := rl.visibleEntrances(ctx, acc, n, body)
	if err != nil {
		return nil, err
	}
	for i := range list {
		relayEntrance(&list[i], n.NodeID)
	}
	return list, nil
}

// relayEntrance turns a den entrance of node nodeID as the node answers
// into the relay view: ref n:<node id>:<id>, and node ids, not "".
func relayEntrance(e *model.Entrance, nodeID string) {
	e.Ref = "n:" + nodeID + ":" + e.ID
	e.ListenNode = nodeID
	if e.Node == "" {
		e.Node = nodeID
	}
}

// handleAnyEntranceCreate is POST /api/v1/entrances.
func (rl *Relay) handleAnyEntranceCreate(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var req model.EntranceRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Kind != model.EntranceDen {
		rl.createEntrance(w, r, tc, req)
		return
	}
	entrance.Defaults(&req)
	if err := entrance.Validate(req); err != nil {
		rl.writeEntranceErr(w, err)
		return
	}
	if req.ListenDen == "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "listen_den is required for a den entrance")
		return
	}
	listen := cmp.Or(req.ListenNode, req.Node)
	body := req
	body.ListenNode, body.ListenDen = "", ""
	body.CreatedBy = entranceClient(req.CreatedBy, r)
	rl.proxyDenEntrance(w, r, tc, http.MethodPost, listen, req.ListenDen, "", body)
}

// proxyDenEntrance sends a call on /api/v1/dens/{listenDen}/entrances[/{id}]
// to node nodeID through handleProxy, and answers with relay refs.
func (rl *Relay) proxyDenEntrance(w http.ResponseWriter, r *http.Request, tc *teamCaller, method, nodeID, listenDen, id string, in any) {
	p := "/api/v1/nodes/" + url.PathEscape(nodeID) + "/api/v1/dens/" + url.PathEscape(listenDen) + "/entrances"
	if id != "" {
		p += "/" + url.PathEscape(id)
	}
	u, err := url.Parse(p)
	if err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "bad path")
		return
	}
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	pr := r.Clone(r.Context())
	pr.Method, pr.URL, pr.RequestURI = method, u, ""
	pr.Body, pr.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	pr.Header.Set("Content-Type", "application/json")
	pr.SetPathValue("id", nodeID)
	rec := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	rl.handleProxy(rec, pr, tc)
	var e model.Entrance
	if rec.status >= 200 && rec.status < 300 && json.Unmarshal(rec.body.Bytes(), &e) == nil && e.ID != "" {
		relayEntrance(&e, nodeID)
		writeJSON(w, rec.status, e)
		return
	}
	if ct := rec.header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(rec.status)
	w.Write(rec.body.Bytes())
}

// bufferedResponse keeps a whole answer of handleProxy.
type bufferedResponse struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(status int) {
	if !b.wrote {
		b.status, b.wrote = status, true
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	b.wrote = true
	return b.body.Write(p)
}

func (b *bufferedResponse) Flush() {}

// denEntrance finds the den entrance id of node nodeID as the caller
// may view it. It answers 404 or 503 and returns false when it cannot.
func (rl *Relay) denEntrance(w http.ResponseWriter, r *http.Request, tc *teamCaller, nodeID, id string) (model.Entrance, bool) {
	ctx := r.Context()
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return model.Entrance{}, false
	}
	n, err := rl.store.node(ctx, tc.Team.ID, nodeID)
	if err == nil && !acc.can(nodeResource(n), model.ActionView) {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no such node")
		return model.Entrance{}, false
	}
	l := rl.getLink(nodeKey{team: tc.Team.ID, node: n.NodeID})
	if l == nil {
		writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "node is offline")
		return model.Entrance{}, false
	}
	list, err := rl.fetchNodeEntrances(r, tc, acc, n, l)
	if err != nil {
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, err.Error())
		return model.Entrance{}, false
	}
	for _, e := range list {
		if e.ID == id {
			return e, true
		}
	}
	writeError(w, http.StatusNotFound, model.ErrNotFound, "no such entrance")
	return model.Entrance{}, false
}

func (rl *Relay) handleAnyEntranceGet(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	nodeID, id, ok := anyRef(w, r.PathValue("ref"))
	switch {
	case !ok:
	case nodeID == "":
		rl.getEntrance(w, r, tc, id)
	default:
		if e, ok := rl.denEntrance(w, r, tc, nodeID, id); ok {
			writeJSON(w, http.StatusOK, e)
		}
	}
}

func (rl *Relay) handleAnyEntrancePatch(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	nodeID, id, ok := anyRef(w, r.PathValue("ref"))
	if !ok {
		return
	}
	var p model.EntrancePatch
	if !decodeJSON(w, r, &p) {
		return
	}
	if nodeID == "" {
		rl.patchEntrance(w, r, tc, id, p)
		return
	}
	if e, ok := rl.denEntrance(w, r, tc, nodeID, id); ok {
		rl.proxyDenEntrance(w, r, tc, http.MethodPatch, nodeID, e.ListenDen, id, p)
	}
}

func (rl *Relay) handleAnyEntranceDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	nodeID, id, ok := anyRef(w, r.PathValue("ref"))
	switch {
	case !ok:
	case nodeID == "":
		rl.deleteEntrance(w, r, tc, id)
	default:
		if e, ok := rl.denEntrance(w, r, tc, nodeID, id); ok {
			rl.proxyDenEntrance(w, r, tc, http.MethodDelete, nodeID, e.ListenDen, id, nil)
		}
	}
}

// handleAdminEntrances is GET /api/v1/admin/entrances.
func (rl *Relay) handleAdminEntrances(w http.ResponseWriter, r *http.Request, c *caller) {
	writeJSON(w, http.StatusOK, model.EntranceSettings{
		Modes: rl.entranceModes(), RoutesURL: rl.routesURL(), RoutesURLFlag: rl.cfg.RoutesURL, RoutesMode: rl.routesSpec().mode,
		RelayPorts: rl.relayPorts(), RelayPortsFlag: rl.cfg.RelayPorts, Limits: rl.limitDefault(),
	})
}

// handleAdminEntrancesPatch is PATCH /api/v1/admin/entrances.
func (rl *Relay) handleAdminEntrancesPatch(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.EntranceSettingsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	routes := ""
	if req.RoutesURL != nil && strings.TrimSpace(*req.RoutesURL) != "" {
		v, err := checkRoutesURL(strings.TrimSpace(*req.RoutesURL), rl.cfg.PublicURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, err.Error())
			return
		}
		routes = v
	}
	ports := ""
	if req.RelayPorts != nil {
		lo, hi, err := parsePortRange(*req.RelayPorts)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, err.Error())
			return
		}
		if lo > 0 {
			ports = strconv.Itoa(lo) + "-" + strconv.Itoa(hi)
		}
	}
	nextRoutes, nextPorts := rl.routesURL(), rl.relayPorts()
	if req.RoutesURL != nil {
		nextRoutes = cmp.Or(routes, rl.cfg.RoutesURL)
	}
	if req.RelayPorts != nil {
		nextPorts = cmp.Or(ports, rl.cfg.RelayPorts)
	}
	if err := checkRouteRanges(nextRoutes, nextPorts); err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, err.Error())
		return
	}
	if l := req.Limits; l != nil && (l.BandwidthBps < 0 || l.Connections < 0 || l.RequestsPerMin < 0) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "limits must not be negative (0 is no limit)")
		return
	}
	var modes []string
	if req.Modes != nil {
		modes = []string{}
		for _, m := range *req.Modes {
			if !slices.Contains(model.EntranceModes, m) {
				writeError(w, http.StatusBadRequest, model.ErrBadRequest, fmt.Sprintf("mode %q: want %s", m, strings.Join(model.EntranceModes, ", ")))
				return
			}
			if !slices.Contains(modes, m) {
				modes = append(modes, m)
			}
		}
		slices.Sort(modes)
	}
	rl.mu.Lock()
	var err error
	if req.RoutesURL != nil {
		if routes == "" {
			err = rl.store.clearSetting(ctx, settingRoutesURL)
		} else {
			err = rl.store.setSetting(ctx, settingRoutesURL, routes)
		}
		if err == nil {
			rl.routesStored = routes
		}
	}
	if err == nil && req.Modes != nil {
		b, _ := json.Marshal(modes)
		if err = rl.store.setSetting(ctx, settingEntranceModes, string(b)); err == nil {
			rl.modesStored = modes
		}
	}
	if err == nil && req.RelayPorts != nil {
		if ports == "" {
			err = rl.store.clearSetting(ctx, settingRelayPorts)
		} else {
			err = rl.store.setSetting(ctx, settingRelayPorts, ports)
		}
		if err == nil {
			rl.portsStored = ports
		}
	}
	rl.mu.Unlock()
	if err == nil && req.Limits != nil {
		err = rl.setLimitDefault(ctx, *req.Limits)
	}
	if err == nil && req.RoutesURL != nil {
		err = rl.applyRoutes(ctx)
	}
	if err != nil {
		rl.internal(w, err)
		return
	}
	rl.log.Info("entrance settings changed", "by", c.user.ID, "routes_url", rl.routesURL(), "modes", rl.entranceModes())
	rl.handleAdminEntrances(w, r, c)
}

// entranceInfo is RelayInfo.Entrances.
func (rl *Relay) entranceInfo() *model.RelayEntrances {
	off, err := rl.routesOff(context.Background())
	if err != nil {
		off = "the relay could not check its routes"
	}
	return &model.RelayEntrances{Modes: rl.entranceModes(), Routes: off == "", RoutesOff: off, RelayPorts: rl.relayPorts()}
}
