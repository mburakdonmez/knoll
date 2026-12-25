package main

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/model"
)

// editFlags are the flags of `knoll den forwards edit`. Each flag that is
// set changes one field; the others keep their value.
type editFlags struct {
	localPort                                                  int
	bind, mode, who, expires, yesPublic, addPrefix, hostHeader string
	origin, originSNI                                          string
	users, groups, allowIPs, rewrites, reqHeaders, respHeaders []string
	newLink, keepPath, noPathFallback, tlsVerify, noRedirect   bool
	noCookie, noWebSocket                                      bool
	connectTimeout, idleTimeout, idleExpiry                    time.Duration
}

var (
	accessFlags = []string{"who", "user", "group", "allow-ip", "expires", "idle-expiry", "new-link"}
	routeFlags  = []string{"keep-path", "no-path-fallback", "add-prefix", "rewrite", "host-header", "origin", "origin-sni", "tls-verify",
		"req-header", "resp-header", "no-redirect-rewrite", "no-cookie-rewrite", "connect-timeout", "no-websocket"}
)

// nonEmpty drops empty values: `--allow-ip ""` clears the list.
func nonEmpty(list []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(s string) bool { return s == "" })
}

func relayKind(kind string) bool {
	return kind == model.EntranceRoute || kind == model.EntranceRelayPort || kind == model.EntranceConnect
}

// patch builds the change of entrance e from the flags that changed.
func (f *editFlags) patch(e model.Entrance, changed func(string) bool) (model.EntrancePatch, error) {
	var p model.EntrancePatch
	some := func(names []string) bool { return slices.ContainsFunc(names, changed) }
	if changed("local-port") {
		p.Port = &f.localPort
	}
	if changed("bind") {
		p.Bind = &f.bind
	}
	if changed("mode") {
		p.Mode = &f.mode
	}
	if changed("idle-timeout") && e.Kind != model.EntranceRoute {
		s := int(f.idleTimeout / time.Second)
		p.IdleTimeoutSec = &s
	}
	if some(accessFlags) {
		acc, err := f.access(e, changed)
		if err != nil {
			return p, err
		}
		p.Access = acc
		if acc.Who == model.AccessPublic && e.Kind != model.EntranceRelayPort && (e.Access == nil || e.Access.Who != model.AccessPublic) {
			name := cmp.Or(e.DenName, e.Den)
			if f.yesPublic != name {
				return p, fmt.Errorf("making it public needs --yes-public %s (the den name): anyone on the internet can open it", model.CommandArg(name, "<name>"))
			}
			p.Confirm = f.yesPublic
		}
	}
	if some(routeFlags) || changed("idle-timeout") && e.Kind == model.EntranceRoute {
		if e.Kind != model.EntranceRoute {
			return p, errors.New("route options are for route entrances")
		}
		o, err := f.route(e, changed)
		if err != nil {
			return p, err
		}
		p.Route = o
	}
	if p == (model.EntrancePatch{}) {
		return p, errors.New("nothing to change: give a flag, see `knoll den forwards edit --help`")
	}
	return p, nil
}

// access is the access of e with the changed flags: the API replaces the whole access.
func (f *editFlags) access(e model.Entrance, changed func(string) bool) (*model.EntranceAccess, error) {
	if !relayKind(e.Kind) {
		return nil, errors.New("--who, --user, --group, --allow-ip, --expires, --idle-expiry and --new-link are for route, relay_port and connect entrances")
	}
	var acc model.EntranceAccess
	if e.Access != nil {
		acc = *e.Access
	}
	acc.Link, acc.NewLink = "", false
	if changed("who") {
		acc.Who = f.who
		if f.who != model.AccessUsers {
			acc.Users, acc.Groups = nil, nil
		}
	}
	if changed("user") {
		acc.Users = nonEmpty(f.users)
	}
	if changed("group") {
		acc.Groups = nonEmpty(f.groups)
	}
	if !changed("who") && (changed("user") || changed("group")) && len(acc.Users)+len(acc.Groups) > 0 {
		acc.Who = model.AccessUsers
	}
	if changed("allow-ip") {
		acc.AllowIPs = nonEmpty(f.allowIPs)
	}
	if changed("expires") {
		acc.ExpiresAt = nil
		if f.expires != "" {
			t, err := time.Parse(time.RFC3339, f.expires)
			if err != nil {
				return nil, fmt.Errorf("--expires %q: want RFC 3339, like 2026-12-31T18:00:00Z, or \"\" for no expiry", f.expires)
			}
			acc.ExpiresAt = &t
		}
	}
	if changed("idle-expiry") {
		acc.IdleExpirySec = int(f.idleExpiry / time.Second)
		if acc.IdleExpirySec == 0 && !changed("expires") {
			acc.ExpiresAt = nil // the end that the idle expiry set
		}
	}
	if f.newLink {
		if acc.Who != model.AccessLink {
			return nil, errors.New("--new-link is for who link")
		}
		acc.NewLink = true
	}
	return &acc, nil
}

// route is the route options of e with the changed flags: the API replaces all of them.
func (f *editFlags) route(e model.Entrance, changed func(string) bool) (*model.RouteOptions, error) {
	var o model.RouteOptions
	if e.Route != nil {
		o = *e.Route
	}
	if changed("keep-path") {
		o.StripPrefix = new(!f.keepPath)
	}
	if changed("no-path-fallback") {
		o.PathFallback = new(!f.noPathFallback)
	}
	if changed("add-prefix") {
		o.AddPrefix = f.addPrefix
	}
	if changed("host-header") {
		o.HostHeader = f.hostHeader
	}
	if changed("origin") {
		o.OriginScheme = f.origin
	}
	if changed("origin-sni") {
		o.OriginServerName = f.originSNI
	}
	if changed("tls-verify") {
		o.NoTLSVerify = new(!f.tlsVerify)
	}
	if changed("no-redirect-rewrite") {
		o.RedirectRewrite = new(!f.noRedirect)
	}
	if changed("no-cookie-rewrite") {
		o.CookiePathRewrite = new(!f.noCookie)
	}
	if changed("no-websocket") {
		o.WebSocket = new(!f.noWebSocket)
	}
	if changed("connect-timeout") {
		o.ConnectTimeoutSec = int(f.connectTimeout / time.Second)
	}
	if changed("idle-timeout") {
		o.IdleTimeoutSec = int(f.idleTimeout / time.Second)
	}
	if changed("rewrite") {
		o.Rewrites = []model.PathRewrite{}
		for _, rw := range nonEmpty(f.rewrites) {
			r, err := parseRewrite(rw)
			if err != nil {
				return nil, err
			}
			o.Rewrites = append(o.Rewrites, r)
		}
	}
	for _, h := range []struct {
		flag string
		in   []string
		out  *[]model.HeaderOp
	}{{"req-header", f.reqHeaders, &o.RequestHeaders}, {"resp-header", f.respHeaders, &o.ResponseHeaders}} {
		if !changed(h.flag) {
			continue
		}
		*h.out = []model.HeaderOp{}
		for _, s := range nonEmpty(h.in) {
			op, err := parseHeaderOp(s)
			if err != nil {
				return nil, err
			}
			*h.out = append(*h.out, op)
		}
	}
	return &o, nil
}

func forwardsEditCmd() *cobra.Command {
	f := &editFlags{}
	cmd := &cobra.Command{
		Use:   "edit <id>",
		Short: "Change a forward: port, address, mode, idle timeout, access or route options",
		Long: "Change a forward, as Edit in the Ports tab does. A flag that is not given keeps its value.\n" +
			"  machine, den:          --local-port and --bind (only while it is stopped), --mode, --idle-timeout (machine: UDP only)\n" +
			"  route, relay_port, connect: --who, --user, --group, --allow-ip, --expires, --idle-expiry, --new-link (who link),\n" +
			"                            --idle-timeout\n" +
			"  route:                    the route options of `knoll den expose` (--idle-timeout is the idle time of the app)\n" +
			"A list flag replaces the list; give it with \"\" to clear it (--allow-ip \"\"). --expires \"\" removes the expiry.\n" +
			"A change to who public needs --yes-public with the den name. See ports.md.",
		Example: `  knoll den forwards edit 3f2a --local-port 18080 --bind 0.0.0.0
  knoll den forwards edit 3f2a --mode persistent
  knoll den forwards edit n:n1:e1 --idle-timeout 2m
  knoll den forwards edit r:p:t:e1 --who users --user ann@example.com --group g1
  knoll den forwards edit r:p:t:e1 --who link --new-link
  knoll den forwards edit r:p:t:e1 --who public --yes-public dev --expires 2026-12-31T18:00:00Z
  knoll den forwards edit r:p:t:e1 --allow-ip "" --no-websocket --req-header set:X-Env=dev`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			keep, err := keepPathChanged(cmd)
			if err != nil {
				return err
			}
			// --strip-prefix sets keepPath: it counts as --keep-path.
			changed := func(name string) bool { return cmd.Flags().Changed(name) || name == "keep-path" && keep }
			return patchForward(cmd, args[0], func(e model.Entrance) (model.EntrancePatch, error) {
				return f.patch(e, changed)
			})
		},
	}
	fl := cmd.Flags()
	fl.IntVar(&f.localPort, "local-port", 0, "machine: local port; den: port in the listen den (0: the target port when it is free, else the next free port)")
	fl.StringVar(&f.bind, "bind", "", "machine and den: address, for example 127.0.0.1 or 0.0.0.0")
	fl.StringVar(&f.mode, "mode", "", "persistent or ephemeral")
	fl.DurationVar(&f.idleTimeout, "idle-timeout", 0, "close a connection or UDP flow after this idle time: machine (UDP only), den, relay_port, connect (route: the idle time of the app)")
	fl.StringVar(&f.who, "who", "", "who may open it: team, users, link or public")
	fl.StringArrayVar(&f.users, "user", nil, "a team member (email or id) who may open it (who users); replaces the list")
	fl.StringArrayVar(&f.groups, "group", nil, "a team group id whose members may open it (who users); replaces the list")
	fl.StringArrayVar(&f.allowIPs, "allow-ip", nil, "an IP address or CIDR range that may connect; replaces the list (\"\": every address)")
	fl.StringVar(&f.expires, "expires", "", "time (RFC 3339) after which the entrance stops (\"\": no expiry)")
	fl.DurationVar(&f.idleExpiry, "idle-expiry", 0, "stop the entrance after this time without use, 1m to 720h: each use moves the end forward (0: off)")
	fl.BoolVar(&f.newLink, "new-link", false, "make a new secret link (who link): the old link stops working")
	fl.StringVar(&f.yesPublic, "yes-public", "", "the den name: confirms that anyone may open it")
	fl.BoolVar(&f.keepPath, "keep-path", false, "keep /f/<team>/<name> in the path the app gets (=false: remove it)")
	addStripPrefix(fl, &f.keepPath)
	fl.BoolVar(&f.noPathFallback, "no-path-fallback", false, "absolute paths of the app page do not find the route (=false: they do)")
	fl.StringVar(&f.addPrefix, "add-prefix", "", "path to put in front of the path the app gets")
	fl.StringArrayVar(&f.rewrites, "rewrite", nil, "path rewrite 'regex=>replacement' (RE2); replaces the list")
	fl.StringVar(&f.hostHeader, "host-header", "", "Host header for the app (\"\": the routes host)")
	fl.StringVar(&f.origin, "origin", "", "scheme of the app: http or https")
	fl.StringVar(&f.originSNI, "origin-sni", "", "TLS server name of an https app (\"\": localhost)")
	fl.BoolVar(&f.tlsVerify, "tls-verify", false, "verify the certificate of an https app")
	fl.StringArrayVar(&f.reqHeaders, "req-header", nil, "request header change: set:Name=Value, add:Name=Value or remove:Name; replaces the list")
	fl.StringArrayVar(&f.respHeaders, "resp-header", nil, "response header change, as --req-header; replaces the list")
	fl.BoolVar(&f.noRedirect, "no-redirect-rewrite", false, "keep the Location headers of the app (false: rewrite them)")
	fl.BoolVar(&f.noCookie, "no-cookie-rewrite", false, "keep the cookie paths and domains of the app (false: rewrite them)")
	fl.DurationVar(&f.connectTimeout, "connect-timeout", 0, "time to connect to the app")
	fl.BoolVar(&f.noWebSocket, "no-websocket", false, "refuse WebSocket upgrades (false: allow them)")
	return cmd
}
