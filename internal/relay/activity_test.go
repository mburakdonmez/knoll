package relay

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestCleanClientName(t *testing.T) {
	for in, want := range map[string]string{
		"cli": "cli", " MCP ": "mcp", "agent:claude-code": "agent:claude-code", "a.b_c-1": "a.b_c-1",
		"": "", "bad value": "", "x/y": "", "é": "", "a1234567890123456789012345678901234567890": "",
		"a123456789012345678901234567890123456789": "a123456789012345678901234567890123456789",
	} {
		if got := cleanClientName(in); got != want {
			t.Errorf("cleanClientName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProxyIdentityHeaders(t *testing.T) {
	p := newPermTeam(t, Config{PublicURL: "https://relay.example:8443"})
	forged := http.Header{
		model.HeaderUserEmail: {"evil@example.com"}, model.HeaderTokenName: {"forged"}, model.HeaderClientIP: {"1.2.3.4"},
		model.HeaderRequestID: {"forged"}, model.HeaderRelayHost: {"evil"}, model.HeaderClient: {"CLI"}, model.HeaderAgent: {"Claude Code"},
	}
	p.tr.want(200, "", req{method: "GET", path: "/api/v1/nodes/n1/api/v1/echo/x", token: p.mgr.Token, hdr: forged})
	h := p.node.header()
	if h.Get(model.HeaderUserEmail) != "mgr@example.com" || h.Get(model.HeaderTokenName) != "" || h.Get(model.HeaderClientIP) != "127.0.0.1" ||
		h.Get(model.HeaderRelayHost) != "relay.example:8443" || h.Get(model.HeaderClient) != "cli" || h.Get(model.HeaderAgent) != "" ||
		len(h.Get(model.HeaderRequestID)) != 16 || len(h.Values(model.HeaderUserEmail)) != 1 {
		t.Fatalf("node saw %v", h)
	}
	first := h.Get(model.HeaderRequestID)

	var tok model.APIToken
	if code := p.tr.call("POST", "/api/v1/tokens", p.mgr.Token, model.APITokenRequest{Name: "deploy"}, &tok); code != 201 {
		t.Fatalf("token = %d", code)
	}
	p.tr.want(200, "", req{method: "GET", path: "/api/v1/nodes/n1/api/v1/echo/x", token: tok.Token, team: p.team.ID,
		hdr: http.Header{model.HeaderAgent: {"agent:claude-code"}, model.HeaderClient: {"bad value"}}})
	h = p.node.header()
	if h.Get(model.HeaderTokenName) != "deploy" || h.Get(model.HeaderAgent) != "agent:claude-code" || h.Get(model.HeaderClient) != "" ||
		h.Get(model.HeaderRequestID) == first {
		t.Fatalf("token call: node saw %v", h)
	}

	// The view-only VNC dial carries the same headers.
	c, _, err := dialWS(p.tr, "/api/v1/nodes/n1/api/v1/dens/"+p.ownerDen+"/vnc", p.viewer.Token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	h = p.node.header()
	if h.Get("X-Knoll-User") != p.viewer.User.ID || h.Get(model.HeaderUserEmail) != "view@example.com" || h.Get(model.HeaderRelayHost) != "relay.example:8443" {
		t.Fatalf("view-only VNC: node saw %v", h)
	}
}

func TestActivityPermissionsThroughRelay(t *testing.T) {
	p := newPermTeam(t, Config{})
	b := "/api/v1/nodes/n1/api/v1/dens/" + p.memBurr + "/activity"
	type row struct {
		method, path string
		s            model.Session
		want         int
	}
	for _, r := range []row{
		{"GET", b, p.viewer, 200},
		{"GET", b + "/status", p.viewer, 200},
		{"GET", b + "?detailed=1", p.viewer, 403},
		{"PUT", b + "/settings", p.viewer, 403},
		{"POST", b + "/delete", p.viewer, 403},
		{"POST", b + "/events", p.viewer, 403},
		{"POST", b + "/events", p.mem, 204},
		{"GET", b, p.mgr, 200},
		{"GET", b + "?detailed=1", p.mgr, 200},
		{"PUT", b + "/settings", p.mgr, 200},
		{"POST", b + "/delete", p.mgr, 200},
		{"POST", b + "/events", p.mgr, 204},
		{"GET", "/api/v1/nodes/n1/api/v1/activity/defaults", p.viewer, 404},
	} {
		var eb model.ErrorBody
		code := p.tr.do(req{method: r.method, path: r.path, token: r.s.Token, in: model.ActivityReport{Action: "forward.start"}}, &eb)
		if code != r.want {
			t.Errorf("%s %s by %s = %d %s, want %d", r.method, r.path, r.s.User.Email, code, eb.Error.Code, r.want)
		}
	}
	// Node defaults: view to read, manage to write (the fake node has no such route).
	p.tr.want(403, model.ErrForbidden, req{method: "PUT", path: "/api/v1/nodes/n1/api/v1/activity/defaults", token: p.viewer.Token})
	if code := p.tr.do(req{method: "PUT", path: "/api/v1/nodes/n1/api/v1/activity/defaults", token: p.mgr.Token}, nil); code == 403 {
		t.Errorf("manager PUT defaults = 403")
	}
}

func TestRelayActivityReports(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	fn := tr.onlineNodeWith(o.Token, team.ID, "n1", []string{model.FeatureActivity})
	old := tr.onlineNodeWith(o.Token, team.ID, "n2", []string{})
	create := func(node string) string {
		var b model.Den
		if code := tr.call("POST", "/api/v1/nodes/"+node+"/api/v1/dens", o.Token, model.CreateDenRequest{Kind: model.KindDesktop}, &b); code != 201 {
			t.Fatalf("create on %s = %d", node, code)
		}
		return b.ID
	}
	id, oldID := create("n1"), create("n2")

	tags := []string{"prod"}
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n1/dens/" + id, token: o.Token, in: model.TagsRequest{Tags: &tags},
		hdr: http.Header{model.HeaderClient: {"ui"}}})
	// The same tags again are no change.
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n1/dens/" + id, token: o.Token, in: model.TagsRequest{Tags: &tags}})
	var pu model.PortURL
	if code := tr.call("POST", "/api/v1/port-urls", o.Token, model.PortURLRequest{Node: "n1", Den: id, Port: 8000}, &pu); code != 200 {
		t.Fatalf("port url = %d", code)
	}
	waitFor(t, "two reports", func() bool { return len(fn.activityReports()) >= 2 })
	time.Sleep(100 * time.Millisecond)
	reps := fn.activityReports()
	if len(reps) != 2 {
		t.Fatalf("reports = %+v", reps)
	}
	slices.SortFunc(reps, func(a, b activityCall) int {
		if a.report.Action < b.report.Action {
			return -1
		}
		return 1
	})
	tagRep, linkRep := reps[0], reps[1]
	if tagRep.den != id || tagRep.report.Action != "den.tags" ||
		!slices.Equal(anyStrings(tagRep.report.Details["before"]), []string{}) || !slices.Equal(anyStrings(tagRep.report.Details["after"]), tags) ||
		tagRep.header.Get("X-Knoll-User") != o.User.ID || tagRep.header.Get(model.HeaderUserEmail) != "o@example.com" ||
		tagRep.header.Get(model.HeaderClient) != "ui" || tagRep.header.Get(model.HeaderRequestID) == "" {
		t.Fatalf("tag report = %+v", tagRep)
	}
	if linkRep.report.Action != "port_link.create" || linkRep.report.Details["port"] != float64(8000) || linkRep.report.Details["expires_at"] == nil {
		t.Fatalf("port link report = %+v", linkRep)
	}

	// A node without the activity feature gets no report.
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n2/dens/" + oldID, token: o.Token, in: model.TagsRequest{Tags: &tags}})
	tr.call("POST", "/api/v1/port-urls", o.Token, model.PortURLRequest{Node: "n2", Den: oldID, Port: 8000}, &pu)
	time.Sleep(200 * time.Millisecond)
	if r := old.activityReports(); len(r) != 0 {
		t.Fatalf("old node got reports %+v", r)
	}
}

func anyStrings(v any) []string {
	list, _ := v.([]any)
	out := []string{}
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}
