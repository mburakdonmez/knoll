package relay

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
)

// pageView are the headers of a browser that opens a page in a tab.
var pageView = []string{"Sec-Fetch-Dest", "document", "Sec-Fetch-Site", "none"}

func fallbackCookieOf(t *testing.T, h http.Header) *http.Cookie {
	t.Helper()
	for _, c := range (&http.Response{Header: h}).Cookies() {
		if c.Name == fallbackCookie {
			return c
		}
	}
	return nil
}

func TestRouteFallback(t *testing.T) {
	env := newSharedRouteEnv(t)
	e := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "app"}, 201)
	if !*e.Route.PathFallback {
		t.Fatalf("path_fallback default = %+v", e.Route)
	}
	prefix := "/f/" + env.team.Slug + "/app"
	b := newBrowser(t)
	env.login(b, env.owner.Token, e, "")

	// No page view yet: no Referer and no cookie name a route.
	if code, _, _ := b.get(env.routes.URL + "/assets/app.js"); code != 404 {
		t.Fatalf("without a page = %d", code)
	}
	// Only a page view sets the cookie, at Path=/.
	if _, _, h := b.get(e.URL + "api"); fallbackCookieOf(t, h) != nil {
		t.Fatal("a request that is not a page view set the fallback cookie")
	}
	code, _, h := b.get(e.URL, pageView...)
	c := fallbackCookieOf(t, h)
	if code != 200 || c == nil || c.Path != "/" || !c.HttpOnly {
		t.Fatalf("page = %d, fallback cookie %+v", code, c)
	}
	if _, _, h := b.get(e.URL, pageView...); fallbackCookieOf(t, h) != nil {
		t.Fatal("a second page view of the same route set the cookie again")
	}

	// By Referer: a 307 to the same path under the route, which the app gets as is.
	code, _, h = b.get(env.routes.URL+"/assets/app.js?v=2", "Referer", e.URL+"page")
	if code != 307 || h.Get("Location") != prefix+"/assets/app.js?v=2" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("by Referer = %d %v", code, h)
	}
	code, body, _ := b.get(env.routes.URL + h.Get("Location"))
	if code != 200 || !strings.Contains(body, "path=/assets/app.js|query=v=2|") || strings.Contains(body, fallbackCookie) {
		t.Fatalf("after the redirect = %d %q", code, body)
	}
	// By cookie, without a Referer.
	if code, _, h := b.get(env.routes.URL+"/api/x", "Sec-Fetch-Site", "same-origin"); code != 307 || h.Get("Location") != prefix+"/api/x" {
		t.Fatalf("by cookie = %d %v", code, h)
	}
	// A POST keeps its method and body through the 307 (a form with action="/login").
	resp, err := b.c.Post(env.routes.URL+"/login", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 307 || resp.Header.Get("Location") != prefix+"/login" {
		t.Fatalf("POST = %d %v", resp.StatusCode, resp.Header)
	}

	// Refused: another origin, another site, a stranger without the cookie.
	for name, hdr := range map[string][]string{
		"cross-origin Referer": {"Referer", "http://evil.example/f/" + env.team.Slug + "/app/"},
		"cross-site fetch":     {"Sec-Fetch-Site", "cross-site"},
		"same-site fetch":      {"Sec-Fetch-Site", "same-site"},
	} {
		if code, _, _ := b.get(env.routes.URL+"/api/x", hdr...); code != 404 {
			t.Fatalf("%s = %d", name, code)
		}
	}
	if code, _, _ := newBrowser(t).get(env.routes.URL + "/api/x"); code != 404 {
		t.Fatalf("stranger = %d", code)
	}

	// WebSocket: no redirect; the app gets it with the session of the cookie and the same Origin.
	ws := "ws" + strings.TrimPrefix(env.routes.URL, "http") + "/ws"
	conn, _, err := websocket.Dial(t.Context(), ws, &websocket.DialOptions{HTTPClient: b.c, HTTPHeader: http.Header{"Origin": {env.routes.URL}}})
	if err != nil {
		t.Fatalf("fallback WebSocket: %v", err)
	}
	if err := conn.Write(t.Context(), websocket.MessageText, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.Read(t.Context()); err != nil || string(data) != "hi" {
		t.Fatalf("echo = %q %v", data, err)
	}
	conn.CloseNow()
	for name, opts := range map[string]*websocket.DialOptions{
		"no Origin":    {HTTPClient: b.c},
		"other Origin": {HTTPClient: b.c, HTTPHeader: http.Header{"Origin": {"http://evil.example"}}},
		"no cookie":    {HTTPClient: newBrowser(t).c, HTTPHeader: http.Header{"Origin": {env.routes.URL}}},
	} {
		if conn, _, err := websocket.Dial(t.Context(), ws, opts); err == nil {
			conn.CloseNow()
			t.Fatalf("WebSocket with %s connected", name)
		}
	}

	// The cookie is keyed to its route: a Referer of another route does not get its session.
	other := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "other"}, 201)
	conn, _, err = websocket.Dial(t.Context(), ws, &websocket.DialOptions{HTTPClient: b.c,
		HTTPHeader: http.Header{"Origin": {env.routes.URL}, "Referer": {other.URL}}})
	if err == nil {
		conn.CloseNow()
		t.Fatal("the cookie of app opened a WebSocket of other")
	}

	// Off: path_fallback false, or Keep the path (strip_prefix false). No cookie, no fallback.
	no := false
	for _, opts := range []model.RouteOptions{{PathFallback: &no}, {StripPrefix: &no}} {
		env.patch(env.owner.Token, e.ID, model.EntrancePatch{Route: &opts}, 200)
		nb := newBrowser(t)
		env.login(nb, env.owner.Token, e, "")
		if _, _, h := nb.get(e.URL, pageView...); fallbackCookieOf(t, h) != nil {
			t.Fatalf("%+v: page view set the fallback cookie", opts)
		}
		if code, _, _ := b.get(env.routes.URL+"/assets/app.js", "Referer", e.URL); code != 404 {
			t.Fatalf("%+v: fallback by Referer = %d", opts, code)
		}
		if code, _, _ := b.get(env.routes.URL + "/assets/app.js"); code != 404 {
			t.Fatalf("%+v: fallback by cookie = %d", opts, code)
		}
	}
	// Keep the path: the app gets the public path and no X-Forwarded-Prefix.
	if code, body, _ := b.get(e.URL + "x"); code != 200 || !strings.Contains(body, "path="+prefix+"/x|") || strings.Contains(body, "xfp=/f/") {
		t.Fatalf("keep the path = %d %q", code, body)
	}
}

func TestRouteQuick(t *testing.T) {
	env := newRouteEnv(t)
	tr := env.tr
	quick := func(token string, route *model.RouteOptions, want int) model.Entrance {
		t.Helper()
		var e model.Entrance
		if code := tr.call("POST", "/api/v1/entrances", token, model.EntranceRequest{Kind: model.EntranceRoute, Node: "n1", Den: env.shop,
			RemotePort: 8000, Quick: true, Route: route, CreatedBy: "ui"}, &e); code != want {
			t.Fatalf("quick = %d, want %d", code, want)
		}
		return e
	}
	now := tr.clock.now()
	e := quick(env.owner.Token, nil, 201)
	prefix := "/f/" + env.team.Slug + "/shop-8000"
	if e.Name != "shop-8000" || e.URL != env.origin("shop-8000")+prefix+"/" || e.Access.Who != model.AccessLink || e.Access.IdleExpirySec != 86400 ||
		e.Access.ExpiresAt == nil || !e.Access.ExpiresAt.Equal(now.Add(24*time.Hour)) || !*e.Route.StripPrefix || !*e.Route.PathFallback ||
		!strings.HasPrefix(e.Access.Link, e.URL+"?knoll_link=") || e.Mode != model.ForwardPersistent {
		t.Fatalf("quick route = %+v %+v", e, e.Access)
	}

	// The link works with the defaults: path rewritten to /, Location and cookies rewritten.
	b := newBrowser(t)
	if code, _, h := b.get(e.Access.Link, pageView...); code != 302 || h.Get("Location") != prefix+"/" {
		t.Fatalf("open the link = %d %v", code, h)
	}
	code, body, h := b.get(e.URL, pageView...)
	if code != 200 || !strings.Contains(body, "path=/|") || !strings.Contains(body, "xfp="+prefix) || h.Get("Set-Cookie") == "" {
		t.Fatalf("page = %d %q", code, body)
	}
	if code, _, h := b.get(e.URL + "redirect?to=/login"); code != 302 || h.Get("Location") != prefix+"/login" {
		t.Fatalf("Location = %d %q", code, h.Get("Location"))
	}

	// Use moves the idle expiry; a day without use stops the route.
	tr.clock.add(23 * time.Hour)
	if code, _, _ := b.get(e.URL); code != 200 {
		t.Fatalf("after 23 h = %d", code)
	}
	var got model.Entrance
	tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+e.ID, env.owner.Token, nil, &got)
	if !got.Access.ExpiresAt.Equal(tr.clock.now().Add(24 * time.Hour)) {
		t.Fatalf("expiry after use = %v, want %v", got.Access.ExpiresAt, tr.clock.now().Add(24*time.Hour))
	}
	tr.clock.add(25 * time.Hour)
	if code, body, _ := b.get(e.URL); code != 404 || !strings.Contains(body, "This app is off") {
		t.Fatalf("after a day without use = %d %q", code, body)
	}

	// A second click: the same route runs again with a new link; the old link stops. Keep the path replaces the options.
	keep := false
	again := quick(env.owner.Token, &model.RouteOptions{StripPrefix: &keep}, 200)
	if again.ID != e.ID || again.Access.Link == "" || again.Access.Link == e.Access.Link || *again.Route.StripPrefix || again.State != model.ForwardListening {
		t.Fatalf("second quick = %+v", again)
	}
	if code, _, _ := newBrowser(t).get(e.Access.Link); code != 403 {
		t.Fatalf("old link = %d", code)
	}
	nb := newBrowser(t)
	nb.get(again.Access.Link)
	if code, body, _ := nb.get(again.URL + "x"); code != 200 || !strings.Contains(body, "path="+prefix+"/x|") {
		t.Fatalf("keep the path = %d %q", code, body)
	}

	// Another user gets an own route; the name of the first one is taken.
	use := []string{"view", "use", "forward", "expose.link"}
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/teams/" + env.team.ID, token: env.owner.Token,
		in: model.UpdateTeamRequest{Settings: &model.TeamSettings{MemberDenActions: use}}})
	theirs := quick(env.mem.Token, nil, 201)
	if theirs.ID == e.ID || !strings.HasPrefix(theirs.Name, "shop-8000-") {
		t.Fatalf("quick of another user = %+v", theirs)
	}
	// Without expose.link: 403 with the permission.
	use = []string{"view", "use", "forward"}
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/teams/" + env.team.ID, token: env.owner.Token,
		in: model.UpdateTeamRequest{Settings: &model.TeamSettings{MemberDenActions: use}}})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/entrances", token: env.cont.Token,
		in: model.EntranceRequest{Kind: model.EntranceRoute, Node: "n1", Den: env.shop, RemotePort: 8000, Quick: true}})
	tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/entrances", token: env.owner.Token,
		in: model.EntranceRequest{Kind: model.EntranceRelayPort, Node: "n1", Den: env.shop, RemotePort: 8000, Quick: true}})
}

// A quick request reuses only a route that a quick request made. A link route
// with an idle expiry that the user made himself looks the same, but stays as it is.
func TestRouteQuickKeepsNormalRoutes(t *testing.T) {
	env := newRouteEnv(t)
	tr := env.tr
	quick := func(route *model.RouteOptions, want int) model.Entrance {
		t.Helper()
		var e model.Entrance
		if code := tr.call("POST", "/api/v1/entrances", env.owner.Token, model.EntranceRequest{Kind: model.EntranceRoute, Node: "n1", Den: env.shop,
			RemotePort: 8000, Quick: true, Route: route, CreatedBy: "cli"}, &e); code != want {
			t.Fatalf("quick = %d, want %d", code, want)
		}
		return e
	}
	get := func(id string) model.Entrance {
		t.Helper()
		var e model.Entrance
		if code := tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+id, env.owner.Token, nil, &e); code != 200 {
			t.Fatalf("get %s = %d", id, code)
		}
		return e
	}
	mine := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "mine",
		Access: &model.EntranceAccess{Who: model.AccessLink, IdleExpirySec: 3600}}, 201)

	keep := false
	q := quick(&model.RouteOptions{StripPrefix: &keep}, 201)
	if q.ID == mine.ID || q.Name != "shop-8000" {
		t.Fatalf("quick took the normal route: %+v", q)
	}
	got := get(mine.ID)
	if !*got.Route.StripPrefix || got.Access.IdleExpirySec != 3600 || !got.Access.ExpiresAt.Equal(*mine.Access.ExpiresAt) {
		t.Fatalf("the normal route changed: %+v %+v", got.Route, got.Access)
	}
	if code, _, _ := newBrowser(t).get(mine.Access.Link); code != 302 {
		t.Fatalf("the link of the normal route = %d, want 302", code)
	}
	if again := quick(nil, 200); again.ID != q.ID || again.Access.Link == q.Access.Link {
		t.Fatalf("second quick = %+v, want a new link of %s", again, q.ID)
	}

	// A quick route made before the flag is a normal route now: the next quick request makes a new one.
	if _, err := tr.rl.store.db.Exec(`UPDATE entrances SET quick = 0 WHERE id = ?`, q.ID); err != nil {
		t.Fatal(err)
	}
	if next := quick(nil, 201); next.ID == q.ID || next.ID == mine.ID || !strings.HasPrefix(next.Name, "shop-8000-") {
		t.Fatalf("quick after the flag went = %+v", next)
	}
}
