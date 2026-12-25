package apiclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// With --profile, a hub that cannot tell its profiles can miss nodes of that profile too.
func TestUnknownProfilesPassTheFilter(t *testing.T) {
	const den = "aaaaaaaaaaaa"
	node := model.NodeSummary{ID: "n1", Ref: "work:t1:n1", Name: "studio", Profile: "work", TeamID: "t1", Via: "relay", Online: true}
	for name, tc := range map[string]struct {
		missing  []model.MissingNodes // nil: a hub 0.3.1
		profiles int                  // status
		refused  bool
	}{
		"hub 0.3.1, profiles fail":  {nil, 500, true},
		"hub 0.3.1":                 {nil, 200, false},
		"hub 0.3.2, profiles fail":  {[]model.MissingNodes{{Ref: "(all)", Profile: "(all)", Error: "read profiles"}}, 200, true},
		"hub 0.3.2, other profile":  {[]model.MissingNodes{{Ref: "home", Profile: "home", Error: "session expired"}}, 200, false},
		"hub 0.3.2, nothing misses": {[]model.MissingNodes{}, 200, false},
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/nodes", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode([]model.NodeSummary{node})
			})
			mux.HandleFunc("GET /api/v1/dens", func(w http.ResponseWriter, _ *http.Request) {
				list := model.DenList{Dens: []model.DenEntry{{Den: model.Den{ID: den, Name: "dev"}, NodeRef: node.Ref, NodeID: node.ID, NodeName: node.Name,
					Profile: node.Profile, TeamID: node.TeamID, Via: node.Via}}, Errors: []model.DenListError{}, Missing: tc.missing}
				for _, m := range tc.missing {
					list.Errors = append(list.Errors, model.DenListError{NodeRef: m.Ref, NodeName: m.Name(), Error: m.Error, Profile: m.Profile})
				}
				_ = json.NewEncoder(w).Encode(list)
			})
			mux.HandleFunc("GET /api/v1/profiles", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.profiles)
				_ = json.NewEncoder(w).Encode([]model.Profile{{Name: "work", Valid: true}})
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			c := New(srv.URL, "")
			c.filter = func(n model.NodeSummary) bool { return n.Profile == "work" }
			_, _, err := c.FindDen(context.Background(), "", "dev", EffectDestroy)
			if refused := err != nil && strings.Contains(err.Error(), "did not answer"); refused != tc.refused || !refused && err != nil {
				t.Errorf("err = %v, want a refusal: %v", err, tc.refused)
			}
		})
	}
}

func TestCloneAnswerWithAWrongID(t *testing.T) {
	clone := model.Den{ID: "../../x", Name: "dev-copy"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(model.CloneResponse{Clone: clone})
	}))
	defer srv.Close()
	c := New(srv.URL, "")
	if out, err := c.CloneDen(context.Background(), "n1", "aaaaaaaaaaaa", model.CloneRequest{}); err == nil || !strings.Contains(err.Error(), "not valid") {
		t.Errorf("clone = %+v, %v", out, err)
	}
	clone.ID = "bbbbbbbbbbbb"
	if _, err := c.CloneDen(context.Background(), "n1", "aaaaaaaaaaaa", model.CloneRequest{}); err != nil {
		t.Error(err)
	}
}
