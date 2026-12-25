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

// Unused implements forward.Node with one list of each place that can hold an entrance to
// one of the ports. A place that fails keeps only the ports that it can hold.
func (n hubNode) Unused(ctx context.Context, ports []forward.DenPort) []bool {
	out := make([]bool, len(ports))
	entries, err := n.h.profiles.List()
	if err != nil {
		n.h.log.Warn("read profiles", "err", err)
		return out
	}
	type answer struct {
		list []model.Entrance
		err  error
	}
	places := make([][]entrancePlace, len(ports))
	answers := map[entrancePlace]*answer{}
	for i, p := range ports {
		if places[i], err = n.entrancePlaces(ctx, entries, p); err != nil {
			n.h.log.Debug("keep a den port", "den", p.Den, "port", p.Port, "err", err)
			continue
		}
		out[i] = true
		for _, pl := range places[i] {
			answers[pl] = &answer{}
		}
	}
	var wg sync.WaitGroup
	for pl, a := range answers {
		wg.Go(func() { a.list, a.err = n.entrancesAt(ctx, entries, pl) })
	}
	wg.Wait()
	for i, p := range ports {
		for _, pl := range places[i] {
			a := answers[pl]
			if a.err != nil {
				n.h.log.Debug("keep a den port", "den", p.Den, "port", p.Port, "err", a.err)
			}
			// The den id only: one den can have two node refs.
			out[i] = out[i] && a.err == nil && !slices.ContainsFunc(a.list, func(e model.Entrance) bool {
				return e.Den == p.Den && e.RemotePort == p.Port && cmp.Or(e.Protocol, model.PortProtocolTCP) == p.Protocol
			})
		}
	}
	return out
}

// entrancePlaces are the places that can hold an entrance to p: the relay team of its den, and
// this machine for a den of this machine. An entrance to a den without a team is on its own node.
func (n hubNode) entrancePlaces(ctx context.Context, entries []profiles.Entry, p forward.DenPort) ([]entrancePlace, error) {
	var out []entrancePlace
	profile, team, nodeID, viaRelay := ParseRef(p.Node)
	if viaRelay {
		home := slices.IndexFunc(entries, func(e profiles.Entry) bool { return e.Name == profile })
		if home < 0 {
			return nil, errors.New("no profile " + profile)
		}
		for _, e := range entries {
			if tunnel.SameRelay(e.RelayURL, entries[home].RelayURL) {
				out = append(out, entrancePlace{e.Name, team})
			}
		}
	}
	localID, local := n.h.b.LocalNode()
	if nodeID != localID && viaRelay {
		return out, nil
	}
	if local == nil {
		return nil, errors.New("the runner is off on this machine")
	}
	b, err := n.Den(ctx, localID, p.Den)
	var se statusError
	switch {
	case errors.As(err, &se) && se.HTTPStatus() == http.StatusNotFound:
		return out, nil // gone, or a den of another node with the same node id
	case err != nil:
		return nil, err
	}
	out = append(out, entrancePlace{})
	if link := b.Labels[backend.LabelLink]; link != "" {
		out = append(out, n.linkPlaces(ctx, entries, link)...)
	}
	return out, nil
}

// linkPlaces are the places of the relay team of a link of this machine.
func (n hubNode) linkPlaces(ctx context.Context, entries []profiles.Entry, link string) (out []entrancePlace) {
	links := n.h.b.Links()
	if i := slices.IndexFunc(links, func(l model.NodeLink) bool { return l.ID == link }); i >= 0 {
		l := links[i]
		for _, e := range entries {
			// Only a connected link proves that a profile with another URL has another relay.
			same := !l.Connected || tunnel.SameRelay(e.RelayURL, l.RelayURL)
			if !same {
				on, _ := n.h.b.LinkOn(ctx, e, l.TeamID)
				same = on == link
			}
			if same {
				out = append(out, entrancePlace{e.Name, l.TeamID})
			}
		}
		return out
	}
	// The relay of this process, which answers, or a lost link, which no relay reaches.
	states, err := n.h.profileStates(ctx)
	if err != nil {
		n.h.log.Warn("read profiles", "err", err)
	}
	for _, st := range states {
		if st.err != nil {
			continue
		}
		for _, t := range st.me.Teams {
			if on, _ := n.h.b.LinkOn(ctx, st.entry, t.ID); on == link {
				out = append(out, entrancePlace{st.entry.Name, t.ID})
			}
		}
	}
	return out
}

// entrancesAt lists the entrances of one place. A relay answers with its own entrances and the
// den entrances of the nodes of the team, and with an error for each node that did not answer.
func (n hubNode) entrancesAt(ctx context.Context, entries []profiles.Entry, pl entrancePlace) ([]model.Entrance, error) {
	if pl == (entrancePlace{}) {
		localID, _ := n.h.b.LocalNode()
		var list []model.Entrance
		return list, n.h.nodeJSON(ctx, http.MethodGet, localID, "/api/v1/entrances", nil, &list)
	}
	e := entries[slices.IndexFunc(entries, func(e profiles.Entry) bool { return e.Name == pl.profile })]
	l, err := apiclient.New(e.RelayURL, e.Session).WithTeam(pl.team).Entrances(ctx, apiclient.EntranceFilter{})
	var ae *apiclient.Error
	switch {
	case errors.As(err, &ae) && (ae.Status == http.StatusNotFound || ae.Status == http.StatusForbidden):
		return nil, nil // the user of this profile is not in the team
	case err != nil:
		return nil, err
	case len(l.Errors) > 0:
		return nil, fmt.Errorf("node %s: %s", l.Errors[0].Name, l.Errors[0].Error)
	}
	return l.Entrances, nil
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
