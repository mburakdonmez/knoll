package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// linkRelay is a relay double for node links: one user with one team,
// registration by session or pairing code, unregistration by node token,
// and tunnels whose yamux sessions the test drives.
type linkRelay struct {
	t         *testing.T
	srv       *httptest.Server
	session   string
	team      model.Team
	code      string
	codeOwner string // the owner a pairing_owner registration gets
	mu        sync.Mutex
	tokens    map[string]string // node token -> node id
	deleted   []string
	logouts   int
	sessions  chan *yamux.Session
	meDown    atomic.Bool // GET /api/v1/me answers 503
	// onDelete runs before the relay forgets a node. false: the relay does not forget it, and answers 500.
	onDelete atomic.Pointer[func(*http.Request) bool]
}

func newLinkRelay(t *testing.T, session, team, code string) *linkRelay {
	t.Helper()
	fr := &linkRelay{t: t, session: session, team: model.Team{ID: team, Slug: team, Name: "Team " + team}, code: code,
		tokens: map[string]string{}, sessions: make(chan *yamux.Session, 8)}
	mux := http.NewServeMux()
	user := model.User{ID: "u-" + session, Email: session + "@example.com"}
	authed := func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+fr.session }
	mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, r *http.Request) {
		if fr.meDown.Load() {
			http.Error(w, `{"error":{"code":"unavailable"}}`, 503)
			return
		}
		if !authed(r) {
			http.Error(w, `{"error":{"code":"unauthorized"}}`, 401)
			return
		}
		json.NewEncoder(w).Encode(model.Me{Context: "relay", User: &user, Team: &fr.team, Teams: []model.Team{fr.team}})
	})
	mux.HandleFunc("GET /api/v1/nodes", func(w http.ResponseWriter, r *http.Request) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		out := []model.NodeSummary{}
		for _, id := range fr.tokens {
			out = append(out, model.NodeSummary{ID: id, Ref: id, Name: id, Online: true})
		}
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		fr.mu.Lock()
		fr.logouts++
		fr.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /api/v1/nodes/register", func(w http.ResponseWriter, r *http.Request) {
		var req model.RegisterNodeRequest
		json.NewDecoder(r.Body).Decode(&req)
		ok := (req.Code != "" && req.Code == fr.code) ||
			(authed(r) && req.TeamID == fr.team.ID && r.Header.Get("X-Knoll-Team") == fr.team.ID)
		if !ok {
			http.Error(w, `{"error":{"code":"forbidden","message":"no"}}`, 403)
			return
		}
		tok := "wn_" + newLinkID()
		fr.mu.Lock()
		for t, id := range fr.tokens {
			if id == req.NodeID {
				delete(fr.tokens, t) // re-registration replaces the token
			}
		}
		fr.tokens[tok] = req.NodeID
		fr.mu.Unlock()
		owner := ""
		if req.Code == "" {
			owner = user.ID
		} else if req.PairingOwner {
			owner = fr.codeOwner
		}
		json.NewEncoder(w).Encode(model.RegisterNodeResponse{NodeID: req.NodeID, NodeToken: tok, TeamID: fr.team.ID, TeamName: fr.team.Name, OwnerID: owner})
	})
	mux.HandleFunc("DELETE /api/v1/nodes/{id}", func(w http.ResponseWriter, r *http.Request) {
		if f := fr.onDelete.Load(); f != nil && !(*f)(r) {
			http.Error(w, `{"error":{"code":"internal"}}`, 500)
			return
		}
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		fr.mu.Lock()
		defer fr.mu.Unlock()
		if fr.tokens[tok] != r.PathValue("id") {
			http.Error(w, `{"error":{"code":"forbidden"}}`, 403)
			return
		}
		delete(fr.tokens, tok)
		fr.deleted = append(fr.deleted, r.PathValue("id"))
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /api/v1/tunnel", func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		fr.mu.Lock()
		_, ok := fr.tokens[tok]
		fr.mu.Unlock()
		if !ok {
			http.Error(w, "bad token", 401)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		nc := websocket.NetConn(context.Background(), c, websocket.MessageBinary)
		sess, err := yamux.Client(nc, tunnel.YamuxConfig(slog.New(slog.NewTextHandler(io.Discard, nil))))
		if err != nil {
			nc.Close()
			return
		}
		fr.sessions <- sess
		<-sess.CloseChan()
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	fr.srv = srv
	return fr
}

func (fr *linkRelay) next() *yamux.Session {
	fr.t.Helper()
	select {
	case s := <-fr.sessions:
		return s
	case <-time.After(10 * time.Second):
		fr.t.Fatal("node did not connect")
		return nil
	}
}

func (fr *linkRelay) deletedNodes() []string {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	return append([]string(nil), fr.deleted...)
}

// call sends a Node API request through a tunnel, as the relay would. The
// spoofed headers must not change the scope.
func call(t *testing.T, sess *yamux.Session, method, path string, out any) int {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return sess.Open() },
	}, Timeout: 5 * time.Second}
	var body io.Reader
	if method == "POST" {
		body = bytes.NewReader([]byte(`{"kind":"shell"}`))
	}
	req, _ := http.NewRequest(method, "http://node"+path, body)
	req.Header.Set("X-Knoll-Link", "other")
	req.Header.Set("X-Knoll-Team", "other")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func denIDs(bs []model.Den) map[string]string {
	out := map[string]string{}
	for _, b := range bs {
		out[b.ID] = b.Labels[backend.LabelLink]
	}
	return out
}

func putProfile(t *testing.T, home, name string, fr *linkRelay) {
	t.Helper()
	ps, _ := profiles.Open(home)
	if err := ps.Put(profiles.Entry{Profile: model.Profile{Name: name, RelayURL: fr.srv.URL, Team: fr.team.ID, User: model.User{ID: "u-" + fr.session}}, Session: fr.session}); err != nil {
		t.Fatal(err)
	}
}

// One node, two links to two relays: each relay sees only the dens made
// through it, the local hub sees all, and removing a link unregisters it
// and deletes only its dens.
func TestTwoLinksAreIsolated(t *testing.T) {
	fakeNodes(t)
	r1 := newLinkRelay(t, "s1", "t1", "")
	r2 := newLinkRelay(t, "s2", "t2", "PAIR-CODE")
	cfg := testConfig(t)
	putProfile(t, cfg.Home, "p1", r1)
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()

	var l1, l2 model.NodeLink
	if code, body := doHdr(t, "POST", u+"/api/v1/links", tok, nil, model.LinkRequest{Profile: "p1", Team: "Team t1"}, &l1); code != 200 {
		t.Fatalf("link with profile = %d %s", code, body)
	}
	if code := do(t, "POST", u+"/api/v1/links", tok, model.LinkRequest{RelayURL: r2.srv.URL, Code: "WRONG"}, nil); code != 403 {
		t.Fatalf("wrong pairing code = %d", code)
	}
	if code, body := doHdr(t, "POST", u+"/api/v1/links", tok, nil, model.LinkRequest{RelayURL: r2.srv.URL, Code: "PAIR-CODE"}, &l2); code != 200 {
		t.Fatalf("link with code = %d %s", code, body)
	}
	s1, s2 := r1.next(), r2.next()
	if l1.TeamID != "t1" || l1.Profile != "p1" || l1.NodeID != s.nodeID || l2.TeamID != "t2" || l2.Profile != "" || l1.ID == l2.ID {
		t.Fatalf("links %+v %+v", l1, l2)
	}
	waitFor(t, "both tunnels up", func() bool {
		ls := s.Links()
		return len(ls) == 2 && ls[0].Connected && ls[1].Connected
	})

	var b1, b2, local model.Den
	call(t, s1, "POST", "/api/v1/dens", &b1)
	call(t, s2, "POST", "/api/v1/dens", &b2)
	do(t, "POST", u+"/api/v1/nodes/"+s.nodeID+"/api/v1/dens", tok, model.CreateDenRequest{Kind: "shell"}, &local)
	if b1.Labels[backend.LabelLink] != l1.ID || b2.Labels[backend.LabelLink] != l2.ID || local.Labels != nil {
		t.Fatalf("labels %v %v %v", b1.Labels, b2.Labels, local.Labels)
	}
	var list []model.Den
	call(t, s1, "GET", "/api/v1/dens", &list)
	if got := denIDs(list); len(got) != 1 || got[b1.ID] != l1.ID {
		t.Fatalf("relay 1 sees %v", got)
	}
	list = nil // json reuses slice elements and their label maps
	call(t, s2, "GET", "/api/v1/dens", &list)
	if got := denIDs(list); len(got) != 1 || got[b2.ID] != l2.ID {
		t.Fatalf("relay 2 sees %v", got)
	}
	if code := call(t, s2, "DELETE", "/api/v1/dens/"+b1.ID, nil); code != 404 {
		t.Fatalf("relay 2 deletes a den of link 1: %d", code)
	}
	list = nil
	do(t, "GET", u+"/api/v1/nodes/"+s.nodeID+"/api/v1/dens", tok, nil, &list)
	if len(list) != 3 {
		t.Fatalf("local hub sees %v", denIDs(list))
	}

	// Linking the same team again renews the token and keeps the link id.
	var again model.NodeLink
	do(t, "POST", u+"/api/v1/links", tok, model.LinkRequest{Profile: "p1"}, &again)
	if again.ID != l1.ID {
		t.Fatalf("relink made a new link %q, want %q", again.ID, l1.ID)
	}
	s1 = r1.next()
	if len(s.Links()) != 2 {
		t.Fatalf("links after relink %+v", s.Links())
	}

	if code := do(t, "DELETE", u+"/api/v1/links/"+l1.ID, tok, nil, nil); code != 204 {
		t.Fatalf("delete link = %d", code)
	}
	if got := r1.deletedNodes(); len(got) != 1 || got[0] != s.nodeID {
		t.Fatalf("relay 1 unregistrations %v", got)
	}
	select {
	case <-s1.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel of the removed link stays open")
	}
	list = nil
	do(t, "GET", u+"/api/v1/nodes/"+s.nodeID+"/api/v1/dens", tok, nil, &list)
	if got := denIDs(list); len(got) != 2 || got[b2.ID] != l2.ID || got[local.ID] != "" {
		t.Fatalf("after removing link 1 the node has %v", got)
	}
	var links []model.NodeLink
	do(t, "GET", u+"/api/v1/links", tok, nil, &links)
	if len(links) != 1 || links[0].ID != l2.ID {
		t.Fatalf("links %+v", links)
	}
	fc, _ := ReadFileConfig(cfg.Home)
	if len(fc.Links) != 1 || fc.Links[0].NodeToken == "" {
		t.Fatalf("config.json links %+v", fc.Links)
	}
	if code := do(t, "DELETE", u+"/api/v1/links/"+l1.ID, tok, nil, nil); code != 404 {
		t.Fatalf("delete again = %d", code)
	}
}

// `knoll link add --code` sends pairing_owner, so a relay from 0.2.3 on
// returns the code's creator and the node stores it. An older relay returns
// no owner, and the link has none, as before.
func TestPairingCodeOwner(t *testing.T) {
	r := newLinkRelay(t, "s1", "t1", "CODE")
	r.codeOwner = "u-creator"
	home := filepath.Join(tempHome(t), "fresh")
	if _, err := AddLink(context.Background(), home, false, model.LinkRequest{RelayURL: r.srv.URL, Code: "CODE"}); err != nil {
		t.Fatal(err)
	}
	old := newLinkRelay(t, "s2", "t2", "OLD")
	if _, err := AddLink(context.Background(), home, false, model.LinkRequest{RelayURL: old.srv.URL, Code: "OLD"}); err != nil {
		t.Fatal(err)
	}
	fc, _ := ReadFileConfig(home)
	if len(fc.Links) != 2 || fc.Links[0].OwnerID != "u-creator" || fc.Links[1].OwnerID != "" {
		t.Fatalf("stored links %+v", fc.Links)
	}
	// Linking again with a code from an old relay keeps the stored owner.
	r.code, r.codeOwner = "CODE2", ""
	if _, err := AddLink(context.Background(), home, false, model.LinkRequest{RelayURL: r.srv.URL, Code: "CODE2"}); err != nil {
		t.Fatal(err)
	}
	if fc, _ := ReadFileConfig(home); len(fc.Links) != 2 || fc.Links[0].OwnerID != "u-creator" {
		t.Fatalf("stored links after a new code %+v", fc.Links)
	}
}

// The local hub lists the local node and the nodes of the profile's team;
// deleting the profile deletes the links it made, not the others.
func TestProfileNodesAndProfileRemoval(t *testing.T) {
	fakeNodes(t)
	r1 := newLinkRelay(t, "s1", "t1", "CODE1")
	cfg := testConfig(t)
	putProfile(t, cfg.Home, "p1", r1)
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()

	var byProfile, byCode model.NodeLink
	do(t, "POST", u+"/api/v1/links", tok, model.LinkRequest{Profile: "p1"}, &byProfile)
	r1.next()
	var nodes []model.NodeSummary
	do(t, "GET", u+"/api/v1/nodes", tok, nil, &nodes)
	if len(nodes) != 2 || nodes[0].Via != "local" || nodes[1].Via != "self" || nodes[1].Profile != "p1" || nodes[1].TeamID != "t1" {
		t.Fatalf("nodes %+v", nodes)
	}

	// A second team link through a pairing code on another relay stays.
	r2 := newLinkRelay(t, "s2", "t2", "CODE2")
	do(t, "POST", u+"/api/v1/links", tok, model.LinkRequest{RelayURL: r2.srv.URL, Code: "CODE2"}, &byCode)
	r2.next()

	if code := do(t, "DELETE", u+"/api/v1/profiles/p1", tok, nil, nil); code != 204 {
		t.Fatalf("delete profile = %d", code)
	}
	ls := s.Links()
	if len(ls) != 1 || ls[0].ID != byCode.ID {
		t.Fatalf("links after profile removal %+v", ls)
	}
	if got := r1.deletedNodes(); len(got) != 1 {
		t.Fatalf("relay 1 unregistrations %v", got)
	}
}

// `knoll link add/rm` without a running server: the link is saved and
// connects at the next start; dens of a link removed offline are deleted
// at the next start.
func TestOfflineLinks(t *testing.T) {
	nodes := fakeNodes(t)
	r1 := newLinkRelay(t, "s1", "t1", "CODE")
	home := filepath.Join(tempHome(t), "fresh")
	l, err := AddLink(context.Background(), home, false, model.LinkRequest{RelayURL: r1.srv.URL, Code: "CODE"})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(home, "node-id")); err != nil || strings.TrimSpace(string(b)) != l.NodeID {
		t.Fatalf("node-id %q, link node %q, %v", b, l.NodeID, err)
	}
	ls, _ := ReadLinks(home)
	if len(ls) != 1 || ls[0].ID != l.ID {
		t.Fatalf("saved links %+v", ls)
	}

	cfg := Defaults(home)
	cfg.Listen = anyPort
	s := start(t, cfg)
	sess := r1.next()
	var b model.Den
	call(t, sess, "POST", "/api/v1/dens", &b)
	s.Close()

	if err := RemoveLink(context.Background(), home, false, l.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := r1.deletedNodes(); len(got) != 1 {
		t.Fatalf("unregistrations %v", got)
	}
	if err := RemoveLink(context.Background(), home, false, l.ID, nil); err == nil {
		t.Fatal("removing a missing link succeeded")
	}
	cfg.Listen = anyPort
	start(t, cfg)
	waitFor(t, "orphan den deleted", func() bool {
		n := nodes.last()
		n.mu.Lock()
		defer n.mu.Unlock()
		_, still := n.dens[b.ID]
		return !still
	})
}

// Without a running server, `knoll logout` and `knoll profile rm` remove only the
// profile. The next start keeps its links and their dens: they are no orphans.
func TestOfflineSignOutKeepsLinksAndDens(t *testing.T) {
	nodes := fakeNodes(t)
	r1 := newLinkRelay(t, "s1", "t1", "CODE")
	cfg := testConfig(t)
	putProfile(t, cfg.Home, "p1", r1)
	s := start(t, cfg)
	l, err := s.CreateLink(context.Background(), model.LinkRequest{Profile: "p1"})
	if err != nil || l.Profile != "p1" {
		t.Fatalf("link = %+v, %v", l, err)
	}
	var b model.Den
	call(t, r1.next(), "POST", "/api/v1/dens", &b)
	s.Close()

	ps, err := profiles.Open(cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Remove("p1"); err != nil {
		t.Fatal(err)
	}
	s = start(t, cfg)
	s.waitForCleanup()
	n := nodes.last()
	n.mu.Lock()
	defer n.mu.Unlock()
	if ls := s.Links(); len(ls) != 1 || ls[0].ID != l.ID || n.dens[b.ID] != l.ID {
		t.Fatalf("after the start: links %+v, dens %v", ls, n.dens)
	}
}

// callAs sends a Node API request through a tunnel with the identity
// headers the relay sets.
func callAs(t *testing.T, sess *yamux.Session, method, path string, hdr map[string]string, in, out any) int {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return sess.Open() },
	}, Timeout: 10 * time.Second}
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://node"+path, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// Who sees where a node is shared: the local machine and the owner of a
// registration see every link, an owner or manager of the team sees the
// team and a count, anyone else nothing. Only owners change links.
func TestNodeLinksPrivacy(t *testing.T) {
	fakeNodes(t)
	r1 := newLinkRelay(t, "s1", "t1", "")
	r2 := newLinkRelay(t, "s2", "t2", "CODE2")
	r2.codeOwner = "u-r2owner"
	cfg := testConfig(t)
	putProfile(t, cfg.Home, "p1", r1)
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()

	var l1 model.NodeLink
	do(t, "POST", u+"/api/v1/links", tok, model.LinkRequest{Profile: "p1"}, &l1)
	s1 := r1.next()
	fc, _ := ReadFileConfig(cfg.Home)
	if len(fc.Links) != 1 || fc.Links[0].OwnerID != "u-s1" {
		t.Fatalf("stored links %+v", fc.Links)
	}

	as := func(user string, role model.Role) map[string]string {
		return map[string]string{"X-Knoll-User": user, "X-Knoll-Role": string(role), "X-Knoll-Team": "t1"}
	}
	get := func(sess *yamux.Session, hdr map[string]string) model.NodeLinks {
		t.Helper()
		var nl model.NodeLinks
		if code := callAs(t, sess, "GET", "/api/v1/links", hdr, nil, &nl); code != 200 {
			t.Fatalf("GET links = %d", code)
		}
		return nl
	}
	owner := as("u-s1", model.RoleMember) // the owner sees all, whatever the role
	if nl := get(s1, owner); nl.Scope != model.LinksFull || nl.Current != l1.ID || len(nl.Links) != 1 || nl.Links[0].Profile != "" || !nl.Links[0].CanRemove {
		t.Fatalf("owner sees %+v", nl)
	}
	if nl := get(s1, as("u-mgr", model.RoleManager)); nl.Scope != model.LinksTeam || nl.Links != nil || nl.OtherTeams != 0 || nl.Current != l1.ID {
		t.Fatalf("manager sees %+v", nl)
	}
	for _, hdr := range []map[string]string{as("u-mem", model.RoleMember), as("u-view", model.RoleViewer), as("", model.RoleOwner), {}} {
		if nl := get(s1, hdr); nl.Scope != model.LinksNone || nl.Links != nil || nl.OtherTeams != 0 {
			t.Fatalf("%v sees %+v", hdr, nl)
		}
	}
	// A relay header names the owner; a link header from anyone changes nothing.
	if nl := get(s1, map[string]string{"X-Knoll-User": "u-new", "X-Knoll-Link-Owner": "u-new"}); nl.Scope != model.LinksFull {
		t.Fatalf("relay-named owner sees %+v", nl)
	}
	if nl := get(s1, map[string]string{"X-Knoll-User": "u-mem", "X-Knoll-Link-Owner": "u-s1", "X-Knoll-Link": "local"}); nl.Scope != model.LinksNone {
		t.Fatalf("member with forged link header sees %+v", nl)
	}

	// Only the owner shares, and only with a pairing code.
	share := model.LinkRequest{RelayURL: r2.srv.URL, Code: "CODE2"}
	if code := callAs(t, s1, "POST", "/api/v1/links", as("u-mgr", model.RoleManager), share, nil); code != 403 {
		t.Fatalf("manager shares = %d", code)
	}
	if code := callAs(t, s1, "POST", "/api/v1/links", owner, model.LinkRequest{Profile: "p1", Team: "t2"}, nil); code != 400 {
		t.Fatalf("owner shares with a profile of this machine = %d", code)
	}
	var l2 model.NodeLink
	if code := callAs(t, s1, "POST", "/api/v1/links", owner, share, &l2); code != 200 || l2.TeamID != "t2" || l2.Profile != "" {
		t.Fatalf("owner shares = %d %+v", code, l2)
	}
	s2 := r2.next()
	fc, _ = ReadFileConfig(cfg.Home)
	if len(fc.Links) != 2 || fc.Links[1].OwnerID != "u-r2owner" {
		t.Fatalf("stored links %+v", fc.Links)
	}
	nl := get(s1, owner)
	if len(nl.Links) != 2 || nl.Links[0].ID != l1.ID || !nl.Links[0].CanRemove || nl.Links[1].CanRemove {
		t.Fatalf("owner on relay 1 sees %+v", nl)
	}
	if nl := get(s1, as("u-mgr", model.RoleOwner)); nl.Scope != model.LinksTeam || nl.OtherTeams != 1 {
		t.Fatalf("team owner sees %+v", nl)
	}
	// The same user id on another relay is another user.
	if nl := get(s2, as("u-s1", model.RoleMember)); nl.Scope != model.LinksNone {
		t.Fatalf("relay 1's owner id on relay 2 sees %+v", nl)
	}
	r2owner := map[string]string{"X-Knoll-User": "u-r2owner"}
	if nl := get(s2, r2owner); nl.Scope != model.LinksFull || nl.Links[0].CanRemove || !nl.Links[1].CanRemove {
		t.Fatalf("owner on relay 2 sees %+v", nl)
	}
	if code := callAs(t, s1, "DELETE", "/api/v1/links/"+l2.ID, owner, nil, nil); code != 403 {
		t.Fatalf("relay 1 owner removes relay 2 link = %d", code)
	}
	if code := callAs(t, s2, "DELETE", "/api/v1/links/"+l1.ID, r2owner, nil, nil); code != 403 {
		t.Fatalf("relay 2 owner removes relay 1 link = %d", code)
	}
	if code := callAs(t, s1, "DELETE", "/api/v1/links/"+l1.ID, as("u-mgr", model.RoleManager), nil, nil); code != 403 {
		t.Fatalf("manager removes = %d", code)
	}

	// The local machine sees everything with profile names.
	var local model.NodeLinks
	do(t, "GET", u+"/api/v1/nodes/"+s.nodeID+"/api/v1/links", tok, nil, &local)
	if local.Scope != model.LinksFull || len(local.Links) != 2 || local.Links[0].Profile != "p1" || !local.Links[1].CanRemove {
		t.Fatalf("local sees %+v", local)
	}

	// A link saved before owners were recorded: the profile's user owns it.
	UpdateFileConfig(cfg.Home, func(fc *FileConfig) error { fc.Links[0].OwnerID = ""; return nil })
	s.reloadLinks()
	if nl := get(s1, owner); nl.Scope != model.LinksFull {
		t.Fatalf("legacy owner sees %+v", nl)
	}

	// The owner stops sharing through the link itself: the answer arrives, then the link goes.
	if code := callAs(t, s1, "DELETE", "/api/v1/links/"+l1.ID, owner, nil, nil); code != 204 {
		t.Fatalf("owner removes its link = %d", code)
	}
	waitFor(t, "link removed", func() bool { return len(s.Links()) == 1 })
	if got := r1.deletedNodes(); len(got) != 1 {
		t.Fatalf("relay 1 unregistrations %v", got)
	}
}
