package relay

import (
	"slices"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The proxy keeps only the dens the caller may view in metrics/current;
// a history needs view on the den, the processes need use.
func TestMetricsProxyPermissions(t *testing.T) {
	p := newPermTeam(t, Config{})
	p.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + p.team.ID + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "role:viewer", Resource: "den-tag:secret", Actions: []string{"view"}, Effect: "deny"}})
	const n1 = "/api/v1/nodes/n1/api/v1/metrics"
	ids := func(s model.Session) []string {
		t.Helper()
		var cur model.MetricsCurrent
		if code := p.tr.call("GET", n1+"/current", s.Token, nil, &cur); code != 200 {
			t.Fatalf("current = %d", code)
		}
		if cur.Node.NodeID != "n1" {
			t.Fatalf("node = %+v", cur.Node)
		}
		var out []string
		for _, b := range cur.Dens {
			out = append(out, b.DenID)
		}
		return out
	}
	if got := ids(p.owner); len(got) != 3 || !slices.Contains(got, p.secretDen) {
		t.Fatalf("owner dens = %v", got)
	}
	if got := ids(p.viewer); len(got) != 2 || slices.Contains(got, p.secretDen) {
		t.Fatalf("viewer dens = %v", got)
	}

	sb := n1 + "/dens/" + p.secretDen
	p.tr.want(403, model.ErrForbidden, req{method: "GET", path: sb + "?step=10", token: p.viewer.Token})
	p.tr.want(200, "", req{method: "GET", path: sb + "?step=10", token: p.cont.Token})
	p.tr.want(200, "", req{method: "GET", path: n1 + "/node", token: p.viewer.Token})
	p.tr.want(403, model.ErrForbidden, req{method: "GET", path: sb + "/processes", token: p.cont.Token})
	p.tr.want(403, model.ErrForbidden, req{method: "GET", path: n1 + "/dens/" + p.ownerDen + "/processes", token: p.viewer.Token})
	p.tr.want(200, "", req{method: "GET", path: sb + "/processes?limit=5", token: p.mgr.Token})
	p.tr.want(200, "", req{method: "GET", path: n1 + "/dens/" + p.memBurr + "/processes", token: p.mem.Token})
	p.tr.want(403, model.ErrForbidden, req{method: "GET", path: n1 + "/dens/" + p.ownerDen + "/processes", token: p.mem.Token})
}

// GET /api/v1/metrics/current of the relay lists the nodes with the feature,
// filtered per den. An old node and an offline node add errors.
func TestMetricsAggregate(t *testing.T) {
	p := newPermTeam(t, Config{})
	n2 := p.tr.onlineNodeWith(p.owner.Token, p.team.ID, "n2", model.NodeFeatures())
	n2.add(2)
	if _, code := p.tr.register(p.owner.Token, p.team.ID, model.RegisterNodeRequest{NodeID: "n3", Name: "n3"}); code != 200 {
		t.Fatalf("register n3 = %d", code)
	}
	list := func(s model.Session, query string) model.MetricsList {
		t.Helper()
		var l model.MetricsList
		if code := p.tr.call("GET", "/api/v1/metrics/current"+query, s.Token, nil, &l); code != 200 {
			t.Fatalf("list = %d", code)
		}
		return l
	}
	all := list(p.owner, "")
	if len(all.Nodes) != 1 || all.Nodes[0].NodeRef != "n2" || all.Nodes[0].Via != "relay" || all.Nodes[0].TeamID != p.team.ID {
		t.Fatalf("nodes = %+v", all.Nodes)
	}
	if len(all.Dens) != 2 || all.Dens[0].NodeID != "n2" || all.Dens[0].NodeName != "fake-n2" {
		t.Fatalf("dens = %+v", all.Dens)
	}
	errs := map[string]model.MetricsListError{}
	for _, e := range all.Errors {
		errs[e.NodeRef] = e
	}
	if e := errs["n1"]; len(errs) != 2 || e.NeedsVersion != "0.2.15" {
		t.Fatalf("errors = %+v", all.Errors)
	}
	if e := errs["n3"]; e.Error != "node is offline" || e.NeedsVersion != "" {
		t.Fatalf("n3 error = %+v", e)
	}

	// A viewer denied on the node tag sees nothing of n2.
	p.tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n2", token: p.owner.Token, in: model.TagsRequest{Tags: &[]string{"gpu"}}})
	p.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + p.team.ID + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "role:viewer", Resource: "node-tag:gpu", Actions: []string{"view"}, Effect: "deny"}})
	if vl := list(p.viewer, ""); len(vl.Nodes) != 0 || len(vl.Dens) != 0 || len(vl.Errors) != 2 {
		t.Fatalf("viewer list = %+v", vl)
	}
	if one := list(p.mem, "?node=n2"); len(one.Nodes) != 1 || len(one.Dens) != 2 || len(one.Errors) != 0 {
		t.Fatalf("?node=n2 = %+v", one)
	}
}

// The dens of metrics/current through the relay aggregate drop those the
// caller may not view.
func TestMetricsAggregateFiltersDens(t *testing.T) {
	p := newPermTeam(t, Config{})
	p.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + p.team.ID + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "role:viewer", Resource: "den-tag:secret", Actions: []string{"view"}, Effect: "deny"}})
	var created model.Den
	p.tr.onlineNodeWith(p.owner.Token, p.team.ID, "n2", model.NodeFeatures())
	if code := p.tr.call("POST", "/api/v1/nodes/n2/api/v1/dens", p.owner.Token, model.CreateDenRequest{Kind: model.KindDesktop}, &created); code != 201 {
		t.Fatalf("create = %d", code)
	}
	if code := p.tr.call("POST", "/api/v1/nodes/n2/api/v1/dens", p.owner.Token, model.CreateDenRequest{Kind: model.KindDesktop}, nil); code != 201 {
		t.Fatalf("create = %d", code)
	}
	tags := []string{"secret"}
	p.tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n2/dens/" + created.ID, token: p.owner.Token, in: model.TagsRequest{Tags: &tags}})
	var l model.MetricsList
	if code := p.tr.call("GET", "/api/v1/metrics/current?node=n2", p.viewer.Token, nil, &l); code != 200 {
		t.Fatalf("list = %d", code)
	}
	if len(l.Dens) != 1 || l.Dens[0].Usage.DenID == created.ID {
		t.Fatalf("viewer dens = %+v", l.Dens)
	}
}
