package main

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// The tests of this file check that every option of the Ports tab has a CLI flag (docs/ports.md, "UI, CLI and MCP").

func TestForwardsEditPatch(t *testing.T) {
	exp := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	route := model.Entrance{Kind: model.EntranceRoute, Den: "b1", DenName: "dev",
		Access: &model.EntranceAccess{Who: model.AccessTeam, AllowIPs: []string{"10.0.0.0/8"}, ExpiresAt: &exp},
		Route:  &model.RouteOptions{StripPrefix: new(true), OriginScheme: "http", ConnectTimeoutSec: 30, IdleTimeoutSec: 3600, WebSocket: new(true), AddPrefix: "/x"}}
	set := func(names ...string) func(string) bool {
		return func(n string) bool {
			for _, x := range names {
				if x == n {
					return true
				}
			}
			return false
		}
	}

	f := &editFlags{who: "users", users: []string{"ann@example.com"}, groups: []string{"g1"}, allowIPs: []string{""}, expires: "",
		addPrefix: "", noWebSocket: true, idleTimeout: 2 * time.Minute, rewrites: []string{"^/a=>/b"}, reqHeaders: []string{"set:X-A=1"}, origin: "https"}
	p, err := f.patch(route, set("who", "user", "group", "allow-ip", "expires", "add-prefix", "no-websocket", "idle-timeout", "rewrite", "req-header", "origin"))
	if err != nil {
		t.Fatal(err)
	}
	a, o := p.Access, p.Route
	if a.Who != model.AccessUsers || a.Users[0] != "ann@example.com" || a.Groups[0] != "g1" || len(a.AllowIPs) != 0 || a.ExpiresAt != nil {
		t.Fatalf("access = %+v", a)
	}
	if o.AddPrefix != "" || *o.WebSocket || o.IdleTimeoutSec != 120 || o.OriginScheme != "https" || o.ConnectTimeoutSec != 30 || !*o.StripPrefix ||
		o.Rewrites[0] != (model.PathRewrite{Match: "^/a", Replace: "/b"}) || o.RequestHeaders[0].Name != "X-A" || p.IdleTimeoutSec != nil {
		t.Fatalf("route = %+v", o)
	}

	// A list flag replaces; the access keeps the fields that no flag names.
	p, err = (&editFlags{allowIPs: []string{"203.0.113.0/24"}}).patch(route, set("allow-ip"))
	if err != nil || p.Access.Who != model.AccessTeam || p.Access.AllowIPs[0] != "203.0.113.0/24" || p.Access.ExpiresAt == nil || p.Route != nil {
		t.Fatalf("allow-ip = %+v %v", p, err)
	}
	if _, err := (&editFlags{who: "public"}).patch(route, set("who")); err == nil || !strings.Contains(err.Error(), "--yes-public dev") {
		t.Fatalf("public without confirm: %v", err)
	}
	if p, err := (&editFlags{who: "public", yesPublic: "dev"}).patch(route, set("who", "yes-public")); err != nil || p.Confirm != "dev" {
		t.Fatalf("public = %+v %v", p, err)
	}
	if _, err := (&editFlags{newLink: true}).patch(route, set("new-link")); err == nil || !strings.Contains(err.Error(), "who link") {
		t.Fatalf("new link of a team route: %v", err)
	}
	if p, err := (&editFlags{who: "link", newLink: true}).patch(route, set("who", "new-link")); err != nil || !p.Access.NewLink {
		t.Fatalf("new link = %+v %v", p, err)
	}
	machine := model.Entrance{Kind: model.EntranceMachine, Protocol: "udp"}
	if p, err := (&editFlags{idleTimeout: time.Minute, localPort: 5353}).patch(machine, set("idle-timeout", "local-port")); err != nil ||
		*p.IdleTimeoutSec != 60 || *p.Port != 5353 || p.Route != nil {
		t.Fatalf("machine = %+v %v", p, err)
	}
	for _, bad := range []string{"who", "origin"} {
		if _, err := (&editFlags{}).patch(machine, set(bad)); err == nil {
			t.Errorf("--%s of a machine entrance: no error", bad)
		}
	}
	if _, err := (&editFlags{}).patch(machine, set()); err == nil || !strings.Contains(err.Error(), "nothing to change") {
		t.Fatalf("no flag: %v", err)
	}
}

func TestExposeRelayPortName(t *testing.T) {
	b := &model.Den{ID: "b1", Name: "dev"}
	req, err := (&exposeFlags{relayPort: "any", name: "mc", who: "team", yesPublic: "dev"}).request("n", b, 25565)
	if err != nil || req.Name != "mc" || req.Kind != model.EntranceRelayPort {
		t.Fatalf("relay port name = %+v %v", req, err)
	}
	if _, err := (&exposeFlags{route: "app", name: "mc", who: "team"}).request("n", b, 80); err == nil || !strings.Contains(err.Error(), "--name is for --relay-port") {
		t.Fatalf("--name with --route: %v", err)
	}
}

func TestEntranceColumnsAccessAndLimit(t *testing.T) {
	exp := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	e := model.Entrance{Kind: model.EntranceRoute, State: model.ForwardListening,
		Access: &model.EntranceAccess{Who: model.AccessLink, AllowIPs: []string{"10.0.0.0/8", "::1/128"}, ExpiresAt: &exp},
		Limit:  &model.EntranceLimitHit{Kind: "requests", Count: 3}}
	if got := entranceAccess(e); got != "link from 10.0.0.0/8,::1/128 until 2026-12-31T18:00:00Z" {
		t.Errorf("access = %q", got)
	}
	if got := entranceState(e); got != "listening (limited: requests)" {
		t.Errorf("state = %q", got)
	}
}

// relayForwards runs `knoll den <args>` against a fake relay with a route of team acme.
// stderr holds the error output of the last run.
func relayForwards(t *testing.T) (relay *apiclienttest.Hub, run func(args ...string) (string, error), stderr *bytes.Buffer) {
	t.Helper()
	relay = apiclienttest.New(t, "")
	relay.AddUser("ann@example.com", "password1")
	team := relay.AddTeam("acme", "ann@example.com")
	relay.SetRelayFeatures(model.RelayFeatures())
	relay.AddNode(model.NodeSummary{ID: "n1", Name: "server", Online: true, TeamID: team, TeamName: "acme"})
	relay.AddDen("n1", model.Den{ID: devID, Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	// The relay lists only the den id of an entrance, as the real relay does: a confirm looks up the name.
	relay.AddTeamEntrance("acme", model.Entrance{ID: "re_1", Kind: model.EntranceRoute, Name: "app", Node: "n1", Den: devID, RemotePort: 3000,
		Protocol: "tcp", URL: "https://apps.example/f/acme/app/", State: model.ForwardListening, Access: &model.EntranceAccess{Who: model.AccessTeam},
		Route: &model.RouteOptions{StripPrefix: new(true), OriginScheme: "http", WebSocket: new(true), IdleTimeoutSec: 3600}})
	tok := relay.Session("ann@example.com")
	stderr = &bytes.Buffer{}
	return relay, func(args ...string) (string, error) {
		var out bytes.Buffer
		stderr.Reset()
		root := portsRootURL(t, relay.URL(), tok, &out, stderr)
		addGlobalFlags(root)
		root.Commands()[0].AddCommand(denExposeCmd())
		root.SetArgs(append([]string{"--team", "acme", "den", "--url", relay.URL(), "--token", tok}, args...))
		err := root.Execute()
		return out.String(), err
	}, stderr
}

// The relay lists only the den id of an entrance: the DEN column shows the name from the dens of the node.
func TestForwardsDenNameOfRelayEntrance(t *testing.T) {
	relay, run, _ := relayForwards(t)
	relay.AddTeamEntrance("acme", model.Entrance{ID: "re_gone", Kind: model.EntranceRoute, Name: "gone", Node: "n1", Den: "b404", RemotePort: 3001,
		Protocol: "tcp", State: model.ForwardListening, Access: &model.EntranceAccess{Who: model.AccessTeam}})
	out, err := run("forwards")
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 2 {
			rows[f[0]] = f
		}
	}
	// A den that the node does not list keeps its id.
	if rows["re_1"][2] != "dev" || rows["re_gone"][2] != "b404" {
		t.Fatalf("DEN column:\n%s", out)
	}
	if out, err := run("forwards", "--json"); err != nil || !strings.Contains(out, `"den_name": "dev"`) {
		t.Fatalf("forwards --json = %s %v", out, err)
	}
}

func TestForwardsEditRelayEntrance(t *testing.T) {
	relay, run, _ := relayForwards(t)
	out, err := run("forwards", "edit", "r:re_1", "--who", "link", "--allow-ip", "203.0.113.0/24", "--expires", "2026-12-31T18:00:00Z",
		"--no-websocket", "--req-header", "set:X-Env=dev", "--idle-timeout", "2m")
	if err != nil || !strings.Contains(out, "https://apps.example/f/acme/app/ -> dev:3000: listening") {
		t.Fatalf("edit = %q %v", out, err)
	}
	ps := relay.TeamEntrancePatches()
	if len(ps) != 1 {
		t.Fatalf("patches %+v", ps)
	}
	a, o := ps[0].Access, ps[0].Route
	if a.Who != model.AccessLink || a.AllowIPs[0] != "203.0.113.0/24" || a.ExpiresAt == nil || a.NewLink || o == nil || *o.WebSocket ||
		o.IdleTimeoutSec != 120 || !*o.StripPrefix || o.RequestHeaders[0] != (model.HeaderOp{Op: "set", Name: "X-Env", Value: "dev"}) || ps[0].IdleTimeoutSec != nil {
		t.Fatalf("patch %+v %+v %+v", ps[0], a, o)
	}
	out, err = run("forwards", "edit", "re_1", "--new-link")
	if err != nil || !strings.Contains(out, "Secret link (shown one time): https://relay.example/l/new-secret") {
		t.Fatalf("new link = %q %v", out, err)
	}
	if ps := relay.TeamEntrancePatches(); len(ps) != 2 || !ps[1].Access.NewLink || ps[1].Access.AllowIPs[0] != "203.0.113.0/24" || ps[1].Route != nil {
		t.Fatalf("new link patch %+v", ps)
	}
	if _, err := run("forwards", "edit", "re_1", "--who", "public"); err == nil || !strings.Contains(err.Error(), "--yes-public dev") {
		t.Fatalf("public without confirm: %v", err)
	}
	if out, err := run("forwards", "edit", "re_1", "--who", "public", "--yes-public", "dev"); err != nil || relay.TeamEntrancePatches()[2].Confirm != "dev" {
		t.Fatalf("public = %q %v", out, err)
	}
	if out, err := run("forwards", "stop", "re_1"); err != nil || !strings.Contains(out, ": stopped") {
		t.Fatalf("stop = %q %v", out, err)
	}
	if out, err := run("forwards", "start", "re_1"); err != nil || !strings.Contains(out, ": listening") {
		t.Fatalf("start = %q %v", out, err)
	}
	if out, err := run("forwards"); err != nil || !strings.Contains(out, "PUBLIC from 203.0.113.0/24 until 2026-12-31T18:00:00Z") {
		t.Fatalf("list = %q %v", out, err)
	}
}

// --strip-prefix (0.2.21 to 0.2.24) is a hidden alias of --keep-path: --strip-prefix=false keeps the path, with a note on stderr.
func TestStripPrefixAlias(t *testing.T) {
	relay, run, stderr := relayForwards(t)
	const note = "Note: --strip-prefix is deprecated, use --keep-path"
	if _, err := run("expose", "dev", "3000", "--route", "old", "--persist", "--strip-prefix=false"); err != nil || !strings.Contains(stderr.String(), note) {
		t.Fatalf("expose --strip-prefix=false: %v %q", err, stderr)
	}
	if _, err := run("expose", "dev", "3001", "--route", "new", "--persist", "--keep-path"); err != nil || stderr.Len() != 0 {
		t.Fatalf("expose --keep-path: %v %q", err, stderr)
	}
	if _, err := run("expose", "dev", "3002", "--route", "plain", "--persist", "--strip-prefix"); err != nil || !strings.Contains(stderr.String(), note) {
		t.Fatalf("expose --strip-prefix: %v %q", err, stderr)
	}
	reqs := relay.TeamEntranceRequests()
	if len(reqs) != 3 || *reqs[0].Route.StripPrefix || *reqs[1].Route.StripPrefix || !*reqs[2].Route.StripPrefix {
		t.Fatalf("requests %+v", reqs)
	}
	if _, err := run("expose", "dev", "3003", "--route", "x", "--keep-path", "--strip-prefix=false"); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("both flags: %v", err)
	}

	if _, err := run("forwards", "edit", "r:re_1", "--strip-prefix=false"); err != nil || !strings.Contains(stderr.String(), note) {
		t.Fatalf("edit --strip-prefix=false: %v %q", err, stderr)
	}
	if _, err := run("forwards", "edit", "r:re_1", "--keep-path=false"); err != nil || stderr.Len() != 0 {
		t.Fatalf("edit --keep-path=false: %v %q", err, stderr)
	}
	ps := relay.TeamEntrancePatches()
	if len(ps) != 2 || *ps[0].Route.StripPrefix || !*ps[1].Route.StripPrefix {
		t.Fatalf("patches %+v", ps)
	}
	if !strings.Contains(helpOf(t, forwardsEditCmd()), "--keep-path") || strings.Contains(helpOf(t, forwardsEditCmd()), "--strip-prefix") ||
		strings.Contains(helpOf(t, denExposeCmd()), "--strip-prefix") {
		t.Fatal("--strip-prefix must be hidden from the help")
	}
}

func TestForwardsEditIdleExpiry(t *testing.T) {
	relay, run, _ := relayForwards(t)
	if _, err := run("forwards", "edit", "re_1", "--idle-expiry", "2h", "--expires", "2026-12-31T18:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := run("forwards", "edit", "re_1", "--idle-expiry", "0"); err != nil {
		t.Fatal(err)
	}
	ps := relay.TeamEntrancePatches()
	if len(ps) != 2 || ps[0].Access.IdleExpirySec != 7200 || ps[0].Access.ExpiresAt == nil || ps[0].Route != nil ||
		ps[1].Access.IdleExpirySec != 0 || ps[1].Access.ExpiresAt != nil {
		t.Fatalf("patches %+v", ps)
	}
}

// helpOf is the help text of cmd.
func helpOf(t *testing.T, cmd *cobra.Command) string {
	t.Helper()
	var b bytes.Buffer
	cmd.SetOut(&b)
	if err := cmd.Help(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestForwardsIntoAndDenEdit(t *testing.T) {
	srv, node := entranceHub(t)
	run := func(args ...string) (string, error) {
		var b bytes.Buffer
		err := portsRootURL(t, srv.URL, "x", &b, io.Discard, args...).Execute()
		return b.String(), err
	}
	out, err := run("forward", "dev", "53:5353/udp", "--into", "desk", "--persist")
	if err != nil {
		t.Fatalf("forward --into = %q %v", out, err)
	}
	es := node.Entrances("n1")
	if len(es) != 1 {
		t.Fatalf("entrances %+v", es)
	}
	ref := "n:n1:" + es[0].ID
	if out, err := run("forwards", "--into", "desk"); err != nil || !strings.Contains(out, es[0].ID) || !strings.Contains(out, "desk:5353") {
		t.Fatalf("forwards --into desk = %q %v", out, err)
	}
	if out, err := run("forwards", "--into", "dev"); err != nil || !strings.Contains(out, "No forwards") {
		t.Fatalf("forwards --into dev = %q %v", out, err)
	}
	if _, err := run("forwards", "edit", ref, "--who", "team"); err == nil || !strings.Contains(err.Error(), "are for route, relay_port and connect") {
		t.Fatalf("access of a den entrance: %v", err)
	}
	if _, err := run("forwards", "stop", ref); err != nil {
		t.Fatal(err)
	}
	if out, err := run("forwards", "edit", ref, "--idle-timeout", "2m", "--local-port", "5454"); err != nil {
		t.Fatalf("edit = %q %v", out, err)
	}
	if out, err := run("forwards", "start", ref); err != nil || !strings.Contains(out, "desk:5454") || !strings.Contains(out, "listening") {
		t.Fatalf("start = %q %v", out, err)
	}
	if es := node.Entrances("n1"); es[0].IdleTimeoutSec != 120 || es[0].Port != 5454 {
		t.Fatalf("entrance after edit %+v", es[0])
	}
}

// localHubWithRelay starts a local hub whose profile p signs ann in to relay (a fake with den desk on node n9 of team acme).
func localHubWithRelay(t *testing.T) (*httptest.Server, *apiclienttest.Hub) {
	t.Helper()
	relay, session := relayHub(t)
	home := tempDir(t)
	ps, err := profiles.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Put(profiles.Entry{Profile: model.Profile{Name: "p", RelayURL: relay.URL()}, Session: session}); err != nil {
		t.Fatal(err)
	}
	h, err := hub.New(hub.Config{Backend: hubBackend{newHub(t)}, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		h.Close()
	})
	return srv, relay
}

// --via relay on a local hub asks the relay of the node's profile, as the Relay button of the Proxy URL column does.
func TestPortsURLViaRelayThroughLocalHub(t *testing.T) {
	srv, relay := localHubWithRelay(t)
	var out bytes.Buffer
	if err := portsRootURL(t, srv.URL, "x", &out, io.Discard, "ports", "url", "cccccccccccc", "8000", "--via", "relay").Execute(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != relay.URL()+"/p/t-cccccccccccc-8000/\n" {
		t.Fatalf("relay link %q, want the link of the relay %s", got, relay.URL())
	}
	if ps := relay.Ports("cccccccccccc"); len(ps) != 1 || !ps[0].Enabled || !ps[0].HTTP {
		t.Fatalf("the port must be enabled as HTTP first: %+v", ps)
	}
	out.Reset()
	if err := portsRootURL(t, srv.URL, "x", &out, io.Discard, "ports", "url", "cccccccccccc", "8000", "--via", "local").Execute(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, srv.URL+"/p/") {
		t.Fatalf("local link %q, want a link of the local hub %s", got, srv.URL)
	}
	if err := portsRootURL(t, srv.URL, "x", io.Discard, io.Discard, "ports", "url", "dev", "8000", "--via", "relay").Execute(); err == nil ||
		!strings.Contains(err.Error(), "is not on a relay") {
		t.Fatalf("relay link of a local node: %v", err)
	}
}

// --via relay on a relay with a routes host makes the quick route of the UI Relay button, and falls back to the /p/ link.
func TestPortsURLViaRelayQuickRoute(t *testing.T) {
	srv, relay := localHubWithRelay(t)
	relay.SetRelayFeatures(model.RelayFeatures())
	relay.SetRelayEntrances(&model.RelayEntrances{Routes: true, Modes: model.DefaultEntranceModes})
	run := func(args ...string) (string, string, error) {
		t.Helper()
		var out, errOut bytes.Buffer
		err := portsRootURL(t, srv.URL, "x", &out, &errOut, append([]string{"ports", "url", "cccccccccccc", "8000", "--via", "relay"}, args...)...).Execute()
		return out.String(), errOut.String(), err
	}
	out, errOut, err := run()
	if err != nil || out != relay.URL()+"/f/acme/app-8000/?knoll_link=secret-1\n" ||
		!strings.Contains(errOut, "A secret link of route app-8000: it stops after a day without use") {
		t.Fatalf("quick route = %q %q %v", out, errOut, err)
	}
	// The same request as the Relay button of the UI (PortsTab.tsx quickRoute), with created_by cli.
	reqs := relay.TeamEntranceRequests()
	if len(reqs) != 1 {
		t.Fatalf("requests %+v", reqs)
	}
	r := reqs[0]
	if r.Kind != model.EntranceRoute || !r.Quick || r.Node != "n9" || r.Den != "cccccccccccc" || r.RemotePort != 8000 ||
		r.CreatedBy != model.ForwardByCLI || r.Route == nil || !*r.Route.StripPrefix {
		t.Fatalf("quick request %+v %+v", r, r.Route)
	}
	if ps := relay.Ports("cccccccccccc"); len(ps) != 1 || !ps[0].Enabled || !ps[0].HTTP {
		t.Fatalf("the port must be enabled as HTTP first: %+v", ps)
	}
	// A second call gives the same route a new link; --keep-path keeps the path.
	out, _, err = run("--keep-path")
	if err != nil || out != relay.URL()+"/f/acme/app-8000/?knoll_link=secret-2\n" {
		t.Fatalf("second call = %q %v", out, err)
	}
	if reqs := relay.TeamEntranceRequests(); len(reqs) != 2 || *reqs[1].Route.StripPrefix {
		t.Fatalf("keep path request %+v", reqs[1].Route)
	}

	// A member without expose.link: the /p/ link of the relay, with the reason.
	relay.RefuseQuickRoutes()
	out, errOut, err = run()
	if err != nil || out != relay.URL()+"/p/t-cccccccccccc-8000/\n" || !strings.Contains(errOut, "A /p/ link on the relay address") ||
		!strings.Contains(errOut, "expose.link") {
		t.Fatalf("fallback on 403 = %q %q %v", out, errOut, err)
	}
	// A relay without a routes host: the /p/ link, and no quick request.
	relay.SetRelayEntrances(&model.RelayEntrances{Modes: model.DefaultEntranceModes})
	n := len(relay.TeamEntranceRequests())
	out, errOut, err = run()
	if err != nil || out != relay.URL()+"/p/t-cccccccccccc-8000/\n" || !strings.Contains(errOut, "the relay has no routes host") ||
		len(relay.TeamEntranceRequests()) != n {
		t.Fatalf("no routes host = %q %q %v", out, errOut, err)
	}
}

// A relay before quick routes answers 400 to quick: the /p/ link, with the reason.
func TestPortsURLQuickRouteFallbackOn400(t *testing.T) {
	srv, relay := localHubWithRelay(t)
	relay.SetRelayFeatures(model.RelayFeatures())
	relay.SetRelayEntrances(&model.RelayEntrances{Routes: true, Modes: model.DefaultEntranceModes})
	relay.RejectQuickRoutes()
	var out, errOut bytes.Buffer
	err := portsRootURL(t, srv.URL, "x", &out, &errOut, "ports", "url", "cccccccccccc", "8000", "--via", "relay").Execute()
	if err != nil || out.String() != relay.URL()+"/p/t-cccccccccccc-8000/\n" || !strings.Contains(errOut.String(), "A /p/ link on the relay address") {
		t.Fatalf("fallback on 400 = %q %q %v", out.String(), errOut.String(), err)
	}
}

func TestAdminEntrancesAndTeamLimits(t *testing.T) {
	home, _ := realRelay(t, false)
	r := must(t, runCLI(t, home, "", "admin", "entrances", "set", "--modes", "team,link,connect,public", "--routes-url", "https://apps.example.org",
		"--bandwidth", "2.5", "--requests-per-min", "600"))
	for _, want := range []string{"Modes:        connect, link, public, team", "Routes URL:   https://apps.example.org (flag: -)",
		"Team limits:  2.5 MB/s, 600 requests/min (default of each team)"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("set: no %q in\n%s", want, r.stdout)
		}
	}
	r = must(t, runCLI(t, home, "", "admin", "entrances", "set", "--connections", "50", "--routes-url", ""))
	if !strings.Contains(r.stdout, "Team limits:  2.5 MB/s, 50 connections, 600 requests/min") || !strings.Contains(r.stdout, "Routes URL:   none: no routes") {
		t.Fatalf("set keeps the other limits:\n%s", r.stdout)
	}
	if r := must(t, runCLI(t, home, "", "admin", "entrances")); !strings.Contains(r.stdout, "50 connections") {
		t.Fatalf("get:\n%s", r.stdout)
	}
	if r := runCLI(t, home, "", "admin", "entrances", "set", "--modes", "all"); r.err == nil || !strings.Contains(r.err.Error(), `mode "all"`) {
		t.Fatalf("bad mode: %+v", r)
	}

	r = must(t, runCLI(t, home, "", "admin", "teams", "limits", "op-s-team"))
	if !strings.Contains(r.stdout, "Team op-s-team: the relay defaults apply: 2.5 MB/s, 50 connections, 600 requests/min") {
		t.Fatalf("limits:\n%s", r.stdout)
	}
	r = must(t, runCLI(t, home, "", "admin", "teams", "limits", "op-s-team", "--connections", "5"))
	if !strings.Contains(r.stdout, "Team op-s-team: own limits: 5 connections") {
		t.Fatalf("own limits:\n%s", r.stdout)
	}
	if r := must(t, runCLI(t, home, "", "admin", "teams")); !strings.Contains(r.stdout, "5 connections") {
		t.Fatalf("teams list shows no limits:\n%s", r.stdout)
	}
	r = must(t, runCLI(t, home, "", "admin", "teams", "limits", "op-s-team", "--default"))
	if !strings.Contains(r.stdout, "the relay defaults apply") {
		t.Fatalf("default:\n%s", r.stdout)
	}
	if r := runCLI(t, home, "", "admin", "teams", "limits", "nope"); r.err == nil || !strings.Contains(r.err.Error(), "no team nope") {
		t.Fatalf("unknown team: %+v", r)
	}
}
