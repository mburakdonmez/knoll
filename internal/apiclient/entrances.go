package apiclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
)

const entrancesPath = "/api/v1/entrances"

// EntranceFilter of Entrances. An empty field matches every entrance.
type EntranceFilter struct {
	Node, Den, Kind, Protocol string
	ListenDen                 string // only the den entrances that listen in this den
}

// HasEntrances reports whether the target is a local hub with the entrances API.
func (c *Client) HasEntrances(ctx context.Context) bool {
	me, err := c.Me(ctx)
	return err == nil && me.Context == "local" && slices.Contains(me.APIFeatures, model.HubFeatureEntrances)
}

// HasRelayEntrances reports whether the target is a relay with the entrances
// API (GET, PATCH and DELETE /api/v1/entrances): its routes, relay ports and
// connect entrances, without a local hub.
func (c *Client) HasRelayEntrances(ctx context.Context) bool {
	info, err := c.RelayInfo(ctx)
	return err == nil && slices.Contains(model.InferFeatures(info.Version, info.APIFeatures, model.RelayFeatureSince), model.RelayFeatureRoutes)
}

// Entrances lists the entrances of every kind that match f.
func (c *Client) Entrances(ctx context.Context, f EntranceFilter) (*model.EntranceList, error) {
	q := url.Values{}
	for k, v := range map[string]string{"node": f.Node, "den": f.Den, "kind": f.Kind, "protocol": f.Protocol, "listen_den": f.ListenDen} {
		if v != "" {
			q.Set(k, v)
		}
	}
	p := entrancesPath
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	l, err := one[model.EntranceList](ctx, c, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if l.Entrances == nil {
		l.Entrances = []model.Entrance{}
	}
	if l.Errors == nil {
		l.Errors = []model.EntranceListError{}
	}
	return l, nil
}

// CreateEntrance makes an entrance and starts it.
func (c *Client) CreateEntrance(ctx context.Context, req model.EntranceRequest) (*model.Entrance, error) {
	return one[model.Entrance](ctx, c, http.MethodPost, entrancesPath, req)
}

// UpdateEntrance changes, starts or stops an entrance.
func (c *Client) UpdateEntrance(ctx context.Context, ref string, p model.EntrancePatch) (*model.Entrance, error) {
	return one[model.Entrance](ctx, c, http.MethodPatch, entrancesPath+"/"+url.PathEscape(ref), p)
}

// RemoveEntrance stops an entrance and forgets it.
func (c *Client) RemoveEntrance(ctx context.Context, ref string) error {
	return c.del(ctx, entrancesPath+"/"+url.PathEscape(ref))
}

// Entrance reads one entrance by its ref.
func (c *Client) Entrance(ctx context.Context, ref string) (*model.Entrance, error) {
	return one[model.Entrance](ctx, c, http.MethodGet, entrancesPath+"/"+url.PathEscape(ref), nil)
}

// denEntrancesPath is the den entrances of a listen den (Node API).
func denEntrancesPath(node, id string) string {
	return denPath(node, id) + "/entrances"
}

// entrancesErr turns the 404 of a node without den entrances into a needs_upgrade error.
func (c *Client) entrancesErr(ctx context.Context, node string, err error) error {
	if !IsNotFound(err) {
		return err
	}
	info, ierr := c.NodeInfo(ctx, node)
	if ierr != nil || model.HasFeature(info.Version, info.APIFeatures, model.FeatureEntrances) {
		return err
	}
	return &Error{
		Status: http.StatusNotFound, Code: model.ErrNotFound, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("node %s runs Knoll %s; den entrances need Knoll v%s or newer. Upgrade it: %s",
			info.Name, displayVersion(info.Version), model.NodeFeatureSince[model.FeatureEntrances], UpgradeAdvice(node, info.Version, info.APIFeatures)),
	}
}

// NodeEntrances lists the den entrances of a node (Node API).
func (c *Client) NodeEntrances(ctx context.Context, node string) ([]model.Entrance, error) {
	l, err := list[model.Entrance](ctx, c, nodePath(node)+"/entrances")
	return l, c.entrancesErr(ctx, node, err)
}

// DenEntrances lists the den entrances that listen in den id (Node API).
func (c *Client) DenEntrances(ctx context.Context, node, id string) ([]model.Entrance, error) {
	l, err := list[model.Entrance](ctx, c, denEntrancesPath(node, id))
	return l, c.entrancesErr(ctx, node, err)
}

// CreateDenEntrance makes an entrance in the listen den id (Node API).
// req.Node is "" for a target on the same node, else the relay id of the target node.
func (c *Client) CreateDenEntrance(ctx context.Context, node, id string, req model.EntranceRequest) (*model.Entrance, error) {
	e, err := one[model.Entrance](ctx, c, http.MethodPost, denEntrancesPath(node, id), req)
	return e, c.entrancesErr(ctx, node, err)
}

// UpdateDenEntrance changes, starts or stops a den entrance (Node API).
func (c *Client) UpdateDenEntrance(ctx context.Context, node, id, eid string, p model.EntrancePatch) (*model.Entrance, error) {
	return one[model.Entrance](ctx, c, http.MethodPatch, denEntrancesPath(node, id)+"/"+url.PathEscape(eid), p)
}

// RemoveDenEntrance stops a den entrance and forgets it (Node API).
func (c *Client) RemoveDenEntrance(ctx context.Context, node, id, eid string) error {
	return c.del(ctx, denEntrancesPath(node, id)+"/"+url.PathEscape(eid))
}

// Hold is an open hold of an ephemeral entrance.
type Hold struct {
	done  chan struct{}
	ended bool // read it after done
}

// Done closes when the hold ends.
func (h *Hold) Done() <-chan struct{} { return h.done }

// Ended reports whether the other side ended the entrance: it then closes the
// hold with the normal status. It is false while the hold is open, and after a
// cut of the connection.
func (h *Hold) Ended() bool {
	select {
	case <-h.done:
		return h.ended
	default:
		return false
	}
}

// HoldDenEntrance keeps the ephemeral den entrance eid until ctx ends or the node closes the
// hold. It returns after the hold WebSocket is open.
func (c *Client) HoldDenEntrance(ctx context.Context, node, id, eid string) (*Hold, error) {
	return c.hold(ctx, denEntrancesPath(node, id)+"/"+url.PathEscape(eid)+"/hold", "", eid)
}

// teamEntrancesPath is the relay entrances of a team.
func teamEntrancesPath(team string) string {
	return "/api/v1/teams/" + url.PathEscape(team) + "/entrances"
}

func (c *Client) routesErr(ctx context.Context, err error) error {
	return c.relayFeatureErr(ctx, err, model.RelayFeatureRoutes, "routes need")
}

// TeamEntrances lists the relay entrances of a team (relay API).
func (c *Client) TeamEntrances(ctx context.Context, team string) (*model.EntranceList, error) {
	l, err := one[model.EntranceList](ctx, c, http.MethodGet, teamEntrancesPath(team), nil)
	if err != nil {
		return nil, c.routesErr(ctx, err)
	}
	return l, nil
}

// CreateTeamEntrance makes a relay entrance of a team (relay API).
func (c *Client) CreateTeamEntrance(ctx context.Context, team string, req model.EntranceRequest) (*model.Entrance, error) {
	e, err := one[model.Entrance](ctx, c, http.MethodPost, teamEntrancesPath(team), req)
	if err != nil {
		return nil, c.routesErr(ctx, err)
	}
	return e, nil
}

// TeamEntrance reads one relay entrance (relay API).
func (c *Client) TeamEntrance(ctx context.Context, team, id string) (*model.Entrance, error) {
	return one[model.Entrance](ctx, c, http.MethodGet, teamEntrancesPath(team)+"/"+url.PathEscape(id), nil)
}

// UpdateTeamEntrance changes a relay entrance (relay API).
func (c *Client) UpdateTeamEntrance(ctx context.Context, team, id string, p model.EntrancePatch) (*model.Entrance, error) {
	return one[model.Entrance](ctx, c, http.MethodPatch, teamEntrancesPath(team)+"/"+url.PathEscape(id), p)
}

// RemoveTeamEntrance removes a relay entrance (relay API).
func (c *Client) RemoveTeamEntrance(ctx context.Context, team, id string) error {
	return c.del(ctx, teamEntrancesPath(team)+"/"+url.PathEscape(id))
}

// HoldEntrance keeps the ephemeral relay entrance e until ctx ends or the
// relay closes the hold. It returns after the hold WebSocket is open; done
// closes when the hold ends. On a local hub the hold goes through the
// relay of the profile in the ref (r:<profile>:<team>:<id>).
func (c *Client) HoldEntrance(ctx context.Context, e *model.Entrance) (done <-chan struct{}, err error) {
	path := teamEntrancesPath(e.TeamID) + "/" + url.PathEscape(e.ID) + "/hold"
	if rest, ok := strings.CutPrefix(e.Ref, "r:"); ok && strings.Count(rest, ":") >= 2 {
		profile := rest[:strings.LastIndexByte(rest[:strings.LastIndexByte(rest, ':')], ':')]
		path = "/api/v1/profiles/" + url.PathEscape(profile) + "/relay" + path
	}
	h, err := c.hold(ctx, path, e.TeamID, e.Name)
	if err != nil {
		return nil, err
	}
	return h.done, nil
}

// hold opens the hold WebSocket at path (team: the X-Knoll-Team header, "" keeps the client team).
func (c *Client) hold(ctx context.Context, path, team, name string) (*Hold, error) {
	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	header := http.Header{}
	c.setHeaders(header)
	if team != "" {
		header.Set("X-Knoll-Team", team)
	}
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: c.HTTP, HTTPHeader: header})
	if err != nil {
		if resp != nil && resp.StatusCode >= 300 {
			return nil, errorFromResponse(resp)
		}
		return nil, fmt.Errorf("hold entrance %s: %w", name, err)
	}
	h := &Hold{done: make(chan struct{})}
	go func() {
		defer close(h.done)
		defer conn.CloseNow()
		_, _, err := conn.Read(ctx) // the other side sends nothing: Read returns at the end
		h.ended = websocket.CloseStatus(err) == websocket.StatusNormalClosure
		conn.Close(websocket.StatusNormalClosure, "")
	}()
	return h, nil
}

// RouteLogin asks the relay for a one-time sign-in to a route.
func (c *Client) RouteLogin(ctx context.Context, req model.RouteLoginRequest) (*model.RouteLoginResponse, error) {
	return one[model.RouteLoginResponse](ctx, c, http.MethodPost, "/api/v1/route-logins", req)
}

// AdminEntrances reads the entrance settings of the relay (operator).
func (c *Client) AdminEntrances(ctx context.Context) (*model.EntranceSettings, error) {
	s, err := one[model.EntranceSettings](ctx, c, http.MethodGet, "/api/v1/admin/entrances", nil)
	if err != nil {
		return nil, c.routesErr(ctx, err)
	}
	return s, nil
}

// SetAdminEntrances changes the entrance settings of the relay (operator).
// Limits and RelayPorts need the relay features entrance_limits and relay_ports.
func (c *Client) SetAdminEntrances(ctx context.Context, req model.EntranceSettingsRequest) (*model.EntranceSettings, error) {
	if req.Limits != nil {
		if err := c.requireRelayFeature(ctx, model.RelayFeatureEntranceLimits, "entrance limits need"); err != nil {
			return nil, err
		}
	}
	if req.RelayPorts != nil {
		if err := c.requireRelayFeature(ctx, model.RelayFeatureRelayPorts, "relay ports need"); err != nil {
			return nil, err
		}
	}
	s, err := one[model.EntranceSettings](ctx, c, http.MethodPatch, "/api/v1/admin/entrances", req)
	if err != nil {
		return nil, c.routesErr(ctx, err)
	}
	return s, nil
}
