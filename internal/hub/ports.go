package hub

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/portlink"
)

// portGrant is the den port of a hub port token.
type portGrant struct {
	ref, den string
	port     int
}

// handlePortURL serves POST /api/v1/port-urls on the local hub.
func (h *Hub) handlePortURL(w http.ResponseWriter, r *http.Request) {
	var req model.PortURLRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Port < 1 || req.Port > 65535 || req.Node == "" || req.Den == "" || strings.ContainsAny(req.Den, "/?#") {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "node, den and a port from 1 to 65535 are required")
		return
	}
	if id, local := h.b.LocalNode(); local == nil || req.Node != id {
		if _, _, _, ok := ParseRef(req.Node); !ok {
			writeError(w, http.StatusNotFound, model.ErrNotFound, "no such node")
			return
		}
	}
	g := portGrant{ref: req.Node, den: req.Den, port: req.Port}
	token, expires := h.ports.Mint(g.ref+"/"+g.den+"/"+strconv.Itoa(g.port), g, time.Now())
	out := model.PortURL{URL: "http://" + r.Host + "/p/" + token + "/", ExpiresAt: expires.UTC()}
	out.BrowserURL = out.URL
	if host, port, err := net.SplitHostPort(r.Host); err == nil && loopbackHost(host) {
		out.BrowserURL = fmt.Sprintf("http://p%d-%s.localhost:%s/", req.Port, token, port)
	}
	writeJSON(w, http.StatusOK, out)
	h.reportActivity(withClient(r.Context(), r), req.Node, req.Den, model.ActivityReport{Action: "port_link.create", Target: strconv.Itoa(req.Port),
		Details: map[string]any{"node": req.Node, "port": req.Port, "expires_at": out.ExpiresAt}})
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// WithPorts serves the port links of the hub in front of next: hosts
// p<port>-<token>.localhost (an origin per port, the app at /) and paths
// /p/<token>/ (in a CSP sandbox). The token is the only credential.
func (h *Hub) WithPorts(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token, port, ok := portHost(r.Host); ok {
			g, live := h.ports.Use(token, time.Now())
			if !live || g.port != port {
				portlink.Expired(w)
				return
			}
			h.servePort(w, r, g, r.URL.EscapedPath(), "")
			return
		}
		rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/p/")
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		token, sub, slash := strings.Cut(rest, "/")
		if !slash {
			portlink.Redirect(w, token)
			return
		}
		g, live := h.ports.Use(token, time.Now())
		if !live {
			portlink.Expired(w)
			return
		}
		h.servePort(portlink.Sandboxed(w, r.Header.Get("Origin")), r, g, "/"+sub, "/p/"+token)
	})
}

// portHost parses a host p<port>-<token>.localhost[:port].
func portHost(hostport string) (token string, port int, ok bool) {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	label, ok := strings.CutSuffix(strings.ToLower(host), ".localhost")
	if !ok || !strings.HasPrefix(label, "p") {
		return "", 0, false
	}
	ps, token, ok := strings.Cut(label[1:], "-")
	if !ok || token == "" {
		return "", 0, false
	}
	port, err := strconv.Atoi(ps)
	if err != nil {
		return "", 0, false
	}
	return token, port, true
}

// servePort sends a request of a port link to the HTTP proxy of its port.
// rest is the escaped app path; prefix becomes X-Forwarded-Prefix.
func (h *Hub) servePort(w http.ResponseWriter, r *http.Request, g portGrant, rest, prefix string) {
	nodeRest := fmt.Sprintf("/api/v1/dens/%s/ports/%d/http%s", url.PathEscape(g.den), g.port, rest)
	path, err := url.PathUnescape(nodeRest)
	if err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "bad path")
		return
	}
	r2 := r.Clone(r.Context())
	for k := range r2.Header {
		if strings.HasPrefix(k, "X-Knoll-") {
			r2.Header.Del(k)
		}
	}
	r2.Header.Del("X-Forwarded-Prefix")
	if prefix != "" {
		r2.Header.Set("X-Forwarded-Prefix", prefix)
	}
	if id, local := h.b.LocalNode(); local != nil && g.ref == id {
		r2.URL.Path, r2.URL.RawPath = path, nodeRest
		r2.RequestURI = r2.URL.RequestURI()
		local.ServeHTTP(w, r2)
		return
	}
	profile, team, node, ok := ParseRef(g.ref)
	if !ok {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such node")
		return
	}
	e, err := h.profiles.Get(profile)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	h.proxyRelay(w, r2, e, team, "/api/v1/nodes/"+url.PathEscape(node)+nodeRest)
}

// isPortHTTP reports whether relPath (/api/v1/nodes/{id}/api/v1/...) is the
// HTTP proxy of a den port, whose cookies belong to the app.
func isPortHTTP(method, relPath string) bool {
	if !strings.HasPrefix(relPath, "/api/v1/nodes/") {
		return false
	}
	rest := nodeRest(relPath)
	return strings.HasPrefix(rest, "/api/v1/") && authz.RouteFor(method, rest).PortHTTP
}
