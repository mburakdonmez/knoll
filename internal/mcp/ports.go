package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

type portInput struct {
	Node     string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den      string `json:"den" jsonschema:"Den id or name."`
	Port     int    `json:"port" jsonschema:"Port in the den, 1-65535."`
	Protocol string `json:"protocol,omitempty" jsonschema:"tcp or udp. Optional: tcp. udp needs Knoll 0.2.21 on the node."`
}

type portURLInput struct {
	Node     string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den      string `json:"den" jsonschema:"Den id or name."`
	Port     int    `json:"port" jsonschema:"TCP port of the web app in the den, 1-65535."`
	Protocol string `json:"protocol,omitempty" jsonschema:"tcp only: a proxy URL is HTTP. udp is refused."`
	Via      string `json:"via,omitempty" jsonschema:"local: a link through the Knoll hub of this machine. relay: a link through the relay of the node (a secret link on the routes host when the relay has one). Optional: the hub or relay this MCP server talks to."`
	KeepPath bool   `json:"keep_path,omitempty" jsonschema:"A link on the routes host: the app gets the full path /f/<team>/<name>/... Optional: false, the app gets its paths from /."`
}

type enablePortInput struct {
	Node     string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den      string `json:"den" jsonschema:"Den id or name."`
	Port     int    `json:"port" jsonschema:"Port in the den, 1-65535."`
	Protocol string `json:"protocol,omitempty" jsonschema:"tcp or udp. Optional: tcp. udp needs Knoll 0.2.21 on the node and cannot be http."`
	Name     string `json:"name,omitempty" jsonschema:"Optional name of the port, for example web. Empty keeps the current name."`
	HTTP     *bool  `json:"http,omitempty" jsonschema:"The port serves HTTP: the HTTP proxy and proxy URLs work (open_port_url sets it itself). Optional: a new port is not HTTP, an existing port keeps its value."`
}

// portsResult is what list_ports returns.
type portsResult struct {
	Ports     []model.Port          `json:"ports"`
	Listening []model.ListeningPort `json:"listening"`
	// Entrances are the forwards to the den (every kind), when a local hub runs.
	Entrances []model.Entrance `json:"entrances,omitempty"`
}

type forwardInput struct {
	Node       string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den        string `json:"den" jsonschema:"Den id or name."`
	Port       int    `json:"port" jsonschema:"Port in the den, 1-65535."`
	Protocol   string `json:"protocol,omitempty" jsonschema:"tcp or udp. Optional: tcp. udp needs Knoll 0.2.21 on the hub and the node."`
	LocalPort  int    `json:"local_port,omitempty" jsonschema:"Local port on this machine. Optional: the den port when it is free, else the next free port."`
	Bind       string `json:"bind,omitempty" jsonschema:"Local address. Optional: 127.0.0.1. Use 0.0.0.0 only when the user asks for other machines of the network."`
	Persistent bool   `json:"persistent,omitempty" jsonschema:"Keep the forward after this MCP server ends and after a restart of the hub. Optional: false, the forward ends with this MCP server."`
}

type listForwardsInput struct {
	Node       string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional, with den."`
	Den        string `json:"den,omitempty" jsonschema:"Den id or name: only the forwards to this den. Optional: every forward."`
	Kind       string `json:"kind,omitempty" jsonschema:"Entrance kind. Optional: every kind."`
	Protocol   string `json:"protocol,omitempty" jsonschema:"Protocol of the den port. Optional: every protocol."`
	ListenNode string `json:"listen_node,omitempty" jsonschema:"Node ref, id or name of listen_den. Optional, with listen_den."`
	ListenDen  string `json:"listen_den,omitempty" jsonschema:"Den id or name: only the den entrances that open inside this den (ports of other dens in it). Optional."`
}

type forwardIDInput struct {
	ID string `json:"id" jsonschema:"Forward id from forward_port, or a ref (m:..., n:..., r:...) from list_forwards or create_entrance. A unique start of an id works too."`
}

// errNoLocalHub: forwards need the hub of this machine.
var errNoLocalHub = errors.New("local forwards need the Knoll app or `knoll serve` (0.2.7 or newer) on this machine. " +
	"For an HTTP port use open_port_url: it needs no local port")

func portBounds(p map[string]*jsonschema.Schema) {
	p["port"].Minimum = new(1.0)
	p["port"].Maximum = new(65535.0)
	if pr := p["protocol"]; pr != nil {
		pr.Enum = enum(model.PortProtocolTCP, model.PortProtocolUDP)
	}
}

func registerPorts(s *sdk.Server, src ClientSource) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "list_ports",
		Description: "List the enabled ports of a den on its node (port, protocol, name, http, enabled, open connections or UDP flows), " +
			"the TCP and UDP ports with a listener in it when it runs (port, protocol, address, process), " +
			"and, when the Knoll hub runs on this machine, entrances: the forwards to the den of every kind (as list_forwards with den).",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}, bindTarget(src, listPorts))

	sdk.AddTool(s, &sdk.Tool{
		Name: "enable_port",
		Description: "Forward a TCP or UDP port of a den: add it, or enable it again. Returns the port. " +
			"With http true the port also serves the HTTP proxy (the UI calls this Proxy URL only).",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
		InputSchema: schema[enablePortInput](portBounds),
	}, bind(src, enablePort))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "disable_port",
		Description: "Stop forwarding a port of a den. Its open connections close at once. The port stays in the list, disabled. Returns the port.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
		InputSchema: schema[portInput](portBounds),
	}, bind(src, disablePort))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "remove_port",
		Description: "Remove a port of a den from its node. Its open connections close at once. Entrances to the port stop working until it is enabled again.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
		InputSchema: schema[portInput](portBounds),
	}, bind(src, removePort))

	sdk.AddTool(s, &sdk.Tool{
		Name: "open_port_url",
		Description: "Get a proxy URL of a web app in a den: HTTP and WebSocket only, no local port. " +
			"It enables the TCP port and marks it HTTP when needed, as the UI does. " +
			"`url` goes through the hub or relay and any HTTP client can fetch it without credentials. " +
			"`browser_url` is the link for a browser tab. via chooses the hub: local (this machine) or relay (the relay of the node). " +
			"A relay with a routes host makes a secret link on the routes host, as the Relay button of the UI: the app gets its paths, " +
			"cookies and redirects right. The answer then has `route` (remove_forward with its ref ends it); a new call gives it a new link. " +
			"Else `note` says why the link is on the relay address. The link expires after a day without use.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: schema[portURLInput](func(p map[string]*jsonschema.Schema) {
			portBounds(p)
			p["via"].Enum = enum(apiclient.ViaLocal, apiclient.ViaRelay)
		}),
	}, bind(src, openPortURL))

	sdk.AddTool(s, &sdk.Tool{
		Name: "forward_port",
		Description: "Listen on a local port of this machine and forward it to a TCP or UDP port of a den (any TCP: databases, SSH, dev servers; UDP: DNS, game servers). " +
			"The Knoll hub of this machine listens, so the user sees the forward in the Knoll UI. The port is enabled on the node when needed. " +
			"Returns the forward: connect to bind:local_port. Without persistent it ends when this MCP server ends. " +
			"This makes a forward of kind machine. For the other kinds (den, route, relay_port, connect) use create_entrance. " +
			"For an HTTP app prefer open_port_url: it needs no local port. Needs the Knoll app or `knoll serve` on this machine.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: schema[forwardInput](func(p map[string]*jsonschema.Schema) {
			portBounds(p)
			p["local_port"].Minimum = new(0.0)
			p["local_port"].Maximum = new(65535.0)
		}),
	}, bindTarget(src, forwardPort))

	sdk.AddTool(s, &sdk.Tool{
		Name: "list_forwards",
		Description: "List the forwards that the user can see: every entrance of kind machine (a local port of this machine), " +
			"den (a port in another den), route (an HTTP route of the relay), relay_port (a public TCP or UDP port of the relay) " +
			"and connect (knoll connect <team>/<name>), made in the UI, with the CLI or by agents. " +
			"Returns entrances (ref, id, kind, den, remote_port, protocol, bind, port, listen_node and listen_den for kind den, " +
			"name, url, access, route, mode, state, message, limit, connections, flows, bytes_in, bytes_out) and errors (nodes or relays that did not answer). " +
			"Without the Knoll hub on this machine it lists the route, relay_port and connect entrances of the relay.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
		InputSchema: schema[listForwardsInput](func(p map[string]*jsonschema.Schema) {
			p["kind"].Enum = enum(model.EntranceMachine, model.EntranceDen, model.EntranceRoute, model.EntranceRelayPort, model.EntranceConnect)
			p["protocol"].Enum = enum(model.PortProtocolTCP, model.PortProtocolUDP)
		}),
	}, bindTarget(src, listForwards))

	sdk.AddTool(s, &sdk.Tool{
		Name: "start_forward",
		Description: "Start a stopped forward, or retry one in state error: its entrance listens again. " +
			"Give the id of a machine forward (forward_port), or the ref of any entrance from list_forwards: " +
			"m:... (machine), n:... (den), r:... (route, relay_port, connect).",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bindTarget(src, startForward))

	sdk.AddTool(s, &sdk.Tool{
		Name: "stop_forward",
		Description: "Stop a forward: its entrance closes. A persistent one stays in the list, stopped. An ephemeral one ends. " +
			"Give the id of a machine forward (forward_port), or the ref of any entrance from list_forwards: " +
			"m:... (machine), n:... (den), r:... (route, relay_port, connect).",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}, bindTarget(src, stopForward))

	sdk.AddTool(s, &sdk.Tool{
		Name: "remove_forward",
		Description: "Stop a forward and remove it from the list. Give the id of a machine forward (forward_port), " +
			"or the ref of any entrance from list_forwards: m:... (machine), n:... (den), r:... (route, relay_port, connect).",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
	}, bindTarget(src, removeForward))

	registerEntrances(s, src)
}

// forwardSet is the forwards of the target, with the MCP hint when there are none.
func forwardSet(ctx context.Context, t *apiclient.Target) (*apiclient.ForwardSet, error) {
	s, err := t.ForwardSet(ctx)
	if errors.Is(err, apiclient.ErrNoForwards) {
		return nil, errNoLocalHub
	}
	return s, err
}

// findForward is ForwardSet.Find with the tool that lists the forwards.
func findForward(ctx context.Context, s *apiclient.ForwardSet, id string) (*model.Entrance, error) {
	e, err := s.Find(ctx, id)
	if apiclient.IsNotFound(err) {
		return nil, fmt.Errorf("%w. Call list_forwards for the refs", err)
	}
	return e, err
}

func forwardPort(ctx context.Context, t *apiclient.Target, in forwardInput) (*sdk.CallToolResult, any, error) {
	if !t.LocalForwards(ctx) {
		return nil, nil, errNoLocalHub
	}
	n, b, err := t.Client.FindDen(ctx, in.Node, in.Den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	req := model.ForwardRequest{Node: apiclient.NodeRef(n), Den: b.ID, RemotePort: in.Port, Protocol: in.Protocol, LocalPort: in.LocalPort, Bind: in.Bind,
		Mode: model.ForwardEphemeral, CreatedBy: model.ForwardByMCP, OwnerPID: os.Getpid()}
	if in.Persistent {
		req.Mode, req.OwnerPID = model.ForwardPersistent, 0
	}
	f, err := t.Client.CreateForward(ctx, req)
	if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
		return nil, nil, fmt.Errorf("%w. Call forward_port again with local_port %d, or without local_port", err, free)
	}
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(f)
	return res, nil, err
}

func listForwards(ctx context.Context, t *apiclient.Target, in listForwardsInput) (*sdk.CallToolResult, any, error) {
	s, err := forwardSet(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	f := apiclient.EntranceFilter{Kind: in.Kind, Protocol: in.Protocol}
	if in.Den != "" {
		n, b, err := t.Client.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
		if err != nil {
			return nil, nil, err
		}
		f.Node, f.Den = apiclient.NodeRef(n), b.ID
	}
	if in.ListenDen != "" {
		_, b, err := t.Client.FindDen(ctx, in.ListenNode, in.ListenDen, apiclient.EffectOther)
		if err != nil {
			return nil, nil, err
		}
		f.ListenDen = b.ID
	}
	l, err := s.List(ctx, f)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(l)
	return res, nil, err
}

// patchForward sends p to the forward id and returns the entrance.
func patchForward(ctx context.Context, t *apiclient.Target, id string, p model.EntrancePatch) (*sdk.CallToolResult, any, error) {
	s, err := forwardSet(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	e, err := findForward(ctx, s, id)
	if err != nil {
		return nil, nil, err
	}
	got, err := s.Update(ctx, *e, p)
	if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
		return nil, nil, fmt.Errorf("%w. Call update_entrance with id %s and port %d, then start_forward", err, model.CommandArg(e.Ref, "<ref>"), free)
	}
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(got)
	return res, nil, err
}

func startForward(ctx context.Context, t *apiclient.Target, in forwardIDInput) (*sdk.CallToolResult, any, error) {
	return patchForward(ctx, t, in.ID, model.EntrancePatch{Running: new(true)})
}

func stopForward(ctx context.Context, t *apiclient.Target, in forwardIDInput) (*sdk.CallToolResult, any, error) {
	return patchForward(ctx, t, in.ID, model.EntrancePatch{Running: new(false)})
}

func removeForward(ctx context.Context, t *apiclient.Target, in forwardIDInput) (*sdk.CallToolResult, any, error) {
	s, err := forwardSet(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	e, err := findForward(ctx, s, in.ID)
	if err != nil {
		return nil, nil, err
	}
	if err := s.Remove(ctx, *e); err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(map[string]string{"removed": in.ID})
	return res, nil, err
}

func listPorts(ctx context.Context, t *apiclient.Target, in denInput) (*sdk.CallToolResult, any, error) {
	c := t.Client
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	node := apiclient.NodeRef(n)
	ports, err := c.Ports(ctx, node, b.ID)
	if err != nil {
		return nil, nil, err
	}
	out := portsResult{Ports: ports, Listening: []model.ListeningPort{}}
	if b.State == model.StateRunning {
		// The ports are the answer: a failed listener scan only leaves listening empty.
		if ls, err := c.Listening(ctx, node, b.ID, model.HasFeature(n.Version, n.APIFeatures, model.FeatureUDP)); err == nil {
			out.Listening = ls
		}
	}
	if t.LocalForwards(ctx) {
		if s, err := t.ForwardSet(ctx); err == nil {
			if l, err := s.List(ctx, apiclient.EntranceFilter{Node: node, Den: b.ID}); err == nil {
				out.Entrances = l.Entrances
			}
		}
	}
	res, err := jsonResult(out)
	return res, nil, err
}

func enablePort(ctx context.Context, c *apiclient.Client, in enablePortInput) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	req := model.PortRequest{Enabled: new(true), HTTP: in.HTTP}
	if in.Name != "" {
		req.Name = &in.Name
	}
	p, err := c.SetPort(ctx, apiclient.NodeRef(n), b.ID, in.Port, in.Protocol, req)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(p)
	return res, nil, err
}

func disablePort(ctx context.Context, c *apiclient.Client, in portInput) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	p, err := c.SetPort(ctx, apiclient.NodeRef(n), b.ID, in.Port, in.Protocol, model.PortRequest{Enabled: new(false)})
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(p)
	return res, nil, err
}

func removePort(ctx context.Context, c *apiclient.Client, in portInput) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectDestroy)
	if err != nil {
		return nil, nil, err
	}
	if err := c.DeletePort(ctx, apiclient.NodeRef(n), b.ID, in.Port, in.Protocol); err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(map[string]any{"removed": in.Port, "protocol": cmp.Or(in.Protocol, model.PortProtocolTCP)})
	return res, nil, err
}

func openPortURL(ctx context.Context, c *apiclient.Client, in portURLInput) (*sdk.CallToolResult, any, error) {
	if in.Protocol == model.PortProtocolUDP {
		return nil, nil, errors.New("a proxy URL is HTTP only: UDP ports have none. Use forward_port with protocol udp, or create_entrance with kind relay_port or connect")
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	u, err := c.OpenPortURL(ctx, n, b.ID, in.Port, apiclient.PortURLOptions{Via: in.Via, KeepPath: in.KeepPath, By: model.ForwardByMCP})
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(u)
	return res, nil, err
}
