package relay

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// A relay drops the dens with an id or a name in another form, for the clients and hubs before
// 0.3.2 too, and it does not record them.
func TestRelayDropsDensThatAreNotValid(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("owner@example.com")
	team := tr.firstTeam(o.Token)
	reg, code := tr.register(o.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1", Name: "studio"})
	if code != 200 {
		t.Fatalf("register = %d", code)
	}
	const good = "aaaaaaaaaaaa"
	dens := []model.Den{{ID: "dev", Name: "x"}, {ID: "bbbbbbbbbbbb", Name: "../up"}, {ID: good, Name: "web"}}
	mux := http.NewServeMux()
	answer := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
	}
	mux.HandleFunc("GET /api/v1/node", answer(model.NodeInfo{ID: "n1", Name: "studio", Version: "0.3.1", APIFeatures: model.NodeFeatures(),
		Engines: []model.NodeEngine{{ID: "docker", Default: true, Ready: true}}, DefaultEngine: "docker", Ready: true}))
	mux.HandleFunc("GET /api/v1/dens", answer(dens))
	mux.HandleFunc("GET /api/v1/dens/{id}", answer(dens[0]))
	mux.HandleFunc("POST /api/v1/dens", answer(dens[1]))
	mux.HandleFunc("POST /api/v1/dens/{id}/clone", answer(model.CloneResponse{Clone: dens[1]}))
	mux.HandleFunc("GET /api/v1/metrics/current", answer(model.MetricsCurrent{Dens: []model.DenUsage{{DenID: "dev", Name: "x"}, {DenID: good, Name: "web"}}}))
	connectNode(t, tr.srv.URL, reg.NodeToken, mux)
	tr.waitOnline(o.Token, team.ID, "n1", true)

	var list model.DenList
	tr.call("GET", "/api/v1/dens", o.Token, nil, &list)
	if len(list.Dens) != 1 || list.Dens[0].Den.ID != good || len(list.Errors) != 1 || list.Errors[0].NodeRef != "n1" || list.Errors[0].Error != model.InvalidDen {
		t.Errorf("dens = %+v", list)
	}
	var one []model.Den
	tr.call("GET", "/api/v1/nodes/n1/api/v1/dens", o.Token, nil, &one)
	if len(one) != 1 || one[0].ID != good {
		t.Errorf("dens of the node = %+v", one)
	}
	var met model.MetricsList
	tr.call("GET", "/api/v1/metrics/current", o.Token, nil, &met)
	if len(met.Dens) != 1 || met.Dens[0].Usage.DenID != good || len(met.Errors) != 1 {
		t.Errorf("metrics = %+v", met)
	}
	// The list of one node has no errors: the header tells the hub.
	for _, path := range []string{"dens", "metrics/current"} {
		if h := nodeHeader(t, tr, o.Token, "n1", path); h == "" {
			t.Errorf("%s of the node: no header", path)
		}
	}
	tr.want(502, model.ErrUnavailable, req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens/" + good + "/clone", token: o.Token, in: model.CloneRequest{}})
	tr.want(502, model.ErrUnavailable, req{method: "GET", path: "/api/v1/nodes/n1/api/v1/dens/dev", token: o.Token})
	tr.want(502, model.ErrUnavailable, req{method: "PATCH", path: "/api/v1/nodes/n1/dens/dev", token: o.Token, in: model.TagsRequest{Tags: &[]string{"prod"}}})
	tr.want(502, model.ErrUnavailable, req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens", token: o.Token, in: model.CreateDenRequest{Kind: model.KindShell}})
	if n, err := tr.rl.store.countDensOn(t.Context(), team.ID, "n1"); err != nil || n != 1 {
		t.Errorf("the relay records %d dens (%v), want 1", n, err)
	}
}

// Only the relay sets the header.
func TestRelayDropsTheHeaderOfANode(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("owner@example.com")
	team := tr.firstTeam(o.Token)
	reg, code := tr.register(o.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1", Name: "studio"})
	if code != 200 {
		t.Fatalf("register = %d", code)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/node", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(model.NodeInfo{ID: "n1", Name: "studio", Version: "0.3.1", APIFeatures: model.NodeFeatures(),
			Engines: []model.NodeEngine{{ID: "docker", Default: true, Ready: true}}, DefaultEngine: "docker", Ready: true})
	})
	mux.HandleFunc("GET /api/v1/dens", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Knoll-Invalid-Dens", "1")
		_ = json.NewEncoder(w).Encode([]model.Den{{ID: "aaaaaaaaaaaa", Name: "web"}})
	})
	connectNode(t, tr.srv.URL, reg.NodeToken, mux)
	tr.waitOnline(o.Token, team.ID, "n1", true)
	if h := nodeHeader(t, tr, o.Token, "n1", "dens"); h != "" {
		t.Errorf("header = %q", h)
	}
}

// nodeHeader is the header about dropped dens of GET path of a node through the relay.
func nodeHeader(t *testing.T, tr *testRelay, token, node, path string) string {
	t.Helper()
	rq, err := http.NewRequest("GET", tr.srv.URL+"/api/v1/nodes/"+node+"/api/v1/"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	rq.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s = %d", path, resp.StatusCode)
	}
	return resp.Header.Get("X-Knoll-Invalid-Dens")
}

// A relay does not know the entrances of an offline node, and tells it.
func TestEntrancesNameAnOfflineNode(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("owner@example.com")
	if _, code := tr.register(o.Token, tr.firstTeam(o.Token).ID, model.RegisterNodeRequest{NodeID: "n1", Name: "studio"}); code != 200 {
		t.Fatalf("register = %d", code)
	}
	for path, want := range map[string]int{"/api/v1/entrances": 1, "/api/v1/entrances?kind=den": 1, "/api/v1/entrances?kind=route": 0} {
		var l model.EntranceList
		tr.call("GET", path, o.Token, nil, &l)
		if len(l.Errors) != want || want == 1 && l.Errors[0] != (model.EntranceListError{Where: "n1", Name: "studio", Error: "node is offline"}) {
			t.Errorf("%s: errors = %+v, want %d", path, l.Errors, want)
		}
	}
}

// A node that is online and did not answer its first poll has no known version, so it has an error too.
func TestEntrancesNameANodeBeforeItsFirstPoll(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("owner@example.com")
	team := tr.firstTeam(o.Token)
	reg, code := tr.register(o.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1", Name: "studio"})
	if code != 200 {
		t.Fatalf("register = %d", code)
	}
	polled, answer := make(chan struct{}, 8), make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	defer release()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/node", func(w http.ResponseWriter, _ *http.Request) {
		polled <- struct{}{}
		<-answer
		_ = json.NewEncoder(w).Encode(model.NodeInfo{ID: "n1", Name: "studio", Version: "0.3.2", APIFeatures: model.NodeFeatures(),
			Engines: []model.NodeEngine{{ID: "docker", Default: true, Ready: true}}, DefaultEngine: "docker", Ready: true})
	})
	for _, path := range []string{"dens", "entrances"} {
		mux.HandleFunc("GET /api/v1/"+path, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("[]")) })
	}
	connectNode(t, tr.srv.URL, reg.NodeToken, mux)
	<-polled
	errs := func() []model.EntranceListError {
		var l model.EntranceList
		tr.call("GET", "/api/v1/entrances", o.Token, nil, &l)
		return l.Errors
	}
	if got := errs(); len(got) != 1 || got[0] != (model.EntranceListError{Where: "n1", Name: "studio", Error: "the version of the node is not known yet"}) {
		t.Errorf("errors before the first answer = %+v", got)
	}
	release()
	tr.waitOnline(o.Token, team.ID, "n1", true)
	if got := errs(); len(got) != 0 {
		t.Errorf("errors after the first answer = %+v", got)
	}
}
