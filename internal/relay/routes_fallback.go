package relay

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
)

// fallbackCookie names the route of the last app page of the browser on the
// routes host (Path=/). Its value is a route session of that route.
const fallbackCookie = "knoll_fallback"

// fallbackOn reports whether absolute paths of the app find the route.
func fallbackOn(o model.RouteOptions) bool { return *o.StripPrefix && *o.PathFallback }

// isPageView reports whether r loads a page in a browser tab.
func isPageView(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if d := r.Header.Get("Sec-Fetch-Dest"); d != "" {
		return d == "document"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// setFallbackCookie gives the browser a fallback cookie for the route of s,
// unless its cookie names that route already.
func (rl *Relay) setFallbackCookie(w http.ResponseWriter, r *http.Request, s routeSession) {
	if c, err := r.Cookie(fallbackCookie); err == nil {
		if old, ok := rl.routeSessions.Use(c.Value, rl.cfg.Now()); ok && old.entranceID == s.entranceID && old.userID == s.userID && old.linkHash == s.linkHash {
			return
		}
	}
	rl.setSessionCookie(w, fallbackCookie, s, "/", strings.HasPrefix(rl.routesURL(), "https://"))
}

// sameRoutesOrigin reports whether origin ("https://apps.example.com") is
// the routes host.
func (rl *Relay) sameRoutesOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	routes, err := url.Parse(rl.routesURL())
	return err == nil && strings.EqualFold(u.Scheme, routes.Scheme) && hostKey(u.Scheme, u.Host) == hostKey(routes.Scheme, routes.Host)
}

// routeOfPath returns the team slug and route name of a path under
// /f/<team>/<name>/, else "".
func routeOfPath(p string) (slug, name string) {
	rest, ok := strings.CutPrefix(p, "/f/")
	if !ok {
		return "", ""
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 3 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return parts[0], parts[1]
}

// routeFallback serves an absolute path of an app outside /f/ on the shared origin (docs/routes.md, Absolute paths):
// a 307 to the route of the same-origin Referer or of the fallback cookie. A WebSocket goes to the app.
func (rl *Relay) routeFallback(w http.ResponseWriter, r *http.Request) {
	notFound := func() {
		routePage(w, http.StatusNotFound, "Not found", "This host serves Knoll routes under /f/<team>/<name>/ only.")
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		notFound()
		return
	}
	ws := isWebSocket(r)
	if ws && !rl.sameRoutesOrigin(r.Header.Get("Origin")) {
		notFound()
		return
	}
	var slug, name string
	if ref := r.Header.Get("Referer"); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || !rl.sameRoutesOrigin(u.Scheme+"://"+u.Host) {
			notFound()
			return
		}
		slug, name = routeOfPath(u.EscapedPath())
	}
	ctx := r.Context()
	var s routeSession
	token, hasSession := "", false
	if c, err := r.Cookie(fallbackCookie); err == nil {
		token = c.Value
		s, hasSession = rl.routeSessions.Use(token, rl.cfg.Now())
	}
	var team teamRow
	var e entranceRow
	var err error
	switch {
	case name != "":
		team, e, err = rl.routeNamed(ctx, slug, name)
	case hasSession:
		if e, err = rl.entranceByID(ctx, s.entranceID); err == nil {
			team, err = rl.store.team(ctx, e.TeamID)
		}
	default:
		notFound()
		return
	}
	if errors.Is(err, errNotFound) {
		notFound()
		return
	}
	if err != nil {
		rl.log.Error("route fallback lookup failed", "err", err)
		routePage(w, http.StatusInternalServerError, "Error", "The relay could not read this route.")
		return
	}
	opts := entrance.RouteDefaults(&e.Options)
	if e.Kind != model.EntranceRoute || !fallbackOn(opts) {
		notFound()
		return
	}
	sc := scopeOf(rl.routesSpec(), team, e)
	prefix := sc.prefix
	if !ws {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Vary", "Referer, Cookie")
		target := prefix + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	if !rl.liveRoute(w, ctx, team, e, nil) {
		return
	}
	if _, ok, err := rl.sessionFor(ctx, token, e, team); err != nil || !ok {
		routePage(w, http.StatusForbidden, "Open the app page again", "This connection needs the page of its app first.")
		return
	}
	rl.passRoute(w, r, e, opts, sc)
}
