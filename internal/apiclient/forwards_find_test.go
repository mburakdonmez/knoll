package apiclient_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// The id of an entrance is a choice of its node: an equal id does not win over a longer one. A ref does.
func TestFindForward(t *testing.T) {
	mux := http.NewServeMux()
	answer := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
	}
	mux.HandleFunc("GET /api/v1/me", answer(model.Me{Context: "local", APIFeatures: model.HubFeatures()}))
	mux.HandleFunc("GET /api/v1/entrances", answer(model.EntranceList{Entrances: []model.Entrance{
		{ID: "3f9c", Ref: "n:work:3f9c", Kind: model.EntranceDen, DenName: "x"},
		{ID: "3f9c2a1b7d4e", Ref: "m:3f9c2a1b7d4e", Kind: model.EntranceMachine, DenName: "dev"},
		{ID: "b00000000001", Ref: "m:b00000000001", Kind: model.EntranceMachine, DenName: "web"},
	}, Errors: []model.EntranceListError{}}))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	tg, err := apiclient.Resolve(ctx(t), apiclient.Options{URL: srv.URL, Token: "tok", Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s, err := tg.ForwardSet(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"n:work:3f9c": "n:work:3f9c", "m:3f9c2a1b7d4e": "m:3f9c2a1b7d4e", "3f9c2a1b7d4e": "m:3f9c2a1b7d4e", "b0": "m:b00000000001"} {
		if e, err := s.Find(ctx(t), id); err != nil || e.Ref != want {
			t.Errorf("Find(%q) = %+v, %v, want %s", id, e, err, want)
		}
	}
	if e, err := s.Find(ctx(t), "3f9c"); !apiclient.IsBadRequest(err) || !strings.Contains(err.Error(), "n:work:3f9c, m:3f9c2a1b7d4e") {
		t.Errorf("Find(3f9c) = %+v, %v, want an error with both refs", e, err)
	}
	if _, err := s.Find(ctx(t), "c"); !apiclient.IsNotFound(err) {
		t.Errorf("Find(c) = %v", err)
	}
}

// A relay entrance shows one time for each profile of its relay and team. That is one entrance.
// The same id on another relay or in another team is another one.
func TestFindForwardOfTwoProfiles(t *testing.T) {
	const id = "re_030ec24fd46d"
	entry := func(profile, team string) model.Entrance {
		return model.Entrance{ID: id, Ref: "r:" + profile + ":" + team + ":" + id, TeamID: team, Kind: model.EntranceRoute, DenName: "dev"}
	}
	for _, tc := range []struct {
		name    string
		entries []model.Entrance
		want    string // ref; "": not unique
	}{
		{"one relay and team", []model.Entrance{entry("again", "t1"), entry("work", "t1")}, "r:again:t1:" + id},
		{"one relay in two spellings", []model.Entrance{entry("port", "t1"), entry("work", "t1")}, "r:port:t1:" + id},
		{"another team", []model.Entrance{entry("again", "t1"), entry("work", "t2")}, ""},
		{"another relay", []model.Entrance{entry("far", "t1"), entry("work", "t1")}, ""},
	} {
		s := forwardSet(t, model.EntranceList{Entrances: tc.entries}, []model.Profile{
			{Name: "again", RelayURL: "https://relay.example.com/"}, {Name: "port", RelayURL: "HTTPS://Relay.example.com:443"}, {Name: "work", RelayURL: "https://relay.example.com"}, {Name: "far", RelayURL: "https://far.example.com"}})
		e, err := s.Find(ctx(t), id)
		switch {
		case tc.want != "" && (err != nil || e.Ref != tc.want):
			t.Errorf("%s: Find = %+v, %v, want %s", tc.name, e, err, tc.want)
		case tc.want == "" && (!apiclient.IsBadRequest(err) || !strings.Contains(err.Error(), "give a full ref") || strings.Contains(err.Error(), "more of the id")):
			t.Errorf("%s: Find = %+v, %v, want an error that asks for a full ref", tc.name, e, err)
		}
		if e, err := s.Find(ctx(t), tc.entries[1].Ref); err != nil || e.Ref != tc.entries[1].Ref {
			t.Errorf("%s: Find(ref) = %+v, %v", tc.name, e, err)
		}
	}
}

// While a node did not answer, an id gives a warning, and a ref does not.
func TestFindForwardWhileANodeIsMissing(t *testing.T) {
	s := forwardSet(t, model.EntranceList{
		Entrances: []model.Entrance{{ID: "3f2a00000001", Ref: "n:work:t1:n2:3f2a00000001", Kind: model.EntranceDen, DenName: "web"}},
		Errors: []model.EntranceListError{
			{Where: "work:t1:n1", Name: "studio", Error: "node is offline"},
			{Where: "work t2", Name: "Ops", Error: "use forward 3f2a00000002"},
			{Where: "home", Name: "profile home", Profile: "home", Error: "use forward 3f2a00000002"},
			{Where: "work:t3", Name: "Lab", Profile: "work", Error: "use forward 3f2a00000002"},
		}}, nil)
	for id, warns := range map[string]bool{"3f2a": true, "3f2a00000001": true, "n:work:t1:n2:3f2a00000001": false} {
		var got []string
		e, err := s.Find(apiclient.WithWarnings(ctx(t), func(m string) { got = append(got, m) }), id)
		if err != nil || e.ID != "3f2a00000001" {
			t.Fatalf("Find(%q) = %+v, %v", id, e, err)
		}
		text := strings.Join(got, "\n")
		if !warns {
			if text != "" {
				t.Errorf("Find(%q) warns: %q", id, text)
			}
			continue
		}
		for _, part := range []string{"this command uses forward n:work:t1:n2:3f2a00000001", `work:t1:n1 ("studio"): offline`, `team "Ops" of profile "work": an error`,
			`profile "home": its relay did not answer`, `team "Lab" of profile "work": the relay did not give its node list`} {
			if !strings.Contains(text, part) {
				t.Errorf("Find(%q) warns %q, want %q in it", id, text, part)
			}
		}
		if strings.Contains(text, "00000002") {
			t.Errorf("the warning has the error text: %q", text)
		}
	}
	for _, id := range []string{"c", "n:work:t1:n2:c"} {
		warn := func(m string) { t.Errorf("Find(%q) finds nothing and warns: %q", id, m) }
		if _, err := s.Find(apiclient.WithWarnings(ctx(t), warn), id); !apiclient.IsNotFound(err) {
			t.Errorf("Find(%q) = %v", id, err)
		}
	}
}

// forwardSet is the forwards of a hub with the entrances l and the profiles ps.
func forwardSet(t *testing.T, l model.EntranceList, ps []model.Profile) *apiclient.ForwardSet {
	t.Helper()
	mux := http.NewServeMux()
	answer := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
	}
	mux.HandleFunc("GET /api/v1/me", answer(model.Me{Context: "local", APIFeatures: model.HubFeatures()}))
	mux.HandleFunc("GET /api/v1/entrances", answer(l))
	mux.HandleFunc("GET /api/v1/profiles", answer(ps))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	tg, err := apiclient.Resolve(ctx(t), apiclient.Options{URL: srv.URL, Token: "tok", Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s, err := tg.ForwardSet(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}
