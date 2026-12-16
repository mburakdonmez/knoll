package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
)

// Route login numbers (plan C3).
const (
	routeCodeTTL     = 10 * time.Minute    // relay.LoginTokenTTL
	routeSessionIdle = 24 * time.Hour      // portlink.Idle
	routeSessionMax  = 30 * 24 * time.Hour // SessionTTL
	routeCookie      = "knoll_route"
	routeLinkParam   = "knoll_link"
	routeAuthPath    = ".knoll/auth"
)

// routeCode is a one-time route login code.
type routeCode struct {
	entranceID, userID string
}

// routeSession is a signed-in route visitor: a user (team, users) or the
// holder of the secret link (userID "", linkHash set).
type routeSession struct {
	entranceID, userID, linkHash string
	created                      time.Time
}

// dropSessions ends the route sessions and codes of an entrance.
func (rl *Relay) dropSessions(id string) {
	rl.routeSessions.Drop(func(s routeSession) bool { return s.entranceID == id })
	rl.routeCodes.Drop(func(c routeCode) bool { return c.entranceID == id })
}

// IsRoutesHost reports whether host (a request Host) is on the routes host:
// the shared origin, a route host of the wildcard or its bare domain, or a
// port of the range.
func (rl *Relay) IsRoutesHost(host string) bool {
	_, _, ok := rl.routesSpec().match(host)
	return ok
}

// RoutesRedirect serves /f/ on the main host: a 308 to the address of the
// route, or 404 when the relay has no routes.
func (rl *Relay) RoutesRedirect(w http.ResponseWriter, r *http.Request) {
	switch s := rl.routesSpec(); s.mode {
	case "":
		routePage(w, http.StatusNotFound, "This relay has no routes host", "The relay operator sets one with --routes-url.")
	case routesShared:
		http.Redirect(w, r, s.String()+r.URL.RequestURI(), http.StatusPermanentRedirect)
	default:
		rl.redirectToOrigin(w, r, s)
	}
}

// RoutesHandler serves the routes host: the routes only, never the UI or
// the API.
func (rl *Relay) RoutesHandler() http.Handler {
	shared := http.NewServeMux()
	shared.HandleFunc("/f/{team}/{name}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.EscapedPath()+"/", http.StatusPermanentRedirect)
	})
	shared.HandleFunc("/f/{team}/{name}/{rest...}", rl.serveRoute)
	shared.HandleFunc("/", rl.routeFallback)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := rl.routesSpec()
		if p, ok := r.Context().Value(routePortKey{}).(int); ok {
			if !s.inRange(p) {
				routePage(w, http.StatusNotFound, "Not found", "This port serves no app.")
				return
			}
			rl.serveOwnOrigin(w, r, s, "", p)
			return
		}
		label, port, ok := s.match(r.Host)
		switch {
		case !ok:
			routePage(w, http.StatusNotFound, "Not found", "This host serves Knoll routes only.")
		case s.mode == routesShared:
			if isServiceWorker(r) {
				refuseServiceWorker(w)
				return
			}
			shared.ServeHTTP(w, r)
		case label == "" && port == 0:
			rl.redirectToOrigin(w, r, s)
		default:
			rl.serveOwnOrigin(w, r, s, label, port)
		}
	})
}

// routePage writes a short HTML page. The sandbox gives it an opaque origin:
// a route cannot read the cookies of another path through it.
func routePage(w http.ResponseWriter, status int, title, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>%s</title>`+
		`<body style="font-family:system-ui,sans-serif;max-width:36rem;margin:4rem auto;padding:0 1rem">`+
		`<h1 style="font-size:1.4rem">%s</h1><p>%s</p></body>`, html.EscapeString(title), html.EscapeString(title), html.EscapeString(text))
}

// mainURL is the base URL of the relay UI.
func (rl *Relay) mainURL() string {
	if rl.cfg.PublicURL != "" {
		return rl.cfg.PublicURL
	}
	return rl.cfg.LocalURL
}

// safeReturn keeps ret when it is a path under prefix, else prefix + "/".
func safeReturn(prefix, ret string) string {
	u, err := url.Parse(ret)
	if err != nil || u.Scheme != "" || u.Host != "" || strings.HasPrefix(ret, "//") || strings.Contains(ret, "\\") ||
		!strings.HasPrefix(u.Path, prefix+"/") || strings.Contains(u.Path, "/../") || strings.HasSuffix(u.Path, "/..") {
		return prefix + "/"
	}
	return ret
}

// routeNamed finds the route name of the team slug. A missing team or
// entrance is errNotFound.
func (rl *Relay) routeNamed(ctx context.Context, slug, name string) (teamRow, entranceRow, error) {
	team, err := rl.store.teamBySlug(ctx, slug)
	if err != nil {
		return team, entranceRow{}, err
	}
	e, err := rl.entranceNamed(ctx, team.ID, name)
	return team, e, err
}

// liveRoute answers the page of a route lookup error, or of a route that
// is off, expired, turned off by the operator, or whose owner may no longer
// share it. It returns false then.
func (rl *Relay) liveRoute(w http.ResponseWriter, ctx context.Context, team teamRow, e entranceRow, err error) bool {
	if err != nil && !errors.Is(err, errNotFound) {
		rl.log.Error("route lookup failed", "err", err)
		routePage(w, http.StatusInternalServerError, "Error", "The relay could not read this route.")
		return false
	}
	now := rl.cfg.Now()
	if err != nil || e.Kind != model.EntranceRoute || !e.Running || e.Access.ExpiresAt != nil && !now.Before(*e.Access.ExpiresAt) {
		routePage(w, http.StatusNotFound, "This app is off", "Ask the person who shared it to start it again.")
		return false
	}
	if !rl.modeAllowed(e.Kind, e.Access.Who) {
		routePage(w, http.StatusForbidden, "This app is off", modeOffMessage(e.Kind, e.Access.Who)+".")
		return false
	}
	if off, err := rl.routesOff(ctx); err != nil || off != "" {
		if err != nil {
			rl.log.Error("route check failed", "err", err)
			off = "the relay could not check this route"
		}
		routePage(w, http.StatusForbidden, "This app is off", strings.ToUpper(off[:1])+off[1:]+".")
		return false
	}
	if rl.noOwnerCheck {
		return true
	}
	msg, err := rl.ownerMay(ctx, e, team)
	if err != nil {
		rl.log.Error("route owner check failed", "err", err)
		routePage(w, http.StatusInternalServerError, "Error", "The relay could not check this route.")
		return false
	}
	rl.runOf(e.ID).setError(msg)
	if msg != "" {
		routePage(w, http.StatusForbidden, "This app is off", msg+".")
		return false
	}
	return true
}

// serveRoute serves one request of a route on the shared origin (plan S4,
// request path).
func (rl *Relay) serveRoute(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	team, e, err := rl.routeNamed(ctx, r.PathValue("team"), r.PathValue("name"))
	if !rl.liveRoute(w, ctx, team, e, err) {
		return
	}
	rl.serveRouteIn(w, r, team, e, scopeOf(rl.routesSpec(), team, e), r.PathValue("rest"))
}

// serveRouteIn serves the path rest under the prefix of a live route.
func (rl *Relay) serveRouteIn(w http.ResponseWriter, r *http.Request, team teamRow, e entranceRow, sc routeScope, rest string) {
	ctx := r.Context()
	if foreignRequest(r, sc.origin, e.Access.Who != model.AccessPublic) {
		routePage(w, http.StatusForbidden, "Not allowed", "This app takes requests from its own pages only.")
		return
	}
	if rest == routeAuthPath {
		rl.routeAuth(w, r, e, sc)
		return
	}
	if e.Access.Who == model.AccessLink && r.URL.Query().Has(routeLinkParam) {
		rl.routeLinkLogin(w, r, e, sc)
		return
	}
	s, ok, err := rl.routeVisitor(ctx, r, e, team, sc)
	if err != nil {
		rl.log.Error("route session check failed", "err", err)
		routePage(w, http.StatusInternalServerError, "Error", "The relay could not check your session.")
		return
	}
	if !ok {
		if e.Access.Who == model.AccessLink {
			routePage(w, http.StatusForbidden, "This app needs its link", "Open the link that you got for this app.")
			return
		}
		login := rl.mainURL() + "/route-login?" + url.Values{"entrance": {e.ID}, "return": {r.URL.RequestURI()}}.Encode()
		http.Redirect(w, r, login, http.StatusFound)
		return
	}
	opts := routeOptions(e)
	if sc.mode == routesShared && fallbackOn(opts) && isPageView(r) {
		rl.setFallbackCookie(w, r, s)
	}
	newOnOrigin(w, r, e, sc)
	rl.passRoute(w, r, e, opts, sc)
}

// routeOptions are the options of route e with the defaults.
func routeOptions(e entranceRow) model.RouteOptions { return entrance.RouteDefaults(&e.Options) }

// passRoute sends a signed-in request to the app of e: the IP allow list,
// the WebSocket option and the team limits apply.
func (rl *Relay) passRoute(w http.ResponseWriter, r *http.Request, e entranceRow, opts model.RouteOptions, sc routeScope) {
	if !entrance.IPAllowed(e.Access.AllowIPs, clientIP(r)) {
		routePage(w, http.StatusForbidden, "Not allowed", "This app does not accept connections from your address.")
		return
	}
	if !*opts.WebSocket && isWebSocket(r) {
		routePage(w, http.StatusForbidden, "No WebSockets", "This app does not accept WebSocket connections.")
		return
	}
	run := rl.runOf(e.ID)
	w, done, ok := rl.limitRoute(w, r, e, run)
	if !ok {
		return
	}
	defer done()
	rl.touchIdleExpiry(r.Context(), e)
	rl.proxyRoute(w, r, e, run, opts, sc)
}

// ownerMay checks that the creator of e may still share it: an enabled
// member with forward and the expose action of the Who on the den. It
// returns the reason when not.
func (rl *Relay) ownerMay(ctx context.Context, e entranceRow, team teamRow) (string, error) {
	u, err := rl.store.userByID(ctx, e.CreatedBy)
	if errors.Is(err, errNotFound) {
		return "the owner of this app is gone", nil
	}
	if err != nil {
		return "", err
	}
	action := exposeAction(e.Kind, e.Access.Who)
	refuse := fmt.Sprintf("%s may no longer share this app (missing permission %s)", u.Email, action)
	if u.Disabled {
		return refuse, nil
	}
	m, err := rl.store.memberOf(ctx, u.ID, team.ID)
	if errors.Is(err, errNotFound) {
		return refuse, nil
	}
	if err != nil {
		return "", err
	}
	tc := &teamCaller{caller: &caller{user: u}, membership: m}
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		return "", err
	}
	n, err := rl.store.node(ctx, team.ID, e.NodeID)
	if errors.Is(err, errNotFound) {
		return "the node of this app is gone", nil
	}
	if err != nil {
		return "", err
	}
	meta, err := rl.store.denMeta(ctx, team.ID, n.NodeID, e.DenID)
	if err != nil && !errors.Is(err, errNotFound) {
		return "", err
	}
	res := denResource(n, e.DenID, meta)
	if !acc.can(res, model.ActionForward) {
		return fmt.Sprintf("%s may no longer share this app (missing permission %s)", u.Email, model.ActionForward), nil
	}
	if !acc.can(res, action) {
		return refuse, nil
	}
	return "", nil
}

// routeVisitor checks the route cookie for e. A public route takes everyone.
func (rl *Relay) routeVisitor(ctx context.Context, r *http.Request, e entranceRow, team teamRow, sc routeScope) (routeSession, bool, error) {
	if e.Access.Who == model.AccessPublic {
		return routeSession{entranceID: e.ID, created: rl.cfg.Now()}, true, nil
	}
	c, err := r.Cookie(sc.cookie)
	if err != nil {
		return routeSession{}, false, nil
	}
	return rl.sessionFor(ctx, c.Value, e, team)
}

// sessionFor checks the route session token for e.
func (rl *Relay) sessionFor(ctx context.Context, token string, e entranceRow, team teamRow) (routeSession, bool, error) {
	now := rl.cfg.Now()
	s, ok := rl.routeSessions.Use(token, now)
	if !ok || s.entranceID != e.ID || now.Sub(s.created) > routeSessionMax {
		return s, false, nil
	}
	switch {
	case e.Access.Who == model.AccessPublic:
		return s, true, nil
	case e.Access.Who == model.AccessLink:
		return s, s.userID == "" && s.linkHash != "" && s.linkHash == e.LinkHash, nil
	case s.userID == "":
		return s, false, nil
	}
	ok, err := rl.mayVisit(ctx, s.userID, e, team)
	return s, ok, err
}

// mayVisit reports whether userID passes the Who team or users of e.
func (rl *Relay) mayVisit(ctx context.Context, userID string, e entranceRow, team teamRow) (bool, error) {
	u, err := rl.store.userByID(ctx, userID)
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	if err != nil || u.Disabled {
		return false, err
	}
	m, err := rl.store.memberOf(ctx, userID, team.ID)
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch e.Access.Who {
	case model.AccessTeam:
		return true, nil
	case model.AccessUsers:
		if slices.Contains(e.Access.Users, userID) {
			return true, nil
		}
		for _, g := range m.Groups {
			if slices.Contains(e.Access.Groups, g) {
				return true, nil
			}
		}
	}
	return false, nil
}

// setRouteCookie starts a route session and sets its cookie. The cookie has
// no Domain: only the host of the route gets it.
func (rl *Relay) setRouteCookie(w http.ResponseWriter, s routeSession, sc routeScope) {
	rl.setSessionCookie(w, sc.cookie, s, sc.cookiePath, strings.HasPrefix(sc.origin, "https://"))
}

// setSessionCookie starts a route session and sets it as cookie name at path.
func (rl *Relay) setSessionCookie(w http.ResponseWriter, name string, s routeSession, path string, secure bool) {
	tok, _ := rl.routeSessions.Mint(randomHex(16), s, rl.cfg.Now())
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: tok, Path: path, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure,
	})
}

// routeAuth serves /.knoll/auth?code=&return=: the end of a route login.
func (rl *Relay) routeAuth(w http.ResponseWriter, r *http.Request, e entranceRow, sc routeScope) {
	q := r.URL.Query()
	g, ok := rl.routeCodes.Take(q.Get("code"), rl.cfg.Now())
	if !ok || g.entranceID != e.ID {
		routePage(w, http.StatusForbidden, "This sign-in link expired", "Open the app again to sign in.")
		return
	}
	rl.setRouteCookie(w, routeSession{entranceID: e.ID, userID: g.userID, created: rl.cfg.Now()}, sc)
	http.Redirect(w, r, safeReturn(sc.prefix, q.Get("return")), http.StatusFound)
}

// routeLinkLogin takes ?knoll_link=<secret>: a session for the link
// holder, then the same URL without the parameter.
func (rl *Relay) routeLinkLogin(w http.ResponseWriter, r *http.Request, e entranceRow, sc routeScope) {
	q := r.URL.Query()
	secret := q.Get(routeLinkParam)
	if e.LinkHash == "" || hashToken(secret) != e.LinkHash {
		routePage(w, http.StatusForbidden, "This link is not valid", "Ask the person who shared the app for a new link.")
		return
	}
	rl.setRouteCookie(w, routeSession{entranceID: e.ID, linkHash: e.LinkHash, created: rl.cfg.Now()}, sc)
	q.Del(routeLinkParam)
	u := *r.URL
	u.RawQuery = q.Encode()
	http.Redirect(w, r, safeReturn(sc.prefix, u.RequestURI()), http.StatusFound)
}

// handleRouteLogin is POST /api/v1/route-logins: a one-time code that signs
// the caller in to a route with Who team or users.
func (rl *Relay) handleRouteLogin(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.RouteLoginRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	e, err := rl.entranceByID(ctx, req.Entrance)
	if err != nil {
		rl.fail(w, err, "no such app")
		return
	}
	m, err := rl.store.memberOf(ctx, c.user.ID, e.TeamID)
	if c.tokenTeam != "" && c.tokenTeam != e.TeamID {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no such app")
		return
	}
	off, err := rl.routesOff(ctx)
	if err != nil {
		rl.internal(w, err)
		return
	}
	spec := rl.routesSpec()
	sc := scopeOf(spec, m.Team, e)
	switch {
	case e.Access.Who != model.AccessTeam && e.Access.Who != model.AccessUsers:
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "this app needs no sign-in")
		return
	case off != "":
		writeError(w, http.StatusConflict, model.ErrConflict, off)
		return
	case sc.origin == "":
		writeError(w, http.StatusConflict, model.ErrConflict, noRoutePort(spec))
		return
	case !e.Running:
		writeError(w, http.StatusConflict, model.ErrConflict, "this app is off")
		return
	}
	ok, err := rl.mayVisit(ctx, c.user.ID, e, m.Team)
	if err != nil {
		rl.internal(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "this app is shared with other people of the team only")
		return
	}
	ret := safeReturn(sc.prefix, req.Return)
	code, _ := rl.routeCodes.Mint(randomHex(16), routeCode{entranceID: e.ID, userID: c.user.ID}, rl.cfg.Now())
	redirect := sc.origin + sc.prefix + "/" + routeAuthPath + "?" + url.Values{"code": {code}, "return": {ret}}.Encode()
	writeJSON(w, http.StatusOK, model.RouteLoginResponse{Redirect: redirect, Name: e.Name, Den: e.DenID, Port: e.Port, TeamName: m.Team.Name})
}

// countingBody counts the bytes the app reads of the request body.
type countingBody struct {
	io.ReadCloser
	r *entranceRun
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.r.bytesIn.Add(int64(n))
	return n, err
}

// countingWriter counts the bytes of the response body.
type countingWriter struct {
	http.ResponseWriter
	r *entranceRun
}

func (c countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.r.bytesOut.Add(int64(n))
	return n, err
}

// Unwrap lets http.ResponseController reach Flush and Hijack (WebSockets).
func (c countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// routeTransport is the transport of e: every connection is a port tunnel
// to the node over its link, with TLS for an https origin.
func (rl *Relay) routeTransport(e entranceRow, run *entranceRun, opts model.RouteOptions) *http.Transport {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.transport != nil {
		return run.transport
	}
	connect := time.Duration(opts.ConnectTimeoutSec) * time.Second
	dial := func(ctx context.Context) (net.Conn, error) {
		l := rl.getLink(nodeKey{team: e.TeamID, node: e.NodeID})
		if l == nil {
			return nil, errors.New("node is offline")
		}
		ctx, cancel := context.WithTimeout(ctx, connect)
		defer cancel()
		h := http.Header{}
		setNodeHeaders(h, e.CreatedBy, e.TeamID)
		h.Set(model.HeaderClient, "route")
		u := fmt.Sprintf("ws://node/api/v1/dens/%s/ports/%d/tunnel?idle=%d", url.PathEscape(e.DenID), e.Port, opts.IdleTimeoutSec)
		return apiclient.DialPortURL(ctx, &http.Client{Transport: l.transport}, u, h)
	}
	t := &http.Transport{
		DialContext:         func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
	}
	if opts.OriginScheme == "https" {
		sni := opts.OriginServerName
		if sni == "" {
			sni = "localhost"
		}
		t.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := dial(ctx)
			if err != nil {
				return nil, err
			}
			tc := tls.Client(c, &tls.Config{ServerName: sni, InsecureSkipVerify: *opts.NoTLSVerify, RootCAs: rl.cfg.RouteRootCAs, NextProtos: []string{"http/1.1"}})
			hctx, cancel := context.WithTimeout(ctx, connect)
			defer cancel()
			if err := tc.HandshakeContext(hctx); err != nil {
				c.Close()
				return nil, err
			}
			return tc, nil
		}
	}
	run.transport = t
	return t
}

// proxyRoute sends the request to the app.
func (rl *Relay) proxyRoute(w http.ResponseWriter, r *http.Request, e entranceRow, run *entranceRun, opts model.RouteOptions, sc routeScope) {
	run.inflight.Add(1)
	defer run.inflight.Add(-1)
	prefix := sc.prefix
	proto := "http"
	if strings.HasPrefix(sc.origin, "https://") {
		proto = "https"
	}
	host := opts.HostHeader
	if host == "" {
		host = r.Host
	}
	origins := []string{host, "localhost", "127.0.0.1", "localhost:" + strconv.Itoa(e.Port), "127.0.0.1:" + strconv.Itoa(e.Port)}
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = countingBody{ReadCloser: r.Body, r: run}
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = opts.OriginScheme
			pr.Out.URL.Host = "origin"
			pr.Out.URL.Path = rewritePath(opts, prefix, pr.In.URL.Path)
			pr.Out.URL.RawPath = ""
			if q := pr.In.URL.Query(); q.Has(routeLinkParam) {
				q.Del(routeLinkParam)
				pr.Out.URL.RawQuery = q.Encode()
			}
			dropCookies(pr.Out.Header, isRelayCookie)
			pr.SetXForwarded()
			pr.Out.Header.Set("X-Forwarded-For", clientIP(pr.In))
			pr.Out.Header.Set("X-Forwarded-Proto", proto)
			if *opts.StripPrefix {
				pr.Out.Header.Set("X-Forwarded-Prefix", prefix)
			}
			pr.Out.Host = host
			applyHeaderOps(pr.Out.Header, opts.RequestHeaders)
		},
		Transport:     rl.routeTransport(e, run, opts),
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			h := resp.Header
			if loc := h.Get("Location"); loc != "" {
				h.Set("Location", rewriteLocation(opts, prefix, sc.origin, origins, loc))
			}
			applyHeaderOps(h, opts.ResponseHeaders) // before the filters below: an op may not set a relay cookie (H1)
			if cs := h.Values("Set-Cookie"); len(cs) > 0 {
				out := make([]string, 0, len(cs))
				for _, c := range cs {
					if isRelayCookie(setCookieName(c)) {
						continue
					}
					c = rewriteSetCookie(opts, prefix, c)
					if sc.mode == routesPorts {
						c = cookieUnder(prefix, c) // cookies do not keep ports apart: the path does
					}
					out = append(out, c)
				}
				h["Set-Cookie"] = out
			}
			if sc.noServiceWorker() {
				h.Del("Service-Worker-Allowed")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return
			}
			rl.log.Debug("route to app failed", "entrance", e.ID, "err", err)
			msg := "The app did not answer. Check that it runs and listens on port " + strconv.Itoa(e.Port) + "."
			var ae *apiclient.Error
			if errors.As(err, &ae) {
				msg = ae.Message
			}
			routePage(w, http.StatusBadGateway, "The app did not answer", msg)
		},
	}
	rp.ServeHTTP(countingWriter{ResponseWriter: w, r: run}, r)
}
