package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// wantOnce lists the dens of the local hub: each of want one time, by den id, with its via.
func wantOnce(t *testing.T, s *Server, want map[string]string) {
	t.Helper()
	var list model.DenList
	if code := do(t, "GET", s.LocalURL()+"/api/v1/dens", s.LocalToken(), nil, &list); code != 200 {
		t.Fatalf("dens = %d", code)
	}
	got := map[string]string{}
	for _, e := range list.Dens {
		if _, twice := got[e.Den.ID]; twice {
			t.Errorf("den %s is in the list two times", e.Den.ID)
		}
		got[e.Den.ID] = e.Via
	}
	for _, e := range list.Errors {
		if e.Error != "node is offline" { // the nodes of other tests at the shared relay
			t.Errorf("error %+v", e)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("dens = %v, want %v", got, want)
	}
	for id, via := range want {
		if got[id] != via {
			t.Errorf("den %s has via %q, want %q", id, got[id], via)
		}
	}
}

// createDen makes a den on the node of s: through the relay at url in team, or locally.
func createDen(t *testing.T, s *Server, url, token, team string) string {
	t.Helper()
	hdr := map[string]string{}
	if team != "" {
		hdr["X-Knoll-Team"] = team
	}
	var b model.Den
	if code, body := doHdr(t, "POST", url+"/api/v1/nodes/"+s.nodeID+"/api/v1/dens", token, hdr, model.CreateDenRequest{Kind: "shell"}, &b); code != 201 {
		t.Fatalf("create = %d %s", code, body)
	}
	return b.ID
}

// A den of a link shows one time, with the relay and its team, also after the relay got a new
// URL and the profile still uses the old one.
func TestLinkedDenShowsOnce(t *testing.T) {
	fakeNodes(t)
	ctx := context.Background()
	r := newRealRelay(t)
	team := r.newTeam("Once")
	cfg := testConfig(t)
	r.profile(cfg.Home, "p1", r.url)
	s := start(t, cfg)
	s.proofs.check = func(ctx context.Context, url, team, node, token string) error {
		if strings.HasPrefix(url, "https://") {
			return errors.New("no network in tests")
		}
		return tunnel.CheckRelayIdentity(ctx, url, team, node, token)
	}
	l, err := s.CreateLink(ctx, model.LinkRequest{Profile: "p1", Team: team.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "tunnel", func() bool { return s.Links()[0].Connected })
	linked, own := createDen(t, s, r.url, r.token, team.ID), createDen(t, s, s.LocalURL(), s.LocalToken(), "")
	want := map[string]string{linked: "self", own: "local"}
	wantOnce(t, s, want)

	moved := r.at(nil).URL
	if _, err := s.SetLinkURL(ctx, l.ID, moved); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "tunnel at the new URL", func() bool { ls := s.Links(); return ls[0].Connected && ls[0].RelayURL == moved })
	wantOnce(t, s, want)
	r.profile(cfg.Home, "p2", moved) // with p1 at the URL before
	wantOnce(t, s, want)

	other := r.newTeam("Other")
	for _, tc := range []struct {
		name, url, team, want string
	}{
		{"the link", moved, team.ID, l.ID},
		{"another spelling", moved + "/", team.ID, l.ID},
		{"the URL before", r.url, team.ID, l.ID},
		{"another team", moved, other.ID, ""},
		{"no team", moved, "", ""},
		{"another relay", "https://relay.example.com", team.ID, ""},
	} {
		if got, _ := s.LinkOn(ctx, profiles.Entry{Profile: model.Profile{RelayURL: tc.url}, Session: r.token}, tc.team); got != tc.want {
			t.Errorf("%s: LinkOn = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The link and the profile use two URLs of one relay. A URL that the relay confirms is as good as the
// URL of the link. Without that, the local copy shows.
func TestSecondURLOfARelayShowsADenOnce(t *testing.T) {
	fakeNodes(t)
	ctx := context.Background()
	r := newRealRelay(t)
	team := r.newTeam("Second")
	old := r.at(func(h http.Handler) http.Handler { // a relay before 0.3.2
		return http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
			switch rq.URL.Path {
			case "/api/v1/relay/info":
				_ = json.NewEncoder(w).Encode(model.RelayInfo{Name: "relay", Version: "0.3.1"})
			case "/api/v1/relay/identity":
				http.NotFound(w, rq)
			default:
				h.ServeHTTP(w, rq)
			}
		})
	}).URL
	cfg := testConfig(t)
	r.profile(cfg.Home, "p1", old)
	s := start(t, cfg)
	current := r.at(nil).URL
	l, err := s.CreateLink(ctx, model.LinkRequest{RelayURL: current, Code: r.pair(team.ID)})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "tunnel", func() bool { return s.Links()[0].Connected })
	linked, own := createDen(t, s, r.url, r.token, team.ID), createDen(t, s, s.LocalURL(), s.LocalToken(), "")
	shows := func(via, profile string) {
		t.Helper()
		wantOnce(t, s, map[string]string{linked: via, own: "local"})
		var list model.DenList
		do(t, "GET", s.LocalURL()+"/api/v1/dens", s.LocalToken(), nil, &list)
		for _, e := range list.Dens {
			if e.Den.ID == linked && (e.Profile != profile || profile != "" && e.TeamID != team.ID) {
				t.Errorf("the den shows through profile %q and team %q, want profile %q", e.Profile, e.TeamID, profile)
			}
		}
	}
	shows("local", "") // the old relay confirms nothing
	r.profile(cfg.Home, "p2", r.url)
	shows("self", "p2") // the relay confirms its second URL
	r.profile(cfg.Home, "p3", current)
	shows("self", "p3") // the URL of the link is better

	for url, want := range map[string]hub.LinkProof{old: hub.NoProof, r.url: hub.ProofOtherURL, current: hub.ProofLinkURL} {
		id, proof := s.LinkOn(ctx, profiles.Entry{Profile: model.Profile{RelayURL: url}, Session: r.token}, team.ID)
		if proof != want || (id == l.ID) != (want != hub.NoProof) {
			t.Errorf("LinkOn(%s) = %q %d, want %d", url, id, proof, want)
		}
	}
}

// One check answers many lists. A list does not wait long for it, and a failure counts for a short time.
func TestRelayProofsAreRemembered(t *testing.T) {
	const url = "https://relay.example.com"
	l := StoredLink{ID: "l1", TeamID: "t1", NodeID: "n1", NodeToken: "wn_1"}
	var calls atomic.Int32
	answer := make(chan error, 1)
	p := relayProofs{wait: 20 * time.Millisecond, check: func(_ context.Context, u, team, node, token string) error {
		if u != url || team != "t1" || node != "n1" || token != l.NodeToken {
			t.Errorf("check of %s %s %s %s", u, team, node, token)
		}
		calls.Add(1)
		return <-answer
	}}
	ctx := context.Background()
	begin := time.Now()
	for range 50 {
		if p.confirmed(ctx, l, url+"/") {
			t.Fatal("a check without an answer is no proof")
		}
	}
	if d := time.Since(begin); d > 500*time.Millisecond { // one wait, not 50
		t.Errorf("50 lists waited %s", d)
	}
	answer <- nil
	waitFor(t, "the answer", func() bool { return p.confirmed(ctx, l, url) })
	if n := calls.Load(); n != 1 {
		t.Errorf("%d checks, want 1", n)
	}

	expire := func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, r := range p.byURL {
			if time.Until(r.until) > proofKept {
				t.Errorf("an answer counts until %s", r.until)
			}
			r.until = time.Now().Add(-time.Second)
		}
	}
	expire()
	answer <- errors.New("another server")
	for range 3 {
		if p.confirmed(ctx, l, url) {
			t.Error("the URL is still a proof after its check failed")
		}
	}
	waitFor(t, "the second check", func() bool { return calls.Load() >= 2 })
	if n := calls.Load(); n != 2 {
		t.Errorf("%d checks, want 2: a failure counts for a time", n)
	}
	p.wait = time.Minute
	l.NodeToken = "wn_2" // a renewed link
	answer <- nil
	if !p.confirmed(ctx, l, url) || calls.Load() != 3 {
		t.Errorf("no new check for a new token (%d checks)", calls.Load())
	}
}

// A link stays saved after its relay removed the node. Then another machine can register the node id.
func TestRemovedNodeIsNotThisMachine(t *testing.T) {
	fakeNodes(t)
	r := newRealRelay(t)
	team := r.newTeam("Removed")
	cfg := testConfig(t)
	r.profile(cfg.Home, "p1", r.url)
	s := start(t, cfg)
	if _, err := s.CreateLink(context.Background(), model.LinkRequest{Profile: "p1", Team: team.ID}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "tunnel", func() bool { return s.Links()[0].Connected })
	linked := createDen(t, s, r.url, r.token, team.ID)
	hdr := map[string]string{"X-Knoll-Team": team.ID}
	if code, body := doHdr(t, "DELETE", r.url+"/api/v1/nodes/"+s.nodeID, r.token, hdr, nil, nil); code >= 300 {
		t.Fatalf("remove = %d %s", code, body)
	}
	waitFor(t, "the end of the tunnel", func() bool { return !s.Links()[0].Connected })

	var reg model.RegisterNodeResponse
	if code, body := doHdr(t, "POST", r.url+"/api/v1/nodes/register", "", nil,
		model.RegisterNodeRequest{NodeID: s.nodeID, Name: "linux-box", Code: r.pair(team.ID)}, &reg); code >= 300 {
		t.Fatalf("register = %d %s", code, body)
	}
	const other = "ffffffffffff"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/node", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(model.NodeInfo{ID: s.nodeID, Name: "linux-box", Version: "0.3.1"})
	})
	mux.HandleFunc("GET /api/v1/dens", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]model.Den{{ID: linked, Name: "den-" + linked}, {ID: other, Name: "other"}})
	})
	c, err := tunnel.New(tunnel.Config{RelayURL: r.url, NodeToken: reg.NodeToken, Handler: mux, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "the other machine", func() bool {
		var ns []model.NodeSummary
		doHdr(t, "GET", r.url+"/api/v1/nodes", r.token, hdr, nil, &ns)
		return len(ns) == 1 && ns[0].Online
	})
	wantOnce(t, s, map[string]string{linked: "local", other: "relay"})
}

// The node of the relay process has no saved link. Its dens show one time, with any URL of the
// relay. Only its own URLs prove the relay: another server can have a token of it.
func TestHostDenShowsOnce(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	cfg.RelayHost = true
	cfg.RelayListen = anyPort
	cfg.Relay.PublicURL = "https://relay.example.com"
	s := start(t, cfg)
	relayURL := "http://" + s.RelayAddr()
	var sess model.Session
	if code, body := doHdr(t, "POST", relayURL+"/api/v1/auth/signup", "", nil,
		model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: s.RelaySetupCode()}, &sess); code != 200 {
		t.Fatalf("signup = %d %s", code, body)
	}
	var me model.Me
	do(t, "GET", relayURL+"/api/v1/me", sess.Token, nil, &me)
	waitFor(t, "host node", func() bool {
		var ns []model.NodeSummary
		do(t, "GET", relayURL+"/api/v1/nodes", sess.Token, nil, &ns)
		return len(ns) == 1 && ns[0].Online
	})
	ps, err := profiles.Open(cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	e := profiles.Entry{Profile: model.Profile{Name: "p1", RelayURL: relayURL, User: sess.User}, Session: sess.Token}
	if err := ps.Put(e); err != nil {
		t.Fatal(err)
	}
	linked, own := createDen(t, s, relayURL, sess.Token, ""), createDen(t, s, s.LocalURL(), s.LocalToken(), "")
	wantOnce(t, s, map[string]string{linked: "self", own: "local"})

	to, err := url.Parse(relayURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(httputil.NewSingleHostReverseProxy(to))
	defer proxy.Close()
	team := me.Teams[0].ID
	for _, tc := range []struct{ name, url, session, team, want string }{
		{"the public URL", "https://relay.example.com/", sess.Token, team, HostLinkID},
		{"the listener", relayURL, sess.Token, team, HostLinkID},
		{"localhost", "http://localhost:" + to.Port(), sess.Token, team, HostLinkID},
		{"another loopback address", "http://127.0.0.2:" + to.Port(), sess.Token, team, ""},
		{"https at the listener", "https://" + s.RelayAddr(), sess.Token, team, ""},
		{"a path at the listener", relayURL + "/x", sess.Token, team, ""},
		{"another server", proxy.URL, sess.Token, team, ""},
		{"another team", relayURL, sess.Token, "t-other", ""},
		{"a session of another relay", relayURL, "ws_of_another_relay", team, ""},
	} {
		p := profiles.Entry{Profile: model.Profile{Name: "p1", RelayURL: tc.url}, Session: tc.session}
		if got, _ := s.LinkOn(context.Background(), p, tc.team); got != tc.want {
			t.Errorf("%s: LinkOn = %q, want %q", tc.name, got, tc.want)
		}
		if link, on := s.HostLink(context.Background(), p); link != HostLinkID || (on == tc.team) != (tc.want != "") {
			t.Errorf("%s: HostLink = %q %q, want the team: %v", tc.name, link, on, tc.want != "")
		}
	}
	e.RelayURL = proxy.URL
	if err := ps.Put(e); err != nil {
		t.Fatal(err)
	}
	wantOnce(t, s, map[string]string{linked: "local", own: "local"})
}

// The errors about links propose commands, and a user can copy them.
func TestLinkErrorsProposePlainValues(t *testing.T) {
	const bad = "x$(pwd)"
	home := tempHome(t)
	if _, err := saveLink(home, StoredLink{ID: bad, RelayURL: "https://old.example.com", TeamID: "t1", NodeID: "n1"}); err != nil {
		t.Fatal(err)
	}
	p := profiles.Entry{Profile: model.Profile{Name: bad, RelayURL: "https://new.example.com"}}
	err := checkAddURL(home, p, "https://new.example.com", "t1")
	for _, part := range []string{"`knoll login --relay https://old.example.com --name <name>`", "`knoll link set-url <link id> https://new.example.com`"} {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("error = %v, want %q in it", err, part)
		}
	}
	if err := os.Mkdir(dbPath(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := markRemoved(context.Background(), home, bad, []string{"aaaaaaaaaaaa"}); err == nil || !strings.Contains(err.Error(), "`knoll link rm <lost id>`") {
		t.Errorf("error = %v", err)
	}
}

// `link add --team` finds one team of the relay. A running server uses the same function.
func TestLinkAddFindsOneTeam(t *testing.T) {
	r := newRealRelay(t)
	create := func(name, slug string) model.Team {
		var tm model.Team
		if code, body := doHdr(t, "POST", r.url+"/api/v1/teams", r.token, nil, model.CreateTeamRequest{Name: name, Slug: slug}, &tm); code != 201 {
			t.Fatalf("create team = %d %s", code, body)
		}
		t.Cleanup(func() { // the tests have one relay, also with -count
			if code := do(t, "DELETE", r.url+"/api/v1/teams/"+tm.ID, r.token, nil, nil); code != 204 {
				t.Errorf("delete team %s = %d", slug, code)
			}
		})
		return tm
	}
	// The relay sorts the teams by name, so the right one is the last.
	const unknown = "0123456789abcdef"
	right := create("Zeta Link", "links")
	byName, byID, noID := create("links", "links-two"), create(right.ID, "links-three"), create(unknown, "links-four")
	for _, tc := range []struct {
		team, want string
		status     int
		msg        string
	}{
		{"links", "", 400, "id " + right.ID + ", slug links"},
		{"links", "", 400, "id " + byName.ID + ", slug links-two"},
		{right.ID, right.ID, 0, ""},
		{byID.ID, byID.ID, 0, ""},
		{"zeta link", right.ID, 0, ""},
		{"links-four", noID.ID, 0, ""},
		{unknown, "", 404, `no team "` + unknown + `" for this account`},
	} {
		t.Run(tc.team, func(t *testing.T) {
			cfg := testConfig(t)
			r.profile(cfg.Home, "p1", r.url)
			l, err := AddLink(context.Background(), cfg.Home, false, model.LinkRequest{Profile: "p1", Team: tc.team})
			if tc.status == 0 {
				if err != nil || l.TeamID != tc.want {
					t.Fatalf("team %s, %v, want %s", l.TeamID, err, tc.want)
				}
				return
			}
			if n := len(storedLinks(t, cfg.Home)); n != 0 {
				t.Errorf("linked to the team %s", l.TeamID)
			}
			wantStatus(t, err, tc.status, tc.msg)
			if strings.Contains(err.Error(), "("+model.ErrBadRequest+")") {
				t.Errorf("a client adds the code to the message: %v", err)
			}
		})
	}
}

// A team with an empty id is no team: the relay would choose another one.
func TestLinkAddTeamWithoutID(t *testing.T) {
	r := newRealRelay(t)
	registered := 0
	srv := r.at(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			switch {
			case q.URL.Path == "/api/v1/me":
				ghost := model.Team{Slug: "ghost", Name: "Ghost"}
				_ = json.NewEncoder(w).Encode(model.Me{Context: "relay", Team: &ghost, Teams: []model.Team{ghost}})
				return
			case q.Method == http.MethodPost:
				registered++
			}
			next.ServeHTTP(w, q)
		})
	})
	for _, team := range []string{"ghost", ""} {
		cfg := testConfig(t)
		r.profile(cfg.Home, "p1", srv.URL)
		if l, err := AddLink(context.Background(), cfg.Home, false, model.LinkRequest{Profile: "p1", Team: team}); err == nil || registered != 0 {
			t.Errorf("--team %q: linked to %q, %d registrations", team, l.TeamID, registered)
		}
	}
}

// The refusal of a removal proposes a command: the id of a lost link comes from the dens.
func TestRemovalProposesAPlainID(t *testing.T) {
	for id, want := range map[string]string{"l1a2": "l1a2", "x$(pwd)": "<link id>"} {
		if got := rmLinkYes(id); got != "knoll link rm "+want+" --yes" {
			t.Errorf("rmLinkYes(%q) = %q", id, got)
		}
	}
}
