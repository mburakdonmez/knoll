package server

import (
	"encoding/json"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The hub tells the team of its node on the relay of its own process, next to the links and only when the client asks.
func TestHostTeamNextToTheLinks(t *testing.T) {
	for _, public := range []string{"", "https://relay.example.com"} {
		fakeNodes(t)
		cfg := testConfig(t)
		cfg.RelayHost, cfg.RelayListen, cfg.Relay.PublicURL = true, anyPort, public
		s := start(t, cfg)
		type list struct {
			Links []model.NodeLink  `json:"links"`
			Host  map[string]string `json:"host"`
		}
		get := func() (out list) {
			t.Helper()
			var plain, raw json.RawMessage
			if code := do(t, "GET", s.LocalURL()+"/api/v1/links", s.LocalToken(), nil, &plain); code != 200 || string(plain) != "[]" {
				t.Fatalf("the list of links = %d %s", code, plain)
			}
			if code := do(t, "GET", s.LocalURL()+"/api/v1/links?host=true", s.LocalToken(), nil, &raw); code != 200 {
				t.Fatalf("links with the host = %d", code)
			}
			if err := json.Unmarshal(raw, &out); err != nil || out.Links == nil {
				t.Fatalf("links with the host = %s", raw)
			}
			return out
		}
		if got := get(); got.Host != nil {
			t.Fatalf("a relay without an operator: %+v", got.Host)
		}
		relayURL := "http://" + s.RelayAddr()
		var sess model.Session
		if code, body := doHdr(t, "POST", relayURL+"/api/v1/auth/signup", "", nil,
			model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: s.RelaySetupCode()}, &sess); code != 200 {
			t.Fatalf("signup = %d %s", code, body)
		}
		var me model.Me
		do(t, "GET", relayURL+"/api/v1/me", sess.Token, nil, &me)
		want := relayURL
		if public != "" {
			want = public
		}
		got := get().Host
		if me.Team == nil || got["team_id"] != me.Team.ID || got["team_name"] != me.Team.Name || got["node_id"] != s.nodeID || got["relay_url"] != want {
			t.Fatalf("host = %v, want team %+v at %s", got, me.Team, want)
		}
		if code := do(t, "GET", s.LocalURL()+"/api/v1/links?host=true", sess.Token, nil, nil); code != 401 {
			t.Fatalf("links for a relay user = %d", code)
		}
		if code := do(t, "DELETE", s.LocalURL()+"/api/v1/links/host", s.LocalToken(), nil, nil); code != 404 {
			t.Fatalf("remove the host = %d", code)
		}
		off := false
		if code := do(t, "PUT", s.LocalURL()+"/api/v1/settings", s.LocalToken(), model.Settings{RelayHost: &off}, nil); code != 200 {
			t.Fatalf("relay off = %d", code)
		}
		if got := get(); got.Host != nil {
			t.Fatalf("the relay is off: %+v", got.Host)
		}
	}
}
