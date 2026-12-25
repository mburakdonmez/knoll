package server

import (
	"net/http"
	"testing"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// Relay host with a runner: the host's node joins the owner's team through
// an in-process link, dens made through the relay carry that link, and
// relay_host switches live.
func TestHostModeWithRunner(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	cfg.RelayHost = true
	cfg.RelayListen = anyPort
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()
	relayURL := "http://" + s.RelayAddr()

	var info model.RelayInfo
	if code := do(t, "GET", relayURL+"/api/v1/relay/info", "", nil, &info); code != 200 || info.Signup != "open" || !info.OwnerSetup {
		t.Fatalf("relay info = %d %+v", code, info)
	}
	// The hub shows the owner setup code to the desktop app; the relay refuses a first signup without it.
	var hs model.Settings
	if code := do(t, "GET", u+"/api/v1/settings", tok, nil, &hs); code != 200 || hs.RelaySetupCode == "" || hs.RelaySetupCode != s.RelaySetupCode() {
		t.Fatalf("settings = %d, setup code %q", code, hs.RelaySetupCode)
	}
	if code, body := doHdr(t, "POST", relayURL+"/api/v1/auth/signup", "", nil, model.Credentials{Email: "someone@example.com", Password: "password123"}, nil); code != 403 {
		t.Fatalf("signup without the setup code = %d %s", code, body)
	}
	var sess model.Session
	owner := model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: hs.RelaySetupCode}
	if code, body := doHdr(t, "POST", relayURL+"/api/v1/auth/signup", "", nil, owner, &sess); code != 200 {
		t.Fatalf("signup = %d %s", code, body)
	}
	if s.RelaySetupCode() != "" {
		t.Fatal("the setup code stays after the first signup")
	}
	waitFor(t, "host node online in the owner's team", func() bool {
		var ns []model.NodeSummary
		do(t, "GET", relayURL+"/api/v1/nodes", sess.Token, nil, &ns)
		return len(ns) == 1 && ns[0].ID == s.nodeID && ns[0].Online
	})
	var b model.Den
	if code, body := doHdr(t, "POST", relayURL+"/api/v1/nodes/"+s.nodeID+"/api/v1/dens", sess.Token, nil, model.CreateDenRequest{Kind: "shell"}, &b); code != 201 {
		t.Fatalf("create through the relay = %d %s", code, body)
	}
	if b.Labels[backend.LabelLink] != HostLinkID {
		t.Fatalf("den through the in-process relay has labels %v", b.Labels)
	}
	var local model.Den
	do(t, "POST", u+"/api/v1/nodes/"+s.nodeID+"/api/v1/dens", tok, model.CreateDenRequest{Kind: "shell"}, &local)
	var list []model.Den
	do(t, "GET", relayURL+"/api/v1/nodes/"+s.nodeID+"/api/v1/dens", sess.Token, nil, &list)
	if len(list) != 1 || list[0].ID != b.ID {
		t.Fatalf("relay sees %+v, want only the den made through it", list)
	}

	// The local hub reaches the in-process relay through a profile.
	var lr model.ProfileLoginResponse
	if code, body := doHdr(t, "POST", u+"/api/v1/profiles/login", tok, nil, model.ProfileLoginRequest{RelayURL: relayURL, Method: "password", Email: "owner@example.com", Password: "password123"}, &lr); code != 200 || lr.Profile == nil {
		t.Fatalf("profile login = %d %s", code, body)
	}
	var nodes []model.NodeSummary
	do(t, "GET", u+"/api/v1/nodes", tok, nil, &nodes)
	if len(nodes) != 2 || nodes[0].Via != "local" || nodes[1].Via != "self" || nodes[1].Profile != lr.Profile.Name {
		t.Fatalf("hub nodes %+v", nodes)
	}

	off, on := false, true
	var st model.Settings
	if code := do(t, "PUT", u+"/api/v1/settings", tok, model.Settings{RelayHost: &off}, &st); code != 200 || *st.RelayHost {
		t.Fatalf("relay off = %d %+v", code, st)
	}
	if _, err := http.Get(relayURL + "/api/v1/relay/info"); err == nil {
		t.Fatal("relay listener still open")
	}
	// Its link is not a lost link: its entrances come back with it.
	if link, team := s.HostLink(t.Context(), profiles.Entry{Profile: *lr.Profile, Session: sess.Token}); link != HostLinkID || team != "" {
		t.Fatalf("host link while the relay is off = %q %q", link, team)
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, model.Settings{RelayHost: &on}, &st); code != 200 || !*st.RelayHost {
		t.Fatalf("relay on = %d %+v", code, st)
	}
	relayURL = "http://" + s.RelayAddr() // port 0: the relay listens on a new port after the restart
	if code := do(t, "GET", relayURL+"/api/v1/me", sess.Token, nil, nil); code != 200 {
		t.Fatalf("session after the relay restart = %d", code)
	}
	waitFor(t, "host node back online", func() bool {
		var ns []model.NodeSummary
		do(t, "GET", relayURL+"/api/v1/nodes", sess.Token, nil, &ns)
		return len(ns) == 1 && ns[0].Online
	})
	fc, err := ReadFileConfig(cfg.Home)
	if err != nil || !fc.RelayHost {
		t.Fatalf("config.json %+v %v", fc, err)
	}
}
