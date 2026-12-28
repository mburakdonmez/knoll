package relay

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
)

// permTeam is a team with an online node, every role, a group, and dens
// of two creators.
type permTeam struct {
	tr                    *testRelay
	team                  model.Team
	owner, mgr, mem, cont model.Session // cont is a member in group "contractors"
	viewer                model.Session
	node                  *fakeNode
	ownerDen, memBurr     string
	secretDen             string // tagged "secret", created by the owner
}

func newPermTeam(t *testing.T, cfg Config) *permTeam {
	tr := newTestRelay(t, cfg)
	p := &permTeam{tr: tr}
	p.owner = tr.signup("owner@example.com")
	p.team = tr.firstTeam(p.owner.Token)
	p.mgr = tr.join(p.owner.Token, p.team.ID, "mgr@example.com", model.RoleManager)
	p.mem = tr.join(p.owner.Token, p.team.ID, "mem@example.com", model.RoleMember)
	p.cont = tr.join(p.owner.Token, p.team.ID, "cont@example.com", model.RoleMember)
	p.viewer = tr.join(p.owner.Token, p.team.ID, "view@example.com", model.RoleViewer)
	p.node = tr.onlineNode(p.owner.Token, p.team.ID, "n1")
	p.ownerDen = p.create(p.owner, 201)
	p.memBurr = p.create(p.mem, 201)
	p.secretDen = p.create(p.owner, 201)
	tags := []string{"secret"}
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n1/dens/" + p.secretDen, token: p.owner.Token, in: model.TagsRequest{Tags: &tags}})
	members := []string{p.cont.User.ID}
	var g model.Group
	tr.call("POST", "/api/v1/teams/"+p.team.ID+"/groups", p.owner.Token, model.GroupRequest{Name: "contractors", Members: &members}, &g)
	tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + p.team.ID + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "group:" + g.ID, Resource: "den-tag:secret", Actions: []string{"use"}, Effect: "deny"}})
	return p
}

func (p *permTeam) create(s model.Session, want int) string {
	p.tr.t.Helper()
	var b model.Den
	code := p.tr.call("POST", "/api/v1/nodes/n1/api/v1/dens", s.Token, model.CreateDenRequest{Kind: model.KindDesktop}, &b)
	if code != want {
		p.tr.t.Fatalf("create by %s = %d, want %d", s.User.Email, code, want)
	}
	if code == 201 && (b.CreatedBy == nil || b.CreatedBy.ID != s.User.ID || slices.Contains(b.Tags, "forged") || slices.Contains(b.Allowed, "everything")) {
		p.tr.t.Fatalf("created den = %+v", b)
	}
	return b.ID
}

func TestPermissionMatrixThroughTunnel(t *testing.T) {
	p := newPermTeam(t, Config{})
	// Members may use dens of others: the secret rule must still deny the group.
	use := []string{"view", "use"}
	p.tr.want(200, "", req{method: "PATCH", path: "/api/v1/teams/" + p.team.ID, token: p.owner.Token, in: model.UpdateTeamRequest{Settings: &model.TeamSettings{MemberDenActions: use}}})
	ob, mb, sb := p.ownerDen, p.memBurr, p.secretDen
	b := func(id, sub string) string {
		if sub == "" {
			return "/api/v1/nodes/n1/api/v1/dens/" + id
		}
		return "/api/v1/nodes/n1/api/v1/dens/" + id + "/" + sub
	}
	who := map[string]model.Session{"owner": p.owner, "mgr": p.mgr, "mem": p.mem, "cont": p.cont, "viewer": p.viewer}
	type row struct {
		method, path string
		ok           []string // callers that pass the permission check
	}
	all := []string{"owner", "mgr", "mem", "cont", "viewer"}
	rows := []row{
		{"GET", "/api/v1/nodes/n1/api/v1/node", all},
		{"GET", "/api/v1/nodes/n1/api/v1/engines", all},
		{"GET", "/api/v1/nodes/n1/api/v1/dens", all},
		{"GET", b(ob, ""), all},
		{"GET", b(ob, "screenshot"), all},
		{"GET", b(ob, "logs"), all},
		{"POST", b(ob, "start"), []string{"owner", "mgr", "mem", "cont"}},
		{"POST", b(ob, "stop"), []string{"owner", "mgr", "mem", "cont"}},
		{"POST", b(ob, "exec"), []string{"owner", "mgr", "mem", "cont"}},
		{"POST", b(ob, "input"), []string{"owner", "mgr", "mem", "cont"}},
		{"GET", b(ob, "files") + "?path=/x", []string{"owner", "mgr", "mem", "cont"}},
		{"PUT", b(ob, "files") + "?path=/x", []string{"owner", "mgr", "mem", "cont"}},
		{"GET", b(ob, "fs/list") + "?path=/home/knoll&hidden=1", []string{"owner", "mgr", "mem", "cont"}},
		{"GET", b(ob, "fs/stat") + "?path=/x", []string{"owner", "mgr", "mem", "cont"}},
		{"GET", b(ob, "fs/archive") + "?path=/x&format=zip", []string{"owner", "mgr", "mem", "cont"}},
		{"POST", b(ob, "fs/delete"), []string{"owner", "mgr", "mem", "cont"}},
		{"POST", b(ob, "fs/move"), []string{"owner", "mgr", "mem", "cont"}},
		{"GET", b(ob, "fs/list") + "?path=/root&as=root", []string{"owner", "mgr"}},
		{"GET", b(ob, "files") + "?path=/etc/shadow&as=root", []string{"owner", "mgr"}},
		{"PUT", b(ob, "files") + "?as=root&path=/etc/x", []string{"owner", "mgr"}},
		{"POST", b(ob, "fs/chmod") + "?a%73=root", []string{"owner", "mgr"}},
		{"GET", b(sb, "fs/list") + "?path=/", []string{"owner", "mgr", "mem"}},
		{"POST", b(sb, "exec"), []string{"owner", "mgr", "mem"}},
		{"POST", b(sb, "start"), []string{"owner", "mgr", "mem"}},
		{"GET", b(sb, "screenshot"), all},
		{"POST", b(mb, "exec"), []string{"owner", "mgr", "mem", "cont"}},
		{"POST", "/api/v1/nodes/n1/api/v1/engines/builtin", []string{"owner", "mgr"}},
		{"POST", "/api/v1/nodes/n1/api/v1/unknown", []string{"owner", "mgr"}},
		{"GET", b(ob, "unknown"), []string{"owner", "mgr"}},
	}
	for _, r := range rows {
		for _, name := range all {
			var eb model.ErrorBody
			code := p.tr.do(req{method: r.method, path: r.path, token: who[name].Token, in: map[string]any{}}, &eb)
			allowed := code != 403
			if allowed != slices.Contains(r.ok, name) || code == 403 && eb.Error.Code != model.ErrForbidden {
				t.Errorf("%s %s by %s = %d %s", r.method, r.path, name, code, eb.Error.Code)
			}
		}
	}
	// Terminal (use) through a WebSocket.
	for name, wantOK := range map[string]bool{"mem": true, "viewer": false, "cont": false} {
		id := ob
		if name == "cont" {
			id = sb
		}
		_, _, err := dialWS(p.tr, b(id, "terminal"), who[name].Token, nil)
		if (err == nil) != wantOK {
			t.Errorf("terminal by %s: err %v", name, err)
		}
	}

	// Deleting: members delete their own dens only (team default).
	p.tr.want(403, model.ErrForbidden, req{method: "DELETE", path: b(ob, ""), token: p.mem.Token})
	p.tr.want(403, model.ErrForbidden, req{method: "DELETE", path: b(mb, "") + "?forget=true", token: p.viewer.Token})
	p.tr.want(204, "", req{method: "DELETE", path: b(mb, "") + "?forget=true", token: p.mem.Token})
	if want := []string{"/api/v1/dens/" + mb + "?forget=true"}; !slices.Equal(p.node.deletes, want) {
		t.Errorf("deletes on the node %v, want %v", p.node.deletes, want)
	}
	p.tr.want(204, "", req{method: "DELETE", path: b(ob, ""), token: p.mgr.Token})
	if p.tr.firstTeam(p.owner.Token).Usage.Dens != 1 {
		t.Fatalf("usage after deletes = %+v", p.tr.firstTeam(p.owner.Token).Usage)
	}
	// Viewers cannot create.
	p.create(p.viewer, 403)
	p.create(p.cont, 201)
}

// Jobs: view lists them, cancel and retry need manage on the node.
func TestJobsNeedManageToChange(t *testing.T) {
	p := newPermTeam(t, Config{})
	const jobs = "/api/v1/nodes/n1/api/v1/jobs"
	for _, s := range []model.Session{p.mem, p.viewer, p.owner} {
		var list []model.Job
		if code := p.tr.call("GET", jobs, s.Token, nil, &list); code != 200 || list == nil {
			t.Fatalf("list by %s = %d", s.User.Email, code)
		}
	}
	for _, s := range []model.Session{p.mem, p.viewer} {
		p.tr.want(403, model.ErrForbidden, req{method: "DELETE", path: jobs + "/job_1", token: s.Token})
		p.tr.want(403, model.ErrForbidden, req{method: "POST", path: jobs + "/job_1/retry", token: s.Token})
	}
	var j model.Job
	if code := p.tr.call("DELETE", jobs+"/job_1", p.owner.Token, nil, &j); code != 200 || j.ID != "job_1" || j.State != model.JobCanceled {
		t.Fatalf("cancel by owner = %d %+v", code, j)
	}
	if code := p.tr.call("POST", jobs+"/job_1/retry", p.owner.Token, nil, &j); code != 200 || j.State != model.JobQueued {
		t.Fatalf("retry by owner = %d %+v", code, j)
	}
}

func TestUpgradeNeedsTheUpgradeAction(t *testing.T) {
	p := newPermTeam(t, Config{})
	const up = "/api/v1/nodes/n1/api/v1/upgrade"
	for _, s := range []model.Session{p.mem, p.viewer, p.cont} {
		p.tr.want(403, model.ErrForbidden, req{method: "POST", path: up, token: s.Token})
	}
	for _, s := range []model.Session{p.owner, p.mgr} {
		var res model.UpgradeResponse
		if code := p.tr.call("POST", up, s.Token, nil, &res); code != 202 || res.Job == nil {
			t.Fatalf("upgrade by %s = %d %+v", s.User.Email, code, res)
		}
	}
	// manage alone does not give upgrade.
	rules := "/api/v1/teams/" + p.team.ID + "/rules"
	p.tr.want(201, "", req{method: "POST", path: rules, token: p.owner.Token,
		in: model.RuleRequest{Subject: "user:" + p.mem.User.ID, Resource: "nodes:*", Actions: []string{"manage"}, Effect: "allow"}})
	p.tr.want(403, model.ErrForbidden, req{method: "POST", path: up, token: p.mem.Token})
	p.tr.want(201, "", req{method: "POST", path: rules, token: p.owner.Token,
		in: model.RuleRequest{Subject: "role:member", Resource: "node:n1", Actions: []string{"upgrade"}, Effect: "allow"}})
	p.tr.want(202, "", req{method: "POST", path: up, token: p.mem.Token})
	for _, n := range p.tr.nodes(p.mem.Token, p.team.ID) {
		if !slices.Contains(n.Allowed, model.ActionUpgrade) {
			t.Fatalf("allowed of the member = %v", n.Allowed)
		}
	}
	// Deny wins: the contractors group keeps no upgrade.
	var gs []model.Group
	p.tr.call("GET", "/api/v1/teams/"+p.team.ID+"/groups", p.owner.Token, nil, &gs)
	p.tr.want(201, "", req{method: "POST", path: rules, token: p.owner.Token,
		in: model.RuleRequest{Subject: "group:" + gs[0].ID, Resource: "nodes:*", Actions: []string{"upgrade"}, Effect: "deny"}})
	p.tr.want(403, model.ErrForbidden, req{method: "POST", path: up, token: p.cont.Token})
	p.tr.want(202, "", req{method: "POST", path: up, token: p.mem.Token})
}

func TestListFilteringAndNodeVisibility(t *testing.T) {
	p := newPermTeam(t, Config{})
	tp := "/api/v1/teams/" + p.team.ID
	// Viewers may not see secret dens.
	p.tr.want(201, "", req{method: "POST", path: tp + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "role:viewer", Resource: "den-tag:secret", Actions: []string{"view"}, Effect: "deny"}})
	list := func(s model.Session) map[string]model.Den {
		var bs []model.Den
		if code := p.tr.call("GET", "/api/v1/nodes/n1/api/v1/dens", s.Token, nil, &bs); code != 200 {
			t.Fatalf("list = %d", code)
		}
		out := map[string]model.Den{}
		for _, b := range bs {
			out[b.ID] = b
		}
		return out
	}
	vl := list(p.viewer)
	if len(vl) != 2 || vl[p.secretDen].ID != "" {
		t.Fatalf("viewer list = %+v", vl)
	}
	ml := list(p.mem)
	own, other, secret := ml[p.memBurr], ml[p.ownerDen], ml[p.secretDen]
	if own.CreatedBy == nil || own.CreatedBy.Email != "mem@example.com" || !slices.Equal(own.Allowed, []string{"connect", "delete", "expose.link", "expose.team", "forward", "manage", "use", "view"}) {
		t.Fatalf("own den = %+v", own)
	}
	if !slices.Equal(other.Allowed, []string{"connect", "view"}) || !slices.Equal(secret.Tags, []string{"secret"}) {
		t.Fatalf("other %+v secret %+v", other, secret)
	}
	p.tr.want(404, "", req{method: "PATCH", path: "/api/v1/nodes/n1/dens/" + p.secretDen, token: p.viewer.Token, in: model.TagsRequest{Tags: &[]string{}}})
	p.tr.want(403, model.ErrForbidden, req{method: "GET", path: "/api/v1/nodes/n1/api/v1/dens/" + p.secretDen, token: p.viewer.Token})
	p.tr.want(403, model.ErrForbidden, req{method: "PATCH", path: "/api/v1/nodes/n1/dens/" + p.ownerDen, token: p.mem.Token, in: model.TagsRequest{Tags: &[]string{"x"}}})
	var tagged model.Den
	if code := p.tr.call("PATCH", "/api/v1/nodes/n1/dens/"+p.memBurr, p.mem.Token, model.TagsRequest{Tags: &[]string{"b", "a", "a"}}, &tagged); code != 200 || !slices.Equal(tagged.Tags, []string{"a", "b"}) {
		t.Fatalf("tag own = %d %+v", code, tagged)
	}

	// A den made on the node directly shows up with no creator.
	p.node.add(1)
	if l := list(p.owner); len(l) != 4 {
		t.Fatalf("owner list = %d", len(l))
	}

	// Node tags, names and a node-level deny.
	var ns model.NodeSummary
	name := "Build box"
	p.tr.want(403, model.ErrForbidden, req{method: "PATCH", path: "/api/v1/nodes/n1", token: p.mem.Token, in: model.TagsRequest{Name: &name}})
	if code := p.tr.call("PATCH", "/api/v1/nodes/n1", p.mgr.Token, model.TagsRequest{Name: &name, Tags: &[]string{"gpu"}}, &ns); code != 200 || ns.Name != name || !slices.Equal(ns.Tags, []string{"gpu"}) {
		t.Fatalf("node patch = %d %+v", code, ns)
	}
	p.tr.want(400, "", req{method: "PATCH", path: "/api/v1/nodes/n1", token: p.mgr.Token, in: model.TagsRequest{Tags: &[]string{"Bad Tag"}}})
	p.tr.want(201, "", req{method: "POST", path: tp + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "role:member", Resource: "node-tag:gpu", Actions: []string{"view"}, Effect: "deny"}})
	if len(p.tr.nodes(p.mem.Token, "")) != 0 {
		t.Fatal("member still sees the denied node")
	}
	p.tr.want(404, "", req{method: "GET", path: "/api/v1/nodes/n1/api/v1/node", token: p.mem.Token})
	// A den action needs view on the node, even on own dens.
	p.tr.want(404, "", req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens/" + p.memBurr + "/exec", token: p.mem.Token, in: model.ExecRequest{Shell: "x"}})
	if ns := p.tr.nodes(p.viewer.Token, ""); len(ns) != 1 || ns[0].Name != name || !slices.Equal(ns[0].Allowed, []string{"view"}) {
		t.Fatalf("viewer nodes = %+v", ns)
	}
}

func TestIdentityHeadersCannotBeSpoofed(t *testing.T) {
	p := newPermTeam(t, Config{})
	other := p.tr.signup("other@example.com")
	hdr := http.Header{"X-Knoll-User": {other.User.ID}, "X-Knoll-Team": {p.team.ID}, "X-Knoll-Link": {"forged"}, "X-Knoll-Account": {"forged"}}
	p.tr.want(200, "", req{method: "POST", path: "/api/v1/nodes/n1/api/v1/echo/a%2Fb?x=1&token=t", token: p.mgr.Token, hdr: hdr})
	h := p.node.header()
	if h.Get("X-Knoll-User") != p.mgr.User.ID || h.Get("X-Knoll-Team") != p.team.ID || h.Get("X-Knoll-Link") != "" ||
		h.Get("X-Knoll-Account") != "" || h.Get("Authorization") != "" || len(h.Values("X-Knoll-User")) != 1 {
		t.Fatalf("node saw %v", h)
	}
	// A user of another team cannot pick this team with the header.
	p.tr.want(404, "", req{method: "GET", path: "/api/v1/nodes/n1/api/v1/node", token: other.Token, team: p.team.ID})
	p.tr.want(404, "", req{method: "GET", path: "/api/v1/nodes/n1/api/v1/node", token: other.Token})
}

// The relay tells the node who owns the registration and the caller's role,
// and lets only that owner change where the node is shared.
func TestLinkOwnerHeadersAndWrites(t *testing.T) {
	p := newPermTeam(t, Config{})
	spoof := http.Header{"X-Knoll-User": {p.owner.User.ID}, "X-Knoll-Role": {"owner"}, "X-Knoll-Link-Owner": {p.mem.User.ID}}
	p.tr.want(200, "", req{method: "GET", path: "/api/v1/nodes/n1/api/v1/links", token: p.mem.Token, hdr: spoof})
	h := p.node.header()
	if h.Get("X-Knoll-User") != p.mem.User.ID || h.Get("X-Knoll-Role") != "member" || h.Get("X-Knoll-Link-Owner") != p.owner.User.ID ||
		len(h.Values("X-Knoll-Role")) != 1 || len(h.Values("X-Knoll-Link-Owner")) != 1 {
		t.Fatalf("node saw %v", h)
	}
	p.tr.want(200, "", req{method: "GET", path: "/api/v1/nodes/n1/api/v1/links", token: p.viewer.Token})
	if h := p.node.header(); h.Get("X-Knoll-Role") != "viewer" {
		t.Fatalf("viewer role header %v", h)
	}
	for _, s := range []model.Session{p.mgr, p.mem, p.viewer} {
		p.tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/nodes/n1/api/v1/links", token: s.Token, in: model.LinkRequest{Code: "X"}, hdr: spoof})
		p.tr.want(403, model.ErrForbidden, req{method: "DELETE", path: "/api/v1/nodes/n1/api/v1/links/l1", token: s.Token, hdr: spoof})
	}
	p.tr.want(200, "", req{method: "POST", path: "/api/v1/nodes/n1/api/v1/links", token: p.owner.Token, in: model.LinkRequest{Code: "X"}})
	p.tr.want(200, "", req{method: "DELETE", path: "/api/v1/nodes/n1/api/v1/links/l1", token: p.owner.Token})
	// A registration from before owners were recorded: managers pass, the node decides.
	if _, err := p.tr.rl.store.db.Exec(`UPDATE nodes SET registered_by = ''`); err != nil {
		t.Fatal(err)
	}
	p.tr.want(200, "", req{method: "POST", path: "/api/v1/nodes/n1/api/v1/links", token: p.mgr.Token, in: model.LinkRequest{Code: "X"}})
	if h := p.node.header(); h.Get("X-Knoll-Link-Owner") != "" || h.Get("X-Knoll-Role") != "manager" {
		t.Fatalf("node saw %v", h)
	}
	p.tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/nodes/n1/api/v1/links", token: p.mem.Token, in: model.LinkRequest{Code: "X"}})
}

// The user of the session or the creator of the pairing code owns a
// registration, and only that user may set the node's update token.
func TestRegistrationOwner(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	mgr := tr.join(o.Token, team.ID, "m@example.com", model.RoleManager)
	mem := tr.join(o.Token, team.ID, "mem@example.com", model.RoleMember)
	n1, _ := tr.register(mgr.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1"})
	if n1.OwnerID != mgr.User.ID {
		t.Fatalf("session registration owner %q", n1.OwnerID)
	}
	code := func(s model.Session) string {
		var pr model.Pairing
		tr.call("POST", "/api/v1/teams/"+team.ID+"/pairings", s.Token, nil, &pr)
		return pr.Code
	}
	stored := func(node string) string {
		n, err := tr.rl.store.node(context.Background(), team.ID, node)
		if err != nil {
			t.Fatal(err)
		}
		return n.RegisteredBy
	}
	// A plain code (no pairing_owner, as `knoll link add --code` before 0.2.25).
	var r model.RegisterNodeResponse
	if c := tr.call("POST", "/api/v1/nodes/register", "", model.RegisterNodeRequest{Code: code(mgr), NodeID: "n2"}, &r); c != 200 || r.OwnerID != mgr.User.ID || stored("n2") != mgr.User.ID {
		t.Fatalf("code registration = %d, owner %q, stored %q", c, r.OwnerID, stored("n2"))
	}
	fn := newFakeNode("n2")
	connectNode(t, tr.srv.URL, r.NodeToken, fn.handler())
	tr.waitOnline(o.Token, team.ID, "n2", true)
	tok := req{method: "POST", path: "/api/v1/nodes/n2/api/v1/links", in: model.LinkRequest{Code: "X"}}
	tok.token = mgr.Token
	tr.want(200, "", tok)
	if h := fn.header(); h.Get("X-Knoll-Link-Owner") != mgr.User.ID || h.Get("X-Knoll-User") != mgr.User.ID {
		t.Fatalf("node saw %v", h)
	}
	for _, s := range []model.Session{o, mem} {
		tok.token = s.Token
		tr.want(403, model.ErrForbidden, tok)
	}
	// A registration without an owner gets one when the node links again with a new code and its node token.
	if _, err := tr.rl.store.db.Exec(`UPDATE nodes SET registered_by = '' WHERE node_id = 'n1'`); err != nil {
		t.Fatal(err)
	}
	if c := tr.call("POST", "/api/v1/nodes/register", "", model.RegisterNodeRequest{Code: code(o), PairingOwner: true, NodeID: "n1"}, nil); c != 409 {
		t.Fatalf("re-registration without the node token = %d, want 409", c)
	}
	in := model.RegisterNodeRequest{Code: code(o), PairingOwner: true, NodeID: "n1", NodeTokens: []string{n1.NodeToken}}
	if tr.call("POST", "/api/v1/nodes/register", "", in, &r); r.OwnerID != o.User.ID || stored("n1") != o.User.ID {
		t.Fatalf("re-registration owner %q, stored %q", r.OwnerID, stored("n1"))
	}
}

func TestNodeLinkedToTwoTeams(t *testing.T) {
	tr := newTestRelay(t, Config{})
	a := tr.signup("a@example.com")
	b := tr.signup("b@example.com")
	ta, tb := tr.firstTeam(a.Token), tr.firstTeam(b.Token)
	na := tr.onlineNode(a.Token, ta.ID, "shared")
	nb := tr.onlineNode(b.Token, tb.ID, "shared")
	tr.call("POST", "/api/v1/nodes/shared/api/v1/dens", a.Token, model.CreateDenRequest{Kind: model.KindShell}, nil)
	if na.count() != 1 || nb.count() != 0 {
		t.Fatalf("create went to the wrong link: %d %d", na.count(), nb.count())
	}
	if tr.firstTeam(b.Token).Usage.Dens != 0 {
		t.Fatal("team b counts team a's den")
	}
	// The node unregisters one link with that link's token; the other stays.
	reg, _ := tr.register(a.Token, ta.ID, model.RegisterNodeRequest{NodeID: "shared"})
	tr.want(403, "", req{method: "DELETE", path: "/api/v1/nodes/other", token: reg.NodeToken})
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/nodes/shared", token: reg.NodeToken})
	if len(tr.nodes(a.Token, "")) != 0 || len(tr.nodes(b.Token, "")) != 1 {
		t.Fatal("unregister touched the wrong team")
	}
	tr.want(200, "", req{method: "GET", path: "/api/v1/nodes/shared/api/v1/node", token: b.Token})
}

func TestRegisterNeedsManagerAndPairingIsOneUse(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	mem := tr.join(o.Token, team.ID, "m@example.com", model.RoleMember)
	if _, code := tr.register(mem.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1"}); code != 403 {
		t.Fatalf("member register = %d", code)
	}
	tr.want(403, "", req{method: "POST", path: "/api/v1/teams/" + team.ID + "/pairings", token: mem.Token})
	var pr model.Pairing
	if code := tr.call("POST", "/api/v1/teams/"+team.ID+"/pairings", o.Token, nil, &pr); code != 200 || pr.TeamID != team.ID {
		t.Fatalf("pairing = %d %+v", code, pr)
	}
	var r model.RegisterNodeResponse
	if code := tr.call("POST", "/api/v1/nodes/register", "", model.RegisterNodeRequest{Code: strings.ToLower(strings.ReplaceAll(pr.Code, "-", "")), NodeID: "n1"}, &r); code != 200 ||
		r.TeamID != team.ID || r.TeamName != team.Name || !strings.HasPrefix(r.NodeToken, "wn_") {
		t.Fatalf("register with code = %d %+v", code, r)
	}
	tr.want(401, "", req{method: "POST", path: "/api/v1/nodes/register", in: model.RegisterNodeRequest{Code: pr.Code, NodeID: "n2"}})
	tr.call("POST", "/api/v1/teams/"+team.ID+"/pairings", o.Token, nil, &pr)
	tr.clock.add(PairingTTL)
	tr.want(401, "", req{method: "POST", path: "/api/v1/nodes/register", in: model.RegisterNodeRequest{Code: pr.Code, NodeID: "n3"}})
	// Re-registering rotates the token.
	r2, _ := tr.register(o.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1"})
	if _, err := tr.rl.store.nodeByToken(context.Background(), r.NodeToken); err != errNotFound || r2.NodeToken == r.NodeToken {
		t.Fatalf("old token still valid: %v", err)
	}
}

func TestPlanLimitsNodesAndConcurrentDens(t *testing.T) {
	tr := newTestRelay(t, Config{Plans: true, PollInterval: 100 * time.Millisecond}) // free: 3 nodes, 5 dens
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	n1 := tr.onlineNode(o.Token, team.ID, "n1")
	tr.onlineNode(o.Token, team.ID, "n2")
	tr.onlineNode(o.Token, team.ID, "n3")
	var eb model.ErrorBody
	if _, code := tr.register(o.Token, team.ID, model.RegisterNodeRequest{NodeID: "n4"}); code != 403 {
		t.Fatalf("4th node = %d %+v", code, eb)
	}
	if _, code := tr.register(o.Token, team.ID, model.RegisterNodeRequest{NodeID: "n3"}); code != 200 {
		t.Fatalf("re-register at the limit = %d", code)
	}
	tr.waitOnline(o.Token, "", "n3", false)

	n1.delay = 50 * time.Millisecond
	n1.add(2)
	waitFor(t, "pre-existing dens synced", func() bool { return tr.firstTeam(o.Token).Usage.Dens == 2 })
	var wg sync.WaitGroup
	var created, refused atomic.Int64
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var eb model.ErrorBody
			switch code := tr.call("POST", "/api/v1/nodes/n1/api/v1/dens", o.Token, model.CreateDenRequest{Kind: model.KindShell}, &eb); {
			case code == 201:
				created.Add(1)
			case code == 403 && eb.Error.Code == model.ErrQuotaExceeded:
				refused.Add(1)
			default:
				t.Errorf("create = %d %+v", code, eb)
			}
		}()
	}
	wg.Wait()
	if created.Load() != 3 || refused.Load() != 5 || n1.count() != 5 {
		t.Fatalf("created %d refused %d node has %d", created.Load(), refused.Load(), n1.count())
	}
	// A delete on the node itself frees a slot: the relay asks the nodes again before refusing.
	tr.clock.add(time.Second) // rows recorded before the next list may be dropped
	n1.mu.Lock()
	for id := range n1.dens {
		delete(n1.dens, id)
		break
	}
	n1.mu.Unlock()
	tr.want(201, "", req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens", token: o.Token, in: model.CreateDenRequest{Kind: model.KindShell}})
	tr.want(403, model.ErrQuotaExceeded, req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens", token: o.Token, in: model.CreateDenRequest{Kind: model.KindShell}})
	// Engine actions are not creates.
	tr.want(202, "", req{method: "POST", path: "/api/v1/nodes/n1/api/v1/engines/builtin", token: o.Token, in: model.EngineActionRequest{Action: "install"}})
}

func TestPlanMath(t *testing.T) {
	tr := newTestRelay(t, Config{Plans: true})
	rl := tr.rl
	now := tr.clock.now()
	cases := []struct {
		seats                int
		status               string
		since                time.Time
		name                 string
		eff, mem, node, burr int
	}{
		{0, "none", now, "free", 0, 2, 3, 5},
		{1, "active", now, "paid", 3, 3, 30, 300},
		{2, "active", now, "paid", 4, 4, 40, 400},
		{1, "past_due", now.Add(-PastDueGrace + time.Second), "paid", 3, 3, 30, 300},
		{1, "past_due", now.Add(-PastDueGrace), "free", 0, 2, 3, 5},
		{3, "canceled", now, "free", 0, 2, 3, 5},
	}
	for _, c := range cases {
		p := rl.planFor(teamRow{PaidSeats: c.seats, BillingStatus: c.status, BillingSince: c.since})
		if p.Name != c.name || p.EffectiveSeats != c.eff || p.MaxMembers != c.mem || p.MaxNodes != c.node || p.MaxDens != c.burr || p.PaidSeats != c.seats {
			t.Errorf("%d %s: %+v", c.seats, c.status, p)
		}
	}
	off := newTestRelay(t, Config{})
	if p := off.rl.planFor(teamRow{PaidSeats: 1, BillingStatus: "active"}); p.Name != "unlimited" || p.MaxMembers != 0 || p.MaxDens != 0 {
		t.Fatalf("plans off: %+v", p)
	}
	custom := newTestRelay(t, Config{Plans: true, FreeMembers: 1, FreeSeats: 1, SeatMembers: 5, SeatNodes: 2, SeatDens: 7})
	if p := custom.rl.planFor(teamRow{PaidSeats: 2, BillingStatus: "active"}); p.EffectiveSeats != 3 || p.MaxMembers != 15 || p.MaxNodes != 6 || p.MaxDens != 21 {
		t.Fatalf("custom: %+v", p)
	}
	var info model.RelayInfo
	tr.call("GET", "/api/v1/relay/info", "", nil, &info)
	if !info.Plans.Enabled || info.Plans.FreeMembers != 2 || info.Plans.SeatNodes != 10 || info.Plans.SeatPriceUSD != 5 || info.Plans.Billing {
		t.Fatalf("catalog = %+v", info.Plans)
	}
	// past_due grace starts when the status changes, not on every update.
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	bs := billingStore{rl.store}
	bs.SetTeamBilling(t.Context(), team.ID, 1, "past_due", "c", "s")
	tr.clock.add(PastDueGrace - time.Second)
	bs.SetTeamBilling(t.Context(), team.ID, 1, "past_due", "c", "s")
	if tr.firstTeam(o.Token).Plan.Name != "paid" {
		t.Fatal("grace reset or ended early")
	}
	tr.clock.add(time.Second)
	if p := tr.firstTeam(o.Token).Plan; p.Name != "free" || p.BillingStatus != "past_due" {
		t.Fatalf("after grace: %+v", p)
	}
}

// dialWS opens a WebSocket through the relay.
func dialWS(tr *testRelay, path, token string, protos []string) (*websocket.Conn, net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(tr.srv.URL, "http") + path + "?token=" + token
	c, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{Subprotocols: protos})
	if err != nil {
		return nil, nil, err
	}
	return c, websocket.NetConn(context.Background(), c, websocket.MessageBinary), nil
}

// vncClient does the client side of RFB 3.8 with VNC authentication.
func vncClient(t *testing.T, c net.Conn) {
	t.Helper()
	buf := make([]byte, 64)
	read := func(n int) []byte {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(c, buf[:n]); err != nil {
			t.Fatalf("rfb read: %v", err)
		}
		return buf[:n]
	}
	if string(read(12)) != "RFB 003.008\n" {
		t.Fatal("version")
	}
	c.Write([]byte("RFB 003.008\n"))
	if b := read(2); b[0] != 1 || b[1] != 2 {
		t.Fatalf("security types %v", b)
	}
	c.Write([]byte{2})
	read(16)
	c.Write(bytes.Repeat([]byte{9}, 16))
	if b := read(4); binary.BigEndian.Uint32(b) != 0 {
		t.Fatal("auth failed")
	}
	c.Write([]byte{0}) // not shared
	read(2 + 2 + 16 + 4 + 4)
}

func inputBurst() []byte {
	var m []byte
	m = append(m, 2, 0, 0, 2, 0, 0, 0, 7, 0xff, 0xff, 0xff, 0x21) // SetEncodings, 2 encodings
	m = append(m, 4, 1, 0, 0, 0, 0, 0, 0x61)                      // KeyEvent 'a'
	m = append(m, 5, 1, 0, 10, 0, 10)                             // PointerEvent
	m = append(m, 6, 0, 0, 0, 0, 0, 0, 5)                         // ClientCutText
	m = append(m, "hello"...)
	m = append(m, 3, 0, 0, 0, 0, 0, 0, 64, 0, 48) // FramebufferUpdateRequest
	return m
}

func TestViewOnlyVNCDropsInput(t *testing.T) {
	p := newPermTeam(t, Config{})
	path := "/api/v1/nodes/n1/api/v1/dens/" + p.ownerDen + "/vnc"
	sessions := func() []*rfbSession {
		p.node.mu.Lock()
		defer p.node.mu.Unlock()
		return append([]*rfbSession(nil), p.node.rfb...)
	}

	// A viewer (view only): input never reaches the server.
	ws, c, err := dialWS(p.tr, path, p.viewer.Token, []string{"binary"})
	if err != nil {
		t.Fatalf("viewer vnc: %v", err)
	}
	if ws.Subprotocol() != "binary" {
		t.Fatalf("subprotocol %q", ws.Subprotocol())
	}
	vncClient(t, c)
	c.Write(inputBurst())
	c.Write(inputBurst()[:12]) // another SetEncodings as a marker
	s := sessions()[0]
	waitFor(t, "viewer messages", func() bool { return len(s.got()) >= 3 })
	time.Sleep(50 * time.Millisecond)
	if got := s.got(); !bytes.Equal(got, []byte{2, 3, 2}) || s.shared != 1 {
		t.Fatalf("server got %v shared %d", got, s.shared)
	}
	// A message the filter does not know ends the session.
	c.Write([]byte{200, 0, 0, 0})
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadAll(c); err != nil && !strings.Contains(err.Error(), "status") && !strings.Contains(err.Error(), "EOF") {
		t.Logf("read after unknown message: %v", err)
	}
	ws.CloseNow()

	// A member with use on this den types for real.
	use := []string{"view", "use"}
	p.tr.want(200, "", req{method: "PATCH", path: "/api/v1/teams/" + p.team.ID, token: p.owner.Token, in: model.UpdateTeamRequest{Settings: &model.TeamSettings{MemberDenActions: use}}})
	ws, c, err = dialWS(p.tr, path, p.mem.Token, []string{"binary"})
	if err != nil {
		t.Fatalf("member vnc: %v", err)
	}
	defer ws.CloseNow()
	vncClient(t, c)
	c.Write(inputBurst())
	s = sessions()[1]
	waitFor(t, "member messages", func() bool { return len(s.got()) >= 5 })
	if got := s.got(); !bytes.Equal(got, []byte{2, 4, 5, 6, 3}) || s.shared != 0 {
		t.Fatalf("server got %v shared %d", got, s.shared)
	}

	// The contractor is denied use on the secret den: view only there.
	ws2, c2, err := dialWS(p.tr, "/api/v1/nodes/n1/api/v1/dens/"+p.secretDen+"/vnc", p.cont.Token, []string{"binary"})
	if err != nil {
		t.Fatalf("contractor vnc: %v", err)
	}
	defer ws2.CloseNow()
	vncClient(t, c2)
	c2.Write(inputBurst())
	s = sessions()[2]
	waitFor(t, "contractor messages", func() bool { return len(s.got()) >= 2 })
	time.Sleep(50 * time.Millisecond)
	if got := s.got(); !bytes.Equal(got, []byte{2, 3}) {
		t.Fatalf("server got %v", got)
	}

	// Without view there is no display at all.
	p.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + p.team.ID + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "user:" + p.viewer.User.ID, Resource: "dens:*", Actions: []string{"view"}, Effect: "deny"}})
	if _, _, err := dialWS(p.tr, path, p.viewer.Token, nil); err == nil {
		t.Fatal("viewer without view got a display")
	}
}

// Everybody who may watch the screen may listen, and nobody else. The close code of the node reaches the listener.
func TestSpeakerNeedsView(t *testing.T) {
	p := newPermTeam(t, Config{})
	path := "/api/v1/nodes/n1/api/v1/dens/" + p.ownerDen + "/audio/speaker"
	listen := func(token string) error {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, p.tr.srv.URL+path+"?codec=pcm&token="+token, nil)
		if err != nil {
			return err
		}
		defer c.CloseNow()
		if _, msg, err := c.Read(ctx); err != nil || string(msg) != `{"codec":"pcm"}` {
			t.Fatalf("header %q %v", msg, err)
		}
		if err := c.Write(ctx, websocket.MessageBinary, []byte{3, 0, 0, 0, 0}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != 4012 {
			t.Fatalf("close: %v", err)
		}
		return nil
	}
	var tok, other model.APIToken
	if code := p.tr.call("POST", "/api/v1/tokens", p.viewer.Token, model.APITokenRequest{Name: "listen", TeamID: p.team.ID}, &tok); code != 201 && code != 200 {
		t.Fatalf("token = %d", code)
	}
	for name, token := range map[string]string{"viewer": p.viewer.Token, "contractor": p.cont.Token, "token of the viewer": tok.Token} {
		if err := listen(token); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	h := p.node.header()
	if h.Get("X-Knoll-User") == "" || h.Get("Authorization") != "" {
		t.Errorf("headers at the node: %v", h)
	}
	stranger := p.tr.signup("stranger@example.com")
	if code := p.tr.call("POST", "/api/v1/tokens", stranger.Token, model.APITokenRequest{Name: "listen"}, &other); code != 201 && code != 200 {
		t.Fatalf("token = %d", code)
	}
	p.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + p.team.ID + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "user:" + p.viewer.User.ID, Resource: "dens:*", Actions: []string{"view"}, Effect: "deny"}})
	for name, token := range map[string]string{"viewer without view": p.viewer.Token, "token of that viewer": tok.Token, "stranger": stranger.Token,
		"token of the stranger": other.Token, "no token": ""} {
		if err := listen(token); err == nil {
			t.Errorf("%s got the sound", name)
		}
	}
	if err := listen(p.mem.Token); err != nil {
		t.Errorf("member after the rule: %v", err)
	}
}

// The microphone needs use on the den, as the keyboard and the mouse. Who may only watch and listen gets 403.
func TestMicrophoneNeedsUse(t *testing.T) {
	p := newPermTeam(t, Config{})
	speak := func(den, token string) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		c, resp, err := websocket.Dial(ctx, p.tr.srv.URL+"/api/v1/nodes/n1/api/v1/dens/"+den+"/audio/microphone?codec=pcm&token="+token, nil)
		if err != nil {
			if resp == nil {
				t.Fatal(err)
			}
			return resp.StatusCode
		}
		defer c.CloseNow()
		if _, msg, err := c.Read(ctx); err != nil || string(msg) != `{"codec":"pcm"}` {
			t.Fatalf("header %q %v", msg, err)
		}
		if err := c.Write(ctx, websocket.MessageBinary, []byte("sound")); err != nil {
			t.Fatal(err)
		}
		if _, msg, err := c.Read(ctx); err != nil || string(msg) != "\x03sound" {
			t.Fatalf("the node got %q %v", msg, err)
		}
		if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != 4003 {
			t.Fatalf("close: %v", err)
		}
		return http.StatusOK
	}
	token := func(user string) string {
		t.Helper()
		var tok model.APIToken
		if code := p.tr.call("POST", "/api/v1/tokens", user, model.APITokenRequest{Name: "speak", TeamID: p.team.ID}, &tok); code != 201 && code != 200 {
			t.Fatalf("token = %d", code)
		}
		return tok.Token
	}
	stranger := p.tr.signup("stranger@example.com")
	mine := p.create(p.mem, 201)
	for name, tc := range map[string]struct {
		den, token string
		want       int
	}{
		"owner":                       {p.ownerDen, p.owner.Token, 200},
		"member":                      {mine, p.mem.Token, 200},
		"token of the member":         {mine, token(p.mem.Token), 200},
		"member on another den":       {p.ownerDen, p.mem.Token, 403},
		"viewer":                      {p.ownerDen, p.viewer.Token, 403},
		"token of the viewer":         {p.ownerDen, token(p.viewer.Token), 403},
		"contractor without use here": {p.secretDen, p.cont.Token, 403},
		"no token":                    {p.ownerDen, "", 401},
	} {
		if got := speak(tc.den, tc.token); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
	if got := speak(p.ownerDen, stranger.Token); got != 403 && got != 404 {
		t.Errorf("stranger: %d", got)
	}
}

func TestFilterClientMessagesLengths(t *testing.T) {
	var in bytes.Buffer
	in.Write([]byte{0})
	in.Write(make([]byte, 19))                                       // SetPixelFormat
	in.Write([]byte{6, 0, 0, 0, 0xff, 0xff, 0xff, 0xfc, 1, 2, 3, 4}) // extended ClientCutText, -4
	in.Write([]byte{248, 0, 0, 1, 0, 0, 0, 0x61, 0, 0, 0, 30})       // QEMU key event
	in.Write([]byte{251, 0, 0, 64, 0, 48, 1, 0})                     // SetDesktopSize, 1 screen
	in.Write(make([]byte, 16))
	in.Write([]byte{252, 0, 0, 0, 0, 0, 0, 1, 2, 9, 9}) // Fence with 2 bytes
	in.Write([]byte{150, 1, 0, 0, 0, 0, 0, 64, 0, 48})  // EnableContinuousUpdates
	var out bytes.Buffer
	err := filterClientMessages(&in, &out)
	if err != io.EOF {
		t.Fatalf("err = %v", err)
	}
	want := append(append([]byte{0}, make([]byte, 19)...), 252, 0, 0, 0, 0, 0, 0, 1, 2, 9, 9, 150, 1, 0, 0, 0, 0, 0, 64, 0, 48)
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("forwarded %v", out.Bytes())
	}
}

// POST /api/v1/clones/check needs create on the node, but it is not a create:
// no slot is reserved and the plan passes through unchanged.
func TestProxyCloneCheckIsNotCreate(t *testing.T) {
	tr := newTestRelay(t, Config{Plans: true, PollInterval: 100 * time.Millisecond}) // free: 5 dens
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	n1 := tr.onlineNodeWith(o.Token, team.ID, "n1", model.NodeFeatures())
	check := func() {
		t.Helper()
		var plan model.ClonePlan
		code := tr.call("POST", "/api/v1/nodes/n1/api/v1/clones/check", o.Token, model.CloneCheckRequest{}, &plan)
		if code != 200 || plan.Name != "x-copy" || len(plan.Steps) != 1 {
			t.Fatalf("check = %d %+v", code, plan)
		}
	}
	check()
	n1.add(5)
	waitFor(t, "dens synced", func() bool { return tr.firstTeam(o.Token).Usage.Dens == 5 })
	check()
	if n1.count() != 5 {
		t.Fatalf("node has %d dens", n1.count())
	}
}
