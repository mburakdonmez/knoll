package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

func TestEntrancesAPIMachine(t *testing.T) {
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	node.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	home := tempHome(t)
	b := &openerBackend{fakeBackend: &fakeBackend{localID: "n1", local: node.NodeAPI("n1")}, node: node}
	h, err := New(Config{Backend: b, Home: home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	e := &env{t: t, home: home, hub: testServer(t, h), h: h}

	var me model.Me
	if code, body := e.do("GET", "/api/v1/me", nil, &me); code != 200 || !slices.Contains(me.APIFeatures, model.HubFeatureEntrances) {
		t.Fatalf("me: %d %s", code, body)
	}

	local := freeLocalPort(t)
	var en model.Entrance
	code, body := e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceMachine, Node: "n1", Den: "aaaaaaaaaaaa",
		RemotePort: 8000, Port: local, CreatedBy: model.ForwardByCLI}, &en)
	if code != http.StatusCreated || en.Ref != "m:"+en.ID || en.Kind != model.EntranceMachine || en.Protocol != model.PortProtocolTCP ||
		en.Port != local || en.Bind != model.DefaultForwardBind || en.Mode != model.ForwardEphemeral || en.State != model.ForwardListening {
		t.Fatalf("create: %d %s", code, body)
	}
	echoThrough(t, local)

	for q, want := range map[string]int{
		"": 1, "?node=n1": 1, "?node=n2": 0, "?den=aaaaaaaaaaaa": 1, "?den=x": 0,
		"?kind=machine": 1, "?kind=route": 0, "?protocol=tcp": 1, "?protocol=udp": 0,
	} {
		var l model.EntranceList
		if code, body := e.do("GET", "/api/v1/entrances"+q, nil, &l); code != 200 || len(l.Entrances) != want || l.Errors == nil {
			t.Errorf("list %q: %d %s, want %d", q, code, body, want)
		}
	}

	ref := "/api/v1/entrances/" + url.PathEscape(en.Ref)
	if code, body := e.do("PATCH", ref, model.EntrancePatch{Running: new(false)}, nil); code != 200 {
		t.Fatalf("stop: %d %s", code, body)
	}
	if code, _ := e.do("GET", ref, nil, nil); code != http.StatusNotFound {
		t.Fatalf("a stopped ephemeral entrance must go: %d", code)
	}
	var stopped model.Entrance

	persist := freeLocalPort(t)
	code, body = e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceMachine, Node: "n1", Den: "aaaaaaaaaaaa",
		RemotePort: 8001, Port: persist, Mode: model.ForwardPersistent}, &en)
	if code != http.StatusCreated {
		t.Fatalf("create persistent: %d %s", code, body)
	}
	ref = "/api/v1/entrances/" + url.PathEscape(en.Ref)
	if code, body := e.do("PATCH", ref, model.EntrancePatch{Running: new(false)}, &stopped); code != 200 || stopped.State != model.ForwardStopped {
		t.Fatalf("stop persistent: %d %s", code, body)
	}
	// The idle timeout is for UDP flows: a TCP machine entrance refuses it.
	if code, body := e.do("PATCH", ref, model.EntrancePatch{IdleTimeoutSec: new(5)}, nil); code != http.StatusBadRequest {
		t.Fatalf("idle timeout of a TCP machine entrance: %d %s", code, body)
	}
	if code, body := e.do("GET", ref, nil, nil); code != 200 {
		t.Fatalf("get: %d %s", code, body)
	}
	if code, _ := e.do("DELETE", ref, nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := e.do("GET", ref, nil, nil); code != http.StatusNotFound {
		t.Fatalf("get after delete: %d", code)
	}

	// The Edit dialog changes the flow idle timeout of a UDP machine entrance, also while it runs.
	var udp model.Entrance
	code, body = e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceMachine, Node: "n1", Den: "aaaaaaaaaaaa",
		RemotePort: 53, Port: freeUDPLocalPort(t), Protocol: model.PortProtocolUDP, IdleTimeoutSec: 5, Mode: model.ForwardPersistent}, &udp)
	if code != http.StatusCreated || udp.IdleTimeoutSec != 5 {
		t.Fatalf("create udp: %d %s", code, body)
	}
	ref = "/api/v1/entrances/" + url.PathEscape(udp.Ref)
	if code, body := e.do("PATCH", ref, model.EntrancePatch{IdleTimeoutSec: new(30)}, &udp); code != 200 || udp.IdleTimeoutSec != 30 ||
		udp.State != model.ForwardListening {
		t.Fatalf("idle timeout of a UDP machine entrance: %d %s", code, body)
	}
	if code, body := e.do("PATCH", ref, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessTeam}}, nil); code != http.StatusBadRequest {
		t.Fatalf("access of a machine entrance: %d %s", code, body)
	}
	if code, _ := e.do("DELETE", ref, nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete udp: %d", code)
	}

	for _, bad := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/entrances/nocolon", nil},
		{"GET", "/api/v1/entrances/x:1", nil},
		{"GET", "/api/v1/entrances/m:", nil},
		{"DELETE", "/api/v1/entrances/" + url.PathEscape("n:abc"), nil},
		{"POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceRoute, Node: "n1", Den: "aaaaaaaaaaaa", RemotePort: 80}},
		{"POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceMachine, Node: "n1", Den: "aaaaaaaaaaaa", RemotePort: 53, IdleTimeoutSec: 5}},
		{"POST", "/api/v1/entrances", model.EntranceRequest{Kind: "nope", Node: "n1", Den: "aaaaaaaaaaaa", RemotePort: 80}},
		{"POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceMachine, Node: "n1", Den: "aaaaaaaaaaaa"}},
	} {
		var eb model.ErrorBody
		code, body := e.do(bad.method, bad.path, bad.body, nil)
		if json.Unmarshal([]byte(body), &eb); code != http.StatusBadRequest || eb.Error.Code != model.ErrBadRequest {
			t.Errorf("%s %s: %d %s, want 400", bad.method, bad.path, code, body)
		}
	}
}

func TestEntrancesAPIRoute(t *testing.T) {
	e := newEnv(t)
	fr := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1"}})
	e.addProfile("p1", fr, "s1")

	var en model.Entrance
	code, body := e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceRoute, Node: "p1:t1:n1", Den: "aaaaaaaaaaaa",
		RemotePort: 8000, Name: "app", Mode: model.ForwardPersistent}, &en)
	if code != http.StatusCreated || en.Ref != "r:p1:t1:re_1" || en.Node != "p1:t1:n1" || en.TeamID != "t1" {
		t.Fatalf("create: %d %s", code, body)
	}
	fr.mu.Lock()
	sent := fr.entrances[0].Node
	fr.mu.Unlock()
	if sent != "n1" {
		t.Fatalf("relay got node %q", sent)
	}
	var eb model.ErrorBody
	code, body = e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceRoute, Node: "p1:t1:n1", Den: "denied",
		RemotePort: 8000, Name: "x"}, nil)
	json.Unmarshal([]byte(body), &eb)
	if code != 403 || eb.Error.Detail != model.DetailMissingPermission || eb.Error.Permission != model.ActionExposeTeam {
		t.Fatalf("denied: %d %s", code, body)
	}
	if code, _ := e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceRoute, Node: "local1", Den: "b",
		RemotePort: 8000, Name: "x"}, nil); code != 400 {
		t.Fatalf("route on the local node: %d", code)
	}
	for q, want := range map[string]int{"": 1, "?kind=route": 1, "?kind=machine": 0, "?node=p1:t1:n1": 1, "?den=x": 0} {
		var l model.EntranceList
		if code, body := e.do("GET", "/api/v1/entrances"+q, nil, &l); code != 200 || len(l.Entrances) != want {
			t.Errorf("list %q: %d %s, want %d", q, code, body, want)
		}
	}
	ref := url.PathEscape(en.Ref)
	stopped := false
	if code, body := e.do("PATCH", "/api/v1/entrances/"+ref, model.EntrancePatch{Running: &stopped}, &en); code != 200 || en.State != model.ForwardStopped || en.Ref != "r:p1:t1:re_1" {
		t.Fatalf("patch: %d %s", code, body)
	}
	if code, body := e.do("DELETE", "/api/v1/entrances/"+ref, nil, nil); code != 204 {
		t.Fatalf("delete: %d %s", code, body)
	}
	if code, _ := e.do("GET", "/api/v1/entrances/"+url.PathEscape("r:nope:t1:re_1"), nil, nil); code != 404 {
		t.Fatalf("unknown profile: %d", code)
	}
}

// entranceRelay is a relay double for den entrances: team t1 with the nodes of a fake hub.
type entranceRelay struct {
	mu       sync.Mutex
	version  string
	features []string
}

func (er *entranceRelay) serve(t *testing.T, node *apiclienttest.Hub, nodes ...string) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, r *http.Request) {
		team := model.Team{ID: "t1", Name: "Team t1"}
		writeJSON(w, 200, model.Me{Context: "relay", User: &model.User{ID: "u1"}, Team: &team, Teams: []model.Team{team}})
	})
	mux.HandleFunc("GET /api/v1/nodes", func(w http.ResponseWriter, r *http.Request) {
		out := []model.NodeSummary{}
		for _, id := range nodes {
			out = append(out, model.NodeSummary{ID: id, Ref: id, Name: id, Online: true, Via: "relay", Version: "0.2.21", APIFeatures: model.NodeFeatures()})
		}
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("GET /api/v1/relay/info", func(w http.ResponseWriter, r *http.Request) {
		er.mu.Lock()
		defer er.mu.Unlock()
		writeJSON(w, 200, model.RelayInfo{Name: "relay", Version: er.version, APIFeatures: er.features})
	})
	mux.HandleFunc("GET /api/v1/teams/{team}/entrances", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}})
	})
	mux.HandleFunc("/api/v1/nodes/{id}/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path, r2.URL.RawPath = "/"+r.PathValue("rest"), ""
		node.NodeAPI(r.PathValue("id")).ServeHTTP(w, r2)
	})
	return testServer(t, mux)
}

func TestEntrancesAPIDen(t *testing.T) {
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	node.AddNode(model.NodeSummary{ID: "nA", Name: "a"})
	node.AddNode(model.NodeSummary{ID: "nB", Name: "b"})
	const db, app, db2, app2 = "aaaaaaaaaaaa", "bbbbbbbbbbbb", "cccccccccccc", "dddddddddddd"
	node.AddDen("n1", model.Den{ID: db, Name: "db", Kind: model.KindShell, State: model.StateRunning})
	node.AddDen("n1", model.Den{ID: app, Name: "app", Kind: model.KindShell, State: model.StateRunning})
	node.AddDen("nA", model.Den{ID: db2, Name: "db2", Kind: model.KindShell, State: model.StateRunning})
	node.AddDen("nB", model.Den{ID: app2, Name: "app2", Kind: model.KindShell, State: model.StateRunning})
	home := tempHome(t)
	b := &openerBackend{fakeBackend: &fakeBackend{localID: "n1", local: node.NodeAPI("n1")}, node: node}
	h, err := New(Config{Backend: b, Home: home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	e := &env{t: t, home: home, hub: testServer(t, h), h: h}
	er := &entranceRelay{version: "0.2.20"}
	relay := er.serve(t, node, "nA", "nB", "nC")
	ps, _ := profiles.Open(home)
	if err := ps.Put(profiles.Entry{Profile: model.Profile{Name: "p1", RelayURL: relay.URL, User: model.User{ID: "u1"}}, Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	errBody := func(body string) model.ErrorDetail {
		var eb model.ErrorBody
		_ = json.Unmarshal([]byte(body), &eb)
		return eb.Error
	}

	// Same node: the hub enables the target port, then the node makes the entrance.
	var en model.Entrance
	code, body := e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceDen, Node: "n1", Den: db, RemotePort: 5432,
		ListenDen: app, CreatedBy: model.ForwardByCLI}, &en)
	if code != http.StatusCreated || en.Ref != "n:n1:"+en.ID || en.Kind != model.EntranceDen || en.Node != "n1" || en.ListenNode != "n1" ||
		en.ListenDen != app || en.Port != 5432 || en.Bind != model.DefaultForwardBind || en.State != model.ForwardListening {
		t.Fatalf("create: %d %s", code, body)
	}
	if ps := node.Ports(db); len(ps) != 1 || ps[0].Port != 5432 || !ps[0].Enabled {
		t.Fatalf("target port: %+v", ps)
	}
	if reqs := node.EntranceRequests(); reqs[0].Node != "" || reqs[0].Den != db || reqs[0].ListenDen != "" || reqs[0].CreatedBy != model.ForwardByCLI {
		t.Fatalf("node request: %+v", reqs[0])
	}
	code, body = e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceDen, Node: "n1", Den: db, RemotePort: 53,
		Protocol: model.PortProtocolUDP, ListenDen: app}, nil)
	if code != http.StatusCreated || !slices.ContainsFunc(node.Ports(db), func(p model.Port) bool { return p.Port == 53 && p.Protocol == model.PortProtocolUDP }) {
		t.Fatalf("udp: %d %s", code, body)
	}
	code, body = e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceDen, Node: "n1", Den: db, RemotePort: 5432,
		Port: 5432, ListenDen: app}, nil)
	if d := errBody(body); code != http.StatusConflict || d.Detail != model.DetailPortInUse || d.SuggestedPort != 5433 {
		t.Fatalf("port in use: %d %s", code, body)
	}

	// Across nodes: an old relay cannot grant it.
	cross := model.EntranceRequest{Kind: model.EntranceDen, Node: "p1:t1:nA", Den: db2, RemotePort: 6379, ListenNode: "p1:t1:nB", ListenDen: app2}
	code, body = e.do("POST", "/api/v1/entrances", cross, nil)
	if d := errBody(body); code != http.StatusConflict || d.Detail != model.DetailNeedsUpgrade || !strings.Contains(d.Message, "v0.2.21 or newer on the relay") {
		t.Fatalf("old relay: %d %s", code, body)
	}
	er.mu.Lock()
	er.version, er.features = "0.2.21", model.RelayFeatures()
	er.mu.Unlock()
	var cen model.Entrance
	code, body = e.do("POST", "/api/v1/entrances", cross, &cen)
	if code != http.StatusCreated || cen.Ref != "n:p1:t1:nB:"+cen.ID || cen.Node != "p1:t1:nA" || cen.ListenNode != "p1:t1:nB" || cen.ListenDen != app2 {
		t.Fatalf("cross: %d %s", code, body)
	}
	if reqs := node.EntranceRequests(); reqs[len(reqs)-1].Node != "nA" || reqs[len(reqs)-1].Den != db2 {
		t.Fatalf("cross node request: %+v", reqs[len(reqs)-1])
	}
	if ps := node.Ports(db2); len(ps) != 1 || ps[0].Port != 6379 {
		t.Fatalf("cross target port: %+v", ps)
	}
	for _, bad := range []model.EntranceRequest{
		{Kind: model.EntranceDen, Node: "n1", Den: db, RemotePort: 80, ListenNode: "p1:t1:nB", ListenDen: app2},
		{Kind: model.EntranceDen, Node: "p2:t1:nA", Den: db2, RemotePort: 80, ListenNode: "p1:t1:nB", ListenDen: app2},
	} {
		if code, body := e.do("POST", "/api/v1/entrances", bad, nil); code != 400 || !strings.Contains(errBody(body).Message, "two nodes of the same relay team") {
			t.Errorf("across %s and %s: %d %s", bad.Node, bad.ListenNode, code, body)
		}
	}
	if code, body := e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceDen, Node: "n1", Den: db, RemotePort: 80}, nil); code != 400 {
		t.Fatalf("no listen den: %d %s", code, body)
	}

	// The list has the entrances of every node; nC fails and adds an error.
	for q, want := range map[string]int{"": 3, "?kind=den": 3, "?kind=machine": 0, "?protocol=udp": 1, "?den=" + db: 2, "?node=p1:t1:nA": 1} {
		var l model.EntranceList
		code, body := e.do("GET", "/api/v1/entrances"+q, nil, &l)
		if code != 200 || len(l.Entrances) != want || (q == "" && (len(l.Errors) != 1 || l.Errors[0].Where != "p1:t1:nC")) {
			t.Errorf("list %q: %d %s, want %d", q, code, body, want)
		}
	}

	ref := "/api/v1/entrances/" + url.PathEscape(en.Ref)
	var got model.Entrance
	if code, body := e.do("PATCH", ref, model.EntrancePatch{Running: new(false)}, &got); code != 200 || got.State != model.ForwardStopped || got.Ref != en.Ref {
		t.Fatalf("stop: %d %s", code, body)
	}
	if code, body := e.do("PATCH", ref, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessTeam}}, nil); code != 400 {
		t.Fatalf("access on a den entrance: %d %s", code, body)
	}
	// The end of an entrance reaches its hold through the hub, and through the hub and a relay.
	client := apiclient.New(e.hub.URL, "x")
	holds := map[string]*apiclient.Hold{}
	for _, x := range []model.Entrance{en, cen} {
		if holds[x.Ref], err = client.HoldDenEntrance(t.Context(), x.ListenNode, x.ListenDen, x.ID); err != nil {
			t.Fatalf("hold %s: %v", x.Ref, err)
		}
	}
	for len(node.HeldEntrances()) != len(holds) {
		time.Sleep(time.Millisecond)
	}
	cref := "/api/v1/entrances/" + url.PathEscape(cen.Ref)
	if code, body := e.do("GET", cref, nil, &got); code != 200 || got.Node != "p1:t1:nA" {
		t.Fatalf("get cross: %d %s", code, body)
	}
	for _, r := range []string{ref, cref} {
		if code, body := e.do("DELETE", r, nil, nil); code != http.StatusNoContent {
			t.Fatalf("delete %s: %d %s", r, code, body)
		}
		if code, _ := e.do("GET", r, nil, nil); code != http.StatusNotFound {
			t.Fatalf("get %s after delete: %d", r, code)
		}
	}
	for ref, h := range holds {
		if <-h.Done(); !h.Ended() {
			t.Fatalf("hold of %s: the close of the node did not arrive", ref)
		}
	}
	if code, _ := e.do("DELETE", "/api/v1/entrances/"+url.PathEscape("n:n1:be_ffffffffffff"), nil, nil); code != http.StatusNotFound {
		t.Fatalf("delete unknown: %d", code)
	}

	// A listen node without the feature.
	node.SetNodeVersion("n1", "0.2.20")
	code, body = e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceDen, Node: "n1", Den: db, RemotePort: 22, ListenDen: app}, nil)
	if d := errBody(body); code != http.StatusConflict || d.Detail != model.DetailNeedsUpgrade || !strings.Contains(d.Message, "den entrances need Knoll v0.2.21") {
		t.Fatalf("old node: %d %s", code, body)
	}
}
