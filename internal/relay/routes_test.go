package relay

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
)

// routeEnv is a permTeam with a routes host, an app behind the node's port
// tunnel, and a named den "shop" of the owner.
type routeEnv struct {
	*permTeam
	routes *httptest.Server
	app    *httptest.Server
	shop   string
	port   string // the port of routes
}

// origin is the origin of the route name of the team on the wildcard routes host.
func (env *routeEnv) origin(name string) string {
	return "http://" + name + "--" + env.team.Slug + ".localhost:" + env.port
}

// testApp answers with what it saw, sets cookies and redirects.
func testApp() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			c.Write(r.Context(), typ, data)
		}
	})
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
	}
	mux.HandleFunc("/sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, "self.onfetch = () => {}")
	})
	mux.HandleFunc("/redirect", redirect)
	mux.HandleFunc("/app/redirect", redirect)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "1", Path: "/", Domain: "localhost"})
		w.Header().Set("X-App", "1")
		fmt.Fprintf(w, "path=%s|query=%s|host=%s|cookie=%s|xfp=%s|xfproto=%s|xh=%s",
			r.URL.Path, r.URL.RawQuery, r.Host, r.Header.Get("Cookie"), r.Header.Get("X-Forwarded-Prefix"),
			r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Test"))
	})
	return mux
}

// newRouteEnv has the routes URL http://*.localhost:<port>: a host for each route.
func newRouteEnv(t *testing.T) *routeEnv {
	return newRouteEnvOn(t, newPermTeam(t, Config{}), func(routes string) string {
		return "http://*.localhost:" + routes[strings.LastIndex(routes, ":")+1:]
	})
}

// newSharedRouteEnv has one team and the routes URL of one shared origin.
func newSharedRouteEnv(t *testing.T) *routeEnv {
	tr := newTestRelay(t, Config{})
	p := &permTeam{tr: tr}
	p.owner = tr.signup("owner@example.com")
	p.team = tr.firstTeam(p.owner.Token)
	p.node = tr.onlineNode(p.owner.Token, p.team.ID, "n1")
	return newRouteEnvOn(t, p, func(routes string) string { return routes })
}

func newRouteEnvOn(t *testing.T, p *permTeam, routesURL func(routes string) string) *routeEnv {
	env := &routeEnv{permTeam: p}
	env.routes = httptest.NewServer(p.tr.rl.RoutesHandler())
	t.Cleanup(env.routes.Close)
	env.port = env.routes.URL[strings.LastIndex(env.routes.URL, ":")+1:]
	env.app = httptest.NewServer(testApp())
	t.Cleanup(env.app.Close)
	p.tr.rl.cfg.LocalURL = p.tr.srv.URL
	p.node.mu.Lock()
	p.node.app = strings.TrimPrefix(env.app.URL, "http://")
	p.node.mu.Unlock()
	var s model.EntranceSettings
	routes := routesURL(env.routes.URL)
	if code := p.tr.call("PATCH", "/api/v1/admin/entrances", p.owner.Token, model.EntranceSettingsRequest{RoutesURL: &routes}, &s); code != 200 || s.RoutesURL != routes {
		t.Fatalf("set routes URL = %d %+v", code, s)
	}
	var b model.Den
	if code := p.tr.call("POST", "/api/v1/nodes/n1/api/v1/dens", p.owner.Token, model.CreateDenRequest{Name: "shop", Kind: model.KindDesktop}, &b); code != 201 {
		t.Fatalf("create shop = %d", code)
	}
	env.shop = b.ID
	return env
}

func (env *routeEnv) create(token string, req model.EntranceRequest, want int) model.Entrance {
	env.tr.t.Helper()
	req.Kind, req.Node, req.Mode = model.EntranceRoute, "n1", model.ForwardPersistent
	if req.RemotePort == 0 {
		req.RemotePort = 8000
	}
	var e model.Entrance
	var eb model.ErrorBody
	out := any(&e)
	if want >= 300 {
		out = &eb
	}
	if code := env.tr.call("POST", "/api/v1/teams/"+env.team.ID+"/entrances", token, req, out); code != want {
		env.tr.t.Fatalf("create %+v = %d %+v, want %d", req, code, eb, want)
	}
	return e
}

func (env *routeEnv) patch(token, id string, p model.EntrancePatch, want int) model.Entrance {
	env.tr.t.Helper()
	var e model.Entrance
	if code := env.tr.call("PATCH", "/api/v1/teams/"+env.team.ID+"/entrances/"+id, token, p, &e); code != want {
		env.tr.t.Fatalf("patch %s = %d, want %d", id, code, want)
	}
	return e
}

// browser is a client with cookies that does not follow redirects. It
// dials *.localhost at 127.0.0.1.
type browser struct {
	t *testing.T
	c *http.Client
}

func newBrowser(t *testing.T) *browser {
	jar, _ := cookiejar.New(nil)
	tp := http.DefaultTransport.(*http.Transport).Clone()
	tp.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if h, p, err := net.SplitHostPort(addr); err == nil && (h == "localhost" || strings.HasSuffix(h, ".localhost")) {
			addr = net.JoinHostPort("127.0.0.1", p)
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	t.Cleanup(tp.CloseIdleConnections)
	return &browser{t: t, c: &http.Client{Jar: jar, Transport: tp, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *browser) get(u string, hdr ...string) (int, string, http.Header) {
	b.t.Helper()
	r, _ := http.NewRequest("GET", u, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := b.c.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

// login signs the browser in to e as the session token.
func (env *routeEnv) login(b *browser, token string, e model.Entrance, ret string) {
	env.tr.t.Helper()
	var lr model.RouteLoginResponse
	if code := env.tr.call("POST", "/api/v1/route-logins", token, model.RouteLoginRequest{Entrance: e.ID, Return: ret}, &lr); code != 200 {
		env.tr.t.Fatalf("route login = %d", code)
	}
	code, _, h := b.get(lr.Redirect)
	if code != 302 || h.Get("Location") == "" {
		env.tr.t.Fatalf("auth = %d %v", code, h)
	}
}

func TestRouteAccess(t *testing.T) {
	env := newRouteEnv(t)
	tr := env.tr
	e := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "app"}, 201)
	prefix := "/f/" + env.team.Slug + "/app"
	if e.URL != env.origin("app")+prefix+"/" || e.Ref != "r:"+e.ID || e.State != model.ForwardListening || e.Access.Who != model.AccessTeam || !*e.Route.StripPrefix {
		t.Fatalf("route = %+v", e)
	}

	// Team: a request without a session goes to the login page of the relay UI.
	b := newBrowser(t)
	code, _, h := b.get(e.URL + "x?q=1")
	if loc, _ := url.Parse(h.Get("Location")); code != 302 || loc.Path != "/route-login" || loc.Query().Get("entrance") != e.ID || loc.Query().Get("return") != prefix+"/x?q=1" {
		t.Fatalf("no session = %d %v", code, h)
	}
	env.login(b, env.mem.Token, e, prefix+"/x?q=1")
	code, body, h := b.get(e.URL+"x?q=1", "Cookie", "a=1")
	if code != 200 || !strings.Contains(body, "path=/x|query=q=1|") || !strings.Contains(body, "xfp="+prefix) || h.Get("X-App") != "1" {
		t.Fatalf("member = %d %q", code, body)
	}
	if strings.Contains(body, routeCookie) || !strings.Contains(body, "cookie=a=1") {
		t.Fatalf("the route cookie reached the app, or the app cookie did not: %q", body)
	}
	if sc := h.Get("Set-Cookie"); sc != "sid=1; Path="+prefix {
		t.Fatalf("app cookie = %q", sc)
	}
	var tunnels []string
	env.node.mu.Lock()
	tunnels = append(tunnels, env.node.tunnels...)
	env.node.mu.Unlock()
	if len(tunnels) == 0 || !strings.Contains(tunnels[0], "?idle=3600 user="+env.owner.User.ID) {
		t.Fatalf("tunnels = %v", tunnels)
	}

	// A stranger may not sign in.
	stranger := tr.signup("stranger@example.com")
	tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/route-logins", token: stranger.Token, in: model.RouteLoginRequest{Entrance: e.ID}})

	// Users: the change ends the old sessions; only the listed user gets in.
	env.patch(env.owner.Token, e.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessUsers, Users: []string{"cont@example.com"}}}, 200)
	if code, _, _ := b.get(e.URL); code != 302 {
		t.Fatalf("old session after the access change = %d", code)
	}
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/route-logins", token: env.mem.Token, in: model.RouteLoginRequest{Entrance: e.ID}})
	cb := newBrowser(t)
	env.login(cb, env.cont.Token, e, "")
	if code, _, _ := cb.get(e.URL); code != 200 {
		t.Fatalf("listed user = %d", code)
	}

	// Link: the secret shows once, opens a session and never reaches the app.
	le := env.patch(env.owner.Token, e.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessLink}}, 200)
	if !strings.HasPrefix(le.Access.Link, e.URL+"?knoll_link=") {
		t.Fatalf("link = %q", le.Access.Link)
	}
	var got model.Entrance
	tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+e.ID, env.owner.Token, nil, &got)
	if got.Access.Link != "" {
		t.Fatalf("the link shows again: %q", got.Access.Link)
	}
	lb := newBrowser(t)
	if code, _, _ := lb.get(e.URL); code != 403 {
		t.Fatalf("no link = %d", code)
	}
	code, _, h = lb.get(le.Access.Link)
	if code != 302 || h.Get("Location") != prefix+"/" {
		t.Fatalf("link login = %d %v", code, h)
	}
	if code, body, _ := lb.get(e.URL + "?k=v"); code != 200 || strings.Contains(body, "knoll_link") || !strings.Contains(body, "query=k=v") {
		t.Fatalf("with link session = %d %q", code, body)
	}
	if code, _, _ := newBrowser(t).get(e.URL + "?knoll_link=wrong"); code != 403 {
		t.Fatalf("wrong link = %d", code)
	}
	// New link: the old one stops working.
	nl := env.patch(env.owner.Token, e.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessLink, NewLink: true}}, 200)
	if nl.Access.Link == le.Access.Link || nl.Access.Link == "" {
		t.Fatal("no new link")
	}
	if code, _, _ := newBrowser(t).get(le.Access.Link); code != 403 {
		t.Fatalf("old link = %d", code)
	}

	// Public: needs the typed den name, then anyone gets in.
	tr.want(403, model.ErrForbidden, req{method: "PATCH", path: "/api/v1/teams/" + env.team.ID + "/entrances/" + e.ID, token: env.owner.Token,
		in: model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic}, Confirm: "shop"}})
	mode := []string{"team", "link", "public"}
	tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &mode}, nil)
	tr.want(400, model.ErrBadRequest, req{method: "PATCH", path: "/api/v1/teams/" + env.team.ID + "/entrances/" + e.ID, token: env.owner.Token,
		in: model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic}}})
	env.patch(env.owner.Token, e.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic}, Confirm: "shop"}, 200)
	if code, _, _ := newBrowser(t).get(e.URL); code != 200 {
		t.Fatalf("public = %d", code)
	}

	// IP allow list.
	env.patch(env.owner.Token, e.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic, AllowIPs: []string{"10.0.0.0/8"}}}, 200)
	if code, _, _ := newBrowser(t).get(e.URL); code != 403 {
		t.Fatalf("outside the allow list = %d", code)
	}
	env.patch(env.owner.Token, e.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic, AllowIPs: []string{"127.0.0.1"}}}, 200)
	if code, _, _ := newBrowser(t).get(e.URL); code != 200 {
		t.Fatalf("inside the allow list = %d", code)
	}

	// Expiry.
	exp := tr.clock.now().Add(time.Hour)
	env.patch(env.owner.Token, e.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic, ExpiresAt: &exp}}, 200)
	tr.clock.add(2 * time.Hour)
	if code, body, _ := newBrowser(t).get(e.URL); code != 404 || !strings.Contains(body, "This app is off") {
		t.Fatalf("expired = %d %q", code, body)
	}
	tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+e.ID, env.owner.Token, nil, &got)
	if got.State != model.ForwardStopped {
		t.Fatalf("expired state = %+v", got)
	}

	// The operator turns a mode off: the route stops.
	env.patch(env.owner.Token, e.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic}}, 200)
	mode = []string{"team", "link"}
	tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &mode}, nil)
	if code, _, _ := newBrowser(t).get(e.URL); code != 403 {
		t.Fatalf("mode off = %d", code)
	}

	// The owner loses expose.public: 403 page and state error.
	mode = []string{"team", "link", "public"}
	tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &mode}, nil)
	var rule model.Rule
	tr.call("POST", "/api/v1/teams/"+env.team.ID+"/rules", env.owner.Token, model.RuleRequest{Subject: "user:" + env.mem.User.ID,
		Resource: "den:n1/" + env.memBurr, Actions: []string{"expose.public"}, Effect: "allow"}, &rule)
	var named model.Den
	tr.call("GET", "/api/v1/nodes/n1/api/v1/dens/"+env.memBurr, env.mem.Token, nil, &named)
	pub := env.create(env.mem.Token, model.EntranceRequest{Den: env.memBurr, Name: "pub", Access: &model.EntranceAccess{Who: model.AccessPublic}, Confirm: named.Name}, 201)
	if code, _, _ := newBrowser(t).get(pub.URL); code != 200 {
		t.Fatalf("member public = %d", code)
	}
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/teams/" + env.team.ID + "/rules/" + rule.ID, token: env.owner.Token})
	if code, body, _ := newBrowser(t).get(pub.URL); code != 403 || !strings.Contains(body, "mem@example.com may no longer share this app (missing permission expose.public)") {
		t.Fatalf("owner without expose.public = %d %q", code, body)
	}
	tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+pub.ID, env.owner.Token, nil, &got)
	if got.State != model.ForwardError || !strings.Contains(got.Message, "missing permission expose.public") {
		t.Fatalf("state = %+v", got)
	}
}

func TestRouteAPIPermissions(t *testing.T) {
	env := newRouteEnv(t)
	tr := env.tr
	team := env.team.ID
	// A member may expose its own den to the team, not the den of another.
	env.create(env.mem.Token, model.EntranceRequest{Den: env.memBurr, Name: "mine"}, 201)
	var eb model.ErrorBody
	tr.call("POST", "/api/v1/teams/"+team+"/entrances", env.mem.Token, model.EntranceRequest{Kind: model.EntranceRoute, Node: "n1",
		Den: env.ownerDen, RemotePort: 8000, Name: "theirs", Mode: model.ForwardPersistent}, &eb)
	if eb.Error.Detail != model.DetailMissingPermission || eb.Error.Permission != model.ActionForward {
		t.Fatalf("other den = %+v", eb)
	}
	// Creator defaults: no public.
	tr.call("POST", "/api/v1/teams/"+team+"/entrances", env.mem.Token, model.EntranceRequest{Kind: model.EntranceRoute, Node: "n1",
		Den: env.memBurr, RemotePort: 8000, Name: "pub", Mode: model.ForwardPersistent, Access: &model.EntranceAccess{Who: model.AccessPublic}}, &eb)
	if eb.Error.Permission != model.ActionExposePublic {
		t.Fatalf("public by a member = %+v", eb)
	}
	// Public is off by default (D2c), for the owner too.
	tr.call("POST", "/api/v1/teams/"+team+"/entrances", env.owner.Token, model.EntranceRequest{Kind: model.EntranceRoute, Node: "n1",
		Den: env.shop, RemotePort: 8000, Name: "pub", Mode: model.ForwardPersistent, Access: &model.EntranceAccess{Who: model.AccessPublic}, Confirm: "shop"}, &eb)
	if eb.Error.Detail != model.DetailModeOff {
		t.Fatalf("public off = %+v", eb)
	}
	// Names are unique in the team; validation.
	env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "mine"}, 409)
	env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "Bad Name"}, 400)
	env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "x", Route: &model.RouteOptions{Rewrites: []model.PathRewrite{{Match: "("}}}}, 400)
	env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "x", Protocol: "udp"}, 400)
	// The viewer sees the routes of dens it may view, and may not change them.
	var l model.EntranceList
	tr.call("GET", "/api/v1/teams/"+team+"/entrances", env.viewer.Token, nil, &l)
	if len(l.Entrances) != 1 || l.Entrances[0].Name != "mine" {
		t.Fatalf("viewer list = %+v", l)
	}
	tr.want(403, model.ErrForbidden, req{method: "DELETE", path: "/api/v1/teams/" + team + "/entrances/" + l.Entrances[0].ID, token: env.viewer.Token})
	// The relay listener side of /api/v1/entrances.
	tr.call("GET", "/api/v1/entrances?den="+env.memBurr, env.mem.Token, nil, &l)
	if len(l.Entrances) != 1 {
		t.Fatalf("entrances = %+v", l)
	}
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/entrances/" + url.PathEscape(l.Entrances[0].Ref), token: env.mem.Token})
	tr.want(400, model.ErrBadRequest, req{method: "GET", path: "/api/v1/entrances/m:abc", token: env.mem.Token})
	// The relay info says it has routes.
	var info model.RelayInfo
	tr.call("GET", "/api/v1/relay/info", "", nil, &info)
	if info.Entrances == nil || !info.Entrances.Routes || strings.Join(info.Entrances.Modes, ",") != "connect,link,team" {
		t.Fatalf("info = %+v", info.Entrances)
	}
	// Without a routes host there are no routes.
	empty := ""
	tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{RoutesURL: &empty}, nil)
	env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "y"}, 409)
	tr.want(400, model.ErrBadRequest, req{method: "PATCH", path: "/api/v1/admin/entrances", token: env.owner.Token,
		in: model.EntranceSettingsRequest{Modes: &[]string{"everyone"}}})
	tr.want(403, "", req{method: "GET", path: "/api/v1/admin/entrances", token: env.mem.Token})
}

func TestRouteEphemeralHold(t *testing.T) {
	env := newRouteEnv(t)
	tr := env.tr
	var e model.Entrance
	tr.call("POST", "/api/v1/teams/"+env.team.ID+"/entrances", env.owner.Token, model.EntranceRequest{Kind: model.EntranceRoute, Node: "n1",
		Den: env.shop, RemotePort: 8000, Name: "tmp"}, &e)
	if e.Mode != model.ForwardEphemeral {
		t.Fatalf("mode = %q", e.Mode)
	}
	u := "ws" + strings.TrimPrefix(tr.srv.URL, "http") + "/api/v1/teams/" + env.team.ID + "/entrances/" + e.ID + "/hold"
	c, _, err := websocket.Dial(t.Context(), u, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + env.owner.Token}}})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := newBrowser(t).get(e.URL); code != 302 {
		t.Fatalf("held route = %d", code)
	}
	c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "route removed", func() bool {
		return tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+e.ID, env.owner.Token, nil, nil) == 404
	})
	if code, _, _ := newBrowser(t).get(e.URL); code != 404 {
		t.Fatal("removed route still serves")
	}
}

func TestRouteLoginFlow(t *testing.T) {
	env := newRouteEnv(t)
	tr := env.tr
	e := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "app"}, 201)
	prefix := "/f/" + env.team.Slug + "/app"
	code := func(ret string) (string, url.Values) {
		var lr model.RouteLoginResponse
		if c := tr.call("POST", "/api/v1/route-logins", env.mem.Token, model.RouteLoginRequest{Entrance: e.ID, Return: ret}, &lr); c != 200 {
			t.Fatalf("route login = %d", c)
		}
		u, _ := url.Parse(lr.Redirect)
		if lr.Name != "app" || lr.Den != env.shop || lr.Port != 8000 || !strings.HasPrefix(lr.Redirect, env.origin("app")+prefix+"/.knoll/auth?") {
			t.Fatalf("login = %+v", lr)
		}
		return lr.Redirect, u.Query()
	}
	// One time.
	redirect, q := code(prefix + "/deep?x=1")
	if q.Get("return") != prefix+"/deep?x=1" {
		t.Fatalf("return = %q", q.Get("return"))
	}
	b := newBrowser(t)
	if c, _, h := b.get(redirect); c != 302 || h.Get("Location") != prefix+"/deep?x=1" {
		t.Fatalf("first use = %d %v", c, h)
	}
	if c, _, _ := newBrowser(t).get(redirect); c != 403 {
		t.Fatalf("second use = %d", c)
	}
	// 10 minutes.
	redirect, _ = code("")
	tr.clock.add(11 * time.Minute)
	if c, _, _ := newBrowser(t).get(redirect); c != 403 {
		t.Fatalf("old code = %d", c)
	}
	// A return outside the prefix becomes the prefix.
	for _, ret := range []string{"https://evil.example/", "//evil.example/x", "/f/other/app/", prefix + "/../../x", "/\\evil"} {
		_, q := code(ret)
		if q.Get("return") != prefix+"/" {
			t.Fatalf("return %q = %q", ret, q.Get("return"))
		}
	}
	// A code of another route does not sign in here.
	other := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "other"}, 201)
	var lr model.RouteLoginResponse
	tr.call("POST", "/api/v1/route-logins", env.mem.Token, model.RouteLoginRequest{Entrance: other.ID}, &lr)
	u, _ := url.Parse(lr.Redirect)
	if c, _, _ := newBrowser(t).get(env.origin("app") + prefix + "/.knoll/auth?" + u.RawQuery); c != 403 {
		t.Fatalf("code of another route = %d", c)
	}
	// A session of one route is not a session of another.
	if c, _, _ := b.get(other.URL); c != 302 {
		t.Fatalf("session of app on other = %d", c)
	}
	// Sessions end after 30 days, also when used.
	for range 32 {
		tr.clock.add(23 * time.Hour)
		b.get(e.URL)
	}
	if c, _, _ := b.get(e.URL); c != 302 {
		t.Fatalf("session after 30 days = %d", c)
	}
}

func TestRouteOptionsThroughProxy(t *testing.T) {
	env := newRouteEnv(t)
	e := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "opt", Route: &model.RouteOptions{
		AddPrefix: "/app", HostHeader: "internal:9000", Rewrites: []model.PathRewrite{{Match: "^/app/old/", Replace: "/app/new/"}},
		RequestHeaders:  []model.HeaderOp{{Op: "set", Name: "X-Test", Value: "yes"}},
		ResponseHeaders: []model.HeaderOp{{Op: "remove", Name: "X-App"}, {Op: "add", Name: "X-Route", Value: "1"}},
	}}, 201)
	b := newBrowser(t)
	env.login(b, env.owner.Token, e, "")
	prefix := "/f/" + env.team.Slug + "/opt"
	code, body, h := b.get(e.URL + "old/x")
	if code != 200 || !strings.Contains(body, "path=/app/new/x|") || !strings.Contains(body, "host=internal:9000") || !strings.Contains(body, "xh=yes") {
		t.Fatalf("options = %d %q", code, body)
	}
	if h.Get("X-App") != "" || h.Get("X-Route") != "1" || h.Get("Set-Cookie") != "sid=1; Path="+prefix {
		t.Fatalf("response headers = %v", h)
	}
	code, _, h = b.get(e.URL + "redirect?to=" + url.QueryEscape("http://internal:9000/app/done?a=1"))
	if code != 302 || h.Get("Location") != env.origin("opt")+prefix+"/done?a=1" {
		t.Fatalf("redirect = %d %q", code, h.Get("Location"))
	}
	// WebSocket off.
	off := false
	env.patch(env.owner.Token, e.ID, model.EntrancePatch{Route: &model.RouteOptions{WebSocket: &off}}, 200)
	if code, _, _ := b.get(e.URL+"ws", "Connection", "Upgrade", "Upgrade", "websocket"); code != 403 {
		t.Fatalf("websocket off = %d", code)
	}
}

func TestRouteWebSocket(t *testing.T) {
	env := newRouteEnv(t)
	e := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "ws"}, 201)
	b := newBrowser(t)
	env.login(b, env.owner.Token, e, "")
	u, _ := url.Parse(e.URL + "ws")
	c, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(u.String(), "http"), &websocket.DialOptions{HTTPClient: b.c})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if err := c.Write(t.Context(), websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := c.Read(t.Context()); err != nil || string(data) != "hello" {
		t.Fatalf("echo = %q %v", data, err)
	}
}

func TestRouteProxyHTTPS(t *testing.T) {
	env := newRouteEnv(t)
	tls := httptest.NewUnstartedServer(testApp())
	tls.Config.ErrorLog = log.New(io.Discard, "", 0) // the wrong SNI row fails the handshake
	tls.StartTLS()
	t.Cleanup(tls.Close)
	env.node.mu.Lock()
	env.node.app = strings.TrimPrefix(tls.URL, "https://")
	env.node.mu.Unlock()
	pool := x509.NewCertPool()
	pool.AddCert(tls.Certificate())
	env.tr.rl.cfg.RouteRootCAs = pool
	public := []string{"team", "link", "public"}
	env.tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &public}, nil)
	verify := false
	rows := []struct {
		name, sni string
		noVerify  *bool
		want      int
	}{
		{"verify off", "", nil, 200},
		{"verify on, SNI in the certificate", "example.com", &verify, 200},
		{"verify on, wrong SNI", "wrong.test", &verify, 502},
	}
	for i, row := range rows {
		e := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: fmt.Sprintf("tls%d", i), Confirm: "shop",
			Access: &model.EntranceAccess{Who: model.AccessPublic},
			Route:  &model.RouteOptions{OriginScheme: "https", OriginServerName: row.sni, NoTLSVerify: row.noVerify}}, 201)
		code, body, _ := newBrowser(t).get(e.URL)
		if code != row.want {
			t.Fatalf("%s = %d %q", row.name, code, body)
		}
	}
}

func TestRouteRewrites(t *testing.T) {
	no := false
	def := func(o model.RouteOptions) model.RouteOptions {
		yes := true
		for _, p := range []**bool{&o.StripPrefix, &o.NoTLSVerify, &o.RedirectRewrite, &o.CookiePathRewrite, &o.WebSocket} {
			if *p == nil {
				*p = &yes
			}
		}
		return o
	}
	const prefix = "/f/t/app"
	paths := []struct {
		name string
		o    model.RouteOptions
		in   string
		want string
	}{
		{"strip", def(model.RouteOptions{}), "/f/t/app/a/b", "/a/b"},
		{"strip root", def(model.RouteOptions{}), "/f/t/app/", "/"},
		{"keep prefix", def(model.RouteOptions{StripPrefix: &no}), "/f/t/app/a", "/f/t/app/a"},
		{"add prefix", def(model.RouteOptions{AddPrefix: "/api/"}), "/f/t/app/v1", "/api/v1"},
		{"rewrites in order", def(model.RouteOptions{Rewrites: []model.PathRewrite{{Match: "^/a/", Replace: "/b/"}, {Match: "^/b/", Replace: "/c/"}}}), "/f/t/app/a/x", "/c/x"},
		{"rewrite after add", def(model.RouteOptions{AddPrefix: "/p", Rewrites: []model.PathRewrite{{Match: "^/p/(\\w+)$", Replace: "/q/$1/index"}}}), "/f/t/app/z", "/q/z/index"},
		{"rewrite to no slash", def(model.RouteOptions{Rewrites: []model.PathRewrite{{Match: "^/", Replace: ""}}}), "/f/t/app/z", "/z"},
	}
	for _, tt := range paths {
		if got := rewritePath(tt.o, prefix, tt.in); got != tt.want {
			t.Errorf("rewritePath %s = %q, want %q", tt.name, got, tt.want)
		}
	}
	origins := []string{"apps.example", "localhost", "localhost:8000"}
	const base = "https://apps.example"
	locs := []struct {
		name string
		o    model.RouteOptions
		in   string
		want string
	}{
		{"relative root", def(model.RouteOptions{}), "/login?x=1", "/f/t/app/login?x=1"},
		{"relative page", def(model.RouteOptions{}), "next", "next"},
		{"absolute own host", def(model.RouteOptions{}), "http://localhost:8000/a#f", base + "/f/t/app/a#f"},
		{"absolute own host no path", def(model.RouteOptions{}), "http://localhost:8000", base + "/f/t/app/"},
		{"absolute other host", def(model.RouteOptions{}), "https://accounts.example/x", "https://accounts.example/x"},
		{"add prefix removed", def(model.RouteOptions{AddPrefix: "/api"}), "/api/v1", "/f/t/app/v1"},
		{"outside add prefix", def(model.RouteOptions{AddPrefix: "/api"}), "/other", "/other"},
		{"keep prefix", def(model.RouteOptions{StripPrefix: &no}), "/f/t/app/x", "/f/t/app/x"},
		{"off", def(model.RouteOptions{RedirectRewrite: &no}), "/login", "/login"},
	}
	for _, tt := range locs {
		if got := rewriteLocation(tt.o, prefix, base, origins, tt.in); got != tt.want {
			t.Errorf("rewriteLocation %s = %q, want %q", tt.name, got, tt.want)
		}
	}
	cookies := []struct {
		name string
		o    model.RouteOptions
		in   string
		want string
	}{
		{"root path", def(model.RouteOptions{}), "a=1; Path=/; HttpOnly", "a=1; Path=/f/t/app; HttpOnly"},
		{"sub path", def(model.RouteOptions{}), "a=1; path=/x/", "a=1; Path=/f/t/app/x"},
		{"domain dropped", def(model.RouteOptions{}), "a=1; Domain=localhost; Secure", "a=1; Secure"},
		{"add prefix path", def(model.RouteOptions{AddPrefix: "/api"}), "a=1; Path=/api", "a=1; Path=/f/t/app"},
		{"root path with add prefix", def(model.RouteOptions{AddPrefix: "/api"}), "a=1; Path=/", "a=1; Path=/f/t/app"},
		{"other path with add prefix", def(model.RouteOptions{AddPrefix: "/api"}), "a=1; Path=/other", "a=1; Path=/other"},
		{"no path", def(model.RouteOptions{}), "a=1", "a=1"},
		{"off", def(model.RouteOptions{CookiePathRewrite: &no}), "a=1; Path=/; Domain=x", "a=1; Path=/"},
	}
	for _, tt := range cookies {
		if got := rewriteSetCookie(tt.o, prefix, tt.in); got != tt.want {
			t.Errorf("rewriteSetCookie %s = %q, want %q", tt.name, got, tt.want)
		}
	}
	h := http.Header{"Cookie": {"a=1; knoll_route=x; knoll_route_abc=y", "knoll_port_28100=z; b=2; knoll_fallback=w"}}
	dropCookies(h, isRelayCookie)
	if got := h.Values("Cookie"); len(got) != 1 || got[0] != "a=1; b=2" {
		t.Errorf("dropCookies = %v", got)
	}
	h = http.Header{"X-A": {"1"}}
	applyHeaderOps(h, []model.HeaderOp{{Op: "add", Name: "X-A", Value: "2"}, {Op: "set", Name: "X-B", Value: "3"}, {Op: "remove", Name: "X-C"}})
	if b, _ := json.Marshal(h); string(b) != `{"X-A":["1","2"],"X-B":["3"]}` {
		t.Errorf("applyHeaderOps = %s", b)
	}
}
