package runner_test

import (
	"net/http"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Detailed report actions count only in detailed mode, like the input group.
func TestActivityDetailedReport(t *testing.T) {
	a := newActHarness(t)
	basic := a.create(model.CreateDenRequest{Kind: model.KindShell})
	detailed := a.create(model.CreateDenRequest{Kind: model.KindShell, Activity: &model.ActivitySettings{Mode: model.ActivityDetailed}})
	report := model.ActivityReport{Action: "entrance.connections", Target: "be_0123456789ab", Details: map[string]any{"count": 3}}
	for _, b := range []model.Den{basic, detailed} {
		if code := a.call("POST", "/api/v1/dens/"+b.ID+"/activity/events", report, nil); code != 204 {
			t.Fatalf("report: %d", code)
		}
		if code := a.call("POST", "/api/v1/dens/"+b.ID+"/activity/events", model.ActivityReport{Action: "entrance.create", Target: "be_0123456789ab"}, nil); code != 204 {
			t.Fatalf("create report: %d", code)
		}
	}
	for _, e := range a.events(basic.ID, "") {
		if e.Action == "entrance.connections" {
			t.Fatalf("a detailed report in basic mode: %+v", e)
		}
	}
	if e := a.one(basic.ID, "entrance.create"); e.Detailed || e.Group != model.ActivityGroupPorts {
		t.Fatalf("create entry %+v", e)
	}
	if e := a.one(detailed.ID, "entrance.connections"); !e.Detailed || e.Group != model.ActivityGroupPorts {
		t.Fatalf("detailed entry %+v", e)
	}
}

// The entrance endpoints on a real runner: the port must be enabled, a link
// needs the grant, the node logs the create in both dens.
func TestEntrancesAPI(t *testing.T) {
	a := newActHarness(t)
	a.hdr = http.Header{model.HeaderClient: {"cli"}}
	db := a.create(model.CreateDenRequest{Kind: model.KindShell})
	app := a.create(model.CreateDenRequest{Kind: model.KindShell})
	path := "/api/v1/dens/" + app.ID + "/entrances"
	req := model.EntranceRequest{Den: db.ID, RemotePort: 5432, Mode: model.ForwardPersistent}
	if code := a.call("POST", path, req, nil); code != 409 {
		t.Fatalf("create before enable: %d", code)
	}
	a.call("PUT", "/api/v1/dens/"+db.ID+"/ports/5432", model.PortRequest{}, nil)
	var e model.Entrance
	if code := a.call("POST", path, req, &e); code != 201 || e.State != model.ForwardListening || e.Port != 5432 || e.CreatedBy != "cli" {
		t.Fatalf("create: %d %+v", code, e)
	}
	for _, id := range []string{app.ID, db.ID} {
		if ev := a.one(id, "entrance.create"); ev.Target != e.ID || ev.Actor.Kind != model.ActorLocal {
			t.Fatalf("create entry of %s: %+v", id, ev)
		}
	}
	var list []model.Entrance
	if code := a.call("GET", "/api/v1/entrances", nil, &list); code != 200 || len(list) != 1 || list[0].ID != e.ID {
		t.Fatalf("list: %d %+v", code, list)
	}
	// A link does not see the local dens, and needs a grant.
	a.link = "link-1"
	if code := a.call("POST", path, req, nil); code != 403 {
		t.Fatalf("linked create without a grant: %d", code)
	}
	if code := a.call("GET", "/api/v1/entrances", nil, &list); code != 200 || len(list) != 0 {
		t.Fatalf("linked list: %d %+v", code, list)
	}
	a.link = ""
	if code := a.call("DELETE", path+"/"+e.ID, nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	a.one(app.ID, "entrance.remove")
	if code := a.call("DELETE", path+"/"+e.ID, nil, nil); code != 404 {
		t.Fatalf("second delete: %d", code)
	}
}
