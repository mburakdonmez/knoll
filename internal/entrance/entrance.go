// Package entrance has the code that the hub and the relay share for
// /api/v1/entrances: validation, defaults, the view of a machine forward as
// an entrance, and the dispatcher to the store of each kind.
package entrance

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

var nameRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

var kinds = []string{model.EntranceMachine, model.EntranceDen, model.EntranceRoute, model.EntranceRelayPort, model.EntranceConnect}

// Error is an API error of the dispatcher.
type Error struct {
	model.ErrorDetail
	Status int
}

func (e *Error) Error() string { return e.Message }

// HTTPStatus is the response status.
func (e *Error) HTTPStatus() int { return e.Status }

// ErrorCode is the model.Err* code.
func (e *Error) ErrorCode() string { return e.Code }

// APIError is the full error body.
func (e *Error) APIError() model.ErrorDetail { return e.ErrorDetail }

func badRequest(format string, args ...any) *Error {
	return &Error{Status: http.StatusBadRequest, ErrorDetail: model.ErrorDetail{Code: model.ErrBadRequest, Message: fmt.Sprintf(format, args...)}}
}

func notAvailable(kind string) *Error {
	return badRequest("kind %s needs a newer Knoll", kind)
}

// FromForward is a machine forward of the hub as an entrance.
func FromForward(f model.Forward) model.Entrance {
	proto := f.Protocol
	if proto == "" {
		proto = model.PortProtocolTCP
	}
	return model.Entrance{
		Ref: "m:" + f.ID, ID: f.ID, Kind: model.EntranceMachine, Node: f.Node, Den: f.Den, DenName: f.DenName,
		RemotePort: f.RemotePort, Protocol: proto, Bind: f.Bind, Port: f.LocalPort, IdleTimeoutSec: f.IdleTimeoutSec,
		Mode: f.Mode, State: f.State, Message: f.Message, Connections: f.Connections, Flows: f.Flows, BytesIn: f.BytesIn, BytesOut: f.BytesOut,
		CreatedBy: f.CreatedBy, OwnerPID: f.OwnerPID, CreatedAt: f.CreatedAt,
	}
}

// Defaults fills the empty fields of req that have a default.
func Defaults(req *model.EntranceRequest) {
	if req.Protocol == "" {
		req.Protocol = model.PortProtocolTCP
	}
	if req.Mode == "" {
		req.Mode = model.ForwardEphemeral
	}
	if (req.Kind == model.EntranceMachine || req.Kind == model.EntranceDen) && req.Bind == "" {
		req.Bind = model.DefaultForwardBind
	}
	if req.Kind == model.EntranceDen && req.ListenNode == "" {
		req.ListenNode = req.Node
	}
}

// Validate checks req after Defaults.
func Validate(req model.EntranceRequest) error {
	switch {
	case !slices.Contains(kinds, req.Kind):
		return badRequest("kind %q: want %s", req.Kind, strings.Join(kinds, ", "))
	case req.Node == "" || req.Den == "":
		return badRequest("node and den are required")
	case req.RemotePort < 1 || req.RemotePort > 65535:
		return badRequest("remote_port %d: want 1 to 65535", req.RemotePort)
	case req.Protocol != model.PortProtocolTCP && req.Protocol != model.PortProtocolUDP:
		return badRequest("protocol %q: want tcp or udp", req.Protocol)
	case req.Port < 0 || req.Port > 65535:
		return badRequest("port %d: want 0 to 65535", req.Port)
	case req.Mode != model.ForwardEphemeral && req.Mode != model.ForwardPersistent:
		return badRequest("mode %q: want ephemeral or persistent", req.Mode)
	case req.IdleTimeoutSec < 0:
		return badRequest("idle_timeout_sec must not be negative")
	case req.Name != "" && !nameRE.MatchString(req.Name):
		return badRequest("name %q: 1 to 40 characters of a-z, 0-9 and -", req.Name)
	}
	return nil
}

// maxDenIdleSec bounds idle_timeout_sec of a den entrance: the node
// takes ?idle= from 1 to 86400 seconds.
const maxDenIdleSec = 86400

// validateDen checks the fields of a den entrance after Validate.
func validateDen(req model.EntranceRequest) error {
	switch {
	case req.ListenDen == "":
		return badRequest("listen_den is required for a den entrance")
	case req.IdleTimeoutSec > maxDenIdleSec:
		return badRequest("idle_timeout_sec %d: want 0 to %d", req.IdleTimeoutSec, maxDenIdleSec)
	case req.Access != nil || req.Route != nil || req.Name != "" || req.OwnerPID != 0 || req.Confirm != "":
		return badRequest("a den entrance takes no access, route, name, owner_pid or confirm")
	}
	return nil
}

// Filter of a list. An empty field matches every entrance.
type Filter struct {
	Node, Den, Kind, Protocol string
	// ListenDen keeps only the den entrances that listen in this den.
	ListenDen string
}

// FilterFromQuery reads a Filter from the query parameters node, den,
// kind, protocol and listen_den.
func FilterFromQuery(q url.Values) Filter {
	return Filter{Node: q.Get("node"), Den: q.Get("den"), Kind: q.Get("kind"),
		Protocol: q.Get("protocol"), ListenDen: q.Get("listen_den")}
}

// denOnly reports whether only den entrances can match f.
func (f Filter) denOnly() bool { return f.ListenDen != "" }

// WantsKind reports whether entrances of kind can match f.
func (f Filter) WantsKind(kind string) bool {
	if f.denOnly() && kind != model.EntranceDen {
		return false
	}
	return f.Kind == "" || f.Kind == kind
}

// Apply returns the entrances of list that match f.
func (f Filter) Apply(list []model.Entrance) []model.Entrance {
	out := []model.Entrance{}
	for _, e := range list {
		if (f.Node == "" || e.Node == f.Node) && (f.Den == "" || e.Den == f.Den) &&
			(f.Kind == "" || e.Kind == f.Kind) && (f.Protocol == "" || e.Protocol == f.Protocol) &&
			(f.ListenDen == "" || e.ListenDen == f.ListenDen) {
			out = append(out, e)
		}
	}
	return out
}

// MachineStore keeps the machine forwards (forward.Manager).
type MachineStore interface {
	List(node, den string) []model.Forward
	Get(id string) (model.Forward, error)
	Create(ctx context.Context, req model.ForwardRequest) (model.Forward, error)
	Update(ctx context.Context, id string, p model.ForwardPatch) (model.Forward, error)
	Remove(ctx context.Context, id string) error
}

// RelayStore keeps the relay entrances (kind route). Its ids are the part of
// the ref after "r:".
type RelayStore interface {
	List(ctx context.Context, f Filter) model.EntranceList
	Create(ctx context.Context, req model.EntranceRequest) (model.Entrance, error)
	Get(ctx context.Context, id string) (model.Entrance, error)
	Update(ctx context.Context, id string, p model.EntrancePatch) (model.Entrance, error)
	Remove(ctx context.Context, id string) error
}

// DenStore keeps the den entrances (kind den) in the nodes. Its ids
// are the part of the ref after "n:": <listen node ref>:<entrance id>.
type DenStore interface {
	List(ctx context.Context, f Filter) model.EntranceList
	Create(ctx context.Context, req model.EntranceRequest) (model.Entrance, error)
	Get(ctx context.Context, id string) (model.Entrance, error)
	Update(ctx context.Context, id string, p model.EntrancePatch) (model.Entrance, error)
	Remove(ctx context.Context, id string) error
}

// Dispatcher sends each call to the store of the entrance kind. A nil store
// answers that its kinds need a newer Knoll.
type Dispatcher struct {
	Machine MachineStore
	Den     DenStore
	Relay   RelayStore
}

// relayKind reports whether kind lives in the relay.
func relayKind(kind string) bool {
	return kind == model.EntranceRoute || kind == model.EntranceRelayPort || kind == model.EntranceConnect
}

// ParseRef splits a ref into its kind and id. Refs: m:<id> (machine),
// n:<node ref>:<id> (den), r:<profile>:<team id>:<id> or r:<id> (relay).
func ParseRef(ref string) (kind, id string, err error) {
	prefix, rest, ok := strings.Cut(ref, ":")
	if !ok || rest == "" {
		return "", "", badRequest("entrance ref %q: want m:<id>, n:<node>:<id> or r:...:<id>", ref)
	}
	switch prefix {
	case "m":
		if strings.Contains(rest, ":") {
			return "", "", badRequest("entrance ref %q: want m:<id>", ref)
		}
		return model.EntranceMachine, rest, nil
	case "n":
		return model.EntranceDen, rest, nil
	case "r":
		return model.EntranceRoute, rest, nil
	}
	return "", "", badRequest("entrance ref %q: unknown prefix %q", ref, prefix)
}

// FromForwards is the list of the machine forwards fs that match f.
func FromForwards(fs []model.Forward, f Filter) model.EntranceList {
	out := model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}}
	for _, fw := range fs {
		out.Entrances = append(out.Entrances, FromForward(fw))
	}
	out.Entrances = f.Apply(out.Entrances)
	return out
}

// List returns the entrances that match f.
func (d *Dispatcher) List(ctx context.Context, f Filter) model.EntranceList {
	out := FromForwards(nil, f)
	if d.Machine != nil && f.WantsKind(model.EntranceMachine) {
		out = FromForwards(d.Machine.List(f.Node, f.Den), f)
	}
	if d.Den != nil && f.WantsKind(model.EntranceDen) {
		bl := d.Den.List(ctx, f)
		out.Entrances = append(out.Entrances, f.Apply(bl.Entrances)...)
		out.Errors = append(out.Errors, bl.Errors...)
	}
	if d.Relay != nil && !f.denOnly() && (f.Kind == "" || relayKind(f.Kind)) {
		rl := d.Relay.List(ctx, f)
		out.Entrances = append(out.Entrances, f.Apply(rl.Entrances)...)
		out.Errors = append(out.Errors, rl.Errors...)
	}
	return out
}

// Get returns one entrance.
func (d *Dispatcher) Get(ctx context.Context, ref string) (model.Entrance, error) {
	if id, ok, err := d.denID(ref); ok || err != nil {
		if err != nil {
			return model.Entrance{}, err
		}
		return d.Den.Get(ctx, id)
	}
	if id, ok, err := d.relayID(ref); ok || err != nil {
		if err != nil {
			return model.Entrance{}, err
		}
		return d.Relay.Get(ctx, id)
	}
	id, err := d.machineID(ref)
	if err != nil {
		return model.Entrance{}, err
	}
	fw, err := d.Machine.Get(id)
	if err != nil {
		return model.Entrance{}, err
	}
	return FromForward(fw), nil
}

// Create makes an entrance and starts it.
func (d *Dispatcher) Create(ctx context.Context, req model.EntranceRequest) (model.Entrance, error) {
	Defaults(&req)
	if err := Validate(req); err != nil {
		return model.Entrance{}, err
	}
	if relayKind(req.Kind) && d.Relay != nil {
		return d.Relay.Create(ctx, req)
	}
	if req.Kind == model.EntranceDen && d.Den != nil {
		if err := validateDen(req); err != nil {
			return model.Entrance{}, err
		}
		return d.Den.Create(ctx, req)
	}
	if req.Kind != model.EntranceMachine || d.Machine == nil {
		return model.Entrance{}, notAvailable(req.Kind)
	}
	if req.IdleTimeoutSec != 0 && req.Protocol != model.PortProtocolUDP {
		return model.Entrance{}, badRequest("idle_timeout_sec of a machine entrance is for UDP only")
	}
	if req.Access != nil || req.Route != nil || req.Hold || req.Name != "" || req.ListenNode != "" || req.ListenDen != "" {
		return model.Entrance{}, badRequest("a machine entrance takes no access, route, hold, name or listen den")
	}
	fw, err := d.Machine.Create(ctx, model.ForwardRequest{Node: req.Node, Den: req.Den, RemotePort: req.RemotePort, LocalPort: req.Port,
		Protocol: req.Protocol, IdleTimeoutSec: req.IdleTimeoutSec,
		Bind: req.Bind, Mode: req.Mode, CreatedBy: req.CreatedBy, OwnerPID: req.OwnerPID})
	if err != nil {
		return model.Entrance{}, err
	}
	return FromForward(fw), nil
}

// Update changes, starts or stops an entrance.
func (d *Dispatcher) Update(ctx context.Context, ref string, p model.EntrancePatch) (model.Entrance, error) {
	if id, ok, err := d.denID(ref); ok || err != nil {
		if err != nil {
			return model.Entrance{}, err
		}
		if p.Access != nil || p.Route != nil {
			return model.Entrance{}, badRequest("a den entrance takes no access or route")
		}
		return d.Den.Update(ctx, id, p)
	}
	if id, ok, err := d.relayID(ref); ok || err != nil {
		if err != nil {
			return model.Entrance{}, err
		}
		return d.Relay.Update(ctx, id, p)
	}
	id, err := d.machineID(ref)
	if err != nil {
		return model.Entrance{}, err
	}
	if p.Access != nil || p.Route != nil {
		return model.Entrance{}, badRequest("a machine entrance takes no access or route")
	}
	fw, err := d.Machine.Update(ctx, id, model.ForwardPatch{Running: p.Running, LocalPort: p.Port, Bind: p.Bind, Mode: p.Mode, IdleTimeoutSec: p.IdleTimeoutSec})
	if err != nil {
		return model.Entrance{}, err
	}
	return FromForward(fw), nil
}

// Remove stops an entrance and forgets it.
func (d *Dispatcher) Remove(ctx context.Context, ref string) error {
	if id, ok, err := d.denID(ref); ok || err != nil {
		if err != nil {
			return err
		}
		return d.Den.Remove(ctx, id)
	}
	if id, ok, err := d.relayID(ref); ok || err != nil {
		if err != nil {
			return err
		}
		return d.Relay.Remove(ctx, id)
	}
	id, err := d.machineID(ref)
	if err != nil {
		return err
	}
	return d.Machine.Remove(ctx, id)
}

// relayID is the id of a relay ref ("r:<id>"). ok is false for other kinds.
func (d *Dispatcher) relayID(ref string) (id string, ok bool, err error) {
	kind, id, err := ParseRef(ref)
	if err != nil || kind != model.EntranceRoute {
		return "", false, nil
	}
	if d.Relay == nil {
		return "", true, notAvailable(kind)
	}
	return id, true, nil
}

// denID is the id of a den ref ("n:<node ref>:<id>"). ok is false for
// other kinds.
func (d *Dispatcher) denID(ref string) (id string, ok bool, err error) {
	kind, id, err := ParseRef(ref)
	if err != nil || kind != model.EntranceDen {
		return "", false, nil
	}
	if d.Den == nil {
		return "", true, notAvailable(kind)
	}
	if i := strings.LastIndexByte(id, ':'); i <= 0 || i == len(id)-1 {
		return "", true, badRequest("entrance ref %q: want n:<node>:<id>", ref)
	}
	return id, true, nil
}

// machineID is the forward id of a machine ref, or the error for the other kinds.
func (d *Dispatcher) machineID(ref string) (string, error) {
	kind, id, err := ParseRef(ref)
	if err != nil {
		return "", err
	}
	if kind != model.EntranceMachine || d.Machine == nil {
		return "", notAvailable(kind)
	}
	return id, nil
}
