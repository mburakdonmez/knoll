package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/relay"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// realRelay is a real relay with one owner, shared by the tests of this file: a signup hashes a
// password, which is slow with -race. at gives it one more URL.
type realRelay struct {
	t     *testing.T
	rl    *relay.Relay
	url   string
	token string
	team  model.Team
}

var shared struct {
	sync.Once
	realRelay
	home string
}

func newRealRelay(t *testing.T) *realRelay {
	t.Helper()
	shared.Do(func() {
		var err error
		if shared.home, err = os.MkdirTemp("", "knoll-test-*"); err != nil {
			t.Fatal(err)
		}
		var step atomic.Int64
		// Each read of the clock is 6 s later, so the rate limit of 10 a minute never stops a test.
		now := func() time.Time { return time.Unix(1_800_000_000+6*step.Add(1), 0) }
		if shared.rl, err = relay.New(relay.Config{Home: shared.home, Version: "test", SecretsStore: "file:plain", Now: now}); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(shared.rl.Handler())
		shared.url = srv.URL
		var sess model.Session
		if code, body := doHdr(t, "POST", srv.URL+"/api/v1/auth/signup", "", nil,
			model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: shared.rl.SetupCode()}, &sess); code != 200 {
			t.Fatalf("signup = %d %s", code, body)
		}
		var me model.Me
		do(t, "GET", srv.URL+"/api/v1/me", sess.Token, nil, &me)
		shared.token, shared.team = sess.Token, *me.Team
	})
	r := shared.realRelay
	r.t = t
	return &r
}

// at serves the relay at a new loopback URL. wrap can watch or change the requests.
func (r *realRelay) at(wrap func(http.Handler) http.Handler) *httptest.Server {
	h := r.rl.Handler()
	if wrap != nil {
		h = wrap(h)
	}
	srv := httptest.NewServer(h)
	r.t.Cleanup(srv.Close)
	return srv
}

func (r *realRelay) newTeam(name string) model.Team {
	r.t.Helper()
	var tm model.Team
	if code, body := doHdr(r.t, "POST", r.url+"/api/v1/teams", r.token, nil, model.CreateTeamRequest{Name: name}, &tm); code != 201 {
		r.t.Fatalf("create team = %d %s", code, body)
	}
	return tm
}

func (r *realRelay) pair(team string) string {
	r.t.Helper()
	var p model.Pairing
	if code, body := doHdr(r.t, "POST", r.url+"/api/v1/teams/"+team+"/pairings", r.token, nil, nil, &p); code >= 300 {
		r.t.Fatalf("pairing = %d %s", code, body)
	}
	return p.Code
}

func (r *realRelay) link(home, team string) model.NodeLink {
	r.t.Helper()
	l, err := AddLink(context.Background(), home, false, model.LinkRequest{RelayURL: r.url, Code: r.pair(team)})
	if err != nil {
		r.t.Fatal(err)
	}
	return l
}

func storedLinks(t *testing.T, home string) []StoredLink {
	t.Helper()
	fc, err := ReadFileConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	return fc.Links
}

func wantStatus(t *testing.T, err error, status int, text string) {
	t.Helper()
	var se interface{ HTTPStatus() int }
	if !errors.As(err, &se) || se.HTTPStatus() != status || !strings.Contains(err.Error(), text) {
		t.Fatalf("error = %v, want status %d with %q", err, status, text)
	}
}

// With a running server: the tunnel reconnects at the new URL without a
// restart, and the link keeps its id, node id, token and dens.
func TestSetLinkURLRunning(t *testing.T) {
	nodes := fakeNodes(t)
	r := newRealRelay(t)
	cfg := testConfig(t)
	old := r.link(cfg.Home, r.team.ID)
	before := storedLinks(t, cfg.Home)[0]
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()
	waitFor(t, "tunnel at the old URL", func() bool { return s.Links()[0].Connected })

	createDen := func(base string) (den model.Den) {
		t.Helper()
		if code, body := doHdr(t, "POST", base+"/api/v1/nodes/"+old.NodeID+"/api/v1/dens", r.token,
			map[string]string{"X-Knoll-Team": r.team.ID}, model.CreateDenRequest{Kind: "shell"}, &den); code != 201 {
			t.Fatalf("create den = %d %s", code, body)
		}
		return den
	}
	den := createDen(r.url)

	var tunnels atomic.Int32
	moved := r.at(func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
			if rq.URL.Path == "/api/v1/tunnel" {
				tunnels.Add(1)
			}
			h.ServeHTTP(w, rq)
		})
	})
	var got model.NodeLink
	if code, body := doHdr(t, "PATCH", u+"/api/v1/links/"+old.ID, tok, nil, model.LinkPatch{RelayURL: moved.URL + "/"}, &got); code != 200 {
		t.Fatalf("set url = %d %s", code, body)
	}
	if got.ID != old.ID || got.RelayURL != moved.URL || !got.Connected {
		t.Fatalf("moved link = %+v", got)
	}
	if tunnels.Load() != 1 {
		t.Fatalf("tunnels at the new URL = %d", tunnels.Load())
	}
	want := before
	want.RelayURL = moved.URL
	if after := storedLinks(t, cfg.Home); len(after) != 1 || !reflect.DeepEqual(after[0], want) {
		t.Fatalf("stored link = %+v\nwant %+v", after, want)
	}
	n := nodes.last()
	n.mu.Lock()
	link, still := n.dens[den.ID]
	n.mu.Unlock()
	if !still || link != old.ID {
		t.Fatalf("den after the move: %v, link %q", still, link)
	}
	if nodes.count() != 1 {
		t.Fatal("the runner restarted")
	}
	if den2 := createDen(moved.URL); den2.ID == den.ID {
		t.Fatal("no new den through the new URL")
	}

	// The same URL again: no change, also when the relay does not answer.
	moved.Close()
	if code, body := doHdr(t, "PATCH", u+"/api/v1/links/"+old.ID, tok, nil, model.LinkPatch{RelayURL: moved.URL + "/"}, &got); code != 200 || got.RelayURL != moved.URL {
		t.Fatalf("same url = %d %s", code, body)
	}
	if code, _ := doHdr(t, "PATCH", u+"/api/v1/links/nope", tok, nil, model.LinkPatch{RelayURL: r.url}, nil); code != 404 {
		t.Fatalf("unknown link = %d", code)
	}
	if code, _ := doHdr(t, "PATCH", u+"/api/v1/links/"+old.ID, "", nil, model.LinkPatch{RelayURL: r.url}, nil); code != 401 {
		t.Fatalf("without the local token = %d", code)
	}
}

// Without a server: the next start connects at the new URL.
func TestSetLinkURLNotRunning(t *testing.T) {
	fakeNodes(t)
	r := newRealRelay(t)
	cfg := testConfig(t)
	l := r.link(cfg.Home, r.team.ID)
	moved := r.at(nil)
	got, err := SetLinkURL(context.Background(), cfg.Home, false, l.ID, moved.URL)
	if err != nil || got.ID != l.ID || got.RelayURL != moved.URL {
		t.Fatalf("set url = %+v, %v", got, err)
	}
	s := start(t, cfg)
	waitFor(t, "tunnel at the new URL", func() bool { ls := s.Links(); return ls[0].Connected && ls[0].RelayURL == moved.URL })
}

// Every refusal leaves config.json as it was, and the token stays here.
func TestSetLinkURLRefusals(t *testing.T) {
	fakeNodes(t)
	ctx := context.Background()
	r := newRealRelay(t)
	home := tempHome(t)
	l := r.link(home, r.team.ID)
	before := storedLinks(t, home)
	token := before[0].NodeToken

	refuse := func(url string, status int, text string) {
		t.Helper()
		_, err := SetLinkURL(ctx, home, false, l.ID, url)
		wantStatus(t, err, status, text)
		if strings.Contains(err.Error(), token) {
			t.Fatalf("the error shows the token: %v", err)
		}
		if after := storedLinks(t, home); !reflect.DeepEqual(after, before) {
			t.Fatalf("%s changed the links: %+v", url, after)
		}
	}

	var mu sync.Mutex
	var leaked []string
	watch := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
			b, _ := io.ReadAll(rq.Body)
			rq.Body = io.NopCloser(strings.NewReader(string(b)))
			var hdr strings.Builder
			_ = rq.Header.Write(&hdr)
			if strings.Contains(hdr.String()+string(b)+rq.URL.String(), token) {
				mu.Lock()
				leaked = append(leaked, rq.URL.Path)
				mu.Unlock()
			}
			h.ServeHTTP(w, rq)
		})
	}
	otherRelay, err := relay.New(relay.Config{Home: tempHome(t), Version: "test", SecretsStore: "file:plain"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { otherRelay.Close() })
	other := &realRelay{t: t, rl: otherRelay}
	refuse(other.at(watch).URL, 409, "does not know this link")

	oldRelay := httptest.NewServer(watch(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(model.RelayInfo{Name: "old", Version: "0.3.1", APIFeatures: []string{"clone"}})
	})))
	t.Cleanup(oldRelay.Close)
	refuse(oldRelay.URL, 409, "Upgrade the relay")

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	refuse(gone.URL, 502, "cannot reach the relay")
	refuse("http://relay.example.com", 400, "--insecure-relay")
	refuse("ftp://relay.example.com", 400, "https or http")
	refuse("", 400, "empty")
	_, err = SetLinkURL(ctx, home, false, "nope", gone.URL)
	wantStatus(t, err, 404, `no link "nope"`)

	// The same relay, but the link names another team than its token.
	moved := r.at(watch)
	team2 := r.newTeam("Second")
	edit := func(fn func(*StoredLink)) {
		t.Helper()
		if err := UpdateFileConfig(home, func(fc *FileConfig) error { fn(&fc.Links[0]); return nil }); err != nil {
			t.Fatal(err)
		}
		before = storedLinks(t, home)
	}
	edit(func(l *StoredLink) { l.TeamID = team2.ID })
	refuse(moved.URL, 409, "does not know this link")
	edit(func(l *StoredLink) { l.TeamID = "" })
	refuse(moved.URL, 409, "is not known yet")
	edit(func(l *StoredLink) { l.TeamID = r.team.ID })

	// Another link has the new URL and the team.
	dup := before[0]
	dup.ID, dup.RelayURL = "dup", moved.URL+"/"
	if err := UpdateFileConfig(home, func(fc *FileConfig) error { fc.Links = append(fc.Links, dup); return nil }); err != nil {
		t.Fatal(err)
	}
	before = storedLinks(t, home)
	refuse(moved.URL, 409, "link dup already links")

	mu.Lock()
	defer mu.Unlock()
	if len(leaked) > 0 {
		t.Fatalf("the node token went to an unproven URL: %v", leaked)
	}
}

// A link that changes while the check runs is not saved over.
func TestSetLinkURLChangedDuringCheck(t *testing.T) {
	fakeNodes(t)
	r := newRealRelay(t)
	for name, c := range map[string]struct {
		change func(*FileConfig)
		status int
	}{
		"new token": {func(fc *FileConfig) { fc.Links[0].NodeToken = "wn_new" }, 409},
		"removed":   {func(fc *FileConfig) { fc.Links = nil }, 404},
	} {
		home := tempHome(t)
		l := r.link(home, r.team.ID)
		moved := r.at(func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
				if rq.URL.Path == "/api/v1/relay/identity" {
					_ = UpdateFileConfig(home, func(fc *FileConfig) error { c.change(fc); return nil })
				}
				h.ServeHTTP(w, rq)
			})
		})
		_, err := SetLinkURL(context.Background(), home, false, l.ID, moved.URL)
		wantStatus(t, err, c.status, "during the check")
		for _, l := range storedLinks(t, home) {
			if l.RelayURL != r.url {
				t.Fatalf("%s: the link moved: %+v", name, l)
			}
		}
	}
}

// linkOwner compares the profile URL with the link URL, so a move keeps the owner that it found before.
func TestSetLinkURLKeepsLegacyOwner(t *testing.T) {
	fakeNodes(t)
	r := newRealRelay(t)
	home := tempHome(t)
	l := r.link(home, r.team.ID)
	ps, _ := profiles.Open(home)
	if err := ps.Put(profiles.Entry{Profile: model.Profile{Name: "p1", RelayURL: r.url, User: model.User{ID: "u-legacy"}}, Session: r.token}); err != nil {
		t.Fatal(err)
	}
	if err := UpdateFileConfig(home, func(fc *FileConfig) error {
		fc.Links[0].Profile, fc.Links[0].OwnerID = "p1", ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := SetLinkURL(context.Background(), home, false, l.ID, r.at(nil).URL); err != nil {
		t.Fatal(err)
	}
	if got := storedLinks(t, home)[0]; got.OwnerID != "u-legacy" || linkOwner(home, got) != "u-legacy" {
		t.Fatalf("owner after the move = %q", got.OwnerID)
	}
}

// A relay user cannot move a link: the Node API has no such endpoint.
func TestSetLinkURLNotInNodeAPI(t *testing.T) {
	fakeNodes(t)
	fr := newLinkRelay(t, "s1", "t1", "CODE")
	fr.codeOwner = "u-owner"
	cfg := testConfig(t)
	l, err := AddLink(context.Background(), cfg.Home, false, model.LinkRequest{RelayURL: fr.srv.URL, Code: "CODE"})
	if err != nil {
		t.Fatal(err)
	}
	s := start(t, cfg)
	hdr := map[string]string{"X-Knoll-User": "u-owner", "X-Knoll-Role": "owner"}
	if code := callAs(t, fr.next(), "PATCH", "/api/v1/links/"+l.ID, hdr, model.LinkPatch{RelayURL: "http://127.0.0.1:1"}, nil); code != 404 {
		t.Fatalf("PATCH through the tunnel = %d", code)
	}
	if code := do(t, "PATCH", s.LocalURL()+"/api/v1/nodes/"+s.nodeID+"/api/v1/links/"+l.ID, s.LocalToken(), model.LinkPatch{RelayURL: "http://127.0.0.1:1"}, nil); code != 404 {
		t.Fatalf("PATCH on the local Node API = %d", code)
	}
	if got := storedLinks(t, cfg.Home)[0].RelayURL; got != fr.srv.URL {
		t.Fatalf("relay URL = %s", got)
	}
}

// A GET of the links reads config.json again. When it read the old file before a change, it must
// not put the old URL back after the change: the tunnel would stay at the old URL.
func TestLinkReloadKeepsNewest(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	cfg.NoRunner = true
	setURL := func(u string) {
		t.Helper()
		if err := UpdateFileConfig(cfg.Home, func(fc *FileConfig) error {
			fc.Links = []StoredLink{{ID: "a", TeamID: "t", NodeToken: "x", RelayURL: u}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	setURL("http://127.0.0.1:1")
	old, release := make(chan struct{}), make(chan struct{})
	var hold atomic.Bool
	loadFileConfig = func(home string) (FileConfig, error) {
		fc, err := ReadFileConfig(home)
		if hold.CompareAndSwap(true, false) {
			close(old)
			<-release
		}
		return fc, err
	}
	t.Cleanup(func() { loadFileConfig = ReadFileConfig })
	s := start(t, cfg)
	hold.Store(true)
	var wg sync.WaitGroup
	wg.Go(func() { _ = s.reloadLinks() })
	<-old
	setURL("http://127.0.0.1:2")
	changed := make(chan struct{})
	wg.Go(func() { _ = s.reloadLinks(); close(changed) })
	select {
	case <-changed:
	case <-time.After(300 * time.Millisecond): // it waits for the older read
	}
	close(release)
	wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := s.links[0].RelayURL; got != "http://127.0.0.1:2" {
		t.Fatalf("the server uses %s, config.json has the new URL", got)
	}
}

// A changed URL alone reconnects the tunnel.
func TestTunnelFollowsURL(t *testing.T) {
	r := newRealRelay(t)
	home := tempHome(t)
	r.link(home, r.team.ID)
	l := storedLinks(t, home)[0]
	m := tunnel.NewManager(tunnel.ManagerConfig{Handler: http.NotFoundHandler()})
	defer m.Close()
	seen := make(chan struct{}, 8)
	moved := r.at(func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) { seen <- struct{}{}; h.ServeHTTP(w, rq) })
	})
	m.Set([]tunnel.Link{{ID: l.ID, RelayURL: r.url, NodeToken: l.NodeToken}})
	waitFor(t, "tunnel at the old URL", func() bool { st, _ := m.Status(l.ID); return st.Connected })
	m.Set([]tunnel.Link{{ID: l.ID, RelayURL: moved.URL, NodeToken: l.NodeToken}})
	waitFor(t, "tunnel at the new URL", func() bool { st, _ := m.Status(l.ID); return st.Connected && len(seen) == 1 })
}
