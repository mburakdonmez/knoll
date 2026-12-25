package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// stripPrefixValue is --strip-prefix, the flag before --keep-path (0.2.21 to 0.2.24):
// it sets keep path to the opposite value.
type stripPrefixValue struct{ keepPath *bool }

func (v stripPrefixValue) String() string {
	if v.keepPath == nil {
		return "true"
	}
	return strconv.FormatBool(!*v.keepPath)
}

func (v stripPrefixValue) Set(s string) error {
	b, err := strconv.ParseBool(s)
	if err != nil {
		return err
	}
	*v.keepPath = !b
	return nil
}

func (stripPrefixValue) Type() string { return "bool" }

// addStripPrefix adds --strip-prefix as a hidden alias of --keep-path.
func addStripPrefix(fl *pflag.FlagSet, keepPath *bool) {
	fl.Var(stripPrefixValue{keepPath}, "strip-prefix", "--strip-prefix=false is --keep-path")
	fl.Lookup("strip-prefix").NoOptDefVal = "true"
	_ = fl.MarkHidden("strip-prefix")
}

// keepPathChanged is true when --keep-path or --strip-prefix is given. Both
// together are an error. --strip-prefix prints a one-line note to stderr.
func keepPathChanged(cmd *cobra.Command) (bool, error) {
	keep, strip := cmd.Flags().Changed("keep-path"), cmd.Flags().Changed("strip-prefix")
	if keep && strip {
		return false, errors.New("give --keep-path or --strip-prefix, not both: --strip-prefix=false is --keep-path")
	}
	if strip {
		sayln(cmd.ErrOrStderr(), "Note: --strip-prefix is deprecated, use --keep-path (--strip-prefix=false is --keep-path).")
	}
	return keep || strip, nil
}

// exposeFlags are the flags of `knoll den expose`.
type exposeFlags struct {
	route, who, addPrefix, hostHeader, origin, originSNI, expires, yesPublic string
	relayPort, connect, protocol, name                                       string
	users, groups, allowIPs, rewrites, reqHeaders, respHeaders               []string
	keepPath, noPathFallback, tlsVerify, noRedirect, noCookie, noWebSocket   bool
	persist, idleTimeoutSet                                                  bool
	connectTimeout, idleTimeout, idleExpiry                                  time.Duration
}

// access is the access of the flags: who, users, groups, allow list, expiry and idle expiry.
func (f *exposeFlags) access() (*model.EntranceAccess, error) {
	acc := &model.EntranceAccess{Who: f.who, Users: f.users, Groups: f.groups, AllowIPs: f.allowIPs, IdleExpirySec: int(f.idleExpiry / time.Second)}
	if f.expires != "" {
		t, err := time.Parse(time.RFC3339, f.expires)
		if err != nil {
			return nil, fmt.Errorf("--expires %q: want RFC 3339, like 2026-12-31T18:00:00Z", f.expires)
		}
		acc.ExpiresAt = &t
	}
	return acc, nil
}

// parseHeaderOp reads "set:Name=Value", "add:Name=Value" or "remove:Name".
func parseHeaderOp(s string) (model.HeaderOp, error) {
	op, rest, ok := strings.Cut(s, ":")
	if !ok || (op != "add" && op != "set" && op != "remove") {
		return model.HeaderOp{}, fmt.Errorf("header %q: want set:Name=Value, add:Name=Value or remove:Name", s)
	}
	if op == "remove" {
		return model.HeaderOp{Op: op, Name: rest}, nil
	}
	name, value, ok := strings.Cut(rest, "=")
	if !ok {
		return model.HeaderOp{}, fmt.Errorf("header %q: want %s:Name=Value", s, op)
	}
	return model.HeaderOp{Op: op, Name: name, Value: value}, nil
}

// parseRewrite reads 'regex=>replacement'.
func parseRewrite(s string) (model.PathRewrite, error) {
	m, r, ok := strings.Cut(s, "=>")
	if !ok {
		return model.PathRewrite{}, fmt.Errorf("--rewrite %q: want 'regex=>replacement'", s)
	}
	return model.PathRewrite{Match: m, Replace: r}, nil
}

// request builds the entrance request of the flags.
func (f *exposeFlags) request(node string, b *model.Den, port int) (model.EntranceRequest, error) {
	req := model.EntranceRequest{Kind: model.EntranceRoute, Node: node, Den: b.ID, RemotePort: port, Name: f.route,
		Mode: model.ForwardEphemeral, CreatedBy: model.ForwardByCLI, Confirm: f.yesPublic}
	if f.persist {
		req.Mode = model.ForwardPersistent
	}
	if n := btoi(f.route != "") + btoi(f.relayPort != "") + btoi(f.connect != ""); n != 1 {
		return req, errors.New("give one of --route <name>, --relay-port <N|any> or --connect <name>")
	}
	if f.name != "" && f.relayPort == "" {
		return req, errors.New("--name is for --relay-port: --route and --connect take the name themselves")
	}
	if f.relayPort != "" || f.connect != "" {
		return f.portRequest(req, b)
	}
	if f.protocol != "" && f.protocol != model.PortProtocolTCP {
		return req, errors.New("a route needs a TCP port: --protocol udp is for --relay-port and --connect")
	}
	acc, err := f.access()
	if err != nil {
		return req, err
	}
	if (len(f.users) > 0 || len(f.groups) > 0) && f.who == model.AccessTeam {
		acc.Who = model.AccessUsers
	}
	if acc.Who == model.AccessPublic && f.yesPublic != b.Name {
		return req, fmt.Errorf("a public route needs --yes-public %s (the den name): anyone on the internet can open it", model.CommandArg(b.Name, "<name>"))
	}
	req.Access = acc
	o := &model.RouteOptions{StripPrefix: new(!f.keepPath), PathFallback: new(!f.noPathFallback), AddPrefix: f.addPrefix, HostHeader: f.hostHeader, OriginScheme: f.origin,
		OriginServerName: f.originSNI, NoTLSVerify: new(!f.tlsVerify), RedirectRewrite: new(!f.noRedirect),
		CookiePathRewrite: new(!f.noCookie), WebSocket: new(!f.noWebSocket),
		ConnectTimeoutSec: int(f.connectTimeout / time.Second), IdleTimeoutSec: int(f.idleTimeout / time.Second)}
	for _, rw := range f.rewrites {
		r, err := parseRewrite(rw)
		if err != nil {
			return req, err
		}
		o.Rewrites = append(o.Rewrites, r)
	}
	for _, list := range []struct {
		in  []string
		out *[]model.HeaderOp
	}{{f.reqHeaders, &o.RequestHeaders}, {f.respHeaders, &o.ResponseHeaders}} {
		for _, h := range list.in {
			op, err := parseHeaderOp(h)
			if err != nil {
				return req, err
			}
			*list.out = append(*list.out, op)
		}
	}
	req.Route = o
	return req, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// portRequest builds a relay_port or connect request. They take no route options.
func (f *exposeFlags) portRequest(req model.EntranceRequest, b *model.Den) (model.EntranceRequest, error) {
	req.Protocol = f.protocol
	acc, err := f.access()
	if err != nil {
		return req, err
	}
	if f.relayPort != "" {
		req.Kind, req.Name = model.EntranceRelayPort, f.name
		if f.relayPort != "any" {
			p, err := strconv.Atoi(f.relayPort)
			if err != nil || p < 1 || p > 65535 {
				return req, fmt.Errorf("--relay-port %q: want a port of the relay range, or any", f.relayPort)
			}
			req.Port = p
		}
		if len(f.users) > 0 || len(f.groups) > 0 || (f.who != model.AccessTeam && f.who != model.AccessPublic) {
			return req, errors.New("a relay port is public: it takes --allow-ip and --expires, not --who, --user or --group. Use --connect for team members")
		}
		acc.Who = model.AccessPublic
		if f.yesPublic != b.Name {
			return req, fmt.Errorf("a relay port needs --yes-public %s (the den name): anyone on the internet can connect to it", model.CommandArg(b.Name, "<name>"))
		}
	} else {
		req.Kind, req.Name = model.EntranceConnect, f.connect
		if (len(f.users) > 0 || len(f.groups) > 0) && f.who == model.AccessTeam {
			acc.Who = model.AccessUsers
		}
		if acc.Who != model.AccessTeam && acc.Who != model.AccessUsers {
			return req, errors.New("--connect is for team members after login: --who must be team or users")
		}
	}
	req.Access = acc
	if f.idleTimeoutSet {
		req.IdleTimeoutSec = int(f.idleTimeout / time.Second)
	}
	return req, nil
}

func denExposeCmd() *cobra.Command {
	f := &exposeFlags{}
	cmd := &cobra.Command{
		Use:   "expose <den> <port> (--route <name> | --relay-port <N|any> | --connect <name>)",
		Short: "Share a port of a den through its relay: a route, a relay port or a connect entrance",
		Long: "Share a port of a den through its relay, in one of three ways:\n" +
			"  --route <name>      an HTTP route at https://<route address>/f/<team>/<name>/. The relay needs a routes host\n" +
			"                      (--routes-url). --who sets who may open it: team (members after login, the default),\n" +
			"                      users (--user and --group), link (anyone with the secret link, shown one time), or\n" +
			"                      public (anyone: needs --yes-public with the den name). See routes.md.\n" +
			"  --relay-port <N|any> a TCP or UDP port of the relay, from the range of the operator. It is public: it\n" +
			"                      needs --yes-public with the den name, and takes --allow-ip and --expires.\n" +
			"  --connect <name>    team members open it on their machine with `knoll connect <team>/<name>`.\n" +
			"Without --persist the entrance ends with this command (Ctrl-C). The command exits with an error when the\n" +
			"entrance is removed elsewhere, or when the connection to the relay ends.\n" +
			"The port is enabled first. See ports.md.",
		Example: `  knoll den expose dev 3000 --route app                        # team members, until Ctrl-C
  knoll den expose dev 3000 --route app --who link --persist    # prints the secret link one time
  knoll den expose dev 8443 --route admin --origin https --user ann@example.com
  knoll den expose dev 3000 --route demo --who public --yes-public dev --expires 2026-12-31T18:00:00Z
  knoll den expose dev 25565 --relay-port any --name mc --yes-public dev --persist
  knoll den expose dns 53 --protocol udp --relay-port 20053 --yes-public dns --allow-ip 203.0.113.0/24
  knoll den expose db 5432 --connect db --persist                 # then: knoll connect <team>/db`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			port, err := strconv.Atoi(args[1])
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("port %q: want 1 to 65535", args[1])
			}
			f.idleTimeoutSet = cmd.Flags().Changed("idle-timeout")
			if _, err := keepPathChanged(cmd); err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, b, err := target(ctx, c, args[0], apiclient.EffectSend)
			if err != nil {
				return err
			}
			if n.Profile == "" && n.TeamID != "" {
				c = c.WithTeam(n.TeamID)
			}
			req, err := f.request(apiclient.NodeRef(n), b, port)
			if err != nil {
				return err
			}
			e, err := c.CreateEntrance(ctx, req)
			if free, ok := apiclient.IsPortInUse(err); ok && free != 0 && req.Kind == model.EntranceRelayPort {
				return fmt.Errorf("%w. Try --relay-port %d", err, free)
			}
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			what := map[string]string{model.EntranceRoute: "Route", model.EntranceRelayPort: "Relay port", model.EntranceConnect: "Connect"}[e.Kind]
			say(out, "%s %s -> %s:%d/%s (%s, %s, ref %s)\n", what, e.URL, b.Name, e.RemotePort, e.Protocol, e.Access.Who, e.Mode, e.Ref)
			if e.Access != nil && e.Access.Link != "" {
				say(out, "Secret link (shown one time): %s\n", e.Access.Link)
			}
			if e.State != model.ForwardListening && e.Message != "" {
				say(out, "  %s: %s\n", e.State, e.Message)
			}
			if f.persist {
				say(out, "The relay keeps it. Remove it with `knoll den forwards rm %s`.\n", model.CommandArg(e.Ref, "<ref>"))
				return nil
			}
			hold, err := c.HoldEntrance(ctx, e)
			if err != nil {
				_ = c.RemoveEntrance(ctx, e.Ref)
				return err
			}
			sayln(out, "Ctrl-C stops it.")
			<-hold.Done() // Ctrl-C ends it too
			switch {
			case ctx.Err() != nil:
				return nil
			case hold.Ended():
				return fmt.Errorf("the entrance %s is gone: somebody removed it, or its den, node, team or creator", e.Ref)
			}
			return fmt.Errorf("the connection that keeps the entrance %s ended: the hub or the relay stopped, or the network had a cut. "+
				"The entrance can still exist: look at `knoll den forwards` before you run the command again", e.Ref)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.route, "route", "", "name of the route: 1 to 40 characters of a-z, 0-9 and -")
	fl.StringVar(&f.relayPort, "relay-port", "", "share as a public TCP or UDP port of the relay: a port of its range, or any")
	fl.StringVar(&f.connect, "connect", "", "share as a connect entrance with this name, for `knoll connect <team>/<name>`")
	fl.StringVar(&f.protocol, "protocol", model.PortProtocolTCP, "protocol of the port: tcp, or udp (--relay-port and --connect)")
	fl.StringVar(&f.name, "name", "", "--relay-port: name of the relay port, 1 to 40 characters of a-z, 0-9 and - (default port-<relay port>)")
	fl.StringVar(&f.who, "who", model.AccessTeam, "who may open it: team, users, link or public")
	fl.StringArrayVar(&f.users, "user", nil, "a team member (email or id) who may open it (who users)")
	fl.StringArrayVar(&f.groups, "group", nil, "a team group id whose members may open it (who users)")
	fl.StringArrayVar(&f.allowIPs, "allow-ip", nil, "an IP address or CIDR range that may connect (default every address)")
	fl.StringVar(&f.expires, "expires", "", "time (RFC 3339) after which the entrance stops")
	fl.DurationVar(&f.idleExpiry, "idle-expiry", 0, "stop the entrance after this time without use, 1m to 720h: each use moves the end forward (0: off)")
	fl.BoolVar(&f.keepPath, "keep-path", false, "keep /f/<team>/<name> in the path the app gets (Keep the path in the UI)")
	addStripPrefix(fl, &f.keepPath)
	fl.BoolVar(&f.noPathFallback, "no-path-fallback", false, "absolute paths of the app page (/assets/x) do not find the route (Find absolute paths in the UI)")
	fl.StringVar(&f.addPrefix, "add-prefix", "", "path to put in front of the path the app gets")
	fl.StringArrayVar(&f.rewrites, "rewrite", nil, "path rewrite 'regex=>replacement' (RE2), applied in order")
	fl.StringVar(&f.hostHeader, "host-header", "", "Host header for the app (default the routes host)")
	fl.StringVar(&f.origin, "origin", "http", "scheme of the app: http or https")
	fl.StringVar(&f.originSNI, "origin-sni", "", "TLS server name of an https app (default localhost)")
	fl.BoolVar(&f.tlsVerify, "tls-verify", false, "verify the certificate of an https app")
	fl.StringArrayVar(&f.reqHeaders, "req-header", nil, "request header change: set:Name=Value, add:Name=Value or remove:Name")
	fl.StringArrayVar(&f.respHeaders, "resp-header", nil, "response header change: set:Name=Value, add:Name=Value or remove:Name")
	fl.BoolVar(&f.noRedirect, "no-redirect-rewrite", false, "keep the Location headers of the app")
	fl.BoolVar(&f.noCookie, "no-cookie-rewrite", false, "keep the cookie paths and domains of the app")
	fl.DurationVar(&f.connectTimeout, "connect-timeout", 30*time.Second, "time to connect to the app")
	fl.DurationVar(&f.idleTimeout, "idle-timeout", time.Hour, "an idle connection to the app closes after this time")
	fl.BoolVar(&f.noWebSocket, "no-websocket", false, "refuse WebSocket upgrades")
	fl.BoolVar(&f.persist, "persist", false, "keep the entrance in the relay after this command")
	fl.StringVar(&f.yesPublic, "yes-public", "", "the den name: confirms that anyone may open a public route or relay port")
	return cmd
}
