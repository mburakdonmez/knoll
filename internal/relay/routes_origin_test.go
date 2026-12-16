package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestRoutesURLForms(t *testing.T) {
	for _, tt := range []struct{ in, want, mode string }{
		{"https://Apps.Example.com/", "https://apps.example.com", routesShared},
		{"http://apps.localhost:7780", "http://apps.localhost:7780", routesShared},
		{"https://*.apps.example.com", "https://*.apps.example.com", routesWildcard},
		{"http://*.localhost:8080", "http://*.localhost:8080", routesWildcard},
		{"https://host.tail1.ts.net:28100-28149", "https://host.tail1.ts.net:28100-28149", routesPorts},
	} {
		s, err := parseRoutesURL(tt.in)
		if err != nil || s.String() != tt.want || s.mode != tt.mode {
			t.Errorf("parse %q = %+v %v, want %q %s", tt.in, s, err, tt.want, tt.mode)
		}
	}
	for _, in := range []string{"ftp://x", "https://", "https://x/path", "https://*.com", "https://a.*.b.com", "https://*.x.com:1-2",
		"https://x:5-1", "https://u@x", "https://x?q", "https://x:0-9"} {
		if s, err := parseRoutesURL(in); err == nil {
			t.Errorf("parse %q = %+v, want an error", in, s)
		}
	}
	// No route may get the origin of the UI.
	for _, tt := range []struct{ routes, public string }{
		{"https://relay.example.com", "https://relay.example.com"},
		{"https://*.example.com", "https://example.com"},
		{"https://*.example.com", "https://ui--x.example.com"},
		{"https://host:8000-8100", "https://host:8080"},
	} {
		if _, err := checkRoutesURL(tt.routes, tt.public); err == nil {
			t.Errorf("routes %q with public %q: want an error", tt.routes, tt.public)
		}
	}
	for _, tt := range []struct{ routes, public string }{
		{"https://*.example.com", "https://relay.example.com"},
		{"https://host:28100-28149", "https://host:8444"},
	} {
		if _, err := checkRoutesURL(tt.routes, tt.public); err != nil {
			t.Errorf("routes %q with public %q: %v", tt.routes, tt.public, err)
		}
	}
	if err := checkRouteRanges("https://h:20000-20010", "20010-20020"); err == nil {
		t.Error("overlapping ranges: want an error")
	}
	// A label that does not fit one DNS label uses the id; the relay UI host is never a route host.
	long := entranceRow{ID: "re_0123456789ab", Name: strings.Repeat("n", 40)}
	if l := routeLabel(long, strings.Repeat("t", 30)); l != "re-0123456789ab" {
		t.Errorf("long label = %q", l)
	}
	if l := routeLabel(entranceRow{ID: "re_0123456789ab", Name: "a--b"}, "t"); l != "re-0123456789ab" {
		t.Errorf("label with -- = %q", l)
	}
	w, _ := parseRoutesURL("https://*.example.com")
	if _, _, ok := w.match("relay.example.com"); ok {
		t.Error("relay.example.com matched the wildcard: the UI would be a routes host")
	}
	if label, _, ok := w.match("shop--acme.example.com:443"); !ok || label != "shop--acme" {
		t.Errorf("route host = %q %v", label, ok)
	}
}

// secondTeam makes a team with its own node and a team route "theirs" on
// the app of env.
func (env *routeEnv) secondTeam(t *testing.T) (model.Session, model.Team, model.Entrance) {
	tr := env.tr
	o2 := tr.signup("two@example.com")
	t2 := tr.firstTeam(o2.Token)
	n2 := tr.onlineNode(o2.Token, t2.ID, "n2")
	n2.mu.Lock()
	n2.app = strings.TrimPrefix(env.app.URL, "http://")
	n2.mu.Unlock()
	var b2 model.Den
	if code := tr.call("POST", "/api/v1/nodes/n2/api/v1/dens", o2.Token, model.CreateDenRequest{Name: "shop2", Kind: model.KindDesktop}, &b2); code != 201 {
		t.Fatalf("den of team two = %d", code)
	}
	var theirs model.Entrance
	if code := tr.call("POST", "/api/v1/teams/"+t2.ID+"/entrances", o2.Token, model.EntranceRequest{Kind: model.EntranceRoute, Node: "n2",
		Den: b2.ID, RemotePort: 8000, Name: "theirs", Mode: model.ForwardPersistent}, &theirs); code != 201 {
		t.Fatalf("route of team two = %d", code)
	}
	return o2, t2, theirs
}

// loginTo signs b in to route e of another team than env.team.
func (env *routeEnv) loginTo(b *browser, token string, e model.Entrance) {
	env.tr.t.Helper()
	var lr model.RouteLoginResponse
	if code := env.tr.call("POST", "/api/v1/route-logins", token, model.RouteLoginRequest{Entrance: e.ID}, &lr); code != 200 {
		env.tr.t.Fatalf("route login = %d", code)
	}
	if code, _, _ := b.get(lr.Redirect); code != 302 {
		env.tr.t.Fatalf("auth = %d", code)
	}
}

func cookieNamed(cs []*http.Cookie, prefix string) *http.Cookie {
	for _, c := range cs {
		if strings.HasPrefix(c.Name, prefix) {
			return c
		}
	}
	return nil
}

// B1: the routes of two teams get two origins. The session cookie of one
// route is host-only: the browser never sends it to the other route.
func TestRouteOwnOriginsIsolate(t *testing.T) {
	env := newRouteEnv(t)
	tr := env.tr
	public := []string{"team", "link", "public"}
	tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &public}, nil)
	mine := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "mine", Confirm: "shop",
		Access: &model.EntranceAccess{Who: model.AccessPublic}}, 201)
	o2, t2, theirs := env.secondTeam(t)
	mineURL, _ := url.Parse(mine.URL)
	theirsURL, _ := url.Parse(theirs.URL)
	if mineURL.Host == theirsURL.Host || theirsURL.Host != "theirs--"+t2.Slug+".localhost:"+env.port {
		t.Fatalf("origins: %s and %s", mine.URL, theirs.URL)
	}

	b := newBrowser(t)
	env.loginTo(b, o2.Token, theirs)
	code, _, h := b.get(theirs.URL)
	if code != 200 {
		t.Fatalf("theirs = %d", code)
	}
	cs := (&http.Response{Header: h}).Cookies()
	if sid := cookieNamed(cs, "sid"); sid == nil || sid.Domain != "" {
		t.Fatalf("the app cookie is not host-only: %v", h.Values("Set-Cookie"))
	}
	session := cookieNamed(b.c.Jar.Cookies(theirsURL), routeCookie)
	if session == nil {
		t.Fatal("no session cookie for theirs")
	}
	// The page of mine runs on its own origin: the browser sends it no cookie of theirs.
	for _, c := range b.c.Jar.Cookies(mineURL) {
		t.Errorf("cookie of theirs on the origin of mine: %s", c.Name)
	}
	code, body, _ := b.get(mine.URL)
	if code != 200 || !strings.Contains(body, "cookie=|") {
		t.Fatalf("mine = %d %q", code, body)
	}
	// The path of theirs on the host of mine is an absolute path of mine, never theirs.
	if code, _, h := b.get(mineURL.Scheme + "://" + mineURL.Host + theirsURL.Path); code != 307 || !strings.HasPrefix(h.Get("Location"), mineURL.Path) {
		t.Fatalf("path of theirs on mine = %d %v", code, h)
	}
	// The session token of theirs opens nothing on the host of mine, also with the name of the cookie of theirs.
	stolen := newBrowser(t)
	stolen.c.Jar.SetCookies(mineURL, []*http.Cookie{{Name: session.Name, Value: session.Value, Path: "/"}, {Name: routeCookie, Value: session.Value, Path: "/"}})
	if code, body, _ := stolen.get(mine.URL); code != 200 || strings.Contains(body, session.Value) {
		t.Fatalf("mine with the token of theirs = %d %q", code, body)
	}
	// An unknown label is not a route.
	if code, _, _ := b.get("http://nope--" + t2.Slug + ".localhost:" + env.port + "/f/" + t2.Slug + "/nope/"); code != 404 {
		t.Fatalf("unknown route = %d", code)
	}

	// Absolute paths: the host names the route, no Referer and no fallback cookie.
	if code, _, h := b.get(theirsURL.Scheme+"://"+theirsURL.Host+"/assets/app.js?v=1", pageView...); code != 307 ||
		h.Get("Location") != theirsURL.Path+"assets/app.js?v=1" || fallbackCookieOf(t, h) != nil {
		t.Fatalf("absolute path = %d %v", code, h)
	}
	ws := "ws://" + theirsURL.Host + "/ws"
	conn, _, err := websocket.Dial(t.Context(), ws, &websocket.DialOptions{HTTPClient: b.c, HTTPHeader: http.Header{"Origin": {"http://" + theirsURL.Host}}})
	if err != nil {
		t.Fatalf("WebSocket of an absolute path: %v", err)
	}
	conn.CloseNow()
	if conn, _, err := websocket.Dial(t.Context(), ws, &websocket.DialOptions{HTTPClient: b.c, HTTPHeader: http.Header{"Origin": {"http://" + mineURL.Host}}}); err == nil {
		conn.CloseNow()
		t.Fatal("WebSocket from the origin of mine")
	}

	// A link of the shared form on the bare domain goes to the own origin of the route.
	if code, _, h := b.get("http://localhost:" + env.port + theirsURL.Path + "x?y=1"); code != http.StatusPermanentRedirect || h.Get("Location") != theirs.URL+"x?y=1" {
		t.Fatalf("old link = %d %v", code, h)
	}
	rec := httptest.NewRecorder()
	tr.rl.RoutesRedirect(rec, httptest.NewRequest("GET", "/f/"+t2.Slug+"/theirs/x", nil))
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != theirs.URL+"x" {
		t.Fatalf("main host /f/ = %d %v", rec.Code, rec.Header())
	}
	// On-demand TLS asks for route hosts only.
	for domain, want := range map[string]int{"theirs--" + t2.Slug + ".localhost": 200, "localhost": 200, "nope--" + t2.Slug + ".localhost": 404, "evil.example": 404} {
		if code := tr.call("GET", "/api/v1/relay/route-host?domain="+domain, "", nil, nil); code != want {
			t.Errorf("route-host %s = %d, want %d", domain, code, want)
		}
	}
	// A host per route may install a service worker for its own origin.
	if code, _, h := b.get(theirs.URL+"sw.js", "Service-Worker", "script"); code != 200 || h.Get("Service-Worker-Allowed") != "/" {
		t.Fatalf("service worker on an own host = %d %v", code, h)
	}
}

// The shared origin is for a relay with one team: it refuses service
// workers, and routes stop when a second team comes.
func TestRouteSharedOneTeam(t *testing.T) {
	env := newSharedRouteEnv(t)
	tr := env.tr
	e := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "app"}, 201)
	if e.URL != env.routes.URL+"/f/"+env.team.Slug+"/app/" || e.State != model.ForwardListening {
		t.Fatalf("route = %+v", e)
	}
	b := newBrowser(t)
	env.login(b, env.owner.Token, e, "")
	if code, _, _ := b.get(e.URL+"sw.js", "Service-Worker", "script"); code != 403 {
		t.Fatalf("service worker = %d", code)
	}
	if code, _, h := b.get(e.URL + "sw.js"); code != 200 || h.Get("Service-Worker-Allowed") != "" {
		t.Fatalf("Service-Worker-Allowed = %d %v", code, h)
	}
	var s model.EntranceSettings
	if tr.call("GET", "/api/v1/admin/entrances", env.owner.Token, nil, &s); s.RoutesMode != routesShared {
		t.Fatalf("settings = %+v", s)
	}

	tr.signup("two@example.com") // a second team
	code, body, _ := b.get(e.URL)
	if code != 403 || !strings.Contains(body, "more than one team") {
		t.Fatalf("shared origin with two teams = %d %q", code, body)
	}
	var got model.Entrance
	tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+e.ID, env.owner.Token, nil, &got)
	if got.State != model.ForwardError || !strings.Contains(got.Message, "own address") {
		t.Fatalf("state = %+v", got)
	}
	env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "new"}, 409)
	tr.want(409, model.ErrConflict, req{method: "POST", path: "/api/v1/route-logins", token: env.owner.Token, in: model.RouteLoginRequest{Entrance: e.ID}})
	var info model.RelayInfo
	if tr.call("GET", "/api/v1/relay/info", "", nil, &info); info.Entrances == nil || info.Entrances.Routes || !strings.Contains(info.Entrances.RoutesOff, "more than one team") {
		t.Fatalf("info = %+v", info.Entrances)
	}

	// A host for each route: the route runs again.
	wild := "http://*.localhost:" + env.port
	tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{RoutesURL: &wild}, nil)
	tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+e.ID, env.owner.Token, nil, &got)
	if got.State != model.ForwardListening || got.URL != env.origin("app")+"/f/"+env.team.Slug+"/app/" {
		t.Fatalf("after the wildcard = %+v", got)
	}
}

// A port for each route (tailnet relays): routes of two teams get two ports.
// Cookies do not keep ports apart, so the relay keeps every cookie under the
// path of its route, and gives a reused port an empty storage.
func TestRoutePortsIsolate(t *testing.T) {
	lo, hi := freePortRange(t, 3)
	p := newPermTeam(t, Config{RelayPortsHost: "127.0.0.1", TrustedProxy: "127.0.0.1"})
	env := newRouteEnvOn(t, p, func(string) string { return "http://127.0.0.1:" + strconv.Itoa(lo) + "-" + strconv.Itoa(hi) })
	tr := env.tr
	public := []string{"team", "link", "public"}
	tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &public}, nil)
	no := false
	mine := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "mine", Confirm: "shop",
		Access: &model.EntranceAccess{Who: model.AccessPublic}, Route: &model.RouteOptions{CookiePathRewrite: &no}}, 201)
	o2, t2, theirs := env.secondTeam(t)
	if mine.URL != "http://127.0.0.1:"+strconv.Itoa(lo)+"/f/"+env.team.Slug+"/mine/" ||
		theirs.URL != "http://127.0.0.1:"+strconv.Itoa(lo+1)+"/f/"+t2.Slug+"/theirs/" {
		t.Fatalf("ports: %s and %s", mine.URL, theirs.URL)
	}
	b := newBrowser(t)
	env.loginTo(b, o2.Token, theirs)
	code, _, h := b.get(theirs.URL, pageView...)
	if code != 200 || h.Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("first page of theirs = %d %v", code, h)
	}
	cs := (&http.Response{Header: h}).Cookies()
	if sid := cookieNamed(cs, "sid"); sid == nil || sid.Path != "/f/"+t2.Slug+"/theirs" {
		t.Fatalf("app cookie of theirs = %v", h.Values("Set-Cookie"))
	}
	if _, _, h := b.get(theirs.URL, pageView...); h.Get("Clear-Site-Data") != "" {
		t.Fatal("a second page view cleared the storage")
	}
	// The app of mine gets no cookie of theirs: the session has another name, the app cookie another path.
	code, body, h := b.get(mine.URL, pageView...)
	if code != 200 || !strings.Contains(body, "cookie=|") {
		t.Fatalf("mine = %d %q", code, body)
	}
	// Cookie rewrite off: on a port, the cookie still stays under the path of its route.
	if sid := cookieNamed((&http.Response{Header: h}).Cookies(), "sid"); sid == nil || sid.Path != "/f/"+env.team.Slug+"/mine" {
		t.Fatalf("app cookie of mine = %v", h.Values("Set-Cookie"))
	}
	// The path of theirs on the port of mine is an absolute path of mine.
	theirsURL, _ := url.Parse(theirs.URL)
	if code, _, h := b.get("http://127.0.0.1:" + strconv.Itoa(lo) + theirsURL.Path); code != 307 || !strings.HasPrefix(h.Get("Location"), "/f/"+env.team.Slug+"/mine/") {
		t.Fatalf("path of theirs on mine = %d %v", code, h)
	}
	// No service workers: a port goes to another route after a delete.
	if code, _, _ := b.get(theirs.URL+"sw.js", "Service-Worker", "script"); code != 403 {
		t.Fatalf("service worker = %d", code)
	}
	if _, _, h := b.get(theirs.URL + "sw.js"); h.Get("Service-Worker-Allowed") != "" {
		t.Fatalf("Service-Worker-Allowed = %v", h)
	}

	// A new route on the port of a deleted route: the browser clears the storage of the port.
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/teams/" + env.team.ID + "/entrances/" + mine.ID, token: env.owner.Token})
	if code, _, _ := b.get(mine.URL); code != 404 {
		t.Fatalf("deleted route = %d", code)
	}
	next := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "next", Confirm: "shop",
		Access: &model.EntranceAccess{Who: model.AccessPublic}}, 201)
	if !strings.HasPrefix(next.URL, "http://127.0.0.1:"+strconv.Itoa(lo)+"/") {
		t.Fatalf("next = %s", next.URL)
	}
	if _, _, h := b.get(next.URL, pageView...); h.Get("Clear-Site-Data") == "" {
		t.Fatal("the first page of a new route on a used port kept the storage")
	}
	// Behind a trusted proxy (tailscale serve), the IP allow list of a port sees the client of X-Forwarded-For.
	env.patch(env.owner.Token, next.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic, AllowIPs: []string{"10.1.2.3"}}}, 200)
	if code, body, _ := b.get(next.URL, "X-Forwarded-For", "10.1.2.3"); code != 200 {
		t.Fatalf("client in the allow list behind the proxy = %d %q", code, body)
	}
	if code, _, _ := b.get(next.URL, "X-Forwarded-For", "10.9.9.9"); code != 403 {
		t.Fatalf("client outside the allow list behind the proxy = %d", code)
	}

	// A full range: the route has no address, and its state says why.
	env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "third"}, 201)
	full := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "fourth"}, 201)
	if full.URL != "" || full.State != model.ForwardError || !strings.Contains(full.Message, "no free port") {
		t.Fatalf("full range = %+v", full)
	}
	// The Host of a proxy that sends every port to the main listener names the route too.
	r := httptest.NewRequest("GET", "/f/"+t2.Slug+"/theirs/", nil)
	r.Host = "127.0.0.1:" + strconv.Itoa(lo+1)
	rec := httptest.NewRecorder()
	tr.rl.RoutesHandler().ServeHTTP(rec, r)
	if rec.Code != 302 || !strings.Contains(rec.Header().Get("Location"), "/route-login") {
		t.Fatalf("by Host = %d %v", rec.Code, rec.Header())
	}
}

// do sends a request with a body and headers (name, value pairs).
func (b *browser) do(method, u string, hdr ...string) (int, string) {
	b.t.Helper()
	r, _ := http.NewRequest(method, u, strings.NewReader("x"))
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := b.c.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func originOf(t *testing.T, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Scheme + "://" + u.Host
}

// R1: the hosts of a wildcard and the ports of a range are one site, so the
// browser sends a SameSite=Lax session to every route. The page of one route
// still cannot use another route with the session of the visitor.
func TestRouteCrossRouteRefused(t *testing.T) {
	for name, newEnv := range map[string]func(t *testing.T) *routeEnv{
		"wildcard": newRouteEnv,
		"ports": func(t *testing.T) *routeEnv {
			lo, hi := freePortRange(t, 3)
			return newRouteEnvOn(t, newPermTeam(t, Config{RelayPortsHost: "127.0.0.1"}), func(string) string {
				return "http://127.0.0.1:" + strconv.Itoa(lo) + "-" + strconv.Itoa(hi)
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newEnv(t)
			public := []string{"team", "link", "public"}
			env.tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &public}, nil)
			mine := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "mine", Confirm: "shop",
				Access: &model.EntranceAccess{Who: model.AccessPublic}}, 201)
			o2, _, theirs := env.secondTeam(t)
			b := newBrowser(t)
			env.loginTo(b, o2.Token, theirs)
			mineO, theirsO := originOf(t, mine.URL), originOf(t, theirs.URL)
			ws := "ws" + strings.TrimPrefix(theirs.URL, "http") + "ws"
			dial := func(hdr ...string) (*websocket.Conn, error) {
				h := http.Header{}
				for i := 0; i+1 < len(hdr); i += 2 {
					h.Set(hdr[i], hdr[i+1])
				}
				c, _, err := websocket.Dial(t.Context(), ws, &websocket.DialOptions{HTTPClient: b.c, HTTPHeader: h})
				return c, err
			}

			// The pages of theirs use theirs: fetch, form POST and WebSocket. A link from mine opens it.
			for name, hdr := range map[string][]string{
				"own fetch POST":        {"Origin", theirsO, "Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "cors"},
				"own form POST":         {"Origin", theirsO, "Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "navigate"},
				"own POST, no metadata": {"Origin", theirsO},
			} {
				if code, body := b.do("POST", theirs.URL, hdr...); code != 200 || !strings.Contains(body, "path=/") {
					t.Fatalf("%s = %d %q", name, code, body)
				}
			}
			if code, _ := b.do("GET", theirs.URL, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"); code != 200 {
				t.Fatalf("link from mine = %d", code)
			}
			c, err := dial("Origin", theirsO, "Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "websocket")
			if err != nil {
				t.Fatalf("own WebSocket: %v", err)
			}
			if err := c.Write(t.Context(), websocket.MessageText, []byte("hi")); err != nil {
				t.Fatal(err)
			}
			if _, data, err := c.Read(t.Context()); err != nil || string(data) != "hi" {
				t.Fatalf("echo = %q %v", data, err)
			}
			c.CloseNow()

			// The page of mine cannot use theirs with the session of the visitor.
			for _, a := range []struct {
				name, method string
				hdr          []string
			}{
				{"fetch with credentials", "GET", []string{"Origin", mineO, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "cors"}},
				{"no-cors fetch", "GET", []string{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "no-cors"}},
				{"fetch POST", "POST", []string{"Origin", mineO, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "cors"}},
				{"form POST", "POST", []string{"Origin", mineO, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "navigate"}},
				{"form POST, no metadata", "POST", []string{"Origin", mineO}},
			} {
				if code, body := b.do(a.method, theirs.URL, a.hdr...); code != 403 || strings.Contains(body, "path=") {
					t.Fatalf("%s from mine = %d %q", a.name, code, body)
				}
			}
			// A sign-in code of theirs is not used up by a fetch of mine (login CSRF); the navigation of the UI takes it.
			var lr model.RouteLoginResponse
			if code := env.tr.call("POST", "/api/v1/route-logins", o2.Token, model.RouteLoginRequest{Entrance: theirs.ID}, &lr); code != 200 {
				t.Fatalf("route login = %d", code)
			}
			b2 := newBrowser(t)
			if code, _ := b2.do("GET", lr.Redirect, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "cors"); code != 403 {
				t.Fatalf("sign-in by fetch from mine = %d", code)
			}
			if code, _ := b2.do("GET", lr.Redirect, "Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"); code != 302 {
				t.Fatalf("sign-in navigation = %d", code)
			}
			for name, hdr := range map[string][]string{
				"same-site":   {"Origin", mineO, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "websocket"},
				"no metadata": {"Origin", mineO},
				"other site":  {"Origin", "http://evil.example", "Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "websocket"},
			} {
				if c, err := dial(hdr...); err == nil {
					c.CloseNow()
					t.Fatalf("WebSocket of theirs from %s connected", name)
				}
			}

			// A public route takes requests of other sites, but not of another route.
			if code, _ := b.do("GET", mine.URL, "Origin", "http://evil.example", "Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "cors"); code != 200 {
				t.Fatalf("public route from another site = %d", code)
			}
			if code, _ := b.do("POST", mine.URL, "Origin", theirsO, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "cors"); code != 403 {
				t.Fatalf("public route from another route = %d", code)
			}
		})
	}
}

// W1: a new route with the name of a deleted route gets its host. Its first
// page clears the storage and the service workers of the old app.
func TestRouteWildcardNewRouteClearsStorage(t *testing.T) {
	env := newRouteEnv(t)
	old := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "same"}, 201)
	b := newBrowser(t)
	env.login(b, env.owner.Token, old, "")
	if _, _, h := b.get(old.URL, pageView...); h.Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("first page = %v", h)
	}
	code, body, h := b.get(old.URL, pageView...)
	if code != 200 || h.Get("Clear-Site-Data") != "" || strings.Contains(body, originCookie) {
		t.Fatalf("second page = %d %q %v", code, body, h)
	}
	env.tr.want(204, "", req{method: "DELETE", path: "/api/v1/teams/" + env.team.ID + "/entrances/" + old.ID, token: env.owner.Token})
	next := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "same"}, 201)
	if next.URL != old.URL {
		t.Fatalf("next = %s, old = %s", next.URL, old.URL)
	}
	env.login(b, env.owner.Token, next, "")
	if _, _, h := b.get(next.URL, pageView...); h.Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("first page of the new route kept the storage of the old one: %v", h)
	}
}

// H1: the response header ops of a route cannot set a relay cookie or a cookie of the whole domain.
func TestRouteHeaderOpsCookieFilter(t *testing.T) {
	env := newRouteEnv(t)
	e := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "ops", Route: &model.RouteOptions{
		ResponseHeaders: []model.HeaderOp{
			{Op: "add", Name: "Set-Cookie", Value: routeCookie + "_x=evil; Path=/"},
			{Op: "add", Name: "Set-Cookie", Value: originCookie + "=evil; Path=/"},
			{Op: "add", Name: "Set-Cookie", Value: "planted=1; Domain=localhost; Path=/"},
		},
	}}, 201)
	b := newBrowser(t)
	env.login(b, env.owner.Token, e, "")
	code, _, h := b.get(e.URL)
	planted := false
	for _, c := range h.Values("Set-Cookie") {
		if strings.Contains(c, "evil") || strings.Contains(strings.ToLower(c), "domain=") {
			t.Errorf("Set-Cookie %q", c)
		}
		planted = planted || strings.HasPrefix(c, "planted=1")
	}
	if code != 200 || !planted {
		t.Fatalf("ops = %d %v", code, h.Values("Set-Cookie"))
	}
}
