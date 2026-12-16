package relay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Forms of the routes URL. Each route needs its own origin, so one route cannot read another (docs/routes.md, Addresses).
const (
	routesShared   = "shared"
	routesWildcard = "wildcard"
	routesPorts    = "ports"
)

// routesSpec is a parsed routes URL. The zero value is "no routes".
type routesSpec struct {
	mode     string
	scheme   string
	hostport string // shared and wildcard: host[:port], lower case (wildcard: the domain after "*.")
	host     string // ports: the host name, lower case
	lo, hi   int    // ports: the range
}

var portRangeRE = regexp.MustCompile(`^(.+):([0-9]+-[0-9]+)$`)

// parseRoutesURL reads http(s)://host[:port], http(s)://*.domain[:port] or
// http(s)://host:a-b.
func parseRoutesURL(raw string) (routesSpec, error) {
	bad := fmt.Errorf("routes URL %q: want http(s)://host[:port], http(s)://*.domain[:port] (a host for each route) or http(s)://host:a-b (a port for each route)", raw)
	scheme, rest, ok := strings.Cut(raw, "://")
	scheme = strings.ToLower(scheme)
	rest = strings.TrimSuffix(rest, "/")
	if !ok || (scheme != "http" && scheme != "https") || rest == "" || strings.ContainsAny(rest, "/?#@\\ ") {
		return routesSpec{}, bad
	}
	s := routesSpec{mode: routesShared, scheme: scheme}
	if m := portRangeRE.FindStringSubmatch(rest); m != nil {
		lo, hi, err := parsePortRange(m[2])
		if err != nil {
			return routesSpec{}, fmt.Errorf("routes URL %q: %w", raw, err)
		}
		s.mode, s.lo, s.hi, rest = routesPorts, lo, hi, m[1]
	}
	if d, ok := strings.CutPrefix(rest, "*."); ok {
		if s.mode == routesPorts {
			return routesSpec{}, bad
		}
		s.mode, rest = routesWildcard, d
	}
	u, err := url.Parse(scheme + "://" + rest)
	if err != nil || u.Hostname() == "" || strings.Contains(rest, "*") || u.Path != "" || u.RawQuery != "" || u.User != nil {
		return routesSpec{}, bad
	}
	if s.mode == routesWildcard && !strings.Contains(u.Hostname(), ".") && u.Hostname() != "localhost" {
		return routesSpec{}, fmt.Errorf("routes URL %q: the wildcard needs a domain, like https://*.apps.example.com", raw)
	}
	if s.mode == routesPorts {
		s.host = strings.ToLower(u.Hostname())
	} else {
		s.hostport = strings.ToLower(u.Host)
	}
	return s, nil
}

// String is the normal form of s.
func (s routesSpec) String() string {
	switch s.mode {
	case routesWildcard:
		return s.scheme + "://*." + s.hostport
	case routesPorts:
		return s.scheme + "://" + net.JoinHostPort(s.host, strconv.Itoa(s.lo)+"-"+strconv.Itoa(s.hi))
	case routesShared:
		return s.scheme + "://" + s.hostport
	}
	return ""
}

// routesSpec is the routes URL that applies now.
func (rl *Relay) routesSpec() routesSpec {
	s, _ := parseRoutesURL(rl.routesURL()) // validated when set
	return s
}

var idLabelRE = regexp.MustCompile(`^re-[0-9a-f]{12}$`)

// routeLabel is the host label of route e on a wildcard domain:
// <name>--<team>, or re-<id> when that does not fit one DNS label.
func routeLabel(e entranceRow, slug string) string {
	l := e.Name + "--" + slug
	if len(l) <= 63 && !strings.Contains(e.Name, "--") && !strings.Contains(slug, "--") &&
		!strings.HasPrefix(e.Name, "-") && !strings.HasSuffix(e.Name, "-") && !strings.HasSuffix(slug, "-") {
		return l
	}
	return strings.Replace(e.ID, "_", "-", 1)
}

// isRouteLabel reports whether label can name a route.
func isRouteLabel(label string) bool {
	return strings.Contains(label, "--") || idLabelRE.MatchString(label)
}

// origin is the origin of route e of the team slug, or "" when it has none
// (a route without a port in port mode).
func (s routesSpec) origin(e entranceRow, slug string) string {
	switch s.mode {
	case routesWildcard:
		return s.scheme + "://" + routeLabel(e, slug) + "." + s.hostport
	case routesPorts:
		if !s.inRange(e.RelayPort) {
			return ""
		}
		return s.scheme + "://" + net.JoinHostPort(s.host, strconv.Itoa(e.RelayPort))
	case routesShared:
		return s.scheme + "://" + s.hostport
	}
	return ""
}

func (s routesSpec) inRange(p int) bool { return s.mode == routesPorts && p >= s.lo && p <= s.hi }

// match reports whether host (a request Host) is on the routes host, with
// the route label (wildcard) or port (ports) it names. Both are empty for
// the shared origin and for the bare domain of a wildcard.
func (s routesSpec) match(host string) (label string, port int, ok bool) {
	hk := hostKey(s.scheme, host)
	switch s.mode {
	case routesShared:
		return "", 0, hk == hostKey(s.scheme, s.hostport)
	case routesWildcard:
		dom := hostKey(s.scheme, s.hostport)
		if hk == dom {
			return "", 0, true
		}
		label, ok := strings.CutSuffix(hk, "."+dom)
		if !ok || strings.Contains(label, ".") || !isRouteLabel(label) {
			return "", 0, false
		}
		return label, 0, true
	case routesPorts:
		h, p, err := net.SplitHostPort(host)
		n, perr := strconv.Atoi(p)
		if err != nil || perr != nil || !strings.EqualFold(h, s.host) || !s.inRange(n) {
			return "", 0, false
		}
		return "", n, true
	}
	return "", 0, false
}

// checkRoutesURL validates a routes URL and returns its normal form. No
// route may have the origin of the relay UI (D1).
func checkRoutesURL(raw, publicURL string) (string, error) {
	s, err := parseRoutesURL(raw)
	if err != nil {
		return "", err
	}
	if p, err := url.Parse(publicURL); publicURL != "" && err == nil && strings.EqualFold(p.Scheme, s.scheme) {
		if _, _, ok := s.match(p.Host); ok {
			return "", fmt.Errorf("routes URL %q must not include the public URL: an app on the UI origin could read the sessions of the UI", raw)
		}
	}
	return s.String(), nil
}

// checkRouteRanges refuses a port range of routes that overlaps the relay ports.
func checkRouteRanges(routes, relayPorts string) error {
	s, _ := parseRoutesURL(routes)
	lo, hi, err := parsePortRange(relayPorts)
	if err != nil || s.mode != routesPorts || lo == 0 || hi < s.lo || lo > s.hi {
		return err
	}
	return fmt.Errorf("the ports of the routes URL (%d-%d) and the relay ports (%d-%d) must not overlap", s.lo, s.hi, lo, hi)
}

// routeScope is where a route lives in the browser.
type routeScope struct {
	origin     string // "https://shop--acme.apps.example.com"; "" when the route has no address
	prefix     string // "/f/acme/shop"
	cookie     string // the name of the route session cookie
	cookiePath string
	mode       string // routesShared, routesWildcard, routesPorts
}

// scopeOf is the scope of route e of team in s. On an own origin, the
// session cookie has Path=/ (WebSockets of absolute paths), and a name of
// its own: cookies do not keep ports apart.
func scopeOf(s routesSpec, team teamRow, e entranceRow) routeScope {
	sc := routeScope{origin: s.origin(e, team.Slug), prefix: routePrefix(team.Slug, e.Name), mode: s.mode}
	if s.mode == routesShared {
		sc.cookie, sc.cookiePath = routeCookie, sc.prefix+"/"
	} else {
		sc.cookie, sc.cookiePath = routeCookie+"_"+strings.TrimPrefix(e.ID, "re_"), "/"
	}
	return sc
}

// noServiceWorker reports whether the scope refuses service workers: on a
// shared origin one would see every route, and a port goes to another
// route after a delete.
func (sc routeScope) noServiceWorker() bool { return sc.mode != routesWildcard }

// isRelayCookie reports whether name is a cookie of the relay. The app never
// gets it, and may not set it.
func isRelayCookie(name string) bool {
	return name == routeCookie || name == fallbackCookie || name == originCookie ||
		strings.HasPrefix(name, routeCookie+"_") || strings.HasPrefix(name, portCookie+"_")
}

// The route that the browser last opened on a port (portCookie_<port>) or a wildcard host (originCookie).
const (
	portCookie   = "knoll_port"
	originCookie = "knoll_origin"
)

// isServiceWorker reports whether r fetches a service worker script.
func isServiceWorker(r *http.Request) bool { return r.Header.Get("Service-Worker") != "" }

// refuseServiceWorker answers the script request of a service worker.
func refuseServiceWorker(w http.ResponseWriter) {
	routePage(w, http.StatusForbidden, "No service workers", "Apps on this address cannot install a service worker.")
}

// sharedRoutesOff is why routes on a shared origin are off: the relay has
// more than one team. "" when they may run.
func (rl *Relay) sharedRoutesOff(ctx context.Context) (string, error) {
	var n int
	if err := rl.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM teams`).Scan(&n); err != nil || n <= 1 {
		return "", err
	}
	return sharedRoutesOffMsg, nil
}

const sharedRoutesOffMsg = "this relay serves all routes on one address, and it has more than one team: " +
	"the relay operator must give each route its own address with --routes-url https://*.<domain> or https://<host>:<from>-<to>"

// routesOff is why the routes of the relay cannot run now, or "".
func (rl *Relay) routesOff(ctx context.Context) (string, error) {
	switch rl.routesSpec().mode {
	case "":
		return noRoutesHost, nil
	case routesShared:
		return rl.sharedRoutesOff(ctx)
	}
	return "", nil
}

// routeOfHost finds the route of an own origin: the label of a wildcard
// host, or a port.
func (rl *Relay) routeOfHost(ctx context.Context, s routesSpec, label string, port int) (teamRow, entranceRow, error) {
	var team teamRow
	var e entranceRow
	var err error
	switch {
	case port != 0:
		if e, err = rl.routeByPort(ctx, port); err == nil {
			team, err = rl.store.team(ctx, e.TeamID)
		}
	case strings.Contains(label, "--"):
		name, slug, _ := strings.Cut(label, "--")
		team, e, err = rl.routeNamed(ctx, slug, name)
	case idLabelRE.MatchString(label):
		if e, err = rl.entranceByID(ctx, "re_"+strings.TrimPrefix(label, "re-")); err == nil {
			team, err = rl.store.team(ctx, e.TeamID)
		}
	default:
		err = errNotFound
	}
	if err == nil && (e.Kind != model.EntranceRoute || label != "" && routeLabel(e, team.Slug) != label) {
		err = errNotFound
	}
	return team, e, err
}

// routeByPort finds the route with port p, in memory or relay.db.
func (rl *Relay) routeByPort(ctx context.Context, p int) (entranceRow, error) {
	rl.entr.mu.Lock()
	for _, e := range rl.entr.mem {
		if e.Kind == model.EntranceRoute && e.RelayPort == p {
			cp := *e
			rl.entr.mu.Unlock()
			return cp, nil
		}
	}
	rl.entr.mu.Unlock()
	return scanEntrance(rl.store.db.QueryRowContext(ctx, `SELECT `+entranceCols+` FROM entrances WHERE kind = ? AND relay_port = ?`, model.EntranceRoute, p))
}

// routeOrigin is the origin of route e now, or "".
func (rl *Relay) routeOrigin(ctx context.Context, e entranceRow) string {
	team, err := rl.store.team(ctx, e.TeamID)
	if err != nil {
		return ""
	}
	return rl.routesSpec().origin(e, team.Slug)
}

// redirectToOrigin sends a link of the shared form (/f/<team>/<name>/...) to
// the own origin of the route.
func (rl *Relay) redirectToOrigin(w http.ResponseWriter, r *http.Request, s routesSpec) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/f/"), "/", 3)
	if !strings.HasPrefix(r.URL.Path, "/f/") || len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		routePage(w, http.StatusNotFound, "Not found", "Each app of this relay has its own address.")
		return
	}
	ctx := r.Context()
	team, e, err := rl.routeNamed(ctx, parts[0], parts[1])
	if err != nil && !errors.Is(err, errNotFound) {
		rl.log.Error("route lookup failed", "err", err)
		routePage(w, http.StatusInternalServerError, "Error", "The relay could not read this route.")
		return
	}
	origin := ""
	if err == nil && e.Kind == model.EntranceRoute {
		origin = s.origin(e, team.Slug)
	}
	if origin == "" {
		routePage(w, http.StatusNotFound, "This app is off", "Ask the person who shared it to start it again.")
		return
	}
	http.Redirect(w, r, origin+r.URL.RequestURI(), http.StatusPermanentRedirect)
}

// serveOwnOrigin serves a request on the own origin of a route: the paths
// under its prefix, and the absolute paths of its app.
func (rl *Relay) serveOwnOrigin(w http.ResponseWriter, r *http.Request, s routesSpec, label string, port int) {
	ctx := r.Context()
	team, e, err := rl.routeOfHost(ctx, s, label, port)
	if !rl.liveRoute(w, ctx, team, e, err) {
		return
	}
	sc := scopeOf(s, team, e)
	if sc.noServiceWorker() && isServiceWorker(r) {
		refuseServiceWorker(w)
		return
	}
	p := r.URL.Path
	if p == sc.prefix {
		target := sc.prefix + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
		return
	}
	if rest, ok := strings.CutPrefix(p, sc.prefix+"/"); ok {
		rl.serveRouteIn(w, r, team, e, sc, rest)
		return
	}
	// An absolute path of the app (docs/routes.md, Absolute paths): the host names the route.
	opts := routeOptions(e)
	if !fallbackOn(opts) {
		routePage(w, http.StatusNotFound, "Not found", "This address serves its app under "+sc.prefix+"/ only.")
		return
	}
	if !isWebSocket(r) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		target := sc.prefix + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" || !sameOrigin(r.Header.Get("Origin"), sc.origin) {
		routePage(w, http.StatusForbidden, "Not allowed", "This connection must come from a page of its app.")
		return
	}
	if _, ok, err := rl.routeVisitor(ctx, r, e, team, sc); err != nil || !ok {
		routePage(w, http.StatusForbidden, "Open the app page again", "This connection needs the page of its app first.")
		return
	}
	rl.passRoute(w, r, e, opts, sc)
}

// sameOrigin reports whether origin (an Origin header) is want.
func sameOrigin(origin, want string) bool {
	u, err := url.Parse(origin)
	w, werr := url.Parse(want)
	return err == nil && werr == nil && u.Host != "" && strings.EqualFold(u.Scheme, w.Scheme) && hostKey(u.Scheme, u.Host) == hostKey(w.Scheme, w.Host)
}

// foreignRequest reports whether r comes from a page of another app than the route at origin (R1, docs/security.md).
// session: the route has a relay session, which a page of another site may not use either.
func foreignRequest(r *http.Request, origin string, session bool) bool {
	unsafe := isWebSocket(r) || r.Method != http.MethodGet && r.Method != http.MethodHead
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "same-origin", "none":
		return false
	case "": // no Fetch Metadata
		o := r.Header.Get("Origin")
		return session && unsafe && o != "" && !sameOrigin(o, origin)
	default: // same-site, cross-site
		if !unsafe && r.Header.Get("Sec-Fetch-Mode") == "navigate" {
			return false
		}
		return site != "cross-site" || session
	}
}

// newOnOrigin marks a page view of route e on its own origin. The first view of a route on an origin
// that served another route (a reused port or <name>--<team> host) clears its storage and service workers.
func newOnOrigin(w http.ResponseWriter, r *http.Request, e entranceRow, sc routeScope) {
	if sc.mode != routesPorts && sc.mode != routesWildcard || !isPageView(r) {
		return
	}
	u, err := url.Parse(sc.origin)
	if err != nil {
		return
	}
	name := originCookie
	if sc.mode == routesPorts {
		name = portCookie + "_" + u.Port() // cookies do not keep ports apart
	}
	if c, err := r.Cookie(name); err == nil && c.Value == e.ID {
		return
	}
	w.Header().Set("Clear-Site-Data", `"cache", "storage"`)
	http.SetCookie(w, &http.Cookie{Name: name, Value: e.ID, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: u.Scheme == "https", MaxAge: int((400 * 24 * time.Hour).Seconds())})
}

// assignRoutePort gives route e a port of the range in port mode, when it
// has none in the range. It writes the port to relay.db or memory. A full
// range leaves e without a port: its state shows why.
func (rl *Relay) assignRoutePort(ctx context.Context, e *entranceRow) error {
	s := rl.routesSpec()
	if s.mode != routesPorts || e.Kind != model.EntranceRoute || s.inRange(e.RelayPort) {
		return nil
	}
	rl.rports.mu.Lock()
	defer rl.rports.mu.Unlock()
	used, err := rl.usedRelayPortsLocked(ctx)
	if err != nil {
		return err
	}
	for p := s.lo; p <= s.hi; p++ {
		if used[p] {
			continue
		}
		rl.entr.mu.Lock()
		m := rl.entr.mem[e.ID]
		if m != nil {
			m.RelayPort = p
		}
		rl.entr.mu.Unlock()
		if m == nil {
			if err := rl.store.setRelayPort(ctx, e.ID, p); err != nil {
				return err
			}
		}
		e.RelayPort = p
		return nil
	}
	return nil
}

// noRoutePort is the state message of a route without a port.
func noRoutePort(s routesSpec) string {
	return fmt.Sprintf("no free port for this route in %d-%d: ask the relay operator for a larger range of the routes URL", s.lo, s.hi)
}

// applyRoutes gives every route a port in port mode, and listens on the
// ports of the range (New and a change of the routes URL).
func (rl *Relay) applyRoutes(ctx context.Context) error {
	rl.syncRoutePorts()
	if rl.routesSpec().mode != routesPorts {
		return nil
	}
	rows, err := rl.store.routeEntrances(ctx)
	if err != nil {
		return err
	}
	rl.entr.mu.Lock()
	for _, e := range rl.entr.mem {
		if e.Kind == model.EntranceRoute {
			rows = append(rows, *e)
		}
	}
	rl.entr.mu.Unlock()
	for _, e := range rows {
		if err := rl.assignRoutePort(ctx, &e); err != nil {
			return err
		}
	}
	return nil
}

// routePortSet is the listeners of the port range of the routes URL.
type routePortSet struct {
	mu    sync.Mutex
	key   string // "lo-hi" of the listeners
	srvs  []*http.Server
	addrs []string
}

type routePortKey struct{}

// syncRoutePorts listens on every port of the range in port mode, on the host of --relay-listen.
func (rl *Relay) syncRoutePorts() {
	s := rl.routesSpec()
	key := ""
	if s.mode == routesPorts {
		key = strconv.Itoa(s.lo) + "-" + strconv.Itoa(s.hi)
	}
	rl.rtports.mu.Lock()
	defer rl.rtports.mu.Unlock()
	if key == rl.rtports.key {
		return
	}
	for _, srv := range rl.rtports.srvs {
		srv.Close()
	}
	rl.rtports.srvs, rl.rtports.addrs, rl.rtports.key = nil, nil, key
	if key == "" {
		return
	}
	h := rl.ClientAddrs(rl.RoutesHandler()) // --trusted-proxy applies: tailscale serve is the peer
	for p := s.lo; p <= s.hi; p++ {
		ln, err := net.Listen("tcp", net.JoinHostPort(rl.cfg.RelayPortsHost, strconv.Itoa(p)))
		if err != nil {
			rl.log.Warn("routes port is not free", "port", p, "err", err)
			continue
		}
		port := p
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second,
			ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
				return context.WithValue(ctx, routePortKey{}, port)
			}}
		rl.rtports.srvs = append(rl.rtports.srvs, srv)
		rl.rtports.addrs = append(rl.rtports.addrs, ln.Addr().String())
		rl.wg.Add(1)
		go func() {
			defer rl.wg.Done()
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				rl.log.Warn("routes port stopped", "port", port, "err", err)
			}
		}()
	}
}

// stopRoutePorts closes the listeners of the routes ports (Close).
func (rl *Relay) stopRoutePorts() {
	rl.rtports.mu.Lock()
	defer rl.rtports.mu.Unlock()
	for _, srv := range rl.rtports.srvs {
		srv.Close()
	}
	rl.rtports.srvs, rl.rtports.addrs, rl.rtports.key = nil, nil, ""
}

// handleRouteHost is GET /api/v1/relay/route-host?domain=<host name>: 200 when
// the name is the bare domain or a route host of the wildcard, else 404. It is
// the "ask" endpoint of on-demand TLS in Caddy: a certificate only for real routes.
func (rl *Relay) handleRouteHost(w http.ResponseWriter, r *http.Request) {
	s := rl.routesSpec()
	host := strings.ToLower(r.URL.Query().Get("domain"))
	if _, p, err := net.SplitHostPort(s.hostport); err == nil && host != "" {
		host = net.JoinHostPort(host, p)
	}
	label, _, ok := s.match(host)
	if ok && s.mode == routesWildcard && label != "" {
		_, _, err := rl.routeOfHost(r.Context(), s, label, 0)
		ok = err == nil
	}
	if !ok || s.mode != routesWildcard {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "not a route host of this relay")
		return
	}
	w.WriteHeader(http.StatusOK)
}
