package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// entrancePlace is one list of entrances that can use a den port: a team as the user of a
// profile sees it, or this machine ("", "").
type entrancePlace struct{ profile, team string }

// portPlace is a place that can hold an entrance to one den port. sure is false when the relay of
// the profile is only possibly the one of the den.
type portPlace struct {
	entrancePlace
	sure bool
}

var (
	errPortUsed  = errors.New("an entrance uses it")
	errCannotAsk = errors.New("the profile cannot ask for the entrances of the team")
)

// Unused implements forward.Node. The ports share one list of each place, and wait only for the
// places that can hold an entrance to them.
func (n hubNode) Unused(ctx context.Context, ports []forward.DenPort, each func(i int, unused bool)) {
	entries, err := n.h.profiles.List()
	var mu sync.Mutex
	lists := map[entrancePlace]func() ([]model.Entrance, error){}
	list := func(pl entrancePlace) ([]model.Entrance, error) {
		mu.Lock()
		get := lists[pl]
		if get == nil {
			get = sync.OnceValues(func() ([]model.Entrance, error) { return n.entrancesAt(ctx, entries, pl) })
			lists[pl] = get
		}
		mu.Unlock()
		return get()
	}
	var wg sync.WaitGroup
	for i, p := range ports {
		wg.Go(func() {
			err := err
			if err == nil {
				err = n.unused(ctx, entries, p, list)
			}
			if err != nil {
				n.h.log.Debug("keep a den port", "den", p.Den, "port", p.Port, "err", forward.Short(err))
			}
			each(i, err == nil)
		})
	}
	wg.Wait()
}

// unused is nil when no entrance uses p. This machine must give its list, and at least one profile
// that is on the relay of the den for sure. A profile that cannot ask does not count. A profile that
// is only possibly on that relay can show an entrance, but its answer proves nothing.
func (n hubNode) unused(ctx context.Context, entries []profiles.Entry, p forward.DenPort, list func(entrancePlace) ([]model.Entrance, error)) error {
	places, needsTeam, err := n.entrancePlaces(ctx, entries, p)
	if err != nil {
		return err
	}
	errs := make([]error, len(places))
	var wg sync.WaitGroup
	for i, pl := range places {
		wg.Go(func() {
			l, err := list(pl.entrancePlace)
			// The den id only: one den can have two node refs.
			if slices.ContainsFunc(l, func(e model.Entrance) bool {
				return e.Den == p.Den && e.RemotePort == p.Port && cmp.Or(e.Protocol, model.PortProtocolTCP) == p.Protocol
			}) {
				err = errPortUsed
			}
			errs[i] = err
		})
	}
	wg.Wait()
	for i, pl := range places {
		switch err := errs[i]; {
		case err == errPortUsed:
			return err
		case !pl.sure || err == errCannotAsk:
		case err != nil:
			return err
		case pl.team != "":
			needsTeam = false
		}
	}
	if needsTeam {
		return errors.New("no profile of this machine can ask the relay team of the den")
	}
	return nil
}

// entrancePlaces are the places that can hold an entrance to p: the relay team of its den, and
// this machine for a den of this machine. An entrance to a den without a team is on its own node.
// needsTeam: a relay team can reach the den, so the team must answer.
func (n hubNode) entrancePlaces(ctx context.Context, entries []profiles.Entry, p forward.DenPort) (out []portPlace, needsTeam bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, relayTimeout)
	defer cancel()
	profile, team, nodeID, viaRelay := ParseRef(p.Node)
	if viaRelay {
		home := slices.IndexFunc(entries, func(e profiles.Entry) bool { return e.Name == profile })
		if home < 0 {
			return nil, false, errors.New("no profile " + profile)
		}
		for _, e := range entries {
			if tunnel.SameRelay(e.RelayURL, entries[home].RelayURL) {
				out = append(out, portPlace{entrancePlace{e.Name, team}, true})
			}
		}
	}
	localID, local := n.h.b.LocalNode()
	if nodeID != localID && viaRelay {
		return out, true, nil
	}
	if local == nil {
		return nil, false, errors.New("the runner is off on this machine")
	}
	b, err := n.Den(ctx, localID, p.Den)
	var se statusError
	switch {
	case errors.As(err, &se) && se.HTTPStatus() == http.StatusNotFound:
		return out, viaRelay, nil // gone, or a den of another node with the same node id
	case err != nil:
		return nil, false, err
	}
	out = append(out, portPlace{sure: true})
	linked := false
	if link := b.Labels[backend.LabelLink]; link != "" {
		var team []portPlace
		team, linked = n.linkPlaces(ctx, entries, link)
		out = append(out, team...)
	}
	return out, viaRelay || linked, nil
}

// linkPlaces are the places of the relay team of a link of this machine: one for each profile
// that can be on its relay. linked is false for a lost link, which no relay reaches.
func (n hubNode) linkPlaces(ctx context.Context, entries []profiles.Entry, link string) (out []portPlace, linked bool) {
	var teamOf func(e profiles.Entry) (team string, sure bool) // "": not on the relay
	links := n.h.b.Links()
	if i := slices.IndexFunc(links, func(l model.NodeLink) bool { return l.ID == link }); i >= 0 {
		l := links[i]
		teamOf = func(e profiles.Entry) (string, bool) {
			if tunnel.SameRelay(e.RelayURL, l.RelayURL) {
				return l.TeamID, true
			}
			if !l.Connected { // only a connected link can prove or refuse another URL
				return l.TeamID, false
			}
			on, proof := n.h.b.LinkOn(ctx, e, l.TeamID)
			if on != link {
				return "", false
			}
			return l.TeamID, proof > ProofPastURL // another server can have a past URL now
		}
	} else if host, _ := n.h.b.HostLink(ctx, profiles.Entry{}); host == link {
		teamOf = func(e profiles.Entry) (string, bool) {
			_, team := n.h.b.HostLink(ctx, e)
			return team, true
		}
	} else {
		return nil, false
	}
	places := make([]portPlace, len(entries))
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Go(func() {
			team, sure := teamOf(e)
			places[i] = portPlace{entrancePlace{e.Name, team}, sure}
		})
	}
	wg.Wait()
	return slices.DeleteFunc(places, func(pl portPlace) bool { return pl.team == "" }), true
}

// entrancesAt lists the entrances of one place. A relay answers with its own entrances and the
// den entrances of the nodes of the team, and with an error for each node that did not answer: the
// result then has both.
func (n hubNode) entrancesAt(ctx context.Context, entries []profiles.Entry, pl entrancePlace) ([]model.Entrance, error) {
	ctx, cancel := context.WithTimeout(ctx, relayTimeout)
	defer cancel()
	if pl == (entrancePlace{}) {
		localID, _ := n.h.b.LocalNode()
		var list []model.Entrance
		return list, n.h.nodeJSON(ctx, http.MethodGet, localID, "/api/v1/entrances", nil, &list)
	}
	e := entries[slices.IndexFunc(entries, func(e profiles.Entry) bool { return e.Name == pl.profile })]
	l, err := apiclient.New(e.RelayURL, e.Session).WithTeam(pl.team).Entrances(ctx, apiclient.EntranceFilter{})
	var ae *apiclient.Error
	switch {
	case errors.As(err, &ae) && slices.Contains([]int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}, ae.Status):
		return nil, errCannotAsk
	case err != nil:
		return nil, err
	case len(l.Errors) > 0:
		return l.Entrances, fmt.Errorf("node %s: %s", l.Errors[0].Name, l.Errors[0].Error)
	}
	return l.Entrances, nil
}

// holdEnded tells the forwards that the request r to the node or relay path rest ended, when it
// was the hold of an entrance.
func (h *Hub) holdEnded(r *http.Request, rest string) {
	if r.Method == http.MethodGet && strings.Contains(rest, "/entrances/") && strings.HasSuffix(rest, "/hold") {
		h.forwards.PortReleased()
	}
}

// ownCall is the context key of a port change that the hub makes for a forward or an entrance.
type ownCall struct{}

// takePort tells the forwards that a user changes a den port, so the hub does not remove it. rest
// is the escaped Node API path of r. A disable alone does not count. Call done after the change.
func (h *Hub) takePort(r *http.Request, rest string) (done func(), err error) {
	done = func() {}
	part := strings.Split(rest, "/") // "", api, v1, dens, {id}, ports, {port}
	if r.Method != http.MethodPut || r.Context().Value(ownCall{}) != nil || len(part) != 7 || part[3] != "dens" || part[5] != "ports" {
		return done, nil
	}
	den, derr := url.PathUnescape(part[4])
	num, perr := url.PathUnescape(part[6])
	port, nerr := strconv.Atoi(num)
	if derr != nil || perr != nil || nerr != nil {
		return done, nil // the node refuses it
	}
	data, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(data), r.Body), r.Body}
	var req model.PortRequest
	if json.Unmarshal(data, &req) == nil && req.Enabled != nil && !*req.Enabled && req.Name == nil && req.HTTP == nil {
		return done, nil
	}
	return h.forwards.TakePort(r.Context(), den, port, cmp.Or(r.URL.Query().Get("protocol"), model.PortProtocolTCP))
}
