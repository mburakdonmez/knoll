package relay

import (
	"slices"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// GET /api/v1/dens lists the team's dens over every node the caller may
// view, filtered per den; an offline node adds an error.
func TestDensAggregateFiltersByView(t *testing.T) {
	p := newPermTeam(t, Config{})
	tp := "/api/v1/teams/" + p.team.ID
	n2 := p.tr.onlineNode(p.owner.Token, p.team.ID, "n2")
	n2.add(1)
	if _, code := p.tr.register(p.owner.Token, p.team.ID, model.RegisterNodeRequest{NodeID: "n3", Name: "n3"}); code != 200 {
		t.Fatalf("register n3 = %d", code)
	}
	p.tr.want(201, "", req{method: "POST", path: tp + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "role:viewer", Resource: "den-tag:secret", Actions: []string{"view"}, Effect: "deny"}})
	p.tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n2", token: p.owner.Token, in: model.TagsRequest{Tags: &[]string{"gpu"}}})
	p.tr.want(201, "", req{method: "POST", path: tp + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "role:viewer", Resource: "node-tag:gpu", Actions: []string{"view"}, Effect: "deny"}})

	list := func(s model.Session, query string) model.DenList {
		t.Helper()
		var l model.DenList
		if code := p.tr.call("GET", "/api/v1/dens"+query, s.Token, nil, &l); code != 200 {
			t.Fatalf("list = %d", code)
		}
		return l
	}
	all := list(p.owner, "")
	if len(all.Dens) != 4 || len(all.Errors) != 1 || all.Errors[0].NodeRef != "n3" || all.Errors[0].Error != "node is offline" {
		t.Fatalf("owner list = %+v", all)
	}
	for _, e := range all.Dens {
		if e.TeamID != p.team.ID || e.TeamName != p.team.Name || e.Via != "relay" || e.NodeRef != e.NodeID || e.RelayURL == "" || e.Den.Allowed == nil {
			t.Fatalf("entry %+v", e)
		}
	}

	vl := list(p.viewer, "")
	var ids []string
	for _, e := range vl.Dens {
		ids = append(ids, e.Den.ID)
		if e.NodeID != "n1" || !slices.Equal(e.Den.Allowed, []string{"connect", "view"}) {
			t.Fatalf("viewer entry %+v", e)
		}
	}
	if len(ids) != 2 || slices.Contains(ids, p.secretDen) || len(vl.Errors) != 1 {
		t.Fatalf("viewer list = %+v", vl)
	}

	if one := list(p.mem, "?node=n2"); len(one.Dens) != 1 || one.Dens[0].NodeName != "fake-n2" || len(one.Errors) != 0 {
		t.Fatalf("?node=n2 = %+v", one)
	}
}
