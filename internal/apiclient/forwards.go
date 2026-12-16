package apiclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
)

const forwardsPath = "/api/v1/local/forwards"

// HasForwards reports whether the hub is a local hub with the forwards API.
func (c *Client) HasForwards(ctx context.Context) bool {
	me, err := c.Me(ctx)
	return err == nil && me.Context == "local" && slices.Contains(me.APIFeatures, model.HubFeatureForwards)
}

// LocalForwards reports whether the target is a local hub on this machine
// with the forwards API: the hub of the home folder, or a --url on loopback.
// Only that hub can listen on a port of this machine.
func (t *Target) LocalForwards(ctx context.Context) bool {
	switch t.Kind {
	case TargetLocal:
	case TargetURL:
		u, err := url.Parse(t.Client.BaseURL())
		if err != nil {
			return false
		}
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return false
		}
	default:
		return false
	}
	return t.Client.HasForwards(ctx)
}

// Forwards lists the local forwards of the hub; node and den filter when set (local hub only).
func (c *Client) Forwards(ctx context.Context, node, den string) ([]model.Forward, error) {
	q := url.Values{}
	if node != "" {
		q.Set("node", node)
	}
	if den != "" {
		q.Set("den", den)
	}
	p := forwardsPath
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	return list[model.Forward](ctx, c, p)
}

// Forward returns one local forward (local hub only).
func (c *Client) Forward(ctx context.Context, id string) (*model.Forward, error) {
	return one[model.Forward](ctx, c, http.MethodGet, forwardsPath+"/"+url.PathEscape(id), nil)
}

// CreateForward makes a local forward and starts it. It answers after the
// local port listens, or with the error (IsPortInUse) (local hub only).
func (c *Client) CreateForward(ctx context.Context, req model.ForwardRequest) (*model.Forward, error) {
	if req.Protocol == model.PortProtocolUDP {
		// An older hub ignores protocol and would make a TCP forward.
		me, err := c.Me(ctx)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(me.APIFeatures, model.HubFeatureUDP) {
			return nil, &Error{Status: http.StatusConflict, Code: model.ErrConflict, Detail: model.DetailNeedsUpgrade,
				Message: fmt.Sprintf("the local hub runs Knoll %s; UDP forwards need Knoll v%s or newer. Run: knoll update",
					displayVersion(me.Version), model.HubFeatureSince[model.HubFeatureUDP])}
		}
	}
	return one[model.Forward](ctx, c, http.MethodPost, forwardsPath, req)
}

// UpdateForward changes, starts or stops a local forward (local hub only).
func (c *Client) UpdateForward(ctx context.Context, id string, p model.ForwardPatch) (*model.Forward, error) {
	return one[model.Forward](ctx, c, http.MethodPatch, forwardsPath+"/"+url.PathEscape(id), p)
}

// DeleteForward stops a local forward and forgets it (local hub only).
func (c *Client) DeleteForward(ctx context.Context, id string) error {
	return c.del(ctx, forwardsPath+"/"+url.PathEscape(id))
}

// ErrNoForwards: the target has no list of forwards (no local hub, no relay entrances).
var ErrNoForwards = errors.New("forwards live in the local Knoll hub: start the Knoll app or `knoll serve` (version 0.2.7 or newer). " +
	"Without a local hub, a relay with Knoll 0.2.21 or newer has its routes, relay ports and connect entrances")

// ForwardSet is the forwards of a local hub or a relay: the entrances API when
// the target has it, else the local forwards as machine entrances.
type ForwardSet struct {
	c   *Client
	has bool
}

// ForwardSet returns the forwards of the local hub (every kind), else of the
// relay of the profile or --url (routes, relay ports and connect), or ErrNoForwards.
func (t *Target) ForwardSet(ctx context.Context) (*ForwardSet, error) {
	if t.LocalForwards(ctx) {
		return &ForwardSet{c: t.Client, has: t.Client.HasEntrances(ctx)}, nil
	}
	if t.Kind != TargetLocal && t.Client.HasRelayEntrances(ctx) {
		return &ForwardSet{c: t.Client, has: true}, nil
	}
	return nil, ErrNoForwards
}

// List lists the entrances that match f.
func (s *ForwardSet) List(ctx context.Context, f EntranceFilter) (*model.EntranceList, error) {
	if s.has {
		l, err := s.c.Entrances(ctx, f)
		if err == nil {
			s.denNames(ctx, l.Entrances)
		}
		return l, err
	}
	fs, err := s.c.Forwards(ctx, f.Node, f.Den)
	if err != nil {
		return nil, err
	}
	l := entrance.FromForwards(fs, entrance.Filter{Kind: f.Kind, Protocol: f.Protocol})
	if f.ListenDen != "" {
		l.Entrances = []model.Entrance{} // a hub without entrances has no den entrances
	}
	return &l, nil
}

// denNames fills the den name of the relay entrances in es, which have
// only the den id: one den list for each node. A node that does not
// answer, or a den that it does not list, keeps the name empty.
func (s *ForwardSet) denNames(ctx context.Context, es []model.Entrance) {
	names := map[string]map[string]string{} // node -> den id -> name
	for i := range es {
		e := &es[i]
		if e.DenName != "" || e.Den == "" || e.Node == "" {
			continue
		}
		byID, ok := names[e.Node]
		if !ok {
			byID = map[string]string{}
			if bs, err := s.c.Dens(ctx, e.Node); err == nil {
				for _, b := range bs {
					byID[b.ID] = b.Name
				}
			}
			names[e.Node] = byID
		}
		e.DenName = byID[e.Den]
	}
}

// Update changes, starts or stops entrance e.
func (s *ForwardSet) Update(ctx context.Context, e model.Entrance, p model.EntrancePatch) (*model.Entrance, error) {
	if s.has {
		got, err := s.c.UpdateEntrance(ctx, e.Ref, p)
		if err == nil && got.DenName == "" && got.Den == e.Den {
			got.DenName = e.DenName
		}
		return got, err
	}
	if p.IdleTimeoutSec != nil || p.Access != nil || p.Route != nil {
		return nil, &Error{Status: http.StatusConflict, Code: model.ErrConflict, Detail: model.DetailNeedsUpgrade,
			Message: "the local hub has no entrances API: idle timeout, access and route changes need Knoll " +
				model.HubFeatureSince[model.HubFeatureEntrances] + " or newer. Run: knoll update"}
	}
	f, err := s.c.UpdateForward(ctx, e.ID, model.ForwardPatch{Running: p.Running, LocalPort: p.Port, Bind: p.Bind, Mode: p.Mode})
	if err != nil {
		return nil, err
	}
	got := entrance.FromForward(*f)
	return &got, nil
}

// Remove stops entrance e and forgets it.
func (s *ForwardSet) Remove(ctx context.Context, e model.Entrance) error {
	if s.has {
		return s.c.RemoveEntrance(ctx, e.Ref)
	}
	return s.c.DeleteForward(ctx, e.ID)
}

// Find returns the entrance with ref or id, or the only one whose id starts with id.
func (s *ForwardSet) Find(ctx context.Context, id string) (*model.Entrance, error) {
	all, err := s.List(ctx, EntranceFilter{})
	if err != nil {
		return nil, err
	}
	var found []model.Entrance
	for _, e := range all.Entrances {
		if e.Ref == id || e.ID == id {
			return s.named(ctx, e), nil
		}
		if strings.HasPrefix(e.ID, id) {
			found = append(found, e)
		}
	}
	switch len(found) {
	case 0:
		return nil, &Error{Status: http.StatusNotFound, Code: model.ErrNotFound, Message: "no forward " + id}
	case 1:
		return s.named(ctx, found[0]), nil
	}
	return nil, &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: fmt.Sprintf("forward %s is not unique: give more of the id", id)}
}

// named fills the den name of a relay entrance, which has only the den id:
// a change to who public must confirm that name. It keeps the id when the node does not answer.
func (s *ForwardSet) named(ctx context.Context, e model.Entrance) *model.Entrance {
	if e.DenName == "" && e.Den != "" && e.Node != "" {
		if b, err := s.c.Den(ctx, e.Node, e.Den); err == nil {
			e.DenName = b.Name
		}
	}
	return &e
}
