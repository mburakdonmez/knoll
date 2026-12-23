package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// entranceNode is a fake node with the den entrance API and port
// tunnels that echo. The message "bye" closes a tunnel with code 4002.
type entranceNode struct {
	*fakeNode
	emu     sync.Mutex
	creates []entranceCreate
	grants  []string // X-Knoll-Entrance-Grant of every entrance call
	list    []model.Entrance
	dials   []string // request URI and user of each tunnel or flow
}

type entranceCreate struct {
	grant string
	body  map[string]any
}

func (en *entranceNode) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", en.fakeNode.handler())
	note := func(r *http.Request) {
		en.emu.Lock()
		en.grants = append(en.grants, r.Header.Get(model.EntranceGrantHeader))
		en.emu.Unlock()
	}
	mux.HandleFunc("POST /api/v1/dens/{id}/entrances", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		grant := r.Header.Get(model.EntranceGrantHeader)
		en.emu.Lock()
		en.creates = append(en.creates, entranceCreate{grant: grant, body: body})
		en.emu.Unlock()
		node, _ := body["node"].(string)
		den, _ := body["den"].(string)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(model.Entrance{ID: grant, Kind: model.EntranceDen, Node: node, Den: den,
			ListenDen: r.PathValue("id"), Protocol: model.PortProtocolTCP, State: model.ForwardListening})
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/entrances", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		json.NewEncoder(w).Encode([]model.Entrance{})
	})
	mux.HandleFunc("DELETE /api/v1/dens/{id}/entrances/{eid}", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v1/entrances", func(w http.ResponseWriter, r *http.Request) {
		en.emu.Lock()
		defer en.emu.Unlock()
		json.NewEncoder(w).Encode(en.list)
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/entrances/{eid}/hold", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		if r.PathValue("eid") == "be_00000000dead" {
			return // a node that goes away
		}
		c.Close(websocket.StatusNormalClosure, "the entrance ended")
	})
	echo := func(w http.ResponseWriter, r *http.Request) {
		en.emu.Lock()
		en.dials = append(en.dials, r.URL.RequestURI()+" user="+r.Header.Get("X-Knoll-User"))
		en.emu.Unlock()
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if string(data) == "bye" {
				c.Close(4002, "idle")
				return
			}
			if c.Write(r.Context(), typ, data) != nil {
				return
			}
		}
	}
	mux.HandleFunc("GET /api/v1/dens/{id}/ports/{port}/tunnel", echo)
	mux.HandleFunc("GET /api/v1/dens/{id}/ports/{port}/udp", echo)
	return mux
}

func (en *entranceNode) lastCreate() entranceCreate {
	en.emu.Lock()
	defer en.emu.Unlock()
	return en.creates[len(en.creates)-1]
}

func (en *entranceNode) lastGrant() string {
	en.emu.Lock()
	defer en.emu.Unlock()
	return en.grants[len(en.grants)-1]
}

func (en *entranceNode) lastDial() string {
	en.emu.Lock()
	defer en.emu.Unlock()
	return en.dials[len(en.dials)-1]
}

// entranceTeam is a team with an owner, a member and online nodes. The
// member made den app on n1 and den cache on n2. The owner made
// den db on n2: the member may view it, but not forward its ports.
type entranceTeam struct {
	tr                *testRelay
	team              model.Team
	owner, mem        model.Session
	n1, n2            *entranceNode
	tok1, tok2        string
	app, cache, db    string
	listenPath        string // POST path of entrances in app
	cachePort, dbPort int
}

func (tr *testRelay) onlineEntranceNode(token, teamID, id string, features []string) (*entranceNode, string) {
	tr.t.Helper()
	reg, code := tr.register(token, teamID, model.RegisterNodeRequest{NodeID: id, Name: id})
	if code != 200 {
		tr.t.Fatalf("register %s = %d", id, code)
	}
	en := &entranceNode{fakeNode: newFakeNode(id)}
	en.features = features
	connectNode(tr.t, tr.srv.URL, reg.NodeToken, en.handler())
	tr.waitOnline(token, teamID, id, true)
	return en, reg.NodeToken
}

func newEntranceTeam(t *testing.T) *entranceTeam {
	tr := newTestRelay(t, Config{})
	et := &entranceTeam{tr: tr, cachePort: 6379, dbPort: 5432}
	et.owner = tr.signup("owner@example.com")
	et.team = tr.firstTeam(et.owner.Token)
	et.mem = tr.join(et.owner.Token, et.team.ID, "ann@example.com", model.RoleMember)
	et.n1, et.tok1 = tr.onlineEntranceNode(et.owner.Token, et.team.ID, "n1", model.NodeFeatures())
	et.n2, et.tok2 = tr.onlineEntranceNode(et.owner.Token, et.team.ID, "n2", model.NodeFeatures())
	create := func(s model.Session, node, name string) string {
		var b model.Den
		if code := tr.call("POST", "/api/v1/nodes/"+node+"/api/v1/dens", s.Token, model.CreateDenRequest{Name: name, Kind: model.KindShell}, &b); code != 201 {
			t.Fatalf("create %s = %d", name, code)
		}
		return b.ID
	}
	et.app = create(et.mem, "n1", "app")
	et.cache = create(et.mem, "n2", "cache")
	et.db = create(et.owner, "n2", "db")
	et.listenPath = "/api/v1/nodes/n1/api/v1/dens/" + et.app + "/entrances"
	return et
}

// The close status of a node tells the end of an entrance from a cut: the relay must keep it.
func TestEntranceHoldCloseThroughRelay(t *testing.T) {
	et := newEntranceTeam(t)
	c := apiclient.New(et.tr.srv.URL, et.mem.Token)
	for eid, ended := range map[string]bool{"be_000000000001": true, "be_00000000dead": false} {
		h, err := c.HoldDenEntrance(t.Context(), "n1", et.app, eid)
		if err != nil {
			t.Fatal(err)
		}
		if <-h.Done(); h.Ended() != ended {
			t.Fatalf("hold of %s: ended = %v", eid, h.Ended())
		}
	}
}

func (et *entranceTeam) grantRows() int {
	var n int
	et.tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM den_entrance_grants`).Scan(&n)
	return n
}

// grant makes an entrance from app into den of node, as the member.
func (et *entranceTeam) grant(node, den string, port int, protocol string) string {
	et.tr.t.Helper()
	var e model.Entrance
	in := model.EntranceRequest{Node: node, Den: den, RemotePort: port, Protocol: protocol}
	if code := et.tr.call("POST", et.listenPath, et.mem.Token, in, &e); code != 201 {
		et.tr.t.Fatalf("create entrance to %s = %d", den, code)
	}
	return e.ID
}

func TestEntranceGrantThroughRelay(t *testing.T) {
	et := newEntranceTeam(t)
	tr := et.tr

	// Forward on app (path) but not on db (target): 403 with the permission.
	var eb model.ErrorBody
	code := tr.do(req{method: "POST", path: et.listenPath, token: et.mem.Token,
		in: model.EntranceRequest{Node: "n2", Den: et.db, RemotePort: et.dbPort}}, &eb)
	if code != 403 || eb.Error.Detail != model.DetailMissingPermission || eb.Error.Permission != model.ActionForward ||
		eb.Error.Message != "you may not forward ports of den db (missing permission forward)" {
		t.Fatalf("create to db = %d %+v", code, eb.Error)
	}
	if n := et.grantRows(); n != 0 {
		t.Fatalf("grant rows after a refusal = %d", n)
	}

	// Cross node: a grant row, the header, and node is the target node id.
	// A client copy of the header does not reach the node.
	spoof := http.Header{http.CanonicalHeaderKey(model.EntranceGrantHeader): {"be_000000000bad"}}
	var e model.Entrance
	code = tr.do(req{method: "POST", path: et.listenPath, token: et.mem.Token, hdr: spoof,
		in: model.EntranceRequest{Node: "n2", Den: et.cache, RemotePort: et.cachePort, Mode: model.ForwardPersistent}}, &e)
	c := et.n1.lastCreate()
	if code != 201 || !strings.HasPrefix(c.grant, "be_") || len(c.grant) != 15 || e.ID != c.grant || c.body["node"] != "n2" ||
		c.body["mode"] != model.ForwardPersistent {
		t.Fatalf("create to cache = %d %+v, node got %+v", code, e, c)
	}
	g, err := tr.rl.store.entranceGrant(context.Background(), c.grant)
	if err != nil || g.TeamID != et.team.ID || g.ListenNode != "n1" || g.ListenDen != et.app || g.NodeID != "n2" ||
		g.DenID != et.cache || g.Port != et.cachePort || g.Protocol != model.PortProtocolTCP || g.UserID != et.mem.User.ID {
		t.Fatalf("grant row = %+v, %v", g, err)
	}

	// Same node: node "n1" becomes "".
	same := et.grant("n1", et.app, 8080, "")
	if c := et.n1.lastCreate(); c.grant != same || c.body["node"] != "" {
		t.Fatalf("same node create = %+v", c)
	}

	// A call without a grant never carries the header.
	tr.do(req{method: "GET", path: et.listenPath, token: et.mem.Token, hdr: spoof}, nil)
	if got := et.n1.lastGrant(); got != "" {
		t.Fatalf("spoofed grant header reached the node: %q", got)
	}

	// A listen node without the entrances feature: 409.
	old, _ := tr.onlineEntranceNode(et.owner.Token, et.team.ID, "old", nil)
	old.add(1)
	var bs []model.Den
	tr.call("GET", "/api/v1/nodes/old/api/v1/dens", et.owner.Token, nil, &bs)
	code = tr.do(req{method: "POST", path: "/api/v1/nodes/old/api/v1/dens/" + bs[0].ID + "/entrances", token: et.owner.Token,
		in: model.EntranceRequest{Node: "n2", Den: et.db, RemotePort: et.dbPort}}, &eb)
	if code != 409 || eb.Error.Detail != model.DetailNeedsUpgrade ||
		eb.Error.Message != "node fake-old needs Knoll v"+model.NodeFeatureSince[model.FeatureEntrances]+" for den entrances" {
		t.Fatalf("old node = %d %+v", code, eb.Error)
	}

	// Delete removes the row; a second delete (node 204) is safe.
	tr.want(204, "", req{method: "DELETE", path: et.listenPath + "/" + c.grant, token: et.mem.Token})
	if _, err := tr.rl.store.entranceGrant(context.Background(), c.grant); err != errNotFound {
		t.Fatalf("grant after delete: %v", err)
	}
	if n := et.grantRows(); n != 1 {
		t.Fatalf("grant rows = %d, want 1", n)
	}

	// The list keeps the entrances whose listen den the caller may view.
	tags := []string{"secret"}
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n2/dens/" + et.db, token: et.owner.Token, in: model.TagsRequest{Tags: &tags}})
	tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + et.team.ID + "/rules", token: et.owner.Token,
		in: model.RuleRequest{Subject: "user:" + et.mem.User.ID, Resource: "den-tag:secret", Actions: []string{"view"}, Effect: "deny"}})
	et.n2.emu.Lock()
	et.n2.list = []model.Entrance{{ID: "be_00000000000a", Kind: model.EntranceDen, ListenDen: et.cache},
		{ID: "be_00000000000b", Kind: model.EntranceDen, ListenDen: et.db}}
	et.n2.emu.Unlock()
	var list []model.Entrance
	if code := tr.call("GET", "/api/v1/nodes/n2/api/v1/entrances", et.mem.Token, nil, &list); code != 200 || len(list) != 1 || list[0].ID != "be_00000000000a" {
		t.Fatalf("filtered list = %d %+v", code, list)
	}
	var all model.EntranceList
	if code := tr.call("GET", "/api/v1/entrances?kind=den", et.mem.Token, nil, &all); code != 200 || len(all.Entrances) != 1 ||
		all.Entrances[0].Ref != "n:n2:be_00000000000a" || all.Entrances[0].ListenNode != "n2" || all.Entrances[0].Node != "n2" {
		t.Fatalf("relay list = %d %+v", code, all)
	}
	var lb model.EntranceList
	if code := tr.call("GET", "/api/v1/entrances?listen_den="+et.cache, et.mem.Token, nil, &lb); code != 200 || len(lb.Entrances) != 1 {
		t.Fatalf("listen_den list = %d %+v", code, lb)
	}
	if code := tr.call("GET", "/api/v1/entrances?listen_den=nope", et.mem.Token, nil, &lb); code != 200 || len(lb.Entrances) != 0 {
		t.Fatalf("listen_den nope = %d %+v", code, lb)
	}

	// Kind den on the relay listener goes through the same grant.
	var made model.Entrance
	in := model.EntranceRequest{Kind: model.EntranceDen, Node: "n2", Den: et.cache, RemotePort: et.cachePort, ListenDen: et.app, ListenNode: "n1"}
	if code := tr.call("POST", "/api/v1/entrances", et.mem.Token, in, &made); code != 201 || made.Ref != "n:n1:"+made.ID || made.Node != "n2" {
		t.Fatalf("listener create = %d %+v", code, made)
	}
	if _, err := tr.rl.store.entranceGrant(context.Background(), made.ID); err != nil {
		t.Fatalf("listener grant: %v", err)
	}
	in.Den, in.RemotePort = et.db, et.dbPort
	tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/entrances", token: et.mem.Token, in: in}) // db is hidden now
	et.n1.emu.Lock()
	et.n1.list = []model.Entrance{{ID: made.ID, Kind: model.EntranceDen, ListenDen: et.app, Node: "n2", Den: et.cache}}
	et.n1.emu.Unlock()
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/entrances/n:n1:" + made.ID, token: et.mem.Token})
	if _, err := tr.rl.store.entranceGrant(context.Background(), made.ID); err != errNotFound {
		t.Fatalf("listener grant after delete: %v", err)
	}
}

// dialEntrance opens the dial WebSocket of eid of node n1 with token.
func dialEntrance(tr *testRelay, token, eid, query string) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(tr.srv.URL, "http") + "/api/v1/nodes/n1/entrances/" + eid + "/dial" + query
	return websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
}

func checkEntrances(tr *testRelay, token string, ids ...string) (model.EntranceCheckResponse, int) {
	var out model.EntranceCheckResponse
	code := tr.do(req{method: "POST", path: "/api/v1/nodes/n1/entrances/check", token: token, in: model.EntranceCheckRequest{IDs: ids}}, &out)
	return out, code
}

func TestEntranceDialAndCheck(t *testing.T) {
	et := newEntranceTeam(t)
	tr := et.tr
	eid := et.grant("n2", et.cache, et.cachePort, "")
	uid := et.grant("n2", et.cache, 53, model.PortProtocolUDP)

	// The node token of another node, and no node token.
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/nodes/n1/entrances/check", token: et.tok2, in: model.EntranceCheckRequest{IDs: []string{eid}}})
	tr.want(401, model.ErrUnauthorized, req{method: "POST", path: "/api/v1/nodes/n1/entrances/check", token: et.mem.Token, in: model.EntranceCheckRequest{IDs: []string{eid}}})
	if _, resp, err := dialEntrance(tr, et.tok2, eid, ""); err == nil || resp == nil || resp.StatusCode != 403 {
		t.Fatalf("dial with the token of n2: %v", err)
	}

	out, code := checkEntrances(tr, et.tok1, eid, "be_000000000000")
	if code != 200 || len(out.Results) != 2 || !out.Results[0].OK || out.Results[1].OK || out.Results[1].Code != model.ErrNotFound {
		t.Fatalf("check = %d %+v", code, out)
	}

	// TCP: bytes reach the target port as the grant user, and the close
	// code of the target reaches the listen node.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := dialEntrance(tr, et.tok1, eid, "?protocol=tcp&idle=30")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageBinary, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if typ, msg, err := c.Read(ctx); err != nil || typ != websocket.MessageBinary || string(msg) != "ping" {
		t.Fatalf("echo = %v %q %v", typ, msg, err)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"eof"}`)); err != nil {
		t.Fatal(err)
	}
	if typ, msg, err := c.Read(ctx); err != nil || typ != websocket.MessageText || string(msg) != `{"type":"eof"}` {
		t.Fatalf("text echo = %v %q %v", typ, msg, err)
	}
	want := "/api/v1/dens/" + et.cache + "/ports/6379/tunnel?idle=30 user=" + et.mem.User.ID
	if got := et.n2.lastDial(); got != want {
		t.Fatalf("target dial = %q, want %q", got, want)
	}
	c.Write(ctx, websocket.MessageBinary, []byte("bye"))
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != 4002 {
		t.Fatalf("close = %v, want 4002", err)
	}

	// UDP: one datagram.
	u, _, err := dialEntrance(tr, et.tok1, uid, "?protocol=udp")
	if err != nil {
		t.Fatal(err)
	}
	defer u.CloseNow()
	u.Write(ctx, websocket.MessageBinary, []byte("query"))
	if _, msg, err := u.Read(ctx); err != nil || string(msg) != "query" {
		t.Fatalf("udp echo = %q %v", msg, err)
	}
	if got := et.n2.lastDial(); !strings.HasPrefix(got, "/api/v1/dens/"+et.cache+"/ports/53/udp ") {
		t.Fatalf("udp dial = %q", got)
	}
	if _, resp, err := dialEntrance(tr, et.tok1, uid, "?protocol=tcp"); err == nil || resp == nil || resp.StatusCode != 400 {
		t.Fatalf("tcp dial of a udp grant: %v", err)
	}

	// Revoke forward: the check refuses and the dial answers 403.
	tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + et.team.ID + "/rules", token: et.owner.Token,
		in: model.RuleRequest{Subject: "user:" + et.mem.User.ID, Resource: "dens:*", Actions: []string{"forward"}, Effect: "deny"}})
	out, code = checkEntrances(tr, et.tok1, eid)
	if code != 200 || len(out.Results) != 1 || out.Results[0].OK || out.Results[0].Code != model.ErrForbidden ||
		out.Results[0].Message != "ann@example.com may no longer forward ports of den app (missing permission forward)" {
		t.Fatalf("check after revoke = %d %+v", code, out)
	}
	if _, resp, err := dialEntrance(tr, et.tok1, eid, ""); err == nil || resp == nil || resp.StatusCode != 403 {
		t.Fatalf("dial after revoke: %v", err)
	}
}
