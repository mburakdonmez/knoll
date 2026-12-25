package hub

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// hubRelayEntrances is the entrance.RelayStore of a local hub: the relay
// entrances of each team that a profile reaches, through the relay of the
// profile. Refs are r:<profile>:<team id>:<id>, node refs are hub refs.
type hubRelayEntrances struct{ h *Hub }

func (s hubRelayEntrances) client(profile, team string) (*apiclient.Client, error) {
	e, err := s.h.profiles.Get(profile)
	if err != nil {
		return nil, err
	}
	return apiclient.New(e.RelayURL, e.Session).WithTeam(team), nil
}

// fromRelay is the hub view of an entrance of profile.
func fromRelay(profile string, e model.Entrance) model.Entrance {
	e.Ref = "r:" + profile + ":" + e.TeamID + ":" + e.ID
	e.Node = profile + ":" + e.TeamID + ":" + e.Node
	return e
}

// relayErr keeps the status, code, detail and permission of a relay error.
func relayErr(err error) error {
	var ae *apiclient.Error
	if errors.As(err, &ae) {
		return &entrance.Error{Status: ae.Status, ErrorDetail: model.ErrorDetail{Code: ae.Code, Message: ae.Message, Detail: ae.Detail, Permission: ae.Permission}}
	}
	return err
}

// List asks each (profile, team) of the relay nodes in parallel. A relay
// without routes adds nothing; a failure adds an entry to errors.
func (s hubRelayEntrances) List(ctx context.Context, f entrance.Filter) model.EntranceList {
	out := model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}}
	type pair struct{ profile, team, teamName string }
	var pairs []pair
	nodes, missing := s.h.nodeList(ctx)
	if !f.WantsKind(model.EntranceDen) { // else hubDenEntrances names them
		out.Errors = missingEntrances(missing)
	}
	for _, n := range nodes {
		p := pair{n.Profile, n.TeamID, n.TeamName}
		if n.Profile == "" || n.TeamID == "" || slices.ContainsFunc(pairs, func(q pair) bool { return q.profile == p.profile && q.team == p.team }) {
			continue
		}
		pairs = append(pairs, p)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, p := range pairs {
		wg.Go(func() {
			c, err := s.client(p.profile, p.team)
			var l *model.EntranceList
			if err == nil {
				l, err = c.TeamEntrances(ctx, p.team)
			}
			mu.Lock()
			defer mu.Unlock()
			var ae *apiclient.Error
			if errors.As(err, &ae) && ae.Detail == model.DetailNeedsUpgrade {
				return // an older relay has no relay entrances
			}
			if err != nil {
				out.Errors = append(out.Errors, model.EntranceListError{Where: p.profile + " " + p.team, Name: p.teamName, Error: err.Error()})
				return
			}
			for _, e := range l.Entrances {
				out.Entrances = append(out.Entrances, fromRelay(p.profile, e))
			}
		})
	}
	wg.Wait()
	slices.SortFunc(out.Entrances, func(a, b model.Entrance) int { return strings.Compare(a.Ref, b.Ref) })
	out.Entrances = f.Apply(out.Entrances)
	return out
}

// Create makes the entrance in the relay of the node ref.
func (s hubRelayEntrances) Create(ctx context.Context, req model.EntranceRequest) (model.Entrance, error) {
	profile, team, nodeID, ok := ParseRef(req.Node)
	if !ok {
		return model.Entrance{}, BadRequest("a %s needs a node of a relay (profile:team:node), got %q", req.Kind, req.Node)
	}
	c, err := s.client(profile, team)
	if err != nil {
		return model.Entrance{}, err
	}
	done, err := s.h.forwards.UsePort(ctx, req.Den, req.RemotePort, req.Protocol)
	if err != nil {
		return model.Entrance{}, err
	}
	defer done()
	req.Node = nodeID
	e, err := c.CreateTeamEntrance(ctx, team, req)
	if err != nil {
		return model.Entrance{}, relayErr(err)
	}
	return fromRelay(profile, *e), nil
}

// split reads <profile>:<team>:<id>.
func (s hubRelayEntrances) split(id string) (*apiclient.Client, string, string, string, error) {
	profile, team, eid, ok := ParseRef(id)
	if !ok {
		return nil, "", "", "", BadRequest("relay entrance ref %q: want r:<profile>:<team>:<id>", "r:"+id)
	}
	c, err := s.client(profile, team)
	if errors.Is(err, profiles.ErrNotFound) {
		return nil, "", "", "", NotFound("no profile %s", profile)
	}
	return c, profile, team, eid, err
}

func (s hubRelayEntrances) Get(ctx context.Context, id string) (model.Entrance, error) {
	c, profile, team, eid, err := s.split(id)
	if err != nil {
		return model.Entrance{}, err
	}
	e, err := c.TeamEntrance(ctx, team, eid)
	if err != nil {
		return model.Entrance{}, relayErr(err)
	}
	return fromRelay(profile, *e), nil
}

func (s hubRelayEntrances) Update(ctx context.Context, id string, p model.EntrancePatch) (model.Entrance, error) {
	c, profile, team, eid, err := s.split(id)
	if err != nil {
		return model.Entrance{}, err
	}
	e, err := c.UpdateTeamEntrance(ctx, team, eid, p)
	if err != nil {
		return model.Entrance{}, relayErr(err)
	}
	return fromRelay(profile, *e), nil
}

func (s hubRelayEntrances) Remove(ctx context.Context, id string) error {
	c, _, team, eid, err := s.split(id)
	if err != nil {
		return err
	}
	return relayErr(c.RemoveTeamEntrance(ctx, team, eid))
}
