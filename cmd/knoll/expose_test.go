package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	relayhost "github.com/mburakdonmez/knoll/internal/relay"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// exposeRelay is a real relay with the den web, and the ways to it: direct, and through a real local hub.
func exposeRelay(t *testing.T) (rl *relayhost.Relay, vias map[string]*apiclient.Client) {
	t.Helper()
	rl, err := relayhost.New(relayhost.Config{Home: tempDir(t), Version: "test", SecretsStore: "file:plain"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rl.Handler())
	t.Cleanup(func() { rl.Close(); srv.Close() })
	home := tempDir(t)
	must(t, runCLI(t, home, "password1\n", "login", "--relay", srv.URL, "--password", "--email", "ann@example.com", "--signup", "--setup-code", rl.SetupCode()))
	ps, err := profiles.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := ps.Current()
	if err != nil {
		t.Fatal(err)
	}
	direct := apiclient.New(srv.URL, entry.Session)
	me, err := direct.Me(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n9", Name: "server", Local: true, Online: true})
	node.AddDen("n9", model.Den{ID: "cccccccccccc", Name: "web", Kind: model.KindShell, State: model.StateRunning})
	var reg model.RegisterNodeResponse
	postJSON(t, srv.URL+"/api/v1/nodes/register", entry.Session, model.RegisterNodeRequest{NodeID: "n9", Name: "server", TeamID: me.Team.ID}, &reg)
	tc, err := tunnel.New(tunnel.Config{RelayURL: srv.URL, NodeToken: reg.NodeToken, Handler: node.NodeAPI("n9"), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); tc.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	direct = direct.WithTeam(me.Team.ID)
	isOnline := func(n model.NodeSummary) bool { return n.ID == "n9" && n.Online }
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) { // the tunnel starts in the background
		nodes, err := direct.Nodes(t.Context())
		if slices.ContainsFunc(nodes, isOnline) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node is not online at the relay: %+v, %v", nodes, err)
		}
	}

	h, err := hub.New(hub.Config{Backend: hubBackend{newHub(t)}, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	hsrv := httptest.NewServer(h)
	t.Cleanup(func() { hsrv.Close(); h.Close() })
	return rl, map[string]*apiclient.Client{"direct": direct, "through the hub": apiclient.New(hsrv.URL, "x")}
}

func postJSON(t *testing.T, url, token string, in, out any) {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 || json.NewDecoder(resp.Body).Decode(out) != nil {
		t.Fatalf("POST %s = %d", url, resp.StatusCode)
	}
}

func TestExposeEnds(t *testing.T) {
	rl, vias := exposeRelay(t)
	expose := func(c *apiclient.Client, name string) (ref string, cancel context.CancelFunc, done <-chan error) {
		t.Helper()
		out := &lineBuffer{}
		root := portsRootURL(t, c.BaseURL(), c.Token(), out, io.Discard, "expose", "web", "5432", "--connect", name)
		root.Commands()[0].AddCommand(denExposeCmd())
		cancel, done = background(t, root)
		waitUp(t, out, done)
		return out.waitMatch(t, `ref (r:[^)\s]+)\)`)[1], cancel, done
	}
	for via, c := range vias {
		t.Run("removed "+via, func(t *testing.T) {
			ref, _, done := expose(c, "db")
			if err := c.RemoveEntrance(t.Context(), ref); err != nil {
				t.Fatal(err)
			}
			wantError(t, done, "the entrance "+ref+" is gone: somebody removed it")
		})
		t.Run("Ctrl-C "+via, func(t *testing.T) {
			ref, cancel, done := expose(c, "db")
			cancel()
			if err := waitDone(t, done); err != nil {
				t.Fatalf("Ctrl-C = %v", err)
			}
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
				_, err := c.Entrance(t.Context(), ref)
				if apiclient.IsNotFound(err) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the entrance is still there: %v", err)
				}
			}
		})
		// Ctrl-C and the end of the entrance come together: Ctrl-C wins.
		t.Run("Ctrl-C and removed "+via, func(t *testing.T) {
			ref, cancel, done := expose(c, "db")
			cancel()
			if err := c.RemoveEntrance(t.Context(), ref); err != nil && !apiclient.IsNotFound(err) {
				t.Fatal(err)
			}
			if err := waitDone(t, done); err != nil {
				t.Fatalf("Ctrl-C = %v", err)
			}
		})
	}
	ends := map[string]<-chan error{}
	for via, c := range vias {
		_, _, ends[via] = expose(c, strings.ReplaceAll(via, " ", "-"))
	}
	rl.Close() // the relay stops: nobody removed the entrance
	for _, done := range ends {
		wantError(t, done, "the connection that keeps the entrance r:", "can still exist: look at `knoll den forwards`")
	}
}

func TestExposeRequest(t *testing.T) {
	b := &model.Den{ID: "b1", Name: "dev"}
	f := &exposeFlags{route: "app", who: "team", origin: "https", users: []string{"ann@example.com"},
		rewrites: []string{"^/a=>/b"}, reqHeaders: []string{"set:X-A=1", "remove:X-B"}, respHeaders: []string{"add:X-C=2"},
		connectTimeout: 5 * time.Second, idleTimeout: time.Minute, noWebSocket: true}
	req, err := f.request("p:t:n", b, 3000)
	if err != nil {
		t.Fatal(err)
	}
	o := req.Route
	if req.Kind != model.EntranceRoute || req.Mode != model.ForwardEphemeral || req.Access.Who != model.AccessUsers || o.OriginScheme != "https" ||
		!*o.NoTLSVerify || *o.WebSocket || o.ConnectTimeoutSec != 5 || o.IdleTimeoutSec != 60 || o.Rewrites[0].Replace != "/b" ||
		o.RequestHeaders[1] != (model.HeaderOp{Op: "remove", Name: "X-B"}) || o.ResponseHeaders[0].Value != "2" ||
		!*o.StripPrefix || !*o.PathFallback || req.Access.IdleExpirySec != 0 {
		t.Fatalf("request = %+v %+v", req, o)
	}
	for _, bad := range []*exposeFlags{
		{route: "app", who: "public"},
		{route: "app", who: "public", yesPublic: "other"},
		{route: "app", who: "team", rewrites: []string{"nope"}},
		{route: "app", who: "team", reqHeaders: []string{"set:X"}},
		{route: "app", who: "team", expires: "tomorrow"},
	} {
		if _, err := bad.request("n", b, 1); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	f = &exposeFlags{route: "app", who: "public", yesPublic: "dev", persist: true}
	if req, err := f.request("n", b, 1); err != nil || req.Confirm != "dev" || req.Mode != model.ForwardPersistent {
		t.Fatalf("public = %+v %v", req, err)
	}
	// Keep the path, Find absolute paths off, and an idle expiry (the UI Relay link uses a day).
	f = &exposeFlags{route: "app", who: "link", keepPath: true, noPathFallback: true, idleExpiry: 24 * time.Hour}
	if req, err := f.request("n", b, 1); err != nil || *req.Route.StripPrefix || *req.Route.PathFallback || req.Access.IdleExpirySec != 86400 {
		t.Fatalf("keep path = %+v %v", req, err)
	}
	f = &exposeFlags{connect: "db", who: "team", idleExpiry: 2 * time.Hour}
	if req, err := f.request("n", b, 5432); err != nil || req.Access.IdleExpirySec != 7200 {
		t.Fatalf("connect idle expiry = %+v %v", req, err)
	}
}

func TestExposeRelayPortAndConnect(t *testing.T) {
	b := &model.Den{ID: "b1", Name: "dev"}
	f := &exposeFlags{relayPort: "20005", who: "team", protocol: "udp", yesPublic: "dev", allowIPs: []string{"10.0.0.0/8"}}
	req, err := f.request("n", b, 53)
	if err != nil || req.Kind != model.EntranceRelayPort || req.Port != 20005 || req.Protocol != "udp" || req.Access.Who != model.AccessPublic ||
		req.Confirm != "dev" || req.Route != nil || req.Access.AllowIPs[0] != "10.0.0.0/8" {
		t.Fatalf("relay port = %+v %v", req, err)
	}
	f = &exposeFlags{relayPort: "any", who: "team", yesPublic: "dev"}
	if req, err := f.request("n", b, 80); err != nil || req.Port != 0 {
		t.Fatalf("any = %+v %v", req, err)
	}
	f = &exposeFlags{connect: "db", who: "team", users: []string{"ann@example.com"}, protocol: "tcp"}
	if req, err := f.request("n", b, 5432); err != nil || req.Kind != model.EntranceConnect || req.Name != "db" || req.Access.Who != model.AccessUsers {
		t.Fatalf("connect = %+v %v", req, err)
	}
	for _, bad := range []*exposeFlags{
		{relayPort: "any", who: "team"},                     // no --yes-public
		{relayPort: "any", who: "link", yesPublic: "dev"},   // a relay port is public
		{relayPort: "70000", who: "team", yesPublic: "dev"}, // bad port
		{connect: "db", who: "public"},                      // connect is for members
		{route: "app", connect: "db", who: "team"},          // two kinds
		{who: "team"}, // no kind
		{route: "app", who: "team", protocol: "udp"}, // a route is TCP
	} {
		if _, err := bad.request("n", b, 1); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
}
