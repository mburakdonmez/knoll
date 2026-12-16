package entrance

import (
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Bounds of the route options (plan C3).
const (
	MaxRewrites          = 16
	MaxPatternLen        = 256
	MaxHeaderOps         = 32
	DefaultConnectSec    = 30
	DefaultRouteIdleSec  = 3600
	maxRouteTimeoutSec   = 86400
	maxAccessListEntries = 64
	// QuickIdleExpirySec is the idle expiry of a quick relay link: a day without use, as the /p/ port tokens.
	QuickIdleExpirySec = 86400
	minIdleExpirySec   = 60
	maxIdleExpirySec   = 30 * 86400
)

var headerNameRE = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,128}$")

// RouteDefaults returns o with every default filled. o may be nil.
func RouteDefaults(o *model.RouteOptions) model.RouteOptions {
	var out model.RouteOptions
	if o != nil {
		out = *o
	}
	for _, p := range []**bool{&out.StripPrefix, &out.NoTLSVerify, &out.RedirectRewrite, &out.CookiePathRewrite, &out.WebSocket, &out.PathFallback} {
		if *p == nil {
			*p = new(true)
		}
	}
	if out.OriginScheme == "" {
		out.OriginScheme = "http"
	}
	if out.ConnectTimeoutSec == 0 {
		out.ConnectTimeoutSec = DefaultConnectSec
	}
	if out.IdleTimeoutSec == 0 {
		out.IdleTimeoutSec = DefaultRouteIdleSec
	}
	if out.Rewrites == nil {
		out.Rewrites = []model.PathRewrite{}
	}
	if out.RequestHeaders == nil {
		out.RequestHeaders = []model.HeaderOp{}
	}
	if out.ResponseHeaders == nil {
		out.ResponseHeaders = []model.HeaderOp{}
	}
	return out
}

// ValidateRoute checks route options after RouteDefaults.
func ValidateRoute(o model.RouteOptions) error {
	switch {
	case o.OriginScheme != "http" && o.OriginScheme != "https":
		return badRequest("origin_scheme %q: want http or https", o.OriginScheme)
	case o.AddPrefix != "" && (!strings.HasPrefix(o.AddPrefix, "/") || strings.ContainsAny(o.AddPrefix, "?# ") || len(o.AddPrefix) > MaxPatternLen):
		return badRequest("add_prefix %q: want a path that starts with /", o.AddPrefix)
	case strings.ContainsAny(o.HostHeader, " /?#@") || len(o.HostHeader) > 255:
		return badRequest("host_header %q: want a host name with an optional port", o.HostHeader)
	case strings.ContainsAny(o.OriginServerName, " /?#@:") || len(o.OriginServerName) > 255:
		return badRequest("origin_server_name %q: want a host name", o.OriginServerName)
	case o.ConnectTimeoutSec < 1 || o.ConnectTimeoutSec > 3600:
		return badRequest("connect_timeout_sec %d: want 1 to 3600", o.ConnectTimeoutSec)
	case o.IdleTimeoutSec < 1 || o.IdleTimeoutSec > maxRouteTimeoutSec:
		return badRequest("idle_timeout_sec %d: want 1 to %d", o.IdleTimeoutSec, maxRouteTimeoutSec)
	case len(o.Rewrites) > MaxRewrites:
		return badRequest("rewrites: at most %d", MaxRewrites)
	case len(o.RequestHeaders) > MaxHeaderOps || len(o.ResponseHeaders) > MaxHeaderOps:
		return badRequest("request_headers and response_headers: at most %d each", MaxHeaderOps)
	}
	for i, rw := range o.Rewrites {
		if rw.Match == "" || len(rw.Match) > MaxPatternLen || len(rw.Replace) > MaxPatternLen {
			return badRequest("rewrites[%d]: match must have 1 to %d characters, replace at most %d", i, MaxPatternLen, MaxPatternLen)
		}
		if _, err := regexp.Compile(rw.Match); err != nil {
			return badRequest("rewrites[%d]: %v", i, err)
		}
	}
	for _, ops := range [][]model.HeaderOp{o.RequestHeaders, o.ResponseHeaders} {
		for _, op := range ops {
			switch {
			case op.Op != "add" && op.Op != "set" && op.Op != "remove":
				return badRequest("header op %q: want add, set or remove", op.Op)
			case !headerNameRE.MatchString(op.Name):
				return badRequest("header name %q is not valid", op.Name)
			case strings.ContainsAny(op.Value, "\r\n\x00") || len(op.Value) > 4096:
				return badRequest("header %s: the value must be one line of at most 4096 bytes", op.Name)
			case http.CanonicalHeaderKey(op.Name) == "Host":
				return badRequest("use host_header to set the Host header")
			}
		}
	}
	return nil
}

// AccessAction is the permission that a Who needs: expose.team for team and
// users, expose.link, expose.public.
func AccessAction(who string) string {
	switch who {
	case model.AccessLink:
		return model.ActionExposeLink
	case model.AccessPublic:
		return model.ActionExposePublic
	}
	return model.ActionExposeTeam
}

// AccessMode is the operator mode that a Who needs (users counts as team).
func AccessMode(who string) string {
	if who == model.AccessUsers {
		return model.EntranceModeTeam
	}
	return who
}

// ValidateAccess checks the Who, the IP allow list and the expiry. Users and
// groups are checked by the relay, which knows the team.
func ValidateAccess(a model.EntranceAccess, now time.Time) error {
	switch a.Who {
	case model.AccessTeam, model.AccessLink, model.AccessPublic:
		if len(a.Users) > 0 || len(a.Groups) > 0 {
			return badRequest("users and groups need who users")
		}
	case model.AccessUsers:
		if len(a.Users) == 0 && len(a.Groups) == 0 {
			return badRequest("who users needs at least one user or group")
		}
	default:
		return badRequest("who %q: want team, users, link or public", a.Who)
	}
	if len(a.Users)+len(a.Groups) > maxAccessListEntries || len(a.AllowIPs) > maxAccessListEntries {
		return badRequest("at most %d users and groups, and %d allow_ips", maxAccessListEntries, maxAccessListEntries)
	}
	for _, ip := range a.AllowIPs {
		if _, err := ParseAllowIP(ip); err != nil {
			return badRequest("allow_ips: %q is not an IP address or a CIDR range", ip)
		}
	}
	if a.ExpiresAt != nil && !a.ExpiresAt.After(now) {
		return badRequest("expires_at must be in the future")
	}
	if a.IdleExpirySec != 0 && (a.IdleExpirySec < minIdleExpirySec || a.IdleExpirySec > maxIdleExpirySec) {
		return badRequest("idle_expiry_sec %d: want 0 or %d to %d", a.IdleExpirySec, minIdleExpirySec, maxIdleExpirySec)
	}
	return nil
}

// ParseAllowIP reads one allow list entry: an IP address or a CIDR range.
func ParseAllowIP(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), nil
}

// IPAllowed reports whether ip (no port) matches the allow list. An empty
// list allows every address.
func IPAllowed(list []string, ip string) bool {
	if len(list) == 0 {
		return true
	}
	if h, _, err := net.SplitHostPort(ip); err == nil {
		ip = h
	}
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, s := range list {
		if p, err := ParseAllowIP(s); err == nil && p.Contains(a) {
			return true
		}
	}
	return false
}
