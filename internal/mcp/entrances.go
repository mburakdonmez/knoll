package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

type createEntranceInput struct {
	Kind           string              `json:"kind" jsonschema:"Entrance kind. route: an HTTP route of the relay at https://<route address>/f/<team>/<name>/. relay_port: a public TCP or UDP port of the relay. connect: team members open it with knoll connect <team>/<name>. den: the port opens inside another den (listen_den)."`
	Node           string              `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den            string              `json:"den" jsonschema:"Den id or name."`
	Port           int                 `json:"port" jsonschema:"Port of the app in the den, 1-65535 (TCP for a route). It is enabled when needed."`
	Name           string              `json:"name,omitempty" jsonschema:"Name of the entrance (in the route URL, or in knoll connect <team>/<name>): 1 to 40 characters of a-z, 0-9 and -. Unique in the team. Required for route and connect; relay_port default port-<relay port>; not for den."`
	Who            string              `json:"who,omitempty" jsonschema:"Who may open it. team (default): team members after login. users: the users and groups below. link: anyone with the secret link, which the answer shows one time. public: anyone on the internet."`
	Users          []string            `json:"users,omitempty" jsonschema:"Emails or ids of team members (who users)."`
	Groups         []string            `json:"groups,omitempty" jsonschema:"Group ids of the team (who users)."`
	AllowIPs       []string            `json:"allow_ips,omitempty" jsonschema:"IP addresses or CIDR ranges that may connect. Optional: every address."`
	ExpiresAt      *time.Time          `json:"expires_at,omitempty" jsonschema:"Time (RFC 3339) after which the route stops. Optional."`
	IdleExpirySec  int                 `json:"idle_expiry_sec,omitempty" jsonschema:"route, relay_port and connect: stop the entrance after this many seconds without use, 60 to 2592000; each use moves expires_at forward. Optional: 0, off."`
	Route          *model.RouteOptions `json:"route,omitempty" jsonschema:"Route options: strip_prefix (false: keep the path /f/<team>/<name>), path_fallback (false: absolute paths of the app page do not find the route), add_prefix, rewrites, host_header, origin_scheme, origin_server_name, no_tls_verify, request_headers, response_headers, redirect_rewrite, cookie_path_rewrite, connect_timeout_sec, idle_timeout_sec, websocket. Optional: the defaults."`
	Protocol       string              `json:"protocol,omitempty" jsonschema:"tcp (default) or udp. relay_port, connect and den only. udp in a den entrance needs perl or python3 in both dens."`
	RelayPort      int                 `json:"relay_port,omitempty" jsonschema:"relay_port only: the port of the relay, in the range of the operator. Optional: the lowest free port."`
	Persistent     bool                `json:"persistent,omitempty" jsonschema:"Keep the entrance after this MCP server ends. Optional: false, the entrance ends with this MCP server."`
	Confirm        string              `json:"confirm,omitempty" jsonschema:"For who public and relay_port: the den name. Ask the user first: anyone on the internet can then open the port."`
	ListenNode     string              `json:"listen_node,omitempty" jsonschema:"Den only: node ref, id or name of listen_den. Optional: looked up as node is. A node other than the target node needs two nodes of the same relay team."`
	ListenDen      string              `json:"listen_den,omitempty" jsonschema:"Den only, required: id or name of the den in which the port opens."`
	ListenPort     int                 `json:"listen_port,omitempty" jsonschema:"Den only: port in listen_den. Optional: port when it is free there, else the next free port."`
	Bind           string              `json:"bind,omitempty" jsonschema:"Den only: address in listen_den. Optional: 127.0.0.1."`
	IdleTimeoutSec int                 `json:"idle_timeout_sec,omitempty" jsonschema:"den, relay_port and connect: close a connection or UDP flow after this many seconds without traffic, 0-86400. Optional: the default (TCP 1 hour, UDP 60 s). A route takes route.idle_timeout_sec."`
}

type updateEntranceInput struct {
	ID             string              `json:"id" jsonschema:"Ref of the entrance from list_forwards or create_entrance (m:..., n:..., r:...), or the id of a machine forward."`
	Port           *int                `json:"port,omitempty" jsonschema:"machine: local port. den: port in the listen den. Only while it is stopped (stop_forward first)."`
	Bind           *string             `json:"bind,omitempty" jsonschema:"machine and den: address, 127.0.0.1 or 0.0.0.0. Only while it is stopped."`
	Mode           string              `json:"mode,omitempty" jsonschema:"persistent or ephemeral. Optional: keep."`
	IdleTimeoutSec *int                `json:"idle_timeout_sec,omitempty" jsonschema:"machine (UDP only), den, relay_port and connect: close a connection or UDP flow after this many seconds without traffic, 0-86400. A running UDP machine entrance listens again: open flows end. A route takes route.idle_timeout_sec."`
	Who            string              `json:"who,omitempty" jsonschema:"route, relay_port, connect: who may open it. team, users, link (a secret link) or public (anyone: needs confirm). Optional: keep."`
	Users          []string            `json:"users,omitempty" jsonschema:"Emails or ids of team members (who users). Replaces the list; [] clears it. Absent: keep."`
	Groups         []string            `json:"groups,omitempty" jsonschema:"Group ids of the team (who users). Replaces the list; [] clears it. Absent: keep."`
	AllowIPs       []string            `json:"allow_ips,omitempty" jsonschema:"IP addresses or CIDR ranges that may connect. Replaces the list; [] allows every address. Absent: keep."`
	ExpiresAt      *string             `json:"expires_at,omitempty" jsonschema:"Time (RFC 3339) after which the entrance stops. \"\" removes the expiry. Absent: keep."`
	IdleExpirySec  *int                `json:"idle_expiry_sec,omitempty" jsonschema:"route, relay_port and connect: stop the entrance after this many seconds without use, 60 to 2592000; each use moves expires_at forward. 0 turns it off. Absent: keep."`
	NewLink        bool                `json:"new_link,omitempty" jsonschema:"who link: make a new secret link; the old one stops working. The answer shows access.link one time."`
	Route          *model.RouteOptions `json:"route,omitempty" jsonschema:"route only: the route options to change (strip_prefix false keeps the path, path_fallback, add_prefix, ...). Each field you give replaces the current value; a list (rewrites, request_headers, response_headers) replaces the whole list. Absent fields keep their value."`
	Confirm        string              `json:"confirm,omitempty" jsonschema:"A change to who public needs the den name. Ask the user first: anyone on the internet can then open the port."`
}

func registerEntrances(s *sdk.Server, src ClientSource) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "create_entrance",
		Description: "Share a port of a den. Kind route serves an HTTP app through its relay at https://<route address>/f/<team>/<name>/ " +
			"for team members after login (who team), named users, the holders of a secret link, or anyone (who public). " +
			"A public route needs confirm = the den name, and you must ask the user before you make one. " +
			"The relay needs a routes host (operator flag --routes-url). Returns the entrance: url, ref, state, and access.link one time for who link. " +
			"Kind relay_port opens a TCP or UDP port of the relay: it is public by protocol (anyone on the internet can connect), " +
			"so it needs confirm = the den name, and you must ask the user first. " +
			"Kind connect lets team members open the port on their machine with `knoll connect <team>/<name>` (who team or users). " +
			"Kind den opens the TCP or UDP port inside another den (listen_den, at bind:listen_port there), for example a database of one den for the app in another; " +
			"it needs the Knoll app or `knoll serve` 0.2.21 on this machine, and returns listen_den and port. " +
			"For a local port of this machine (kind machine) use forward_port. " +
			"Errors name the fix: port_in_use gives a free port to use, missing_permission needs a team manager, " +
			"mode_off and range_full need the relay operator. " +
			"Remove it with remove_forward and the ref, or list it with list_forwards.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(true)},
		InputSchema: schema[createEntranceInput](func(p map[string]*jsonschema.Schema) {
			portBounds(p)
			p["kind"].Enum = enum(model.EntranceRoute, model.EntranceRelayPort, model.EntranceConnect, model.EntranceDen)
			p["protocol"].Enum = enum(model.PortProtocolTCP, model.PortProtocolUDP)
			p["who"].Enum = enum(model.AccessTeam, model.AccessUsers, model.AccessLink, model.AccessPublic)
			p["listen_port"].Minimum, p["listen_port"].Maximum = new(0.0), new(65535.0)
			p["idle_timeout_sec"].Minimum, p["idle_timeout_sec"].Maximum = new(0.0), new(86400.0)
		}),
	}, bindTarget(src, createEntrance))

	sdk.AddTool(s, &sdk.Tool{
		Name: "update_entrance",
		Description: "Change a forward of any kind, as Edit in the Ports tab does. A field you do not give keeps its value. " +
			"machine and den: port and bind (only while stopped), mode, idle_timeout_sec (UDP flows). " +
			"route, relay_port and connect: who, users, groups, allow_ips, expires_at, new_link (who link: the answer shows access.link one time). " +
			"route: route options. A change to who public needs confirm = the den name, and you must ask the user first. " +
			"Returns the entrance. Start and stop it with start_forward and stop_forward.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(true)},
		InputSchema: schema[updateEntranceInput](func(p map[string]*jsonschema.Schema) {
			p["mode"].Enum = enum(model.ForwardPersistent, model.ForwardEphemeral)
			p["who"].Enum = enum(model.AccessTeam, model.AccessUsers, model.AccessLink, model.AccessPublic)
			p["port"].Minimum, p["port"].Maximum = new(0.0), new(65535.0)
			p["idle_timeout_sec"].Minimum, p["idle_timeout_sec"].Maximum = new(0.0), new(86400.0)
		}),
	}, func(ctx context.Context, req *sdk.CallToolRequest, in updateEntranceInput) (*sdk.CallToolResult, any, error) {
		t, err := src(ctx)
		if err != nil {
			return nil, nil, err
		}
		// The raw route tells a field set to its zero value ("" or false) from an absent one.
		var raw struct {
			Route json.RawMessage `json:"route"`
		}
		if req != nil && req.Params != nil {
			_ = json.Unmarshal(req.Params.Arguments, &raw)
		}
		res, out, err := updateEntrance(ctx, t, in, raw.Route)
		return res, out, explain(err)
	})
}

func createEntrance(ctx context.Context, t *apiclient.Target, in createEntranceInput) (*sdk.CallToolResult, any, error) {
	c := t.Client
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	if n.Profile == "" && n.TeamID != "" {
		c = c.WithTeam(n.TeamID)
	}
	if in.Kind == model.EntranceDen {
		return createDenEntrance(ctx, t, n, b, in)
	}
	who := in.Who
	if who == "" {
		who = model.AccessTeam
		if in.Kind == model.EntranceRelayPort {
			who = model.AccessPublic
		}
	}
	req := model.EntranceRequest{Kind: in.Kind, Node: apiclient.NodeRef(n), Den: b.ID, RemotePort: in.Port, Name: in.Name,
		Protocol: in.Protocol, Port: in.RelayPort,
		Mode: model.ForwardEphemeral, CreatedBy: model.ForwardByMCP, Confirm: in.Confirm, Route: in.Route,
		Access: &model.EntranceAccess{Who: who, Users: in.Users, Groups: in.Groups, AllowIPs: in.AllowIPs, ExpiresAt: in.ExpiresAt, IdleExpirySec: in.IdleExpirySec}}
	if in.Kind != model.EntranceRoute {
		req.IdleTimeoutSec = in.IdleTimeoutSec
	}
	if in.Persistent {
		req.Mode = model.ForwardPersistent
	}
	e, err := c.CreateEntrance(ctx, req)
	if free, ok := apiclient.IsPortInUse(err); ok && free != 0 && in.Kind == model.EntranceRelayPort {
		return nil, nil, fmt.Errorf("%w. Call create_entrance again with relay_port %d, or without relay_port", err, free)
	}
	if err != nil {
		return nil, nil, err
	}
	if !in.Persistent {
		// The hold ends with this process: the relay then removes the route.
		if _, err := c.HoldEntrance(context.Background(), e); err != nil {
			_ = c.RemoveEntrance(ctx, e.Ref)
			return nil, nil, err
		}
	}
	res, err := jsonResult(e)
	return res, nil, err
}

// createDenEntrance makes a den entrance through the local hub.
func createDenEntrance(ctx context.Context, t *apiclient.Target, n *model.NodeSummary, b *model.Den, in createEntranceInput) (*sdk.CallToolResult, any, error) {
	c := t.Client
	if !t.LocalForwards(ctx) || !c.HasEntrances(ctx) {
		return nil, nil, errNoDenEntrances
	}
	if in.ListenDen == "" {
		return nil, nil, errors.New("listen_den is required for kind den: the den in which the port opens")
	}
	ln, lb, err := c.FindDen(ctx, in.ListenNode, in.ListenDen, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	req := model.EntranceRequest{Kind: model.EntranceDen, Node: apiclient.NodeRef(n), Den: b.ID, RemotePort: in.Port, Protocol: in.Protocol,
		ListenNode: apiclient.NodeRef(ln), ListenDen: lb.ID, Port: in.ListenPort, Bind: in.Bind, IdleTimeoutSec: in.IdleTimeoutSec,
		Mode: model.ForwardEphemeral, CreatedBy: model.ForwardByMCP, Hold: !in.Persistent}
	if in.Persistent {
		req.Mode = model.ForwardPersistent
	}
	e, err := c.CreateEntrance(ctx, req)
	if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
		return nil, nil, fmt.Errorf("%w. Call create_entrance again with listen_port %d, or without listen_port", err, free)
	}
	if err != nil {
		return nil, nil, err
	}
	if !in.Persistent {
		// The hold ends with this process: the node then removes the entrance.
		if _, err := c.HoldDenEntrance(context.Background(), e.ListenNode, e.ListenDen, e.ID); err != nil {
			_ = c.RemoveEntrance(ctx, e.Ref)
			return nil, nil, err
		}
	}
	res, err := jsonResult(e)
	return res, nil, err
}

// errNoDenEntrances: den entrances go through the entrances API of the local hub.
var errNoDenEntrances = errors.New("kind den needs the Knoll app or `knoll serve` 0.2.21 or newer on this machine")

func relayKind(kind string) bool {
	return kind == model.EntranceRoute || kind == model.EntranceRelayPort || kind == model.EntranceConnect
}

// updateEntrance changes the fields of in that are set; rawRoute is the route argument as sent.
func updateEntrance(ctx context.Context, t *apiclient.Target, in updateEntranceInput, rawRoute json.RawMessage) (*sdk.CallToolResult, any, error) {
	s, err := forwardSet(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	e, err := findForward(ctx, s, in.ID)
	if err != nil {
		return nil, nil, err
	}
	p := model.EntrancePatch{Port: in.Port, Bind: in.Bind, IdleTimeoutSec: in.IdleTimeoutSec}
	if in.Mode != "" {
		p.Mode = &in.Mode
	}
	if in.Who != "" || in.Users != nil || in.Groups != nil || in.AllowIPs != nil || in.ExpiresAt != nil || in.IdleExpirySec != nil || in.NewLink {
		acc, err := changedAccess(*e, in)
		if err != nil {
			return nil, nil, err
		}
		p.Access = acc
		if acc.Who == model.AccessPublic && e.Kind != model.EntranceRelayPort && (e.Access == nil || e.Access.Who != model.AccessPublic) {
			name := cmp.Or(e.DenName, e.Den)
			if in.Confirm != name {
				return nil, nil, fmt.Errorf("who public needs confirm = %q (the den name). Ask the user first: anyone on the internet can then open the port", name)
			}
			p.Confirm = in.Confirm
		}
	}
	if len(rawRoute) > 0 && string(rawRoute) != "null" {
		if e.Kind != model.EntranceRoute {
			return nil, nil, errors.New("route options are for kind route")
		}
		var o model.RouteOptions
		if e.Route != nil {
			o = *e.Route
		}
		if err := json.Unmarshal(rawRoute, &o); err != nil {
			return nil, nil, fmt.Errorf("route: %w", err)
		}
		p.Route = &o
	}
	if p.Port == nil && p.Bind == nil && p.Mode == nil && p.IdleTimeoutSec == nil && p.Access == nil && p.Route == nil {
		return nil, nil, errors.New("nothing to change: give at least one field besides id")
	}
	got, err := s.Update(ctx, *e, p)
	if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
		return nil, nil, fmt.Errorf("%w. Call update_entrance again with port %d", err, free)
	}
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(got)
	return res, nil, err
}

// changedAccess is the access of e with the fields of in: the API replaces the whole access.
func changedAccess(e model.Entrance, in updateEntranceInput) (*model.EntranceAccess, error) {
	if !relayKind(e.Kind) {
		return nil, errors.New("who, users, groups, allow_ips, expires_at, idle_expiry_sec and new_link are for kind route, relay_port and connect")
	}
	var acc model.EntranceAccess
	if e.Access != nil {
		acc = *e.Access
	}
	acc.Link, acc.NewLink = "", false
	if in.Who != "" {
		acc.Who = in.Who
		if in.Who != model.AccessUsers {
			acc.Users, acc.Groups = nil, nil
		}
	}
	if in.Users != nil {
		acc.Users = in.Users
	}
	if in.Groups != nil {
		acc.Groups = in.Groups
	}
	if in.Who == "" && len(in.Users)+len(in.Groups) > 0 {
		acc.Who = model.AccessUsers
	}
	if in.AllowIPs != nil {
		acc.AllowIPs = in.AllowIPs
	}
	if in.ExpiresAt != nil {
		acc.ExpiresAt = nil
		if *in.ExpiresAt != "" {
			at, err := time.Parse(time.RFC3339, *in.ExpiresAt)
			if err != nil {
				return nil, fmt.Errorf("expires_at %q: want RFC 3339, like 2026-12-31T18:00:00Z, or \"\" for no expiry", *in.ExpiresAt)
			}
			acc.ExpiresAt = &at
		}
	}
	if in.IdleExpirySec != nil {
		acc.IdleExpirySec = *in.IdleExpirySec
		if acc.IdleExpirySec == 0 && in.ExpiresAt == nil {
			acc.ExpiresAt = nil // the end that the idle expiry set
		}
	}
	if in.NewLink {
		if acc.Who != model.AccessLink {
			return nil, errors.New("new_link is for who link")
		}
		acc.NewLink = true
	}
	return &acc, nil
}
