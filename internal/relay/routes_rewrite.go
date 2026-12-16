package relay

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The route rewrites are pure functions of the options (filled with
// entrance.RouteDefaults) and the public prefix "/f/<team>/<name>" (no
// trailing slash).

// rewritePath is the path the app gets for the public request path p.
func rewritePath(o model.RouteOptions, prefix, p string) string {
	if *o.StripPrefix {
		p = strings.TrimPrefix(p, prefix)
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
	}
	if o.AddPrefix != "" {
		p = strings.TrimRight(o.AddPrefix, "/") + p
	}
	for _, rw := range o.Rewrites {
		re, err := regexp.Compile(rw.Match)
		if err != nil {
			continue // validated on save
		}
		p = re.ReplaceAllString(p, rw.Replace)
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

// publicPath maps an app path back to the public path: add_prefix goes,
// the public prefix comes. ok is false for a path that has no public form.
func publicPath(o model.RouteOptions, prefix, p string) (string, bool) {
	if !strings.HasPrefix(p, "/") {
		return p, false
	}
	if !*o.StripPrefix {
		return p, true // the app sees the public path already
	}
	if ap := strings.TrimRight(o.AddPrefix, "/"); ap != "" {
		if p != ap && !strings.HasPrefix(p, ap+"/") {
			return p, false
		}
		p = strings.TrimPrefix(p, ap)
		if p == "" {
			p = "/"
		}
	}
	return prefix + p, true
}

// rewriteLocation rewrites a Location header of the app. originHosts are the
// hosts that name the app itself (the Host header it got, localhost).
// publicBase is the routes URL ("https://apps.example.com").
func rewriteLocation(o model.RouteOptions, prefix, publicBase string, originHosts []string, loc string) string {
	if !*o.RedirectRewrite || loc == "" {
		return loc
	}
	u, err := url.Parse(loc)
	if err != nil {
		return loc
	}
	if u.IsAbs() || u.Host != "" {
		own := false
		for _, h := range originHosts {
			if strings.EqualFold(u.Host, h) {
				own = true
			}
		}
		if !own {
			return loc
		}
		p, ok := publicPath(o, prefix, pathOr(u.EscapedPath(), "/"))
		if !ok {
			return loc
		}
		return publicBase + withQuery(p, u)
	}
	if !strings.HasPrefix(u.Path, "/") {
		return loc // relative to the current path: still under the prefix
	}
	p, ok := publicPath(o, prefix, u.EscapedPath())
	if !ok {
		return loc
	}
	return withQuery(p, u)
}

func pathOr(p, def string) string {
	if p == "" {
		return def
	}
	return p
}

func withQuery(p string, u *url.URL) string {
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		p += "#" + u.EscapedFragment()
	}
	return p
}

// rewriteSetCookie rewrites one Set-Cookie value of the app: Path=/ and a
// Path under add_prefix map to the public prefix, and Domain goes (the
// routes host owns the cookie).
func rewriteSetCookie(o model.RouteOptions, prefix, sc string) string {
	parts := strings.Split(sc, ";")
	out := parts[:1]
	for _, a := range parts[1:] {
		k, v, _ := strings.Cut(strings.TrimSpace(a), "=")
		switch strings.ToLower(k) {
		case "domain":
			continue
		case "path":
			if *o.CookiePathRewrite {
				p, ok := publicPath(o, prefix, v)
				if v == "/" && *o.StripPrefix {
					p, ok = prefix, true // a cookie for the whole app
				}
				if ok {
					a = " Path=" + strings.TrimRight(p, "/")
					if strings.HasSuffix(a, "=") {
						a += "/"
					}
				}
			}
		}
		out = append(out, a)
	}
	return strings.Join(out, ";")
}

// applyHeaderOps changes h in order.
func applyHeaderOps(h http.Header, ops []model.HeaderOp) {
	for _, op := range ops {
		switch op.Op {
		case "add":
			h.Add(op.Name, op.Value)
		case "set":
			h.Set(op.Name, op.Value)
		case "remove":
			h.Del(op.Name)
		}
	}
}

// setCookieName is the name of the cookie of a Set-Cookie value.
func setCookieName(sc string) string {
	pair, _, _ := strings.Cut(sc, ";")
	name, _, _ := strings.Cut(pair, "=")
	return strings.TrimSpace(name)
}

// cookieUnder keeps a Set-Cookie value under prefix: a Path outside it
// becomes prefix. A cookie without Path gets the path of its request.
func cookieUnder(prefix, sc string) string {
	parts := strings.Split(sc, ";")
	for i, a := range parts[1:] {
		k, v, _ := strings.Cut(strings.TrimSpace(a), "=")
		if strings.EqualFold(k, "path") && v != prefix && !strings.HasPrefix(v, prefix+"/") {
			parts[i+1] = " Path=" + prefix
		}
	}
	return strings.Join(parts, ";")
}

// dropCookies removes the cookies whose name drop matches from the Cookie
// headers of h.
func dropCookies(h http.Header, drop func(name string) bool) {
	vals := h.Values("Cookie")
	if len(vals) == 0 {
		return
	}
	var keep []string
	for _, line := range vals {
		for _, c := range strings.Split(line, ";") {
			c = strings.TrimSpace(c)
			if c == "" {
				continue
			}
			if n, _, _ := strings.Cut(c, "="); drop(n) {
				continue
			}
			keep = append(keep, c)
		}
	}
	h.Del("Cookie")
	if len(keep) > 0 {
		h.Set("Cookie", strings.Join(keep, "; "))
	}
}
