package apiclienttest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// AddTeamRelay gives the hub in home the profile "work" of a relay whose team t1 has nodes, with
// dens by node id. The nodes answer only their den list.
func AddTeamRelay(t *testing.T, home string, nodes []model.NodeSummary, dens map[string][]model.Den) {
	t.Helper()
	team := model.Team{ID: "t1", Name: "Ops"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, model.Me{Context: "relay", User: &model.User{ID: "u1"}, Team: &team, Teams: []model.Team{team}})
	})
	mux.HandleFunc("GET /api/v1/nodes", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, nodes) })
	mux.HandleFunc("GET /api/v1/nodes/{id}/api/v1/dens", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, dens[r.PathValue("id")])
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ps, err := profiles.Open(home)
	if err == nil {
		err = ps.Put(profiles.Entry{Profile: model.Profile{Name: "work", RelayURL: srv.URL, User: model.User{ID: "u1"}}, Session: "s1"})
	}
	if err != nil {
		t.Fatal(err)
	}
}
