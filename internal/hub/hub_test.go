package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func tempHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func testServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Listener.Close()
	start := rand.IntN(1000)
	for i := range 1000 {
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(17000+(start+i)%1000))
		if err == nil {
			srv.Listener = ln
			srv.Start()
			t.Cleanup(srv.Close)
			return srv
		}
	}
	t.Fatal("no free port in 17000-17999")
	return nil
}

// nodeAPI is a Node API double named id. Echo shows what reached it.
func nodeAPI(id string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/node", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(model.NodeInfo{ID: id, Name: "name-" + id, OS: "linux", Arch: "amd64",
			Engines: []model.NodeEngine{{ID: "docker", Name: "x", Default: true, Ready: true, Isolations: []string{"runsc"}, Kinds: []model.DenKind{model.KindShell}}}, DefaultEngine: "docker", Ready: true})
	})
	mux.HandleFunc("GET /api/v1/dens", func(w http.ResponseWriter, r *http.Request) {
		nodeDens(id, w, r)
	})
	mux.HandleFunc("GET /api/v1/metrics/current", func(w http.ResponseWriter, r *http.Request) {
		nodeMetrics(id, w, r)
	})
	mux.HandleFunc("/api/v1/echo", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s %s auth=%q team=%q", id, r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), r.Header.Get("X-Knoll-Team"))
	})
	mux.HandleFunc("GET /api/v1/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		_, b, err := c.Read(r.Context())
		if err != nil {
			return
		}
		c.Write(r.Context(), websocket.MessageText, []byte(id+":"+string(b)))
		c.Close(websocket.StatusNormalClosure, "")
	})
	return mux
}

// fakeRelay is a relay double: one user with a session, teams with nodes.
type fakeRelay struct {
	srv      *httptest.Server
	session  string
	user     model.User
	teams    []model.Team
	nodes    map[string][]string // team id -> node ids
	polls    atomic.Int64
	loggedIn atomic.Int64
	logouts  atomic.Int64
	// failDens makes node den lists answer 502.
	failDens atomic.Bool
	// api answers for the nodes (default nodeAPI).
	api func(id string) http.Handler

	// failEntrances makes GET /api/v1/entrances answer 502.
	failEntrances atomic.Bool
	// refuseEntrances is a status that a proxy answers for it.
	refuseEntrances atomic.Int64
	// hangEntrances makes it accept the call and not answer.
	hangEntrances atomic.Bool
	// denEntrances are the den entrances of the nodes (default: none).
	denEntrances func(node string) []model.Entrance

	mu         sync.Mutex
	entrances  []model.Entrance // relay entrances of every team
	listErrors []model.EntranceListError
}

func newFakeRelay(t *testing.T, session string, teams map[string][]string) *fakeRelay {
	t.Helper()
	fr := &fakeRelay{session: session, user: model.User{ID: "u-" + session, Email: session + "@example.com"}, nodes: teams, api: nodeAPI}
	for id := range teams {
		fr.teams = append(fr.teams, model.Team{ID: id, Name: "Team " + id})
	}
	mux := http.NewServeMux()
	authed := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+fr.session {
				writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "session expired")
				return
			}
			fn(w, r)
		}
	}
	mux.HandleFunc("GET /api/v1/me", authed(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, model.Me{Context: "relay", User: &fr.user, Team: &fr.teams[0], Teams: fr.teams})
	}))
	mux.HandleFunc("GET /api/v1/nodes", authed(func(w http.ResponseWriter, r *http.Request) {
		out := []model.NodeSummary{}
		for _, id := range fr.nodes[r.Header.Get("X-Knoll-Team")] {
			s := model.NodeSummary{ID: id, Ref: id, Name: id, Online: !strings.HasPrefix(id, "down"), Via: "relay", Link: "of-the-relay", Version: "0.2.14"}
			if !strings.HasPrefix(id, "old") {
				s.Version, s.APIFeatures = "0.2.15", model.NodeFeatures()
			}
			out = append(out, s)
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("/api/v1/nodes/{id}/{rest...}", authed(func(w http.ResponseWriter, r *http.Request) {
		if fr.failDens.Load() && r.PathValue("rest") == "api/v1/dens" {
			writeError(w, http.StatusBadGateway, model.ErrUnavailable, "node did not answer")
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + r.PathValue("rest")
		r2.URL.RawPath = ""
		fr.api(r.PathValue("id")).ServeHTTP(w, r2)
	}))
	mux.HandleFunc("GET /api/v1/entrances", authed(func(w http.ResponseWriter, r *http.Request) {
		if fr.hangEntrances.Load() {
			<-r.Context().Done()
			return
		}
		if code := fr.refuseEntrances.Load(); code != 0 {
			http.Error(w, "refused", int(code))
			return
		}
		if fr.failEntrances.Load() {
			writeError(w, http.StatusBadGateway, model.ErrUnavailable, "the relay restarts")
			return
		}
		team := r.Header.Get("X-Knoll-Team")
		nodes, member := fr.nodes[team]
		if !member {
			writeError(w, 404, model.ErrNotFound, "no such team")
			return
		}
		fr.mu.Lock()
		defer fr.mu.Unlock()
		out := model.EntranceList{Entrances: []model.Entrance{}, Errors: append([]model.EntranceListError{}, fr.listErrors...)}
		for _, e := range fr.entrances {
			if e.TeamID == team {
				out.Entrances = append(out.Entrances, e)
			}
		}
		for _, id := range nodes {
			if fr.denEntrances != nil {
				out.Entrances = append(out.Entrances, fr.denEntrances(id)...)
			}
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("GET /api/v1/relay/info", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, model.RelayInfo{Name: "relay", Version: "0.3.1", APIFeatures: model.RelayFeatures()})
	})
	mux.HandleFunc("GET /api/v1/teams/{team}/entrances", authed(func(w http.ResponseWriter, r *http.Request) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		out := model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{}}
		for _, e := range fr.entrances {
			if e.TeamID == r.PathValue("team") {
				out.Entrances = append(out.Entrances, e)
			}
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST /api/v1/teams/{team}/entrances", authed(func(w http.ResponseWriter, r *http.Request) {
		var req model.EntranceRequest
		json.NewDecoder(r.Body).Decode(&req)
		if req.Den == "denied" {
			writeJSON(w, 403, model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrForbidden, Message: "no", Detail: model.DetailMissingPermission, Permission: model.ActionExposeTeam}})
			return
		}
		fr.mu.Lock()
		defer fr.mu.Unlock()
		e := model.Entrance{Ref: "r:re_1", ID: "re_1", Kind: req.Kind, Node: req.Node, Den: req.Den, RemotePort: req.RemotePort,
			Protocol: "tcp", TeamID: r.PathValue("team"), Name: req.Name, Mode: req.Mode, State: model.ForwardListening}
		fr.entrances = append(fr.entrances, e)
		writeJSON(w, 201, e)
	}))
	mux.HandleFunc("PATCH /api/v1/teams/{team}/entrances/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		var p model.EntrancePatch
		json.NewDecoder(r.Body).Decode(&p)
		fr.mu.Lock()
		defer fr.mu.Unlock()
		for i, e := range fr.entrances {
			if e.ID == r.PathValue("id") {
				if p.Running != nil && !*p.Running {
					fr.entrances[i].State = model.ForwardStopped
				}
				writeJSON(w, 200, fr.entrances[i])
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "no such entrance")
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}/entrances/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		for _, e := range fr.entrances {
			if e.ID == r.PathValue("id") {
				writeJSON(w, 200, e)
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "no such entrance")
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}/entrances/{id}/hold", authed(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		<-c.CloseRead(r.Context()).Done()
		fr.mu.Lock()
		defer fr.mu.Unlock()
		fr.entrances = slices.DeleteFunc(fr.entrances, func(e model.Entrance) bool { return e.ID == r.PathValue("id") })
	}))
	mux.HandleFunc("DELETE /api/v1/teams/{team}/entrances/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		fr.entrances = slices.DeleteFunc(fr.entrances, func(e model.Entrance) bool { return e.ID == r.PathValue("id") })
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET /api/v1/teams", authed(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, fr.teams)
	}))
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var c model.Credentials
		json.NewDecoder(r.Body).Decode(&c)
		if c.Password != "right" {
			writeError(w, 401, model.ErrUnauthorized, "wrong email or password")
			return
		}
		fr.loggedIn.Add(1)
		writeJSON(w, 200, model.Session{Token: fr.session, User: fr.user, ExpiresAt: time.Now().Add(time.Hour).UTC()})
	})
	mux.HandleFunc("POST /api/v1/auth/logout", authed(func(w http.ResponseWriter, r *http.Request) {
		fr.logouts.Add(1)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /api/v1/auth/device", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, model.DeviceAuth{DeviceCode: "dc", UserCode: "ABCD-EFGH", VerificationURIComplete: "x", Interval: 1, ExpiresIn: 600})
	})
	mux.HandleFunc("POST /api/v1/auth/device/token", func(w http.ResponseWriter, r *http.Request) {
		if fr.polls.Add(1) == 1 {
			writeError(w, 428, "authorization_pending", "waiting for the browser")
			return
		}
		writeJSON(w, 200, model.Session{Token: fr.session, User: fr.user})
	})
	mux.HandleFunc("POST /api/v1/auth/token-login", func(w http.ResponseWriter, r *http.Request) {
		var req model.TokenLoginRequest
		json.NewDecoder(r.Body).Decode(&req)
		if req.Token != "wl_once" {
			writeError(w, 401, model.ErrUnauthorized, "invalid token")
			return
		}
		writeJSON(w, 200, model.Session{Token: fr.session, User: fr.user})
	})
	fr.srv = testServer(t, mux)
	return fr
}

type fakeBackend struct {
	mu          sync.Mutex
	localID     string
	local       http.Handler
	links       []model.NodeLink
	hostURL     string // of the relay in this process: link "host", team t1; "": it is off
	lost        []model.LostLink
	moved       []model.MoveDensRequest
	proofs      map[string]LinkProof // by relay URL of a link; default ProofLinkURL
	deletedFrom []string
	counted     [][]string // of each removal
	updater     Updater
	releases    Releases
	// onDeleteProfile runs in each removal of the links of a profile.
	onDeleteProfile func()
	hostTeam        func(context.Context) *model.HostTeam // nil: no relay in this process
}

func (f *fakeBackend) Updater() Updater { return f.updater }

func (f *fakeBackend) Releases() Releases { return f.releases }

func (f *fakeBackend) Settings() model.Settings { return model.Settings{NodeName: "n"} }
func (f *fakeBackend) UpdateSettings(_ context.Context, s model.Settings) (model.Settings, error) {
	return s, nil
}
func (f *fakeBackend) LocalNode() (string, http.Handler) { return f.localID, f.local }
func (f *fakeBackend) Links() []model.NodeLink           { f.mu.Lock(); defer f.mu.Unlock(); return f.links }
func (f *fakeBackend) HostTeam(ctx context.Context) *model.HostTeam {
	if f.hostTeam == nil {
		return nil
	}
	return f.hostTeam(ctx)
}
func (f *fakeBackend) LinkOn(_ context.Context, p profiles.Entry, team string) (string, LinkProof) {
	for _, l := range f.Links() {
		if l.RelayURL == p.RelayURL && l.TeamID == team {
			return l.ID, cmp.Or(f.proofs[p.RelayURL], ProofLinkURL)
		}
	}
	if _, on := f.HostLink(context.Background(), p); on != "" && on == team {
		return "host", ProofLinkURL
	}
	if proof := f.proofs[p.RelayURL]; proof != NoProof { // of a link with another URL
		for _, l := range f.Links() {
			if l.TeamID == team {
				return l.ID, proof
			}
		}
	}
	return "", NoProof
}
func (f *fakeBackend) HostLink(_ context.Context, p profiles.Entry) (link, team string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hostURL != "" && f.hostURL == p.RelayURL {
		return "host", "t1"
	}
	return "host", ""
}
func (f *fakeBackend) CreateLink(_ context.Context, req model.LinkRequest) (model.NodeLink, error) {
	if req.Code == "" && req.Profile == "" {
		return model.NodeLink{}, BadRequest("profile or code")
	}
	l := model.NodeLink{ID: "l1", Profile: req.Profile, TeamID: req.Team}
	f.mu.Lock()
	f.links = append(f.links, l)
	f.mu.Unlock()
	return l, nil
}
func (f *fakeBackend) SetLinkURL(_ context.Context, id, relayURL string) (model.NodeLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.links {
		if f.links[i].ID == id {
			f.links[i].RelayURL = relayURL
			return f.links[i], nil
		}
	}
	return model.NodeLink{}, NotFound("no link %q", id)
}
func (f *fakeBackend) DeleteLink(_ context.Context, id string, counted []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counted = append(f.counted, counted)
	for i, l := range f.links {
		if l.ID == id {
			f.links = append(f.links[:i], f.links[i+1:]...)
			return nil
		}
	}
	return NotFound("no link %q", id)
}
func (f *fakeBackend) LostLinks(context.Context) ([]model.LostLink, error) { return f.lost, nil }
func (f *fakeBackend) MoveLinkDens(_ context.Context, id string, req model.MoveDensRequest) (int, error) {
	for _, l := range f.lost {
		if l.ID == id {
			f.moved = append(f.moved, req)
			return l.Dens, nil
		}
	}
	return 0, NotFound("no lost link %q", id)
}
func (f *fakeBackend) DeleteProfileLinks(_ context.Context, profile string, counted []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedFrom = append(f.deletedFrom, profile)
	f.counted = append(f.counted, counted)
	if f.onDeleteProfile != nil {
		f.onDeleteProfile()
	}
	return nil
}

type env struct {
	t    *testing.T
	home string
	hub  *httptest.Server
	h    *Hub
	b    *fakeBackend
}

func newEnv(t *testing.T) *env {
	t.Helper()
	home := tempHome(t)
	b := &fakeBackend{localID: "local1", local: nodeAPI("local1")}
	h, err := New(Config{Backend: b, Home: home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, home: home, hub: testServer(t, h), h: h, b: b}
}

func (e *env) addProfile(name string, fr *fakeRelay, session string) {
	e.t.Helper()
	ps, _ := profiles.Open(e.home)
	if err := ps.Put(profiles.Entry{Profile: model.Profile{Name: name, RelayURL: fr.srv.URL, User: fr.user}, Session: session}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) do(method, path string, body any, out any) (int, string) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.hub.URL+path, rd)
	req.Header.Set("Authorization", "Bearer local-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(b, out); err != nil {
			e.t.Fatalf("decode %q: %v", b, err)
		}
	}
	return resp.StatusCode, string(b)
}

func TestParseRef(t *testing.T) {
	cases := []struct {
		ref, p, team, node string
		ok                 bool
	}{
		{"a@x.com@relay.example:t1:n1", "a@x.com@relay.example", "t1", "n1", true},
		{"a@x.com@127.0.0.1:7780:t1:n1", "a@x.com@127.0.0.1:7780", "t1", "n1", true},
		{"local1", "", "", "", false},
		{"p::n1", "", "", "", false},
		{":t:n", "", "", "", false},
		{"p:t:", "", "", "", false},
	}
	for _, c := range cases {
		p, team, node, ok := ParseRef(c.ref)
		if ok != c.ok || (ok && (p != c.p || team != c.team || node != c.node)) {
			t.Errorf("ParseRef(%q) = %q %q %q %v", c.ref, p, team, node, ok)
		}
	}
	if got, _ := url.PathUnescape(NodeRef("a@b@h:1", "t", "n")); got != "a@b@h:1:t:n" {
		t.Errorf("NodeRef round trip = %q", got)
	}
}

// Nodes: local first, then every team of every valid profile; a profile with
// an expired session or a relay that is down does not break the list.
func TestNodesAggregatesProfilesAndSkipsInvalid(t *testing.T) {
	e := newEnv(t)
	r1 := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1", "local1"}})
	r2 := newFakeRelay(t, "s2", map[string][]string{"t2": {"n2"}, "t3": {"n3"}})
	expired := newFakeRelay(t, "s3", map[string][]string{"t4": {"n4"}})
	e.addProfile("p1", r1, "s1")
	e.addProfile("p2@relay:7780", r2, "s2")
	e.addProfile("old", expired, "stale-session")
	e.b.links = []model.NodeLink{{ID: "l1", RelayURL: r1.srv.URL, TeamID: "t1", NodeID: "local1"}}

	var nodes []model.NodeSummary
	if code, body := e.do("GET", "/api/v1/nodes", nil, &nodes); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	got := map[string]model.NodeSummary{}
	for _, n := range nodes {
		got[n.Ref] = n
	}
	if len(nodes) != 5 || nodes[0].Ref != "local1" || nodes[0].Via != "local" || !nodes[0].Local {
		t.Fatalf("nodes %+v", nodes)
	}
	n1 := got[NodeRef("p1", "t1", "n1")]
	if n1.ID != "n1" || n1.Profile != "p1" || n1.TeamID != "t1" || n1.TeamName != "Team t1" || n1.Via != "relay" || n1.Link != "" || n1.Local {
		t.Fatalf("n1 %+v", n1)
	}
	if self := got[NodeRef("p1", "t1", "local1")]; self.Via != "self" || self.Link != "l1" {
		t.Fatalf("this node through a relay: %+v", self)
	}
	if got[NodeRef("p2@relay:7780", "t2", "n2")].ID != "n2" || got[NodeRef("p2@relay:7780", "t3", "n3")].ID != "n3" {
		t.Fatalf("profile 2 nodes missing: %+v", nodes)
	}

	var ps []model.Profile
	e.do("GET", "/api/v1/profiles", nil, &ps)
	valid := map[string]bool{}
	for _, p := range ps {
		valid[p.Name] = p.Valid
	}
	if !valid["p1"] || !valid["p2@relay:7780"] || valid["old"] || len(ps) != 3 {
		t.Fatalf("profiles %+v", ps)
	}
}

func TestRefRoutingHTTPAndWebSocket(t *testing.T) {
	e := newEnv(t)
	r1 := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1"}})
	r2 := newFakeRelay(t, "s2", map[string][]string{"t2": {"n2"}})
	e.addProfile("a@x@127.0.0.1:1", r1, "s1")
	e.addProfile("p2", r2, "s2")

	_, body := e.do("POST", "/api/v1/nodes/local1/api/v1/echo?x=1", nil, nil)
	if body != `local1 POST /api/v1/echo?x=1 auth="" team=""` {
		t.Fatalf("local: %s", body)
	}
	_, body = e.do("GET", "/api/v1/nodes/"+NodeRef("a@x@127.0.0.1:1", "t1", "n1")+"/api/v1/echo?token=secret&y=2", nil, nil)
	if body != `n1 GET /api/v1/echo?y=2 auth="Bearer s1" team="t1"` {
		t.Fatalf("profile 1: %s", body)
	}
	// ':' may arrive escaped.
	_, body = e.do("GET", "/api/v1/nodes/p2%3At2%3An2/api/v1/echo", nil, nil)
	if body != `n2 GET /api/v1/echo auth="Bearer s2" team="t2"` {
		t.Fatalf("profile 2: %s", body)
	}
	if code, _ := e.do("GET", "/api/v1/nodes/nobody:t:n/api/v1/node", nil, nil); code != 404 {
		t.Fatalf("unknown profile: %d", code)
	}
	if code, _ := e.do("GET", "/api/v1/nodes/n1/api/v1/node", nil, nil); code != 404 {
		t.Fatalf("bare relay node id: %d", code)
	}

	ws := func(ref string) string {
		t.Helper()
		u := "ws" + strings.TrimPrefix(e.hub.URL, "http") + "/api/v1/nodes/" + ref + "/api/v1/ws?token=local-token"
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, u, nil)
		if err != nil {
			t.Fatalf("dial %s: %v", ref, err)
		}
		defer c.CloseNow()
		c.Write(ctx, websocket.MessageText, []byte("hi"))
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := ws("local1"); got != "local1:hi" {
		t.Fatalf("local ws: %s", got)
	}
	if got := ws(NodeRef("p2", "t2", "n2")); got != "n2:hi" {
		t.Fatalf("relay ws: %s", got)
	}
}

func TestProfileLoginForms(t *testing.T) {
	e := newEnv(t)
	fr := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1"}})

	var resp model.ProfileLoginResponse
	code, body := e.do("POST", "/api/v1/profiles/login", model.ProfileLoginRequest{RelayURL: fr.srv.URL, Method: "password", Email: "s1@example.com", Password: "wrong"}, nil)
	if code != 401 || !strings.Contains(body, "unauthorized") {
		t.Fatalf("wrong password: %d %s", code, body)
	}
	code, body = e.do("POST", "/api/v1/profiles/login", model.ProfileLoginRequest{RelayURL: fr.srv.URL, Method: "password", Email: "s1@example.com", Password: "right"}, &resp)
	host := strings.TrimPrefix(fr.srv.URL, "http://")
	if code != 200 || resp.Profile == nil || resp.Profile.Name != "s1@example.com@"+host || !resp.Profile.Valid || resp.Profile.Team != "t1" || !resp.Profile.Current {
		t.Fatalf("password login: %d %s", code, body)
	}

	// Device: start, pending, then done.
	resp = model.ProfileLoginResponse{}
	e.do("POST", "/api/v1/profiles/login", model.ProfileLoginRequest{RelayURL: fr.srv.URL, Method: "device"}, &resp)
	if resp.Device == nil || resp.Device.DeviceCode != "dc" || resp.Profile != nil {
		t.Fatalf("device start %+v", resp)
	}
	poll := model.ProfileLoginPollRequest{RelayURL: fr.srv.URL, DeviceCode: "dc", Name: "dev"}
	if code, body := e.do("POST", "/api/v1/profiles/login/poll", poll, nil); code != 428 || !strings.Contains(body, "authorization_pending") {
		t.Fatalf("pending poll: %d %s", code, body)
	}
	resp = model.ProfileLoginResponse{}
	if code, body := e.do("POST", "/api/v1/profiles/login/poll", poll, &resp); code != 200 || resp.Profile == nil || resp.Profile.Name != "dev" {
		t.Fatalf("finished poll: %d %s", code, body)
	}

	// One-time token, and an API token used as the bearer itself.
	if code, _ := e.do("POST", "/api/v1/profiles/login", model.ProfileLoginRequest{RelayURL: fr.srv.URL, Method: "token", Token: "wl_used", Name: "t"}, nil); code != 401 {
		t.Fatalf("bad one-time token: %d", code)
	}
	if code, body := e.do("POST", "/api/v1/profiles/login", model.ProfileLoginRequest{RelayURL: fr.srv.URL, Method: "token", Token: "wl_once", Name: "tok"}, nil); code != 200 {
		t.Fatalf("one-time token: %d %s", code, body)
	}
	if code, _ := e.do("POST", "/api/v1/profiles/login", model.ProfileLoginRequest{RelayURL: "http://relay.example.com", Method: "password", Email: "a", Password: "b"}, nil); code != 400 {
		t.Fatalf("http relay that is not loopback: %d", code)
	}

	var p model.Profile
	if code, body := e.do("POST", "/api/v1/profiles/dev/use", nil, &p); code != 200 || !p.Current || p.Name != "dev" {
		t.Fatalf("use: %d %s", code, body)
	}

	// Passthrough to the relay with the profile's session.
	var teams []model.Team
	if code, body := e.do("GET", "/api/v1/profiles/dev/relay/api/v1/teams", nil, &teams); code != 200 || len(teams) != 1 {
		t.Fatalf("passthrough: %d %s", code, body)
	}

	if code, _ := e.do("DELETE", "/api/v1/profiles/dev", nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if fr.logouts.Load() != 1 || len(e.b.deletedFrom) != 1 || e.b.deletedFrom[0] != "dev" {
		t.Fatalf("logouts %d, links deleted for %v", fr.logouts.Load(), e.b.deletedFrom)
	}
	if code, _ := e.do("DELETE", "/api/v1/profiles/dev", nil, nil); code != 404 {
		t.Fatalf("delete again: %d", code)
	}
}

// The user can sign in again with the same name while the removal of the profile still deletes dens. The removal
// ends the old session and keeps the new profile.
func TestSignInDuringTheRemovalOfAProfile(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(p *profiles.Entry, other string)
		stays  bool
	}{
		{"a new session", func(p *profiles.Entry, _ string) { p.Session = "s2" }, true},
		{"another relay", func(p *profiles.Entry, other string) { p.RelayURL = other }, true},
		{"the same sign-in with another team", func(p *profiles.Entry, _ string) { p.Team = "t2" }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			fr, other := newFakeRelay(t, "s1", nil), newFakeRelay(t, "s1", nil)
			e.addProfile("dev", fr, "s1")
			ps, err := profiles.Open(e.home)
			if err != nil {
				t.Fatal(err)
			}
			now, err := ps.Get("dev")
			if err != nil {
				t.Fatal(err)
			}
			c.change(&now, other.srv.URL)
			e.b.onDeleteProfile = func() {
				if err := ps.Put(now); err != nil {
					t.Error(err)
				}
			}
			if code, body := e.do("DELETE", "/api/v1/profiles/dev", nil, nil); code != 204 {
				t.Fatalf("delete: %d %s", code, body)
			}
			if n := fr.logouts.Load(); n != 1 || other.logouts.Load() != 0 {
				t.Errorf("logouts %d, on the other relay %d", n, other.logouts.Load())
			}
			got, err := ps.Get("dev")
			if c.stays && (err != nil || got.Session != now.Session || got.RelayURL != now.RelayURL) {
				t.Fatalf("the new profile: %v", err)
			}
			if !c.stays && !errors.Is(err, profiles.ErrNotFound) {
				t.Fatalf("the profile is still there: %v", err)
			}
		})
	}
}

func TestLostLinksEndpoints(t *testing.T) {
	e := newEnv(t)
	if code, body := e.do("GET", "/api/v1/lost-links", nil, nil); code != 200 || body != "[]\n" {
		t.Fatalf("no lost links: %d %s", code, body)
	}
	e.b.lost = []model.LostLink{{ID: "x1", Dens: 2}}
	if _, body := e.do("GET", "/api/v1/lost-links", nil, nil); body != `[{"id":"x1","dens":2}]`+"\n" {
		t.Fatalf("lost links: %s", body)
	}
	if code, body := e.do("POST", "/api/v1/lost-links/x1/move", model.MoveDensRequest{To: "l1"}, nil); code != 200 || body != `{"dens":2}`+"\n" {
		t.Fatalf("move: %d %s", code, body)
	}
	if code, _ := e.do("POST", "/api/v1/lost-links/x2/move", model.MoveDensRequest{Local: true}, nil); code != 404 {
		t.Fatalf("move of an unknown link: %d", code)
	}
	if len(e.b.moved) != 1 || e.b.moved[0].To != "l1" {
		t.Fatalf("moves %+v", e.b.moved)
	}
}

// The name of a profile is one segment of the path, also when it is "relay" or has characters to escape.
func TestProfileRelayPathNames(t *testing.T) {
	e := newEnv(t)
	fr := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1"}})
	for _, name := range []string{"relay", "relay%2Frelay", "é?#%:ann@example.com"} {
		e.addProfile(name, fr, "s1")
		var me model.Me
		if code, body := e.do("GET", "/api/v1/profiles/"+url.PathEscape(name)+"/relay/api/v1/me", nil, &me); code != 200 || me.Context != "relay" {
			t.Errorf("profile %q: %d %s", name, code, body)
		}
		if code, _ := e.do("GET", "/api/v1/profiles/"+url.PathEscape(name)+"/relay/healthz", nil, nil); code != 404 {
			t.Errorf("profile %q: a path outside /api/v1/ gives %d", name, code)
		}
	}
}

// Without the query, the backend must know that the client did not count. An empty query means "no den".
func TestRemovalPassesTheCountedDens(t *testing.T) {
	e := newEnv(t)
	for _, q := range []string{"", "?dens=", "?dens=a,b", "?dens=a%2Cb"} {
		e.do("DELETE", "/api/v1/links/nope"+q, nil, nil)
	}
	// A list that does not parse is not "no list": that would delete all dens.
	e.addProfile("p", newFakeRelay(t, "s1", nil), "s1")
	for _, path := range []string{"links/l1", "profiles/p"} {
		for _, q := range []string{"?dens=a;b", "?dens=%zz", "?x=%zz"} {
			if code, body := e.do("DELETE", "/api/v1/"+path+q, nil, nil); code != 400 {
				t.Errorf("%s%s = %d %s", path, q, code, body)
			}
		}
	}
	if got := fmt.Sprintf("%q %v", e.b.counted, e.b.counted[0] == nil); got != `[[] [""] ["a" "b"] ["a" "b"]] true` {
		t.Fatalf("counted %s", got)
	}
}

// The team of the relay in this process comes from its database: when that is slow, the links still come soon.
func TestLinksDoNotWaitForTheHostTeam(t *testing.T) {
	e := newEnv(t)
	e.b.links = []model.NodeLink{{ID: "l1", TeamID: "t"}}
	late := make(chan struct{})
	e.b.hostTeam = func(ctx context.Context) *model.HostTeam {
		select {
		case <-ctx.Done():
		case <-time.After(6 * time.Second):
			close(late)
		}
		return nil
	}
	var got model.LinkList
	if code, body := e.do("GET", "/api/v1/links?host=true", nil, &got); code != 200 || len(got.Links) != 1 || got.Host != nil {
		t.Fatalf("links = %d %s", code, body)
	}
	select {
	case <-late:
		t.Fatal("the links waited for the host team")
	default:
	}
}

func TestLinksEndpoints(t *testing.T) {
	e := newEnv(t)
	var links []model.NodeLink
	if _, body := e.do("GET", "/api/v1/links", nil, &links); body != "[]\n" {
		t.Fatalf("empty links: %s", body)
	}
	if code, _ := e.do("POST", "/api/v1/links", model.LinkRequest{}, nil); code != 400 {
		t.Fatalf("empty request: %d", code)
	}
	var l model.NodeLink
	if code, _ := e.do("POST", "/api/v1/links", model.LinkRequest{Profile: "p", Team: "t"}, &l); code != 200 || l.ID != "l1" {
		t.Fatalf("create: %d %+v", code, l)
	}
	if code, _ := e.do("DELETE", "/api/v1/links/l1", nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := e.do("DELETE", "/api/v1/links/l1", nil, nil); code != 404 {
		t.Fatalf("delete again: %d", code)
	}
}
