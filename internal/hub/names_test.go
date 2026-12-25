package hub

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	linkedDen = "111111111111" // of nodeDens: made through link l1
	ownDen    = "222222222222" // of nodeDens: made on this machine
)

// listRelay is a relay whose nodes answer the given den lists, by "<team>/<node>". A
// status other than 0 fails GET /me, or the node list of a team.
type listRelay struct {
	teams     []model.Team
	nodes     map[string][]model.NodeSummary
	dens      map[string][]model.Den
	meStatus  int
	nodesFail string // team id
	dropped   bool   // the relay left out dens that are not valid
}

func (lr listRelay) start(t *testing.T) *fakeRelay {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, r *http.Request) {
		if lr.meStatus != 0 {
			writeError(w, lr.meStatus, model.ErrUnauthorized, "session expired")
			return
		}
		writeJSON(w, 200, model.Me{Context: "relay", User: &model.User{ID: "u"}, Teams: lr.teams})
	})
	mux.HandleFunc("GET /api/v1/nodes", func(w http.ResponseWriter, r *http.Request) {
		team := r.Header.Get("X-Knoll-Team")
		if team == lr.nodesFail {
			writeError(w, 500, model.ErrInternal, "the database is locked")
			return
		}
		writeJSON(w, 200, lr.nodes[team])
	})
	mux.HandleFunc("GET /api/v1/teams/{team}/entrances", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}})
	})
	mux.HandleFunc("/api/v1/nodes/{id}/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		dens := lr.dens[r.Header.Get("X-Knoll-Team")+"/"+r.PathValue("id")]
		if lr.dropped {
			w.Header().Set("X-Knoll-Invalid-Dens", "1")
		}
		switch r.PathValue("rest") {
		case "api/v1/dens":
			writeJSON(w, 200, dens)
		case "api/v1/metrics/current":
			cur := model.MetricsCurrent{Dens: []model.DenUsage{}}
			for _, b := range dens {
				cur.Dens = append(cur.Dens, model.DenUsage{DenID: b.ID, Name: b.Name})
			}
			writeJSON(w, 200, cur)
		default:
			writeError(w, 404, model.ErrNotFound, "no")
		}
	})
	return &fakeRelay{srv: testServer(t, mux), user: model.User{ID: "u"}}
}

func online(id, name string) model.NodeSummary {
	return model.NodeSummary{ID: id, Ref: id, Name: name, Online: true, Version: "0.3.1", APIFeatures: model.NodeFeatures()}
}

// places is "<via> <node ref>" of each den in the list, by den name.
func places(list model.DenList) map[string][]string {
	out := map[string][]string{}
	for _, e := range list.Dens {
		out[e.Den.Name] = append(out[e.Den.Name], e.Via+" "+e.NodeRef)
	}
	return out
}

// A node with the id of this machine is this machine only where this machine has a link. Its
// copy of a local den does not show. Its other dens show, and so do all with ?node=.
func TestEqualNodeIDIsNotThisMachine(t *testing.T) {
	same := []model.Den{{ID: ownDen, Name: "mine"}, {ID: linkedDen, Name: "team-work"}, {ID: "333333333333", Name: "other"}}
	for _, tc := range []struct {
		name string
		link model.NodeLink
	}{
		{"no link", model.NodeLink{}},
		{"a link to another team", model.NodeLink{ID: "l1", TeamID: "t1"}},
		{"a link to the team on another relay", model.NodeLink{ID: "l1", TeamID: "t9", RelayURL: "https://relay.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			fr := listRelay{teams: []model.Team{{ID: "t9", Name: "Nine"}}, nodes: map[string][]model.NodeSummary{"t9": {online("local1", "far")}},
				dens: map[string][]model.Den{"t9/local1": same}}.start(t)
			e.addProfile("p1", fr, "s1")
			if tc.link.ID != "" {
				if tc.link.RelayURL == "" {
					tc.link.RelayURL = fr.srv.URL
				}
				e.b.links = []model.NodeLink{tc.link}
			}
			ref := NodeRef("p1", "t9", "local1")

			var nodes []model.NodeSummary
			e.do("GET", "/api/v1/nodes", nil, &nodes)
			if len(nodes) != 2 || nodes[1].Via != "relay" {
				t.Errorf("nodes = %+v, want the relay node with via relay", nodes)
			}
			here, there := []string{"local local1"}, []string{"relay " + ref}
			var list model.DenList
			e.do("GET", "/api/v1/dens", nil, &list)
			if got := places(list); !slices.Equal(got["mine"], here) || !slices.Equal(got["team-work"], here) || !slices.Equal(got["other"], there) {
				t.Errorf("dens = %v, want the local copies, and the other den of the relay node", got)
			}
			var one model.DenList
			e.do("GET", "/api/v1/dens?node="+ref, nil, &one)
			if got := places(one); !slices.Equal(got["mine"], there) || !slices.Equal(got["team-work"], there) {
				t.Errorf("?node= of the other node = %v, want only its dens", got)
			}
			var met model.MetricsList
			e.do("GET", "/api/v1/metrics/current", nil, &met)
			local := 0
			for _, d := range met.Dens {
				if d.Via == "local" {
					local++
				}
			}
			if local != 2 || len(met.Dens) != 3 {
				t.Errorf("usage of %d local dens, want 2 and 1 other: %+v", local, met.Dens)
			}
		})
	}
}

// Through its own link this machine hides only the dens of that link.
func TestLinkHidesOnlyItsOwnDens(t *testing.T) {
	e := newEnv(t)
	fr := listRelay{teams: []model.Team{{ID: "t1", Name: "One"}}, nodes: map[string][]model.NodeSummary{"t1": {online("local1", "laptop")}},
		dens: map[string][]model.Den{"t1/local1": {{ID: ownDen, Name: "mine"}, {ID: linkedDen, Name: "team-work"}}}}.start(t)
	e.addProfile("p1", fr, "s1")
	e.b.links = []model.NodeLink{{ID: "l1", RelayURL: fr.srv.URL, TeamID: "t1"}}
	ref := NodeRef("p1", "t1", "local1")

	var list model.DenList
	e.do("GET", "/api/v1/dens", nil, &list)
	got := places(list)
	if !slices.Equal(got["team-work"], []string{"self " + ref}) {
		t.Errorf("den of the link = %v, want it once, through the relay", got["team-work"])
	}
	if !slices.Contains(got["mine"], "local local1") {
		t.Errorf("den without a link = %v, want the local one in the list", got["mine"])
	}
}

// Two profiles reach the relay of one link at two URLs. The link proves none, one or both.
func TestLinkedDenShowsOnceWithTwoURLs(t *testing.T) {
	for _, proofs := range []int{0, 1, 2} {
		e := newEnv(t)
		lr := listRelay{teams: []model.Team{{ID: "t1", Name: "One"}}, nodes: map[string][]model.NodeSummary{"t1": {online("local1", "laptop")}},
			dens: map[string][]model.Den{"t1/local1": {{ID: linkedDen, Name: "team-work"}}}}
		for i, name := range []string{"p1", "p2"} {
			fr := lr.start(t)
			e.addProfile(name, fr, "s1")
			if i < proofs {
				e.b.links = append(e.b.links, model.NodeLink{ID: "l1", RelayURL: fr.srv.URL, TeamID: "t1"})
			}
		}
		want := "self " + NodeRef("p1", "t1", "local1")
		if proofs == 0 {
			want = "local local1"
		}
		var list model.DenList
		e.do("GET", "/api/v1/dens", nil, &list)
		if got := places(list)["team-work"]; !slices.Equal(got, []string{want}) {
			t.Errorf("%d proofs: den = %v, want %s", proofs, got, want)
		}
		var met model.MetricsList
		e.do("GET", "/api/v1/metrics/current", nil, &met)
		if len(met.Dens) != 2 { // and ownDen
			t.Errorf("%d proofs: usage = %+v", proofs, met.Dens)
		}
	}
}

// A new relay leaves out the dens that are not valid, and tells so in a header.
func TestListsTellThatTheRelayDroppedDens(t *testing.T) {
	e := newEnv(t)
	e.addProfile("p1", listRelay{teams: []model.Team{{ID: "t1", Name: "One"}}, nodes: map[string][]model.NodeSummary{"t1": {online("n1", "studio")}},
		dens: map[string][]model.Den{"t1/n1": {{ID: "aaaaaaaaaaaa", Name: "web"}}}, dropped: true}.start(t), "s1")
	var list model.DenList
	e.do("GET", "/api/v1/dens", nil, &list)
	if len(list.Errors) != 1 || list.Errors[0].NodeName != "studio" || list.Errors[0].Error != model.InvalidDen || !list.Errors[0].Listed || len(places(list)["web"]) != 1 {
		t.Errorf("dens = %+v", list)
	}
	var met model.MetricsList
	e.do("GET", "/api/v1/metrics/current", nil, &met)
	if len(met.Errors) != 1 || met.Errors[0].Error != model.InvalidDen {
		t.Errorf("metrics = %+v", met)
	}
}

// The same rule for the den entrances of this machine.
func TestEqualNodeIDHidesNoEntrance(t *testing.T) {
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	const db, app = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	node.AddDen("n1", model.Den{ID: db, Name: "db", Kind: model.KindShell, State: model.StateRunning})
	node.AddDen("n1", model.Den{ID: app, Name: "app", Kind: model.KindShell, State: model.StateRunning})
	home := tempHome(t)
	b := &openerBackend{fakeBackend: &fakeBackend{localID: "n1", local: node.NodeAPI("n1")}, node: node}
	h, err := New(Config{Backend: b, Home: home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	e := &env{t: t, home: home, hub: testServer(t, h), h: h}
	// The node n1 of the relay answers with the entrances of this machine.
	er := &entranceRelay{version: "0.3.1", features: model.RelayFeatures()}
	e.addProfile("p1", &fakeRelay{srv: er.serve(t, node, "n1"), user: model.User{ID: "u"}}, "s1")

	var en model.Entrance
	if code, body := e.do("POST", "/api/v1/entrances", model.EntranceRequest{Kind: model.EntranceDen, Node: "n1", Den: db, RemotePort: 5432, ListenDen: app}, &en); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	var l model.EntranceList
	e.do("GET", "/api/v1/entrances?kind=den", nil, &l)
	if len(l.Entrances) != 1 || l.Entrances[0].Ref != en.Ref {
		t.Fatalf("entrances = %+v, want only the local one %s", l.Entrances, en.Ref)
	}
}

// A profile whose relay fails, and a team whose node list fails, are in the answer.
func TestListsTellWhatIsMissing(t *testing.T) {
	teams := []model.Team{{ID: "t1", Name: "One"}, {ID: "t2", Name: "Two"}}
	nodes := map[string][]model.NodeSummary{"t1": {online("n1", "studio")}, "t2": {online("n2", "linux-box")}}
	for _, tc := range []struct {
		name  string
		relay listRelay
		down  bool
		want  model.MissingNodes // Error: a part of it
	}{
		{"session expired", listRelay{teams: teams, nodes: nodes, meStatus: 401}, false, model.MissingNodes{Ref: "p1", Profile: "p1", Error: "session expired"}},
		{"relay down", listRelay{teams: teams, nodes: nodes}, true, model.MissingNodes{Ref: "p1", Profile: "p1", Error: "refused"}},
		{"node list of a team fails", listRelay{teams: teams, nodes: nodes, nodesFail: "t2"}, false,
			model.MissingNodes{Ref: "p1:t2", Profile: "p1", TeamID: "t2", TeamName: "Two", Error: "the database is locked"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			fr := tc.relay.start(t)
			e.addProfile("p1", fr, "s1")
			if tc.down {
				fr.srv.Close()
			}
			same := func(m model.MissingNodes) bool {
				ok := strings.Contains(m.Error, tc.want.Error)
				m.Error = tc.want.Error
				return ok && m == tc.want
			}
			var list model.DenList
			e.do("GET", "/api/v1/dens", nil, &list)
			if len(list.Errors) != 1 || list.Errors[0].NodeRef != tc.want.Ref || !strings.Contains(list.Errors[0].Error, tc.want.Error) {
				t.Errorf("errors = %+v, want one for %s", list.Errors, tc.want.Ref)
			}
			if len(list.Missing) != 1 || !same(list.Missing[0]) {
				t.Errorf("missing = %+v, want %+v", list.Missing, tc.want)
			}
			// One node: its errors only. missing still tells a new client.
			var one model.DenList
			e.do("GET", "/api/v1/dens?node=local1", nil, &one)
			if len(one.Dens) == 0 || len(one.Errors) != 0 || len(one.Missing) != 1 {
				t.Errorf("?node=local1 = %+v", one)
			}
			var nl model.NodeList
			if code, body := e.do("GET", "/api/v1/nodes?missing=true", nil, &nl); code != 200 || len(nl.Missing) != 1 || !same(nl.Missing[0]) || nl.Nodes[0].ID != "local1" {
				t.Errorf("nodes?missing=true = %d %s", code, body)
			}
			var plain []model.NodeSummary // v0.3.1 clients
			if code, _ := e.do("GET", "/api/v1/nodes", nil, &plain); code != 200 || plain[0].ID != "local1" {
				t.Errorf("nodes = %d %+v", code, plain)
			}
		})
	}

	e := newEnv(t)
	if _, body := e.do("GET", "/api/v1/dens", nil, nil); !strings.Contains(body, `"missing":[]`) {
		t.Errorf("a complete list has no empty missing: %s", body)
	}
}

// A den with an id or a name in another form is not in the lists. The other dens of the node stay.
func TestListsDropDensThatAreNotValid(t *testing.T) {
	const good = "aaaaaaaaaaaa"
	bad := []model.Den{{ID: "dev", Name: "x"}, {ID: "", Name: "y"}, {ID: "..", Name: "z"}, {ID: "bbbbbbbbbbbb", Name: "../up"}, {ID: "cccccccccccc", Name: "a\nb"},
		{ID: "dddddddddddd"}, {ID: "EEEEEEEEEEEE", Name: "upper"}, {ID: "ffffffffffff\n", Name: "line"}, {ID: "eeeeeeeeeeee", Name: strings.Repeat("a", 41)}}
	e := newEnv(t)
	fr := listRelay{teams: []model.Team{{ID: "t1", Name: "One"}}, nodes: map[string][]model.NodeSummary{"t1": {online("n1", "studio")}},
		dens: map[string][]model.Den{"t1/n1": append(bad, model.Den{ID: good, Name: "web"})}}.start(t)
	e.addProfile("p1", fr, "s1")
	ref := NodeRef("p1", "t1", "n1")

	var list model.DenList
	e.do("GET", "/api/v1/dens?node="+ref, nil, &list)
	if len(list.Dens) != 1 || list.Dens[0].Den.ID != good {
		t.Errorf("dens = %+v, want only %s", list.Dens, good)
	}
	if len(list.Errors) != 1 || list.Errors[0].NodeRef != ref || list.Errors[0].NodeName != "studio" || list.Errors[0].Error != model.InvalidDen {
		t.Errorf("errors = %+v, want one", list.Errors)
	}
	var met model.MetricsList
	e.do("GET", "/api/v1/metrics/current?node="+ref, nil, &met)
	if len(met.Dens) != 1 || met.Dens[0].Usage.DenID != good || len(met.Errors) != 1 {
		t.Errorf("metrics = %+v", met)
	}
}

// Of two copies with a proof, the one at the better URL shows. A relay chooses the rights that it sends,
// so they do not decide between two URLs.
func TestTheBetterProofShows(t *testing.T) {
	for _, tc := range []struct {
		first, second LinkProof
		want          string
	}{
		{ProofPastURL, ProofLinkURL, "p2"},
		{ProofLinkURL, ProofPastURL, "p1"},
		{ProofPastURL, ProofOtherURL, "p2"},
		{ProofOtherURL, ProofLinkURL, "p2"},
		{ProofLinkURL, ProofOtherURL, "p1"},
	} {
		e := newEnv(t)
		e.b.proofs = map[string]LinkProof{}
		for i, proof := range []LinkProof{tc.first, tc.second} {
			den := model.Den{ID: linkedDen, Name: "team-work", Allowed: []string{"view"}}
			if proof == min(tc.first, tc.second) {
				den.Allowed = []string{"view", "use", "manage"}
			}
			fr := listRelay{teams: []model.Team{{ID: "t1", Name: "One"}}, nodes: map[string][]model.NodeSummary{"t1": {online("local1", "laptop")}},
				dens: map[string][]model.Den{"t1/local1": {den}}}.start(t)
			e.addProfile([]string{"p1", "p2"}[i], fr, "s1")
			e.b.links = append(e.b.links, model.NodeLink{ID: "l1", RelayURL: fr.srv.URL, TeamID: "t1"})
			e.b.proofs[fr.srv.URL] = proof
		}
		var list model.DenList
		e.do("GET", "/api/v1/dens", nil, &list)
		if got, want := places(list)["team-work"], "self "+NodeRef(tc.want, "t1", "local1"); !slices.Equal(got, []string{want}) {
			t.Errorf("proofs %d and %d: den = %v, want %s", tc.first, tc.second, got, want)
		}
		var met model.MetricsList
		e.do("GET", "/api/v1/metrics/current", nil, &met)
		for _, d := range met.Dens {
			if d.Usage.DenID == linkedDen && d.Profile != tc.want {
				t.Errorf("proofs %d and %d: usage through %s, want %s", tc.first, tc.second, d.Profile, tc.want)
			}
		}
	}
}

// The list of entrances names one time each place whose entrances it cannot have.
func TestEntrancesTellWhatIsMissing(t *testing.T) {
	e := newEnv(t)
	away := model.NodeSummary{ID: "n1", Ref: "n1", Name: "studio"} // a relay sends no version of an offline node
	teams := []model.Team{{ID: "t1", Name: "One"}, {ID: "t2", Name: "Two"}}
	e.addProfile("p1", listRelay{teams: teams, nodes: map[string][]model.NodeSummary{"t1": {away}}, nodesFail: "t2"}.start(t), "s1")
	e.addProfile("p2", listRelay{meStatus: 401}.start(t), "s1")
	offline := "node " + NodeRef("p1", "t1", "n1") + " studio"
	gone := []string{"p1 p1:t2 Two", "p2 p2 profile p2"}
	for kind, want := range map[string][]string{"": append([]string{offline}, gone...), "den": append([]string{offline}, gone...), "route": gone, "machine": nil} {
		var l model.EntranceList
		e.do("GET", "/api/v1/entrances?kind="+kind, nil, &l)
		var got []string
		for _, x := range l.Errors {
			what := x.Profile
			if what == "" && x.Error == "node is offline" {
				what = "node"
			}
			got = append(got, what+" "+x.Where+" "+x.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("kind %q: errors = %q, want %q", kind, got, want)
		}
	}
}
