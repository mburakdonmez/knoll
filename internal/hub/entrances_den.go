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
	"strings"
	"sync"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
)

// hubDenEntrances is the entrance.DenStore of a local hub, through the Node API of each node.
// Ids are <listen node ref>:<entrance id>; node and listen_node are hub node refs.
type hubDenEntrances struct{ h *Hub }

// errAcrossNodes is the answer for two nodes that are not in one relay team.
const errAcrossNodes = "a den entrance across nodes needs two nodes of the same relay team"

// unescapeRef is a node ref without path escapes.
func unescapeRef(ref string) string {
	if u, err := url.PathUnescape(ref); err == nil {
		return u
	}
	return ref
}

// denView is the hub view of the entrance e that node listen answered.
// The node gives node "" for a target on the same node, else the relay id
// of the target node, in the relay team of listen.
func denView(listen string, e model.Entrance) model.Entrance {
	e.Kind = model.EntranceDen
	e.Ref = "n:" + listen + ":" + e.ID
	e.ListenNode = listen
	switch profile, team, _, ok := ParseRef(listen); {
	case e.Node == "":
		e.Node = listen
	case ok:
		e.Node = profile + ":" + team + ":" + e.Node
	}
	return e
}

// call sends a Node API call to the node ref. A JSON body in is sent, a 2xx
// JSON answer goes into out (nil: none). A node error keeps its whole body:
// the detail, the suggested port and the permission.
func (s hubDenEntrances) call(ctx context.Context, method, node, path string, in, out any) error {
	var body io.Reader
	var size int64
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, size = bytes.NewReader(data), int64(len(data))
	}
	resp, err := s.h.nodeSend(ctx, method, url.PathEscape(node), path, body, size)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var eb model.ErrorBody
		if json.Unmarshal(raw, &eb) == nil && eb.Error.Code != "" {
			return &entrance.Error{Status: resp.StatusCode, ErrorDetail: eb.Error}
		}
		msg := strings.TrimSpace(string(raw))
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &entrance.Error{Status: resp.StatusCode, ErrorDetail: model.ErrorDetail{Code: model.ErrUnavailable, Message: fmt.Sprintf("node %s: %s", node, msg)}}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// missingEntrances are the errors of a list for the profiles and teams whose nodes are not known.
func missingEntrances(missing []model.MissingNodes) []model.EntranceListError {
	out := []model.EntranceListError{}
	for _, m := range missing {
		out = append(out, model.EntranceListError{Where: m.Ref, Name: cmp.Or(m.TeamName, m.TeamID, m.Name()), Error: m.Error, Profile: m.Profile})
	}
	return out
}

// List asks every node with the feature entrances in parallel. A failing node, profile or team adds
// an error, and so does an offline node: a relay does not tell its version. An entrance seen two
// times (this machine through a relay, two profiles of one team) shows once.
func (s hubDenEntrances) List(ctx context.Context, f entrance.Filter) model.EntranceList {
	var nodes []model.NodeSummary
	all, missing := s.h.nodeList(ctx)
	out := model.EntranceList{Entrances: []model.Entrance{}, Errors: missingEntrances(missing)}
	for _, n := range all {
		if !n.Online && n.Version == "" || model.HasFeature(n.Version, n.APIFeatures, model.FeatureEntrances) {
			nodes = append(nodes, n)
		}
	}
	type result struct {
		list []model.Entrance
		err  error
	}
	results := make([]result, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		if !n.Online {
			results[i].err = errors.New("node is offline")
			continue
		}
		wg.Go(func() {
			cctx, cancel := context.WithTimeout(ctx, s.h.denTimeout)
			defer cancel()
			results[i].err = s.call(cctx, http.MethodGet, unescapeRef(n.Ref), "/api/v1/entrances", nil, &results[i].list)
		})
	}
	wg.Wait()

	shown := s.h.listCopies(ctx, nodes, s.h.ownDens(ctx, nodes), func(i int, yield func(id, den string)) {
		for _, e := range results[i].list {
			yield(e.ID, e.ListenDen)
		}
	})
	seen := map[string]bool{}
	for _, i := range shown.order {
		n := nodes[i]
		if err := results[i].err; err != nil {
			out.Errors = append(out.Errors, model.EntranceListError{Where: n.Ref, Name: n.Name, Error: listError(err, s.h.denTimeout)})
			continue
		}
		for _, e := range results[i].list {
			key, ok := shown.key(i, e.ID)
			if !ok || seen[key] {
				continue
			}
			seen[key] = true
			out.Entrances = append(out.Entrances, denView(unescapeRef(n.Ref), e))
		}
	}
	slices.SortFunc(out.Entrances, func(a, b model.Entrance) int { return strings.Compare(a.Ref, b.Ref) })
	out.Entrances = f.Apply(out.Entrances)
	return out
}

// Create enables the target port, then makes the entrance on the listen
// node. Two different nodes must be relay nodes of one profile and team:
// the relay then grants the entrance and carries its traffic.
func (s hubDenEntrances) Create(ctx context.Context, req model.EntranceRequest) (model.Entrance, error) {
	target, listen := unescapeRef(req.Node), unescapeRef(req.ListenNode)
	body := model.EntranceRequest{Kind: model.EntranceDen, Den: req.Den, RemotePort: req.RemotePort, Protocol: req.Protocol,
		Bind: req.Bind, Port: req.Port, Mode: req.Mode, IdleTimeoutSec: req.IdleTimeoutSec, Hold: req.Hold, CreatedBy: req.CreatedBy}
	profile, team, _, viaRelay := ParseRef(listen)
	if listen != target {
		tp, tt, tid, ok := ParseRef(target)
		if !viaRelay || !ok || tp != profile || tt != team {
			return model.Entrance{}, BadRequest(errAcrossNodes)
		}
		body.Node = tid
	}
	if err := s.requireNode(ctx, listen); err != nil {
		return model.Entrance{}, err
	}
	if viaRelay {
		if err := s.requireRelay(ctx, profile); err != nil {
			return model.Entrance{}, err
		}
	}
	done, err := s.h.forwards.UsePort(ctx, req.Den, req.RemotePort, req.Protocol)
	if err != nil {
		return model.Entrance{}, err
	}
	defer done()
	if err := s.enable(ctx, target, req.Den, req.RemotePort, req.Protocol); err != nil {
		return model.Entrance{}, err
	}
	var e model.Entrance
	if err := s.call(ctx, http.MethodPost, listen, denRest(req.ListenDen)+"/entrances", body, &e); err != nil {
		return model.Entrance{}, err
	}
	if req.Hold && req.CreatedBy == model.ForwardByCLI { // `den forward --into` makes it again after a cut
		s.h.forwards.HoldPort(req.Den, req.RemotePort, req.Protocol, listenAddr(e), req.HoldPID)
	}
	return denView(listen, e), nil
}

// listenAddr names a den entrance for its hold: a command makes it again on the same address, with another id.
func listenAddr(e model.Entrance) string { return fmt.Sprintf("%s %s:%d", e.ListenDen, e.Bind, e.Port) }

// needsUpgrade is the 409 of a node or relay without a feature.
func needsUpgrade(format string, args ...any) error {
	return &entrance.Error{Status: http.StatusConflict, ErrorDetail: model.ErrorDetail{
		Code: model.ErrConflict, Detail: model.DetailNeedsUpgrade, Message: fmt.Sprintf(format, args...)}}
}

// requireNode is a 409 when the listen node has no den entrances.
func (s hubDenEntrances) requireNode(ctx context.Context, node string) error {
	var info model.NodeInfo
	if err := s.call(ctx, http.MethodGet, node, "/api/v1/node", nil, &info); err != nil {
		return err
	}
	if model.HasFeature(info.Version, info.APIFeatures, model.FeatureEntrances) {
		return nil
	}
	return needsUpgrade("node %s runs Knoll %s; den entrances need Knoll v%s or newer on the node. Upgrade it: %s",
		info.Name, info.Version, model.NodeFeatureSince[model.FeatureEntrances], apiclient.UpgradeAdvice(node, info.Version, info.APIFeatures))
}

// requireRelay is a 409 when the relay of profile cannot grant den
// entrances. A node behind an older relay refuses them with a 403.
func (s hubDenEntrances) requireRelay(ctx context.Context, profile string) error {
	e, err := s.h.profiles.Get(profile)
	if err != nil {
		return err
	}
	info, err := apiclient.New(e.RelayURL, e.Session).RelayInfo(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(model.InferFeatures(info.Version, info.APIFeatures, model.RelayFeatureSince), model.RelayFeatureEntranceDial) {
		return nil
	}
	return needsUpgrade("relay %s runs Knoll %s; den entrances need Knoll v%s or newer on the relay. The relay operator must update it",
		e.RelayURL, info.Version, model.RelayFeatureSince[model.RelayFeatureEntranceDial])
}

// enable enables the target port with its protocol when it is not enabled,
// as a machine forward does. A UDP port needs the node feature udp.
func (s hubDenEntrances) enable(ctx context.Context, node, den string, port int, protocol string) error {
	n := hubNode{s.h}
	ports, err := n.Ports(ctx, node, den)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(ports, func(p model.Port) bool {
		return p.Port == port && p.Enabled && (p.Protocol == protocol || p.Protocol == "" && protocol == model.PortProtocolTCP)
	}) {
		return nil
	}
	_, err = n.SetPort(ctx, node, den, port, protocol, model.PortRequest{Enabled: new(true)})
	return err
}

// split reads <listen node ref>:<entrance id>.
func (s hubDenEntrances) split(id string) (node, eid string, err error) {
	i := strings.LastIndexByte(id, ':')
	if i <= 0 || i == len(id)-1 {
		return "", "", BadRequest("den entrance ref %q: want n:<node>:<id>", "n:"+id)
	}
	return id[:i], id[i+1:], nil
}

func (s hubDenEntrances) Get(ctx context.Context, id string) (model.Entrance, error) {
	node, eid, err := s.split(id)
	if err != nil {
		return model.Entrance{}, err
	}
	var list []model.Entrance
	if err := s.call(ctx, http.MethodGet, node, "/api/v1/entrances", nil, &list); err != nil {
		return model.Entrance{}, err
	}
	for _, e := range list {
		if e.ID == eid {
			return denView(node, e), nil
		}
	}
	return model.Entrance{}, NotFound("no den entrance %s on node %s", eid, node)
}

func (s hubDenEntrances) Update(ctx context.Context, id string, p model.EntrancePatch) (model.Entrance, error) {
	e, err := s.Get(ctx, id)
	if err != nil {
		return model.Entrance{}, err
	}
	var got model.Entrance
	if err := s.call(ctx, http.MethodPatch, e.ListenNode, denRest(e.ListenDen)+"/entrances/"+url.PathEscape(e.ID), p, &got); err != nil {
		return model.Entrance{}, err
	}
	return denView(e.ListenNode, got), nil
}

func (s hubDenEntrances) Remove(ctx context.Context, id string) error {
	e, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := s.call(ctx, http.MethodDelete, e.ListenNode, denRest(e.ListenDen)+"/entrances/"+url.PathEscape(e.ID), nil, nil); err != nil {
		return err
	}
	s.h.forwards.UnholdPort(e.Den, e.RemotePort, cmp.Or(e.Protocol, model.PortProtocolTCP), listenAddr(e))
	return nil
}
