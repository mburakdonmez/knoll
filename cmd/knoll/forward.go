package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
)

// forwardPoll is how often `den forward` checks the den and its ports.
var forwardPoll = 3 * time.Second

// forwardSpec is one <port>[:<local port>][/udp|/tcp] argument of `den forward`.
type forwardSpec struct {
	remote, local int
	proto         string // tcp or udp
	// auto: no local port or 0. The hub takes the remote port when it is
	// free, else the next free port.
	auto bool
}

func parseForwardSpec(s string) (forwardSpec, error) {
	ports, proto := s, model.PortProtocolTCP
	if p, suffix, ok := strings.Cut(s, "/"); ok {
		if suffix != model.PortProtocolTCP && suffix != model.PortProtocolUDP {
			return forwardSpec{}, fmt.Errorf("port %q: the protocol after / must be tcp or udp", s)
		}
		ports, proto = p, suffix
	}
	remote, local, hasLocal := strings.Cut(ports, ":")
	r, err := strconv.Atoi(remote)
	if err != nil || r < 1 || r > 65535 {
		return forwardSpec{}, fmt.Errorf("port %q: use a den port 1-65535, then an optional :<local port> and /udp", s)
	}
	spec := forwardSpec{remote: r, local: r, proto: proto, auto: !hasLocal}
	if hasLocal {
		l, err := strconv.Atoi(local)
		if err != nil || l < 0 || l > 65535 {
			return forwardSpec{}, fmt.Errorf("port %q: the local port must be 0-65535 (0 picks a free port)", s)
		}
		spec.local, spec.auto = l, l == 0
	}
	return spec, nil
}

// forwardFallbackNote is the first line of `den forward` without a local hub.
const forwardFallbackNote = "No local Knoll hub runs: this command listens itself, and the Knoll UI does not show the forward."

func denForwardCmd() *cobra.Command {
	var (
		bind           string
		persist        bool
		into, intoNode string
	)
	cmd := &cobra.Command{
		Use:   "forward <den> <port>[:<local port>][/udp]... [--into <den>]",
		Short: "Forward local TCP or UDP ports to ports of a den",
		Long: "Forward local TCP or UDP ports to ports of a den. The local Knoll hub (the app or `knoll serve`) listens,\n" +
			"so the Knoll UI and `knoll den forwards` show the forward. A port that is not enabled is enabled first.\n" +
			"Without a local port the hub takes the den port when it is free, else the next free port.\n" +
			"Add /udp for a UDP port (Knoll 0.2.21 or newer on the node; the den needs perl or python3).\n" +
			"Without --persist the forward ends with this command (Ctrl-C). When the hub restarts, the command makes the\n" +
			"forward again on the same local port. It exits with an error when it cannot, or when the hub does not come\n" +
			"back in 2 minutes.\n" +
			"With --persist the hub keeps it, also after a restart: stop it with `knoll den forwards stop <id>`.\n" +
			"Without a local hub this command listens itself, and the UI does not show it.\n" +
			"With --into <den> the port opens inside that den, not on this machine: <port>[:<port in that den>][/udp].\n" +
			"The node runs it (Knoll 0.2.21 or newer, the den needs perl or python3); a den on another node needs\n" +
			"two nodes of the same relay team. See ports.md.",
		Example: `  knoll den forward dev 8000              # localhost:8000 -> dev:8000 until Ctrl-C
  knoll den forward dev 8000:18080 5432   # localhost:18080 -> dev:8000, localhost:5432 -> dev:5432
  knoll den forward dns 53:5353/udp       # UDP localhost:5353 -> dns:53
  knoll den forward dev 5432 --persist    # the hub keeps it, the command returns
  knoll den forward dev 3000 --bind 0.0.0.0
  knoll den forward db 5432 --into app    # app:5432 -> db:5432 until Ctrl-C
  knoll den forward db 5432:15432 --into app --into-node build --persist`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			specs := make([]forwardSpec, 0, len(args)-1)
			for _, a := range args[1:] {
				s, err := parseForwardSpec(a)
				if err != nil {
					return err
				}
				specs = append(specs, s)
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, err := newTarget(ctx)
			if err != nil {
				return err
			}
			c := t.Client
			n, b, err := target(ctx, c, args[0], apiclient.EffectSend)
			if err != nil {
				return err
			}
			if into != "" {
				return forwardInto(ctx, cmd, t, n, b, into, intoNode, specs, bind, persist)
			}
			if intoNode != "" {
				return errors.New("--into-node needs --into <den>")
			}
			if t.LocalForwards(ctx) {
				h := &hubForwarder{hubSession: hubSession{target: t, out: cmd.OutOrStdout()}, node: apiclient.NodeRef(n), den: b}
				return h.run(ctx, specs, bind, persist)
			}
			if persist {
				return errors.New("--persist needs the local Knoll hub: start the Knoll app or `knoll serve`")
			}
			sayln(cmd.ErrOrStderr(), forwardFallbackNote)
			if b.State != model.StateRunning {
				return fmt.Errorf("den %s is %s: start it with `knoll den start %s%s`", b.Name, b.State, model.CommandArg(b.Name, b.ID), nodeFlag())
			}
			f := &forwarder{c: c, node: apiclient.NodeRef(n), id: b.ID, name: b.Name, out: cmd.OutOrStdout(), errOut: cmd.ErrOrStderr()}
			return f.run(ctx, specs, bind)
		},
	}
	cmd.Flags().StringVar(&bind, "bind", "127.0.0.1", "local address to listen on (0.0.0.0: every network of this machine); with --into, the address in that den")
	cmd.Flags().BoolVar(&persist, "persist", false, "keep the forward in the local hub after this command, and after a restart")
	cmd.Flags().StringVar(&into, "into", "", "open the port inside this den (id or name), not on this machine")
	cmd.Flags().StringVar(&intoNode, "into-node", "", "node of the --into den (ref, id or name); default: the den is looked up as <den> is")
	return cmd
}

type forwarder struct {
	c               *apiclient.Client
	node, id, name  string
	outMu           sync.Mutex
	out, errOut     io.Writer
	conns           sync.WaitGroup
	listeners       []*forwardListener
	activeListeners int
}

// forwardListener is one local listener and the connections it accepted.
type forwardListener struct {
	port    int
	proto   string
	ln      io.Closer // net.Listener, or net.PacketConn for udp
	addr    net.Addr
	mu      sync.Mutex
	conns   map[io.Closer]struct{}
	stopped bool
}

func (f *forwarder) printf(format string, args ...any) {
	f.outMu.Lock()
	defer f.outMu.Unlock()
	say(f.out, format+"\n", args...)
}

func (f *forwarder) errorf(format string, args ...any) {
	f.outMu.Lock()
	defer f.outMu.Unlock()
	say(f.errOut, format+"\n", args...)
}

func (f *forwarder) run(ctx context.Context, specs []forwardSpec, bind string) error {
	ports, err := f.c.Ports(ctx, f.node, f.id)
	if err != nil {
		return err
	}
	type key struct {
		port  int
		proto string
	}
	enabled := map[key]bool{}
	for _, p := range ports {
		proto := p.Protocol
		if proto == "" {
			proto = model.PortProtocolTCP
		}
		enabled[key{p.Port, proto}] = p.Enabled
	}
	for _, s := range specs {
		if enabled[key{s.remote, s.proto}] {
			continue
		}
		if _, err := f.c.SetPort(ctx, f.node, f.id, s.remote, s.proto, model.PortRequest{Enabled: new(true)}); err != nil {
			return err
		}
		enabled[key{s.remote, s.proto}] = true
		f.printf("Enabled %s on %s", portLabel(s.remote, s.proto), f.name)
	}
	for _, s := range specs {
		l := &forwardListener{port: s.remote, proto: s.proto, conns: map[io.Closer]struct{}{}}
		addr := net.JoinHostPort(bind, strconv.Itoa(s.local))
		if s.proto == model.PortProtocolUDP {
			pc, err := net.ListenPacket("udp", addr)
			if err != nil {
				f.stopAll()
				return fmt.Errorf("listen for UDP port %d: %w", s.remote, err)
			}
			l.ln, l.addr = pc, pc.LocalAddr()
		} else {
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				f.stopAll()
				return fmt.Errorf("listen for port %d: %w", s.remote, err)
			}
			l.ln, l.addr = ln, ln.Addr()
		}
		f.listeners = append(f.listeners, l)
	}
	f.activeListeners = len(f.listeners)
	for _, l := range f.listeners {
		if l.proto == model.PortProtocolUDP {
			f.printf("Forwarding udp %s -> %s:%d/udp", l.addr, f.name, l.port)
			f.conns.Add(1)
			go func() {
				defer f.conns.Done()
				f.relayUDP(ctx, l)
			}()
			continue
		}
		f.printf("Forwarding %s -> %s:%d", l.addr, f.name, l.port)
		go f.accept(ctx, l)
	}

	t := time.NewTicker(forwardPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			f.stopAll()
			f.conns.Wait()
			return nil
		case <-t.C:
		}
		if f.poll(ctx) == 0 {
			f.conns.Wait()
			if ctx.Err() != nil {
				return nil
			}
			return errors.New("no forwarded port is left")
		}
	}
}

// poll stops the listeners of ports that are no longer enabled and returns
// how many listeners are left.
func (f *forwarder) poll(ctx context.Context) int {
	b, err := f.c.Den(ctx, f.node, f.id)
	switch {
	case ctx.Err() != nil:
		return f.activeListeners
	case apiclient.IsNotFound(err):
		f.stopEach(func(*forwardListener) string { return "Den " + f.name + " is removed" })
	case err != nil:
		// A failed poll can be a short network problem: try again on the next tick.
	case b.State != model.StateRunning:
		f.stopEach(func(*forwardListener) string { return fmt.Sprintf("Den %s is %s", f.name, b.State) })
	default:
		f.stopEach(func(l *forwardListener) string {
			ports := b.Ports
			if l.proto == model.PortProtocolUDP {
				ports = b.UDPPorts
			}
			if slices.Contains(ports, l.port) {
				return ""
			}
			if l.proto == model.PortProtocolUDP {
				return fmt.Sprintf("UDP port %d is disabled on %s", l.port, f.name)
			}
			return fmt.Sprintf("Port %d is disabled on %s", l.port, f.name)
		})
	}
	return f.activeListeners
}

// stopEach stops each running listener for which why returns a reason.
func (f *forwarder) stopEach(why func(*forwardListener) string) {
	for _, l := range f.listeners {
		if l.isStopped() {
			continue
		}
		if reason := why(l); reason != "" {
			l.stop()
			f.activeListeners--
			f.printf("%s: stopped %s", reason, l.addr)
		}
	}
}

func (f *forwarder) stopAll() {
	for _, l := range f.listeners {
		l.stop()
	}
}

func (l *forwardListener) isStopped() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stopped
}

// stop closes the listener and every connection it accepted.
func (l *forwardListener) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	l.stopped = true
	_ = l.ln.Close()
	for c := range l.conns {
		go func() { _ = c.Close() }()
	}
	clear(l.conns)
}

// track adds c to the connections of l. It returns false after stop.
func (l *forwardListener) track(c io.Closer) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return false
	}
	l.conns[c] = struct{}{}
	return true
}

func (l *forwardListener) untrack(c io.Closer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.conns, c)
}

func (f *forwarder) accept(ctx context.Context, l *forwardListener) {
	for {
		conn, err := l.ln.(net.Listener).Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || l.isStopped() {
				return
			}
			// For example too many open files: wait, then accept again.
			f.errorf("Port %d: %v", l.port, err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		f.conns.Add(1)
		go func() {
			defer f.conns.Done()
			f.serve(ctx, l, conn)
		}()
	}
}

func (f *forwarder) serve(ctx context.Context, l *forwardListener, local net.Conn) {
	if !l.track(local) {
		_ = local.Close()
		return
	}
	defer l.untrack(local)
	remote, err := f.c.DialPort(ctx, f.node, f.id, l.port)
	if err != nil {
		_ = local.Close()
		if ctx.Err() == nil && !l.isStopped() {
			f.errorf("Port %d: %v", l.port, err)
		}
		return
	}
	if !l.track(remote) {
		_ = remote.Close()
		_ = local.Close()
		return
	}
	defer l.untrack(remote)
	if err := pipe(local, remote); err != nil && ctx.Err() == nil && !l.isStopped() && !quietPipeError(err) {
		f.errorf("Port %d: %v", l.port, err)
	}
}

// portLabel is "port 53" or "UDP port 53".
func portLabel(port int, proto string) string {
	if proto == model.PortProtocolUDP {
		return fmt.Sprintf("UDP port %d", port)
	}
	return fmt.Sprintf("port %d", port)
}

// relayUDP relays the datagrams of a UDP listener, one flow per source
// address, until the listener stops.
func (f *forwarder) relayUDP(ctx context.Context, l *forwardListener) {
	r := &forward.UDPRelay{
		PC: l.ln.(net.PacketConn),
		Dial: func(ctx context.Context) (forward.DatagramConn, error) {
			c, err := f.c.DialUDP(ctx, f.node, f.id, l.port, 0)
			if err != nil {
				if ctx.Err() == nil && !l.isStopped() {
					f.errorf("UDP port %d: %v", l.port, err)
				}
				return nil, err
			}
			return c, nil
		},
	}
	r.Serve(ctx)
}

// pipe copies both ways with half-close, then closes both connections. It
// returns the first copy error.
func pipe(local net.Conn, remote *apiclient.PortConn) error {
	errc := make(chan error, 2)
	go func() {
		_, err := io.Copy(remote, local)
		if err == nil {
			err = remote.CloseWrite()
		}
		errc <- err
	}()
	go func() {
		_, err := io.Copy(local, remote)
		if err == nil {
			if cw, ok := local.(interface{ CloseWrite() error }); ok {
				err = cw.CloseWrite()
			}
		}
		errc <- err
	}()
	first := <-errc
	if first != nil {
		_ = local.Close()
		_ = remote.Close()
	}
	second := <-errc
	_ = local.Close()
	_ = remote.Close()
	if first != nil {
		return first
	}
	return second
}

// quietPipeError reports ends that need no message: the poll reports a
// disabled port or a stopped den, and local clients often reset.
func quietPipeError(err error) bool {
	var closed *apiclient.PortClosedError
	if errors.As(err, &closed) {
		return closed.Code == apiclient.PortCloseDisabled || closed.Code == apiclient.PortCloseStopped
	}
	return errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// portsView is the JSON of `den ports`.
type portsView struct {
	Ports     []model.Port          `json:"ports"`
	Listening []model.ListeningPort `json:"listening"`
}

func denPortsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ports <den>",
		Short: "List, enable and disable the forwarded ports of a den",
		Long: "List the forwarded ports of a den, and the ports with a listener in it that are not enabled.\n" +
			"See ports.md.",
		Example: `  knoll den ports dev
  knoll den ports enable dev 8000 --http --name web
  knoll den ports enable dns 53/udp
  knoll den ports url dev 8000 --browser
  knoll den ports disable dev 8000
  knoll den ports rm dev 8000`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, b, err := target(ctx, c, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			node := apiclient.NodeRef(n)
			ports, err := c.Ports(ctx, node, b.ID)
			if err != nil {
				return err
			}
			listening := []model.ListeningPort{}
			if b.State == model.StateRunning {
				// The list of ports is the answer: a failed listener scan only drops the hint.
				if ls, err := c.Listening(ctx, node, b.ID, model.HasFeature(n.Version, n.APIFeatures, model.FeatureUDP)); err == nil {
					listening = ls
				}
			}
			out := cmd.OutOrStdout()
			if cli.json {
				return printJSON(out, portsView{Ports: ports, Listening: listening})
			}
			tw := newTable(out)
			tw.row("PORT\tNAME\tHTTP\tENABLED\tCONNS")
			enabled := map[string]bool{}
			for _, p := range ports {
				label := portArg(p.Port, p.Protocol)
				enabled[label] = p.Enabled
				tw.row("%s\t%s\t%s\t%s\t%d", label, dash(p.Name), yesNo(p.HTTP), yesNo(p.Enabled), p.Connections)
			}
			if err := tw.flush(); err != nil {
				return err
			}
			var hint []string
			seen := map[string]bool{}
			for _, l := range listening {
				label := portArg(l.Port, l.Protocol)
				if enabled[label] || seen[label] {
					continue
				}
				seen[label] = true
				s := label
				if l.Process != "" {
					s += " (" + l.Process + ")"
				}
				hint = append(hint, s)
			}
			if len(hint) > 0 {
				say(out, "LISTENING  %s: enable one with `knoll den ports enable %s <port>%s`\n", strings.Join(hint, ", "), model.CommandArg(b.Name, b.ID), nodeFlag())
			}
			return nil
		},
	}
	cmd.AddCommand(portsEnableCmd(), portsDisableCmd(), portsRmCmd(), portsURLCmd())
	return cmd
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// portArg is "8000" for TCP and "53/udp" for UDP, as `den ports` takes it.
func portArg(port int, proto string) string {
	if proto == model.PortProtocolUDP {
		return strconv.Itoa(port) + "/udp"
	}
	return strconv.Itoa(port)
}

// parsePort reads <port>[/udp|/tcp].
func parsePort(s string) (int, string, error) {
	num, proto := s, model.PortProtocolTCP
	if p, suffix, ok := strings.Cut(s, "/"); ok {
		num, proto = p, suffix
	}
	p, err := strconv.Atoi(num)
	if err != nil || p < 1 || p > 65535 || proto != model.PortProtocolTCP && proto != model.PortProtocolUDP {
		return 0, "", fmt.Errorf("port %q: use 1-65535, then an optional /udp", s)
	}
	return p, proto, nil
}

// portCmd runs do, which has effect eff, on the den and port of `den ports <verb> <den> <port>[/udp]`.
func portCmd(use, short string, eff apiclient.Effect, do func(cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, b *model.Den, port int, proto string) error) *cobra.Command {
	return &cobra.Command{
		Use:   use + " <den> <port>[/udp]",
		Short: short,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			port, proto, err := parsePort(args[1])
			if err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			cmd.SetContext(ctx)
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, b, err := target(ctx, c, args[0], eff)
			if err != nil {
				return err
			}
			return do(cmd, c, n, b, port, proto)
		},
	}
}

func portsEnableCmd() *cobra.Command {
	var (
		name string
		http bool
	)
	cmd := portCmd("enable", "Enable a port of a den; it is added when it is new", apiclient.EffectSend, func(cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, b *model.Den, port int, proto string) error {
		req := model.PortRequest{Enabled: new(true)}
		if cmd.Flags().Changed("name") {
			req.Name = &name
		}
		if cmd.Flags().Changed("http") {
			req.HTTP = &http
		}
		p, err := c.SetPort(cmd.Context(), apiclient.NodeRef(n), b.ID, port, proto, req)
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), p)
		}
		kind := ""
		if p.HTTP {
			kind = " (HTTP)"
		}
		say(cmd.OutOrStdout(), "Enabled %s on %s%s\n", portLabel(p.Port, proto), b.Name, kind)
		return nil
	})
	cmd.Flags().StringVar(&name, "name", "", "name of the port, for example web")
	cmd.Flags().BoolVar(&http, "http", false, "the port serves HTTP: the HTTP proxy and proxy URLs work (`ports url` sets it itself); this is Proxy URL only in the UI")
	return cmd
}

func portsDisableCmd() *cobra.Command {
	return portCmd("disable", "Disable a port of a den and close its connections", apiclient.EffectOther, func(cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, b *model.Den, port int, proto string) error {
		p, err := c.SetPort(cmd.Context(), apiclient.NodeRef(n), b.ID, port, proto, model.PortRequest{Enabled: new(false)})
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), p)
		}
		say(cmd.OutOrStdout(), "Disabled %s on %s\n", portLabel(p.Port, proto), b.Name)
		return nil
	})
}

func portsRmCmd() *cobra.Command {
	cmd := portCmd("rm", "Remove a port of a den and close its connections", apiclient.EffectDestroy, func(cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, b *model.Den, port int, proto string) error {
		if err := c.DeletePort(cmd.Context(), apiclient.NodeRef(n), b.ID, port, proto); err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), map[string]any{"removed": port})
		}
		say(cmd.OutOrStdout(), "Removed %s from %s\n", portLabel(port, proto), b.Name)
		return nil
	})
	cmd.Aliases = []string{"remove"}
	return cmd
}

func portsURLCmd() *cobra.Command {
	var (
		browser bool
		o       = apiclient.PortURLOptions{By: model.ForwardByCLI}
	)
	cmd := portCmd("url", "Print a proxy URL of an HTTP port of a den that needs no other sign-in", apiclient.EffectSend, func(cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, b *model.Den, port int, _ string) error {
		u, err := c.OpenPortURL(cmd.Context(), n, b.ID, port, o)
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), u)
		}
		link := u.URL
		if browser {
			link = u.BrowserURL
		}
		sayln(cmd.OutOrStdout(), link)
		if u.Route != nil {
			say(cmd.ErrOrStderr(), "A secret link of route %s: it stops after a day without use. Remove it with `knoll den forwards rm %s`.\n", u.Route.Name, model.CommandArg(u.Route.Ref, "<ref>"))
		}
		if u.Note != "" {
			say(cmd.ErrOrStderr(), "A /p/ link on the relay address (no cookies, no absolute paths): %s\n", u.Note)
		}
		return nil
	})
	cmd.Use = "url <den> <port>"
	cmd.Long = "Print a proxy URL of a TCP port of a den: HTTP and WebSocket only. The port is enabled and marked HTTP first.\n" +
		"--via local makes the link through the local hub (This machine in the UI), --via relay through the relay of the node.\n" +
		"Without --via the hub or relay that this command talks to makes it. A relay with a routes host makes a secret link\n" +
		"on the routes host, as Relay in the UI does: https://<route address>/f/<team>/<den>-<port>/. It stops after a day\n" +
		"without use. A new call gives the same route a new link. --keep-path keeps /f/<team>/<name> in the path of the app.\n" +
		"See ports.md."
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(2)(cmd, args); err != nil {
			return err
		}
		port, proto, err := parsePort(args[1])
		if err == nil && proto == model.PortProtocolUDP {
			return fmt.Errorf("port %s is UDP: a proxy URL is HTTP only. Use `knoll den forward %s %d/udp`, or `knoll den expose` with --relay-port or --connect",
				args[1], model.CommandArg(args[0], "<den>"), port)
		}
		if o.Via != "" && o.Via != apiclient.ViaLocal && o.Via != apiclient.ViaRelay {
			return fmt.Errorf("--via %q: want local or relay", o.Via)
		}
		return nil
	}
	cmd.Flags().BoolVar(&browser, "browser", false, "print the link for a browser tab (an origin of its own on a local hub)")
	cmd.Flags().StringVar(&o.Via, "via", "", "local: a link through this machine; relay: a link through the relay of the node (default: the hub or relay of this command)")
	cmd.Flags().BoolVar(&o.KeepPath, "keep-path", false, "a link on the routes host: the app gets the full path /f/<team>/<name>/...")
	return cmd
}
