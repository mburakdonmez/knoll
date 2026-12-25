package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/hub"
	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	relayhost "github.com/mburakdonmez/knoll/internal/relay"
)

// The tests of this file check that every option of the Ports tab has an MCP field (docs/ports.md, "UI, CLI and MCP").

// relayTeam is a fake relay with team acme, node n9 and den dev, and the MCP tools as ann in acme.
func relayTeam(t *testing.T) (*apiclienttest.Hub, *sdk.ClientSession, context.Context) {
	t.Helper()
	relay := apiclienttest.New(t, "")
	relay.AddUser("ann@example.com", "password1")
	team := relay.AddTeam("acme", "ann@example.com")
	relay.SetRelayFeatures(model.RelayFeatures())
	relay.AddNode(model.NodeSummary{ID: "n9", Name: "server", Online: true, TeamID: team, TeamName: "acme"})
	relay.AddDen("n9", model.Den{ID: "cccccccccccc", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	// The relay lists only the den id of an entrance, as the real relay does: a confirm looks up the name.
	relay.AddTeamEntrance("acme", model.Entrance{ID: "re_r", Kind: model.EntranceRoute, Name: "app", Node: "n9", Den: "cccccccccccc",
		RemotePort: 3000, Protocol: "tcp", State: model.ForwardListening, Access: &model.EntranceAccess{Who: model.AccessTeam, AllowIPs: []string{"10.0.0.0/8"}},
		Route: &model.RouteOptions{StripPrefix: new(true), AddPrefix: "/x", OriginScheme: "http", WebSocket: new(true), IdleTimeoutSec: 3600}})
	relay.AddTeamEntrance("acme", model.Entrance{ID: "re_p", Kind: model.EntranceRelayPort, Name: "port-20000", Node: "n9", Den: "cccccccccccc",
		RemotePort: 25565, Port: 20000, Protocol: "tcp", State: model.ForwardListening, Access: &model.EntranceAccess{Who: model.AccessPublic}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return relay, session(t, ctx, apiclient.New(relay.URL(), relay.Session("ann@example.com")).WithTeam("acme")), ctx
}

func session(t *testing.T, ctx context.Context, c *apiclient.Client) *sdk.ClientSession {
	t.Helper()
	st, ct := sdk.NewInMemoryTransports()
	ss, err := knollmcp.New(knollmcp.Static(c)).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestUpdateEntranceRelay(t *testing.T) {
	relay, cs, ctx := relayTeam(t)

	// Without a local hub the forward tools act on the entrances of the relay.
	res := call(t, ctx, cs, "list_forwards", map[string]any{"kind": "route"})
	var list model.EntranceList
	if res.IsError || json.Unmarshal([]byte(text(res)), &list) != nil || len(list.Entrances) != 1 || list.Entrances[0].Ref != "r:re_r" ||
		list.Entrances[0].DenName != "dev" {
		t.Fatalf("list_forwards on a relay: %s", text(res))
	}

	res = call(t, ctx, cs, "update_entrance", map[string]any{"id": "r:re_r", "who": "link", "new_link": true, "allow_ips": []string{},
		"expires_at": "2026-12-31T18:00:00Z", "route": map[string]any{"add_prefix": "", "websocket": false, "request_headers": []any{
			map[string]any{"op": "set", "name": "X-Env", "value": "dev"}}}})
	var e model.Entrance
	if res.IsError || json.Unmarshal([]byte(text(res)), &e) != nil || e.Access.Link == "" {
		t.Fatalf("update_entrance must show the new link: %s", text(res))
	}
	ps := relay.TeamEntrancePatches()
	a, o := ps[0].Access, ps[0].Route
	if a.Who != model.AccessLink || !a.NewLink || len(a.AllowIPs) != 0 || a.ExpiresAt == nil || o.AddPrefix != "" || *o.WebSocket ||
		!*o.StripPrefix || o.IdleTimeoutSec != 3600 || o.RequestHeaders[0].Name != "X-Env" {
		t.Fatalf("patch %+v %+v %+v", ps[0], a, o)
	}

	res = call(t, ctx, cs, "update_entrance", map[string]any{"id": "re_r", "who": "public"})
	if !res.IsError || !strings.Contains(text(res), `confirm = "dev"`) {
		t.Fatalf("public without confirm: %s", text(res))
	}
	res = call(t, ctx, cs, "update_entrance", map[string]any{"id": "re_r", "who": "public", "confirm": "dev", "expires_at": ""})
	if ps := relay.TeamEntrancePatches(); res.IsError || len(ps) != 2 || ps[1].Confirm != "dev" || ps[1].Access.ExpiresAt != nil || ps[1].Route != nil {
		t.Fatalf("public: %s %+v", text(res), ps)
	}
	res = call(t, ctx, cs, "update_entrance", map[string]any{"id": "re_p", "idle_timeout_sec": 120})
	if ps := relay.TeamEntrancePatches(); res.IsError || *ps[2].IdleTimeoutSec != 120 || ps[2].Access != nil {
		t.Fatalf("idle timeout: %s", text(res))
	}
	for _, bad := range []map[string]any{
		{"id": "re_p", "route": map[string]any{"websocket": false}}, // not a route
		{"id": "re_r"},                   // nothing to change
		{"id": "re_r", "new_link": true}, // who public now
	} {
		if res := call(t, ctx, cs, "update_entrance", bad); !res.IsError {
			t.Errorf("%v: no error: %s", bad, text(res))
		}
	}

	if res := call(t, ctx, cs, "stop_forward", map[string]any{"id": "re_r"}); res.IsError || !strings.Contains(text(res), `"state": "stopped"`) {
		t.Fatalf("stop_forward: %s", text(res))
	}
	if res := call(t, ctx, cs, "start_forward", map[string]any{"id": "re_r"}); res.IsError || !strings.Contains(text(res), `"state": "listening"`) {
		t.Fatalf("start_forward: %s", text(res))
	}
	if res := call(t, ctx, cs, "remove_forward", map[string]any{"id": "re_r"}); res.IsError {
		t.Fatalf("remove_forward: %s", text(res))
	}
}

func TestCreateEntranceRelayPortFields(t *testing.T) {
	relay, cs, ctx := relayTeam(t)
	res := call(t, ctx, cs, "create_entrance", map[string]any{"kind": "relay_port", "den": "dev", "port": 25565, "relay_port": 20000,
		"confirm": "dev", "persistent": true})
	if !res.IsError || !strings.Contains(text(res), "Call create_entrance again with relay_port 20001") {
		t.Fatalf("a taken relay port must name a free one: %s", text(res))
	}
	res = call(t, ctx, cs, "create_entrance", map[string]any{"kind": "relay_port", "den": "dev", "port": 53, "protocol": "udp", "relay_port": 20001,
		"name": "dns", "idle_timeout_sec": 30, "confirm": "dev", "persistent": true})
	reqs := relay.TeamEntranceRequests()
	if r := reqs[len(reqs)-1]; res.IsError || r.Name != "dns" || r.IdleTimeoutSec != 30 || r.Port != 20001 || r.Access.Who != model.AccessPublic {
		t.Fatalf("relay port request %+v: %s", r, text(res))
	}
}

// idle_expiry_sec of create_entrance and update_entrance: the idle expiry of a quick route, for any relay entrance.
func TestEntranceIdleExpiry(t *testing.T) {
	relay, cs, ctx := relayTeam(t)
	res := call(t, ctx, cs, "create_entrance", map[string]any{"kind": "route", "den": "dev", "port": 8080, "name": "web", "who": "link",
		"idle_expiry_sec": 3600, "persistent": true, "route": map[string]any{"strip_prefix": false, "path_fallback": false}})
	reqs := relay.TeamEntranceRequests()
	if res.IsError || len(reqs) != 1 || reqs[0].Access.IdleExpirySec != 3600 || *reqs[0].Route.StripPrefix || *reqs[0].Route.PathFallback {
		t.Fatalf("create_entrance idle_expiry_sec: %s %+v", text(res), reqs)
	}
	res = call(t, ctx, cs, "update_entrance", map[string]any{"id": "re_r", "idle_expiry_sec": 7200, "expires_at": "2026-12-31T18:00:00Z"})
	if ps := relay.TeamEntrancePatches(); res.IsError || len(ps) != 1 || ps[0].Access.IdleExpirySec != 7200 || ps[0].Access.ExpiresAt == nil ||
		ps[0].Access.AllowIPs[0] != "10.0.0.0/8" || ps[0].Route != nil {
		t.Fatalf("update_entrance idle_expiry_sec: %s %+v", text(res), ps)
	}
	// 0 turns it off, and drops the end that it set.
	res = call(t, ctx, cs, "update_entrance", map[string]any{"id": "re_r", "idle_expiry_sec": 0})
	if ps := relay.TeamEntrancePatches(); res.IsError || len(ps) != 2 || ps[1].Access.IdleExpirySec != 0 || ps[1].Access.ExpiresAt != nil {
		t.Fatalf("update_entrance idle_expiry_sec 0: %s %+v", text(res), ps)
	}
}

// open_port_url on a relay with a routes host makes the quick route of the UI Relay button; keep_path keeps the path.
func TestOpenPortURLQuickRoute(t *testing.T) {
	relay, cs, ctx := relayTeam(t)
	relay.SetRelayEntrances(&model.RelayEntrances{Routes: true, Modes: model.DefaultEntranceModes})
	type proxyLink struct {
		URL   string          `json:"url"`
		Route *model.Entrance `json:"route"`
		Note  string          `json:"note"`
	}
	var link proxyLink
	res := call(t, ctx, cs, "open_port_url", map[string]any{"den": "dev", "port": 8000, "keep_path": true})
	if res.IsError || json.Unmarshal([]byte(text(res)), &link) != nil || link.URL != relay.URL()+"/f/acme/app-8000/?knoll_link=secret-1" ||
		link.Route == nil || link.Route.Ref == "" || link.Note != "" {
		t.Fatalf("open_port_url quick route: %s", text(res))
	}
	reqs := relay.TeamEntranceRequests()
	if r := reqs[len(reqs)-1]; !r.Quick || r.Kind != model.EntranceRoute || r.CreatedBy != model.ForwardByMCP || *r.Route.StripPrefix {
		t.Fatalf("quick request %+v %+v", r, r.Route)
	}
	relay.RefuseQuickRoutes()
	link = proxyLink{}
	res = call(t, ctx, cs, "open_port_url", map[string]any{"den": "dev", "port": 8000})
	if res.IsError || json.Unmarshal([]byte(text(res)), &link) != nil || link.URL != relay.URL()+"/p/t-cccccccccccc-8000/" || link.Route != nil ||
		!strings.Contains(link.Note, "expose.link") {
		t.Fatalf("open_port_url fallback: %s", text(res))
	}
}

func TestDenEntranceListenFilterAndEdit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	node.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "db", Kind: model.KindShell, State: model.StateRunning})
	node.AddDen("n1", model.Den{ID: "bbbbbbbbbbbb", Name: "app", Kind: model.KindShell, State: model.StateRunning})
	h, err := hub.New(hub.Config{Backend: hubBackend{node}, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); h.Close() })
	cs := session(t, ctx, apiclient.New(srv.URL, "x"))

	res := call(t, ctx, cs, "create_entrance", map[string]any{"kind": "den", "den": "db", "port": 53, "protocol": "udp", "listen_den": "app", "persistent": true})
	var e model.Entrance
	if res.IsError || json.Unmarshal([]byte(text(res)), &e) != nil {
		t.Fatalf("create_entrance: %s", text(res))
	}
	var list model.EntranceList
	res = call(t, ctx, cs, "list_forwards", map[string]any{"listen_den": "app"})
	if res.IsError || json.Unmarshal([]byte(text(res)), &list) != nil || len(list.Entrances) != 1 || list.Entrances[0].Ref != e.Ref {
		t.Fatalf("list_forwards listen_den app: %s", text(res))
	}
	res = call(t, ctx, cs, "list_forwards", map[string]any{"listen_den": "db"})
	if res.IsError || json.Unmarshal([]byte(text(res)), &list) != nil || len(list.Entrances) != 0 {
		t.Fatalf("list_forwards listen_den db: %s", text(res))
	}
	if res := call(t, ctx, cs, "update_entrance", map[string]any{"id": e.Ref, "who": "team"}); !res.IsError {
		t.Fatalf("access of a den entrance: %s", text(res))
	}
	call(t, ctx, cs, "stop_forward", map[string]any{"id": e.Ref})
	res = call(t, ctx, cs, "update_entrance", map[string]any{"id": e.Ref, "port": 5454, "idle_timeout_sec": 120})
	if res.IsError {
		t.Fatalf("update_entrance: %s", text(res))
	}
	res = call(t, ctx, cs, "start_forward", map[string]any{"id": e.Ref})
	if res.IsError || json.Unmarshal([]byte(text(res)), &e) != nil || e.State != model.ForwardListening || e.Port != 5454 || e.IdleTimeoutSec != 120 {
		t.Fatalf("start_forward: %s", text(res))
	}
}

// via relay through a local hub asks the relay of the node's profile, as the Relay button of the Proxy URL column does.
func TestOpenPortURLViaRelayThroughLocalHub(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	relay := apiclienttest.New(t, "")
	relay.AddUser("ann@example.com", "pw")
	team := relay.AddTeam("acme", "ann@example.com")
	relay.AddNode(model.NodeSummary{ID: "n9", Name: "server", Online: true, TeamID: team, TeamName: "acme"})
	relay.AddDen("n9", model.Den{ID: "cccccccccccc", Name: "web", Kind: model.KindShell, State: model.StateRunning})
	home := t.TempDir()
	ps, err := profiles.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Put(profiles.Entry{Profile: model.Profile{Name: "p", RelayURL: relay.URL()}, Session: relay.Session("ann@example.com")}); err != nil {
		t.Fatal(err)
	}
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	h, err := hub.New(hub.Config{Backend: hubBackend{node}, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); h.Close() })
	cs := session(t, ctx, apiclient.New(srv.URL, "x"))

	res := call(t, ctx, cs, "open_port_url", map[string]any{"den": "web", "port": 8000, "via": "relay"})
	var u model.PortURL
	if res.IsError || json.Unmarshal([]byte(text(res)), &u) != nil || u.URL != relay.URL()+"/p/t-cccccccccccc-8000/" || u.BrowserURL != u.URL {
		t.Fatalf("open_port_url via relay: %s", text(res))
	}
	if got := relay.Ports("cccccccccccc"); len(got) != 1 || !got[0].Enabled || !got[0].HTTP {
		t.Fatalf("the port must be enabled as HTTP first: %+v", got)
	}
	res = call(t, ctx, cs, "open_port_url", map[string]any{"den": "web", "port": 8000, "via": "local"})
	if res.IsError || json.Unmarshal([]byte(text(res)), &u) != nil || !strings.HasPrefix(u.URL, srv.URL+"/p/") {
		t.Fatalf("open_port_url via local: %s", text(res))
	}
}

func TestEntranceSettingsTools(t *testing.T) {
	// The signup of a real relay hashes the password at full cost, which is slow with -race. So only the limit of the
	// test run applies.
	ctx := t.Context()
	rl, err := relayhost.New(relayhost.Config{Home: t.TempDir(), OwnerEmail: "op@example.com", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rl.Handler())
	t.Cleanup(func() { srv.Close(); rl.Close() })
	body, _ := json.Marshal(model.Credentials{Email: "op@example.com", Password: "password123", SetupCode: rl.SetupCode()})
	resp, err := http.Post(srv.URL+"/api/v1/auth/signup", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var s model.Session
	_ = json.NewDecoder(resp.Body).Decode(&s)
	resp.Body.Close()
	cs := session(t, ctx, apiclient.New(srv.URL, s.Token))

	res := call(t, ctx, cs, "update_entrance_settings", map[string]any{"modes": []string{"team", "link", "port"}, "routes_url": "https://apps.example.org",
		"limits": map[string]any{"connections": 50}})
	var got model.EntranceSettings
	if res.IsError || json.Unmarshal([]byte(text(res)), &got) != nil || len(got.Modes) != 3 || got.RoutesURL != "https://apps.example.org" ||
		got.Limits.Connections != 50 {
		t.Fatalf("update_entrance_settings: %s", text(res))
	}
	res = call(t, ctx, cs, "update_entrance_settings", map[string]any{"limits": map[string]any{"requests_per_min": 600}})
	if res.IsError || json.Unmarshal([]byte(text(res)), &got) != nil || got.Limits.Connections != 50 || got.Limits.RequestsPerMin != 600 {
		t.Fatalf("limits must keep the fields not given: %s", text(res))
	}
	if res := call(t, ctx, cs, "update_entrance_settings", map[string]any{"modes": []string{"all"}}); !res.IsError {
		t.Fatalf("a bad mode must fail: %s", text(res))
	}

	res = call(t, ctx, cs, "get_entrance_settings", map[string]any{})
	var view struct {
		Limits model.EntranceLimits `json:"limits"`
		Teams  []struct {
			Slug   string                `json:"slug"`
			Limits *model.EntranceLimits `json:"entrance_limits"`
		} `json:"teams"`
	}
	if res.IsError || json.Unmarshal([]byte(text(res)), &view) != nil || view.Limits.RequestsPerMin != 600 || len(view.Teams) != 1 || view.Teams[0].Limits != nil {
		t.Fatalf("get_entrance_settings: %s", text(res))
	}
	slug := view.Teams[0].Slug
	res = call(t, ctx, cs, "set_team_entrance_limits", map[string]any{"team": slug, "limits": map[string]any{"bandwidth_bps": 1000000}})
	if res.IsError || !strings.Contains(text(res), `"bandwidth_bps": 1000000`) {
		t.Fatalf("set_team_entrance_limits: %s", text(res))
	}
	res = call(t, ctx, cs, "set_team_entrance_limits", map[string]any{"team": slug, "default": true})
	if res.IsError || !strings.Contains(text(res), `"entrance_limits": null`) {
		t.Fatalf("set_team_entrance_limits default: %s", text(res))
	}
	if res := call(t, ctx, cs, "set_team_entrance_limits", map[string]any{"team": slug}); !res.IsError {
		t.Fatalf("no limits and no default must fail: %s", text(res))
	}
}
