package relay

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
)

// schemaV8 holds the grants of den entrances made through the relay.
// The listen node uses the grant id as the entrance id.
const schemaV8 = `CREATE TABLE IF NOT EXISTS den_entrance_grants (
	id            TEXT PRIMARY KEY,
	team_id       TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	listen_node   TEXT NOT NULL,
	listen_den TEXT NOT NULL,
	node_id       TEXT NOT NULL,
	den_id     TEXT NOT NULL,
	port          INTEGER NOT NULL,
	protocol      TEXT NOT NULL,
	user_id       TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS den_entrance_grants_listen ON den_entrance_grants(team_id, listen_node, listen_den);
CREATE INDEX IF NOT EXISTS den_entrance_grants_target ON den_entrance_grants(team_id, node_id, den_id);`

const (
	// maxGrantBody bounds the create body that the relay reads for a grant.
	maxGrantBody = 64 << 10
	// maxCheckIDs bounds the ids of one check call.
	maxCheckIDs = 4096
	// maxIdleSec is the largest ?idle= of a dial (the node accepts 1 to 86400).
	maxIdleSec = 86400
	// entranceFrame is the read limit of a TCP entrance dial. It is the
	// WebSocket frame limit of the node tunnel.
	entranceFrame = 1 << 20
)

// entranceGrant is one row of den_entrance_grants: user UserID made the
// entrance ID in den ListenDen of node ListenNode, to port Port of
// den DenID on node NodeID.
type entranceGrant struct {
	ID, TeamID            string
	ListenNode, ListenDen string
	NodeID, DenID         string
	Port                  int
	Protocol, UserID      string
	CreatedAt             time.Time
}

const entranceGrantCols = `id, team_id, listen_node, listen_den, node_id, den_id, port, protocol, user_id, created_at`

func (s *store) insertEntranceGrant(ctx context.Context, g entranceGrant) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO den_entrance_grants (`+entranceGrantCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		g.ID, g.TeamID, g.ListenNode, g.ListenDen, g.NodeID, g.DenID, g.Port, g.Protocol, g.UserID, ms(g.CreatedAt))
	return err
}

func (s *store) entranceGrant(ctx context.Context, id string) (entranceGrant, error) {
	var g entranceGrant
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT `+entranceGrantCols+` FROM den_entrance_grants WHERE id = ?`, id).Scan(
		&g.ID, &g.TeamID, &g.ListenNode, &g.ListenDen, &g.NodeID, &g.DenID, &g.Port, &g.Protocol, &g.UserID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return entranceGrant{}, errNotFound
	}
	g.CreatedAt = fromMS(created)
	return g, err
}

// deleteEntranceGrant deletes the grant id of an entrance in node
// listenNode. An unknown id is not an error.
func (s *store) deleteEntranceGrant(ctx context.Context, teamID, listenNode, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM den_entrance_grants WHERE team_id = ? AND listen_node = ? AND id = ?`,
		teamID, listenNode, id)
	return err
}

// newEntranceID is "be_" and 12 lowercase hex characters.
func newEntranceID() string { return "be_" + randomHex(6) }

// entranceIDOf returns the entrance id of a DELETE of
// /api/v1/dens/{id}/entrances/{eid}, else "".
func entranceIDOf(method, path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if method != http.MethodDelete || len(parts) != 6 || parts[2] != "dens" || parts[4] != "entrances" {
		return ""
	}
	return parts[5]
}

// nodeHasFeature answers 409 and returns false unless the node of l
// reported feature f. what names the feature in the message.
func nodeHasFeature(w http.ResponseWriter, n nodeRow, l *link, f, what string) bool {
	info, _ := l.snapshot()
	if info == nil {
		writeError(w, http.StatusConflict, model.ErrConflict, "The node did not report its version yet. Try again in a few seconds.")
		return false
	}
	if model.HasFeature(info.Version, info.APIFeatures, f) {
		return true
	}
	entranceErr(w, http.StatusConflict, model.ErrConflict, model.DetailNeedsUpgrade, "",
		fmt.Sprintf("node %s needs Knoll v%s for %s", n.name(), model.NodeFeatureSince[f], what))
	return false
}

// denLabel is the name of a den as its node reports it, else its id.
func (rl *Relay) denLabel(ctx context.Context, teamID, nodeID, denID string) string {
	l := rl.getLink(nodeKey{team: teamID, node: nodeID})
	if l == nil {
		return denID
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	b, status, err := rl.denLookup(ctx, l, teamID, denID)
	if err != nil || status != http.StatusOK || b.Name == "" {
		return denID
	}
	return b.Name
}

// prepareEntranceGrant is the EntranceGrant step of handleProxy: it checks
// forward on the target, stores a grant and sets node of the body.
func (rl *Relay) prepareEntranceGrant(w http.ResponseWriter, r *http.Request, acc access, n nodeRow, l *link, route authz.Route) (*entranceGrant, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxGrantBody+1))
	if err != nil || len(body) > maxGrantBody {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "cannot read the request body")
		return nil, false
	}
	var req model.EntranceRequest
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &req) != nil || json.Unmarshal(body, &fields) != nil || fields == nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body")
		return nil, false
	}
	proto := cmp.Or(req.Protocol, model.PortProtocolTCP)
	switch {
	case req.Den == "":
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "den is required")
		return nil, false
	case req.RemotePort < 1 || req.RemotePort > 65535:
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, fmt.Sprintf("remote_port %d: want 1 to 65535", req.RemotePort))
		return nil, false
	case proto != model.PortProtocolTCP && proto != model.PortProtocolUDP:
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, fmt.Sprintf("protocol %q: want tcp or udp", req.Protocol))
		return nil, false
	}
	if !nodeHasFeature(w, n, l, model.FeatureEntrances, "den entrances") {
		return nil, false
	}
	ctx := r.Context()
	tc := acc.tc
	target := n
	if req.Node != "" && req.Node != n.NodeID {
		t, err := rl.store.node(ctx, tc.Team.ID, req.Node)
		if err == nil && !acc.can(nodeResource(t), model.ActionView) {
			err = errNotFound
		}
		if err != nil {
			rl.fail(w, err, "no such node "+req.Node)
			return nil, false
		}
		target = t
	}
	meta, err := rl.store.denMeta(ctx, tc.Team.ID, target.NodeID, req.Den)
	if err != nil && !errors.Is(err, errNotFound) {
		rl.internal(w, err)
		return nil, false
	}
	res := denResource(target, req.Den, meta)
	if !acc.can(res, model.ActionView) {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such den "+req.Den)
		return nil, false
	}
	if !acc.can(res, model.ActionForward) {
		entranceErr(w, http.StatusForbidden, model.ErrForbidden, model.DetailMissingPermission, model.ActionForward,
			fmt.Sprintf("you may not forward ports of den %s (missing permission %s)",
				rl.denLabel(ctx, tc.Team.ID, target.NodeID, req.Den), model.ActionForward))
		return nil, false
	}
	if proto == model.PortProtocolUDP {
		tl := rl.getLink(nodeKey{team: tc.Team.ID, node: target.NodeID})
		if tl == nil {
			writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "node "+target.name()+" is offline: the relay needs it to check UDP")
			return nil, false
		}
		if !nodeHasFeature(w, target, tl, model.FeatureUDP, "UDP") {
			return nil, false
		}
	}
	g := entranceGrant{ID: newEntranceID(), TeamID: tc.Team.ID, ListenNode: n.NodeID, ListenDen: route.DenID,
		NodeID: target.NodeID, DenID: req.Den, Port: req.RemotePort, Protocol: proto, UserID: tc.user.ID, CreatedAt: rl.cfg.Now()}
	if err := rl.store.insertEntranceGrant(ctx, g); err != nil {
		rl.internal(w, err)
		return nil, false
	}
	nodeField := ""
	if target.NodeID != n.NodeID {
		nodeField = target.NodeID
	}
	fields["node"], _ = json.Marshal(nodeField)
	body, _ = json.Marshal(fields)
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	return &g, true
}

// filterEntrances keeps the entrances of GET /api/v1/entrances of node n
// whose listen den the caller may view.
func (rl *Relay) filterEntrances(ctx context.Context, acc access, n nodeRow, body []byte) ([]byte, error) {
	list, err := rl.visibleEntrances(ctx, acc, n, body)
	if err != nil {
		return nil, err
	}
	return json.Marshal(list)
}

// visibleEntrances decodes a node's entrance list and drops the entrances
// whose listen den the caller may not view.
func (rl *Relay) visibleEntrances(ctx context.Context, acc access, n nodeRow, body []byte) ([]model.Entrance, error) {
	var list []model.Entrance
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("decode entrance list: %w", err)
	}
	metas, err := rl.store.denMetas(ctx, acc.tc.Team.ID, n.NodeID)
	if err != nil {
		return nil, err
	}
	out := make([]model.Entrance, 0, len(list))
	for _, e := range list {
		m, known := metas[e.ListenDen]
		if !known {
			m = denMeta{Tags: []string{}}
		}
		if acc.can(denResource(n, e.ListenDen, m), model.ActionView) {
			out = append(out, e)
		}
	}
	return out, nil
}

// checkGrant checks that the user of g is still an enabled member of the
// team with forward on the listen den and on the target den.
func (rl *Relay) checkGrant(ctx context.Context, g entranceGrant) (model.EntranceCheckResult, *userRow, error) {
	res := model.EntranceCheckResult{ID: g.ID}
	refuse := func(code, msg string) (model.EntranceCheckResult, *userRow, error) {
		res.Code, res.Message = code, msg
		return res, nil, nil
	}
	u, err := rl.store.userByID(ctx, g.UserID)
	if errors.Is(err, errNotFound) {
		return refuse(model.ErrForbidden, "the user who made this entrance is gone")
	}
	if err != nil {
		return res, nil, err
	}
	m, err := rl.store.memberOf(ctx, u.ID, g.TeamID)
	member := err == nil
	if err != nil && !errors.Is(err, errNotFound) {
		return res, nil, err
	}
	var acc access
	if member {
		if acc, err = rl.accessFor(ctx, &teamCaller{caller: &caller{user: u}, membership: m}); err != nil {
			return res, nil, err
		}
	}
	for _, b := range [][2]string{{g.ListenNode, g.ListenDen}, {g.NodeID, g.DenID}} {
		n, err := rl.store.node(ctx, g.TeamID, b[0])
		if errors.Is(err, errNotFound) {
			return refuse(model.ErrNotFound, "node "+b[0]+" of this entrance is no longer in the team")
		}
		if err != nil {
			return res, nil, err
		}
		meta, err := rl.store.denMeta(ctx, g.TeamID, n.NodeID, b[1])
		if err != nil && !errors.Is(err, errNotFound) {
			return res, nil, err
		}
		if u.Disabled || !member || !acc.can(denResource(n, b[1], meta), model.ActionForward) {
			return refuse(model.ErrForbidden, fmt.Sprintf("%s may no longer forward ports of den %s (missing permission %s)",
				u.Email, rl.denLabel(ctx, g.TeamID, n.NodeID, b[1]), model.ActionForward))
		}
	}
	res.OK = true
	return res, &u, nil
}

// checkEntrances answers the check of node nodeID of team teamID.
func (rl *Relay) checkEntrances(ctx context.Context, teamID, nodeID string, ids []string) (model.EntranceCheckResponse, error) {
	out := model.EntranceCheckResponse{Results: make([]model.EntranceCheckResult, 0, len(ids))}
	for _, id := range ids {
		g, err := rl.store.entranceGrant(ctx, id)
		if err != nil && !errors.Is(err, errNotFound) {
			return out, err
		}
		if err != nil || g.TeamID != teamID || g.ListenNode != nodeID {
			out.Results = append(out.Results, model.EntranceCheckResult{ID: id, Code: model.ErrNotFound,
				Message: "the relay has no grant for entrance " + id})
			continue
		}
		res, _, err := rl.checkGrant(ctx, g)
		if err != nil {
			return out, err
		}
		out.Results = append(out.Results, res)
	}
	return out, nil
}

// handleEntranceCheck is POST /api/v1/nodes/{id}/entrances/check with the
// node token of that registration.
func (rl *Relay) handleEntranceCheck(w http.ResponseWriter, r *http.Request) {
	row, ok := rl.nodeCaller(w, r)
	if !ok {
		return
	}
	var req model.EntranceCheckRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.IDs) > maxCheckIDs {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, fmt.Sprintf("at most %d ids in one check", maxCheckIDs))
		return
	}
	out, err := rl.checkEntrances(r.Context(), row.TeamID, row.NodeID, req.IDs)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// dialGrant finds the grant eid of node nodeID of team teamID and checks it
// for a dial. A refusal is an *apiclient.Error.
func (rl *Relay) dialGrant(ctx context.Context, teamID, nodeID, eid, protocol string, idleSec int) (entranceGrant, *userRow, error) {
	g, err := rl.store.entranceGrant(ctx, eid)
	if err != nil && !errors.Is(err, errNotFound) {
		return g, nil, err
	}
	if err != nil || g.TeamID != teamID || g.ListenNode != nodeID {
		return g, nil, &apiclient.Error{Status: http.StatusNotFound, Code: model.ErrNotFound, Message: "the relay has no grant for entrance " + eid}
	}
	if protocol = cmp.Or(protocol, g.Protocol); protocol != g.Protocol {
		return g, nil, &apiclient.Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest,
			Message: fmt.Sprintf("entrance %s is %s, not %s", eid, g.Protocol, protocol)}
	}
	if idleSec < 0 || idleSec > maxIdleSec {
		return g, nil, &apiclient.Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest,
			Message: fmt.Sprintf("idle must be 1 to %d seconds", maxIdleSec)}
	}
	res, u, err := rl.checkGrant(ctx, g)
	if err != nil {
		return g, nil, err
	}
	if !res.OK {
		status := http.StatusForbidden
		if res.Code == model.ErrNotFound {
			status = http.StatusNotFound
		}
		return g, nil, &apiclient.Error{Status: status, Code: res.Code, Message: res.Message}
	}
	return g, u, nil
}

// grantTarget is the link, URL and identity headers of the target port of
// g: the port tunnel (tcp) or UDP flow of the target den, as the grant user.
func (rl *Relay) grantTarget(g entranceGrant, u *userRow, idleSec int) (*link, string, http.Header, error) {
	l := rl.getLink(nodeKey{team: g.TeamID, node: g.NodeID})
	if l == nil {
		return nil, "", nil, &apiclient.Error{Status: http.StatusServiceUnavailable, Code: model.ErrUnavailable,
			Message: "node " + g.NodeID + " of the target den is offline"}
	}
	u2 := "ws://node/api/v1/dens/" + url.PathEscape(g.DenID) + "/ports/" + strconv.Itoa(g.Port) + "/tunnel"
	if g.Protocol == model.PortProtocolUDP {
		u2 = strings.TrimSuffix(u2, "/tunnel") + "/udp"
	}
	if idleSec > 0 {
		u2 += "?idle=" + strconv.Itoa(idleSec)
	}
	h := http.Header{}
	setNodeHeaders(h, g.UserID, g.TeamID)
	h.Set(model.HeaderUserEmail, u.Email)
	return l, u2, h, nil
}

// writeGrantErr writes an *apiclient.Error refusal, or a 500.
func (rl *Relay) writeGrantErr(w http.ResponseWriter, err error) {
	var ae *apiclient.Error
	if errors.As(err, &ae) {
		writeError(w, ae.Status, ae.Code, ae.Message)
		return
	}
	rl.internal(w, err)
}

// handleEntranceDial is GET /api/v1/nodes/{id}/entrances/{eid}/dial: a
// WebSocket to the target port of the grant, with node token auth.
func (rl *Relay) handleEntranceDial(w http.ResponseWriter, r *http.Request) {
	row, ok := rl.nodeCaller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	idle := 0
	if v := q.Get("idle"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, fmt.Sprintf("idle must be 1 to %d seconds", maxIdleSec))
			return
		}
		idle = n
	}
	g, u, err := rl.dialGrant(r.Context(), row.TeamID, row.NodeID, r.PathValue("eid"), q.Get("protocol"), idle)
	if err != nil {
		rl.writeGrantErr(w, err)
		return
	}
	l, target, h, err := rl.grantTarget(g, u, idle)
	if err != nil {
		rl.writeGrantErr(w, err)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(rl.ctx, cancel)
	defer stop()
	dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
	up, resp, err := websocket.Dial(dialCtx, target, &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: l.transport}, HTTPHeader: h, CompressionMode: websocket.CompressionDisabled,
	})
	dialCancel()
	if err != nil {
		if resp != nil && resp.StatusCode >= 300 {
			var eb model.ErrorBody
			if resp.Body != nil && json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&eb) == nil && eb.Error.Code != "" {
				writeJSON(w, resp.StatusCode, eb)
				return
			}
			writeError(w, resp.StatusCode, model.ErrUnavailable, fmt.Sprintf("the node of the target den answered %d", resp.StatusCode))
			return
		}
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, "the node of the target den did not answer")
		return
	}
	defer up.CloseNow()
	down, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer down.CloseNow()
	limit := int64(entranceFrame)
	if g.Protocol == model.PortProtocolUDP {
		limit = apiclient.MaxDatagram
	}
	up.SetReadLimit(limit)
	down.SetReadLimit(limit)
	pipeWS(ctx, down, up)
}

// pipeWS copies the messages of a and b both ways with their type until one
// side ends. It then closes the other side with the close code and reason
// of the side that ended (1011 when that side ended without a close).
func pipeWS(ctx context.Context, a, b *websocket.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type end struct {
		from *websocket.Conn
		err  error
	}
	ends := make(chan end, 2)
	go func() { ends <- end{from: b, err: copyMessages(ctx, a, b)} }()
	go func() { ends <- end{from: a, err: copyMessages(ctx, b, a)} }()
	first := <-ends
	other := a
	if first.from == a {
		other = b
	}
	code, reason := websocket.StatusInternalError, "the other side of the entrance ended"
	var ce websocket.CloseError
	if errors.As(first.err, &ce) {
		code, reason = ce.Code, ce.Reason
		if code == websocket.StatusNoStatusRcvd {
			code = websocket.StatusNormalClosure
		}
	}
	_ = other.Close(code, reason)
	first.from.CloseNow()
	cancel()
	<-ends
}

// copyMessages copies each message of src to dst with its type.
func copyMessages(ctx context.Context, dst, src *websocket.Conn) error {
	for {
		typ, rd, err := src.Reader(ctx)
		if err != nil {
			return err
		}
		wr, err := dst.Writer(ctx, typ)
		if err != nil {
			return err
		}
		if _, err := io.Copy(wr, rd); err != nil {
			wr.Close()
			return err
		}
		if err := wr.Close(); err != nil {
			return err
		}
	}
}

// localNode is the registration of the host's own node nodeID.
func (rl *Relay) localNode(nodeID string) (nodeKey, error) {
	rl.mu.Lock()
	key := rl.localKey
	rl.mu.Unlock()
	if key == nil || key.node != nodeID {
		return nodeKey{}, errors.New("this node is not in a team on the relay of this host")
	}
	return *key, nil
}

// DialEntranceLocal is the TCP dial of a den entrance of the host's own
// node: a tunnel to the target port of the grant eid. A refusal is an
// *apiclient.Error. ctx bounds the dial only.
func (rl *Relay) DialEntranceLocal(ctx context.Context, nodeID, eid string, idleSec int) (*apiclient.PortConn, error) {
	l, target, h, err := rl.localDial(ctx, nodeID, eid, model.PortProtocolTCP, idleSec)
	if err != nil {
		return nil, err
	}
	return apiclient.DialPortURL(ctx, &http.Client{Transport: l.transport}, target, h)
}

// DialEntranceUDPLocal is DialEntranceLocal for a UDP entrance: one flow.
func (rl *Relay) DialEntranceUDPLocal(ctx context.Context, nodeID, eid string, idleSec int) (*apiclient.UDPConn, error) {
	l, target, h, err := rl.localDial(ctx, nodeID, eid, model.PortProtocolUDP, idleSec)
	if err != nil {
		return nil, err
	}
	return apiclient.DialUDPURL(ctx, &http.Client{Transport: l.transport}, target, h)
}

func (rl *Relay) localDial(ctx context.Context, nodeID, eid, protocol string, idleSec int) (*link, string, http.Header, error) {
	key, err := rl.localNode(nodeID)
	if err != nil {
		return nil, "", nil, err
	}
	g, u, err := rl.dialGrant(ctx, key.team, key.node, eid, protocol, idleSec)
	if err != nil {
		return nil, "", nil, err
	}
	return rl.grantTarget(g, u, idleSec)
}

// CheckEntrancesLocal is the check of the den entrances ids of the
// host's own node.
func (rl *Relay) CheckEntrancesLocal(ctx context.Context, nodeID string, ids []string) (model.EntranceCheckResponse, error) {
	key, err := rl.localNode(nodeID)
	if err != nil {
		return model.EntranceCheckResponse{}, err
	}
	return rl.checkEntrances(ctx, key.team, key.node, ids)
}
