// Package server composes the `knoll serve` process: the runner, the
// local listener (UI + Hub API behind the local token), the relay host
// listener and one tunnel per node link. Settings and links apply live.
package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/relay"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/store"
	"github.com/mburakdonmez/knoll/internal/tunnel"
	"github.com/mburakdonmez/knoll/internal/update"
	"github.com/mburakdonmez/knoll/internal/web"
)

// NodeConfig is what starting the local node needs.
type NodeConfig = runner.Config

// startNode starts the runner and returns its Node API. Tests replace it.
var startNode = func(ctx context.Context, cfg NodeConfig) (http.Handler, io.Closer, error) {
	r, err := runner.New(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	return nodeapi.New(r), r, nil
}

// webHandler is the UI. Tests replace it.
var webHandler = web.Handler

// Server is a running `knoll serve` process.
type Server struct {
	log    *slog.Logger
	home   string
	token  string
	nodeID string
	// hostName is the node name without an option.
	hostName string

	unlock func() // frees cfg.Home for another server

	agentCommand func() string // Config.AgentCommand
	agentsMu     sync.Mutex    // one agents change at a time

	ctx    context.Context
	cancel context.CancelFunc

	localLn  net.Listener
	localSrv *http.Server
	hub      *hub.Hub // nil until Start mounts it
	localURL string
	tunnels  *tunnel.Manager

	// removeCtx ends the relay calls of link removals. Close cancels it first, and ctx last.
	removeCtx    context.Context
	stopRemovals context.CancelFunc
	gate         *runner.LinkGate // refuses new dens of links that this process removes or removed
	cleaned      chan struct{}    // closed when the start deleted the dens of removed links. Tests wait for it
	sessions     runner.Sessions  // open terminals and VNC connections, also of a runner that this process stopped
	engineBack   chan struct{}    // an engine answers again: the dens of removed links that waited for it can go

	opMu   sync.Mutex // serializes reconfiguration
	linkMu sync.Mutex // serializes link changes. Never hold it while an engine deletes dens: it can hang
	// tunnelMu orders reads of the links with the tunnels that they start: an
	// older read must not win. Lock it after linkMu and before mu.
	tunnelMu sync.Mutex

	mu         sync.Mutex
	cfg        Config
	onboarded  bool
	notchView  bool
	installCLI bool
	links      []StoredLink
	removing   map[string]bool // the links that a removal works on; true: their tunnels stay closed
	node       *localNode
	runnerErr  error
	host       *hostRelay
	closed     bool

	updates  *update.Manager // nil without Config.Updates
	proofs   relayProofs     // other URLs of the relays of links
	releases *hubReleases    // nil without Config.Updates
	inbox    hubInbox        // release files from the hub for an upgrade of this node
	jobs     *jobs.Queue     // the node's job queue, shared by the runner and the updater
}

type localNode struct {
	name    string
	runtime string
	handler http.Handler
	closer  io.Closer
}

type hostRelay struct {
	cfg   Config
	relay *relay.Relay
	srv   *http.Server
	addr  string
	done  chan struct{}
}

// Start opens the state in cfg.Home, migrates a phase-1 config.json,
// starts listening and applies cfg. A runner that cannot start is logged.
// A HomeInUseError: another server has the lock of cfg.Home.
func Start(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.NodeName == "" {
		cfg.NodeName = defaultNodeName()
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Home, 0o700); err != nil {
		return nil, fmt.Errorf("create home %s: %w", cfg.Home, err)
	}
	unlock, err := lockHome(ctx, cfg.Home)
	if err != nil {
		return nil, err
	}
	s, err := startLocked(ctx, cfg, unlock)
	if err != nil {
		unlock()
		return nil, err
	}
	return s, nil
}

// startLocked is Start for a caller that has the lock of cfg.Home. Close of the server calls unlock.
func startLocked(ctx context.Context, cfg Config, unlock func()) (*Server, error) {
	if update.BrokenForTest(buildinfo.Version) {
		return nil, fmt.Errorf("this update test build (%s) is broken on purpose", buildinfo.Version)
	}
	token, err := ensureSecretFile(filepath.Join(cfg.Home, "local-token"), 32)
	if err != nil {
		return nil, fmt.Errorf("local token: %w", err)
	}
	nodeID, err := ensureSecretFile(filepath.Join(cfg.Home, "node-id"), 8)
	if err != nil {
		return nil, fmt.Errorf("node id: %w", err)
	}
	if err := Migrate(ctx, cfg.Home); err != nil {
		return nil, err
	}
	fc, err := ReadFileConfig(cfg.Home)
	if err != nil {
		return nil, err
	}

	ln, err := listen("local listener", cfg.Listen, "listen", "KNOLL_LISTEN", "listen")
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &Server{
		log:          slog.Default().With("component", "server"),
		home:         cfg.Home,
		token:        token,
		nodeID:       nodeID,
		hostName:     defaultNodeName(),
		ctx:          sctx,
		cancel:       cancel,
		localLn:      ln,
		localURL:     LocalURLFor(ln.Addr().String()),
		onboarded:    fc.Onboarded,
		notchView:    fc.NotchView != nil && *fc.NotchView,
		installCLI:   fc.InstallCLI == nil || *fc.InstallCLI,
		links:        fc.Links,
		removing:     map[string]bool{},
		gate:         &runner.LinkGate{},
		cleaned:      make(chan struct{}),
		engineBack:   make(chan struct{}, 1),
		jobs:         jobs.New(nodeID),
		agentCommand: cfg.AgentCommand,
		unlock:       unlock,
	}
	s.removeCtx, s.stopRemovals = context.WithCancel(sctx)
	s.linkMu.Lock() // until findOrphans ends: no link change comes before it
	s.tunnels = tunnel.NewManager(tunnel.ManagerConfig{
		Handler: http.HandlerFunc(s.serveNode),
		Scope:   runner.WithLink,
		Logger:  slog.Default(),
	})
	if cfg.Updates != nil {
		uc := *cfg.Updates
		uc.Home, uc.Logger, uc.Busy, uc.Jobs = cfg.Home, slog.Default(), s.engineBusy, s.jobs
		if uc.Version == "" {
			uc.Version = buildinfo.Version
		}
		uc.RelayHost = s.RelayHost
		s.updates = update.New(uc)
		s.releases = &hubReleases{home: cfg.Home, newSource: uc.NewSource, log: slog.Default().With("component", "releases")}
		if s.releases.newSource == nil {
			s.releases.newSource = update.NewSource
		}
	}
	if err := s.apply(cfg); err != nil {
		ln.Close()
		s.Close()
		return nil, err
	}
	if err := UpdateFileConfig(cfg.Home, func(f *FileConfig) error { f.Listen = ln.Addr().String(); return nil }); err != nil {
		s.Close()
		return nil, err
	}
	if s.updates != nil {
		go s.updates.Run(sctx)
	}
	h, err := hub.New(hub.Config{Backend: s, Home: cfg.Home, Insecure: cfg.InsecureRelay, Logger: slog.Default()})
	if err != nil {
		s.Close()
		return nil, err
	}
	s.hub = h
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /licenses/{file}", licenses)
	for pattern, eh := range cfg.ExtraHandlers {
		mux.Handle(pattern, s.requireLocalToken(eh))
	}
	mux.Handle("/api/", s.requireLocalToken(h))
	mux.Handle("/", webHandler())
	s.localSrv = &http.Server{
		Handler:           h.WithPorts(mux),
		ReadHeaderTimeout: 30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return sctx },
	}
	go func() {
		if err := s.localSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("local listener stopped", "err", err)
		}
	}()
	if cfg.HubStuck != nil {
		go SelfCheck{URL: s.localURL, Interval: SelfCheckInterval, Timeout: SelfCheckTimeout, Failures: SelfCheckFailures,
			DumpDir: filepath.Join(cfg.Home, "logs"), Log: s.log, Stuck: func(dump string) { cfg.HubStuck(s, dump) }}.Run(sctx)
	}
	go func() {
		orphans := s.findOrphans(sctx)
		s.linkMu.Unlock()
		s.deleteOrphans(sctx, orphans)
		close(s.cleaned)
		s.watchOrphans(sctx)
	}()
	go s.updateAgents()
	go s.fillTeams(sctx, 15*time.Second)
	s.log.Info("knoll serving", "url", s.localURL, "relay_host", cfg.RelayHost, "links", len(fc.Links), "version", buildinfo.Version)
	return s, nil
}

// LocalURL is the base URL of the local listener.
func (s *Server) LocalURL() string { return s.localURL }

// LocalToken is the bearer token of the local listener.
func (s *Server) LocalToken() string { return s.token }

// RelayHost reports whether this process hosts a relay, also while the relay starts again.
func (s *Server) RelayHost() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.RelayHost
}

// RelayAddr is the address of the relay listener, "" when no relay runs.
func (s *Server) RelayAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.host == nil {
		return ""
	}
	return s.host.addr
}

// RelaySetupCode is the owner setup code of the relay of this process while it has no owner, else "".
func (s *Server) RelaySetupCode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.host == nil {
		return ""
	}
	return s.host.relay.SetupCode()
}

// RelaySetupCodeFile is the file that holds the owner setup code of the relay of this process (mode 0600).
func (s *Server) RelaySetupCodeFile() string { return relay.SetupCodePath(s.home) }

// Close stops everything gracefully: the local listener, the tunnels, the
// relay host and the runner (dens keep running).
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	defer s.unlock()
	s.stopRemovals()

	if s.hub != nil {
		s.hub.Close() // local recordings end with complete files
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if s.localSrv != nil {
		if err := s.localSrv.Shutdown(ctx); err != nil {
			s.localSrv.Close()
		}
	} else if s.localLn != nil {
		s.localLn.Close()
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	n := s.node
	s.mu.Unlock()
	if n != nil {
		if c, ok := n.closer.(interface{ CloseSoon() }); ok {
			c.CloseSoon() // a job in an engine that does not answer ends soon
		}
	}
	s.jobs.Close() // before the runner: running jobs use it
	if s.updates != nil {
		s.updates.Close()
	}
	s.tunnels.Close()
	s.stopHost(ctx)
	s.sessions.Close() // the shells of the terminals end only here, not when the runner starts again
	err := s.stopNode()
	s.cancel()
	return err
}

// Quit is Close for the quit of the desktop app: it also installs an update that auto mode downloaded. The check for
// running jobs comes first, because Close cancels them.
func (s *Server) Quit() error {
	install := func() {}
	if s.updates != nil {
		install = s.updates.AtQuit()
	}
	err := s.Close()
	install()
	return err
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain")
	io.WriteString(w, "ok\n")
}

// licenses serves the license files of Knoll (LICENSE, NOTICE, THIRD_PARTY_LICENSES) as text,
// without a token: the app opens them in the browser from Settings.
func licenses(w http.ResponseWriter, r *http.Request) {
	text, ok := knoll.Files[r.PathValue("file")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, text)
}

func (s *Server) requireLocalToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			tok, ok = r.URL.Query().Get("token"), true
		}
		if !ok || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(tok)), []byte(s.token)) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"code":"unauthorized","message":"local token required"}}`+"\n")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// serveNode is the Node API that tunnels, the in-process relay and the local
// hub reach. It follows runner restarts, so tunnels survive them.
func (s *Server) serveNode(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	n := s.node
	s.mu.Unlock()
	if n == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":{"code":"unavailable","message":"the runner is off on this node"}}`+"\n")
		return
	}
	switch {
	case r.URL.Path == "/api/v1/links" || strings.HasPrefix(r.URL.Path, "/api/v1/links/"):
		s.serveLinks(w, r)
		return
	case strings.HasPrefix(r.URL.Path, "/api/v1/upgrade/files/"):
		s.serveUpgradeFile(w, r)
		return
	case r.URL.Path == "/api/v1/root-helper/setup":
		s.serveRootSetup(w, r)
		return
	}
	n.handler.ServeHTTP(w, r)
}

// scoped serves the Node API with a fixed link scope.
func (s *Server) scoped(linkID string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveNode(w, r.WithContext(runner.WithLink(r.Context(), linkID)))
	})
}

// apply moves the running components to cfg. On failure it returns the
// error; the caller decides whether to roll back.
func (s *Server) apply(cfg Config) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("server is closed")
	}
	s.cfg = cfg
	s.mu.Unlock()

	s.applyNode(cfg)
	if err := s.applyHost(cfg); err != nil {
		return err
	}
	s.applyTunnels()
	return nil
}

func (s *Server) applyNode(cfg Config) {
	s.mu.Lock()
	cur := s.node
	s.mu.Unlock()
	if cur != nil && (cfg.NoRunner || cur.name != cfg.NodeName || cur.runtime != cfg.Runtime) {
		if err := s.stopNode(); err != nil {
			s.log.Warn("stop runner", "err", err)
		}
		cur = nil
	}
	if cfg.NoRunner || cur != nil {
		if cfg.NoRunner {
			s.mu.Lock()
			s.runnerErr = nil
			s.mu.Unlock()
		}
		return
	}
	h, c, err := startNode(s.ctx, NodeConfig{
		Home: s.home, NodeID: s.nodeID, NodeName: cfg.NodeName, BuiltinOff: cfg.BuiltinEngine == "off",
		DefaultRuntime: cfg.Runtime, Version: buildinfo.Version, Jobs: s.jobs, Sessions: &s.sessions, PortIdleTimeout: cfg.PortIdleTimeout, Updater: nodeUpdater{s},
		Secrets: secretResolver{s}, Entrances: entranceRelay{s}, Clones: cloneRelay{s}, MetricsOff: cfg.Metrics == "off", MetricsHistoryDays: cfg.MetricsHistoryDays,
		LinkGate: s.gate,
		EngineBack: func() {
			select {
			case s.engineBack <- struct{}{}:
			default: // a pass waits already
			}
		},
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runnerErr = err
	if err != nil {
		s.log.Error("runner did not start; this process serves no local node", "err", err)
		return
	}
	s.node = &localNode{name: cfg.NodeName, runtime: cfg.Runtime, handler: h, closer: c}
}

func (s *Server) stopNode() error {
	s.mu.Lock()
	n := s.node
	s.node = nil
	s.mu.Unlock()
	if n == nil || n.closer == nil {
		return nil
	}
	return n.closer.Close()
}

func hostChanged(a, b Config) bool {
	return a.RelayListen != b.RelayListen || a.Relay != b.Relay
}

func (s *Server) applyHost(cfg Config) error {
	s.mu.Lock()
	h := s.host
	s.mu.Unlock()
	if h != nil && (!cfg.RelayHost || hostChanged(h.cfg, cfg)) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		s.stopHost(ctx)
		cancel()
		h = nil
	}
	if cfg.RelayHost && h == nil {
		var err error
		if h, err = s.startHost(cfg); err != nil {
			return err
		}
		s.mu.Lock()
		s.host = h
		s.mu.Unlock()
	}
	if h == nil {
		return nil
	}
	s.mu.Lock()
	n := s.node
	s.mu.Unlock()
	if n == nil {
		h.relay.DetachLocal()
		return nil
	}
	if err := h.relay.AttachLocal(relay.LocalNode{
		ID: s.nodeID, Name: cfg.NodeName, OS: runtime.GOOS, Arch: runtime.GOARCH, Handler: s.scoped(HostLinkID),
	}); err != nil {
		s.log.Warn("attach the local node to the relay", "err", err)
	}
	return nil
}

func relayConfig(home string, r RelayConfig) relay.Config {
	return relay.Config{
		Home: home, PublicURL: r.PublicURL, TrustedProxy: r.TrustedProxy, RoutesURL: r.RoutesURL, RelayPorts: r.RelayPorts,
		Signup: r.Signup, OwnerEmail: r.OwnerEmail, Version: buildinfo.Version,
		Plans: r.Plans, FreeMembers: r.FreeMembers, FreeNodes: r.FreeNodes, FreeDens: r.FreeDens, FreeSeats: r.FreeSeats,
		SeatMembers: r.SeatMembers, SeatNodes: r.SeatNodes, SeatDens: r.SeatDens, SeatPriceUSD: r.SeatPriceUSD,
		FreeTeamsPerUser: r.FreeTeamsPerUser,
		StripeSecretKey:  r.StripeSecretKey, StripeWebhookSecret: r.StripeWebhookSecret, StripePriceID: r.StripePriceID,
		SMTPURL: r.SMTPURL, SMTPFrom: r.SMTPFrom, RequireEmailVerification: r.VerifyEmail(),
		SecretsStore: r.SecretsStore, SecretsPassphraseFile: r.SecretsPassphraseFile, SecretVersions: r.SecretVersions,
		Logger: slog.Default(),
	}
}

func (s *Server) startHost(cfg Config) (*hostRelay, error) {
	if cfg.RelayListen == "" { // an earlier start that failed can have saved the address
		fc, err := ReadFileConfig(s.home)
		if err != nil {
			return nil, err
		}
		cfg.RelayListen = fc.RelayListen
	}
	addr := cmp.Or(cfg.RelayListen, DefaultRelayListen)
	ln, err := listen("relay listener", addr, "relay-listen", "KNOLL_RELAY_LISTEN", "relay_listen")
	if err != nil {
		return nil, err
	}
	if cfg.RelayListen == "" {
		_, dbErr := os.Stat(filepath.Join(s.home, "relay.db")) // before relay.New makes it
		if err := saveRelayListen(s.home, addr); err != nil {
			ln.Close()
			return nil, err
		}
		if dbErr == nil { // a relay from before: other machines can have used it
			s.log.Warn("the relay had no address, and it now listens on this machine only. Other machines cannot connect to it, "+
				"and not to its relay ports and routes ports, which use the same host. To let them connect, set --relay-listen, "+
				"KNOLL_RELAY_LISTEN or relay_listen in config.json, for example to 0.0.0.0:7780, and start Knoll again", "addr", addr, "config", configfile.Path(s.home))
		}
	}
	cfg.RelayListen = addr
	s.mu.Lock()
	s.cfg.RelayListen = addr // the running server uses it from now on
	s.mu.Unlock()
	if addr == savedOpenListen {
		if fc, err := ReadFileConfig(s.home); err == nil && fc.RelayListen == addr {
			s.log.Warn("the relay is open to other machines: relay_listen in config.json is "+savedOpenListen+". An older Knoll "+
				"can have saved this address. If other machines must not connect, set relay_listen to "+DefaultRelayListen+
				" and start Knoll again. To keep the relay open without this warning, set it to 0.0.0.0:7780", "config", configfile.Path(s.home))
		}
	}
	rc := relayConfig(s.home, cfg.Relay)
	rc.LocalURL = LocalURLFor(ln.Addr().String())
	rc.RelayPortsHost, _, _ = net.SplitHostPort(addr)
	if s.updates != nil {
		rc.Updater = relayUpdater{s}
	}
	rl, err := relay.New(rc)
	if err != nil {
		ln.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	rh := rl.Handler()
	mux.Handle("/api/", rh)
	mux.Handle("/p/", rh)
	mux.Handle("GET /install.sh", rh)
	mux.Handle("GET /install.ps1", rh)
	mux.Handle("GET /releases/", rh)
	mux.HandleFunc("/f/", rl.RoutesRedirect)
	mux.Handle("/", webHandler())
	h := &hostRelay{
		cfg: cfg, relay: rl, addr: ln.Addr().String(), done: make(chan struct{}),
		srv: &http.Server{Handler: rl.ClientAddrs(routesSplit(rl, mux)), ReadHeaderTimeout: 30 * time.Second},
	}
	go func() {
		defer close(h.done)
		if err := h.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("relay listener stopped", "err", err)
		}
	}()
	public := cfg.Relay.PublicURL
	if public == "" {
		public = LocalURLFor(h.addr)
	}
	s.log.Info("relay host listening", "addr", h.addr, "url", public, "signup", cfg.Relay.Signup, "plans", cfg.Relay.Plans)
	if rl.SetupCode() != "" {
		s.log.Warn("the relay has no owner: the owner account needs the owner setup code", "file", relay.SetupCodePath(s.home))
	}
	return h, nil
}

// routesSplit serves the routes host with the routes only, and every other
// host with main. The routes host never serves the UI or the API (D1).
func routesSplit(rl *relay.Relay, main http.Handler) http.Handler {
	routes := rl.RoutesHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rl.IsRoutesHost(r.Host) {
			routes.ServeHTTP(w, r)
			return
		}
		main.ServeHTTP(w, r)
	})
}

func (s *Server) stopHost(ctx context.Context) {
	s.mu.Lock()
	h := s.host
	s.host = nil
	s.mu.Unlock()
	if h == nil {
		return
	}
	// Close the relay first: it ends tunnels, which Shutdown does not wait for.
	if err := h.relay.Close(); err != nil {
		s.log.Warn("close relay", "err", err)
	}
	if err := h.srv.Shutdown(ctx); err != nil {
		h.srv.Close()
	}
	<-h.done
}

// applyTunnels runs one tunnel per link while the runner is on. A link with
// a new relay URL or token reconnects (tunnel.Manager.Set).
func (s *Server) applyTunnels() {
	s.tunnelMu.Lock()
	defer s.tunnelMu.Unlock()
	s.setTunnels()
}

// setTunnels is applyTunnels for a caller that holds tunnelMu. It also opens the gates of the links, except
// while a removal works on them.
func (s *Server) setTunnels() {
	s.mu.Lock()
	var want []tunnel.Link
	var open []string
	for _, l := range s.links {
		noTunnel, removing := s.removing[l.ID]
		if !removing {
			open = append(open, l.ID)
		}
		if s.node != nil && !s.closed && !noTunnel {
			want = append(want, tunnel.Link{ID: l.ID, RelayURL: l.RelayURL, NodeToken: l.NodeToken, Insecure: s.cfg.InsecureRelay})
		}
	}
	s.mu.Unlock()
	s.gate.Open(open...)
	s.tunnels.Set(want)
}

// Settings implements hub.Backend.
func (s *Server) Settings() model.Settings {
	links := s.Links()
	s.mu.Lock()
	defer s.mu.Unlock()
	relayHost, runnerOn := s.cfg.RelayHost, !s.cfg.NoRunner
	onboarded, notch, install := s.onboarded, s.notchView, s.installCLI
	relayOpts := s.cfg.Relay
	st := model.Settings{
		NodeName:       s.cfg.NodeName,
		RelayHost:      &relayHost,
		PublicURL:      &relayOpts.PublicURL,
		RoutesURL:      &relayOpts.RoutesURL,
		TrustedProxy:   &relayOpts.TrustedProxy,
		Links:          links,
		RunnerEnabled:  &runnerOn,
		DefaultRuntime: s.cfg.Runtime,
		Onboarded:      &onboarded,
		NotchView:      &notch,
		InstallCLI:     &install,
		InApp:          len(s.cfg.ExtraHandlers) > 0,
	}
	if s.cfg.RelayHost {
		st.RelayListen = cmp.Or(s.cfg.RelayListen, DefaultRelayListen)
		if s.host != nil {
			st.RelayListen = s.host.addr
			st.RelaySetupCode = s.host.relay.SetupCode()
		}
	}
	us, err := update.LoadSettings(s.home)
	if err != nil {
		s.log.Warn("read update settings", "err", err)
	}
	tokenSet := us.Token != ""
	st.UpdateMode, st.UpdateChannel, st.UpdateTokenSet = us.Mode, us.Channel, &tokenSet
	fc, err := ReadFileConfig(s.home)
	if err != nil {
		s.log.Warn("read config.json", "err", err)
	}
	st.ImageUpdateMode, st.ImageSource = fc.imageSettings()
	st.NotchMaxItems, st.NotchPreviews = fc.notchList()
	agentsAuto, engineAuto, login := fc.AgentsAutoUpdateOn(), fc.EngineAutoUpdateOn(), fc.StartAtLoginOn()
	st.AgentsAutoUpdate, st.EngineAutoUpdate, st.StartAtLogin = &agentsAuto, &engineAuto, &login
	return st
}

// Updater implements hub.Backend.
func (s *Server) Updater() hub.Updater {
	if s.updates == nil {
		return nil
	}
	return s.updates
}

// Releases implements hub.Backend.
func (s *Server) Releases() hub.Releases {
	if s.releases == nil {
		return nil
	}
	return s.releases
}

// Updates is the update manager; nil without Config.Updates.
func (s *Server) Updates() *update.Manager { return s.updates }

// engineBusy is why an update must wait although no job blocks it: a runtime that installs or starts without a job
// (the start with Knoll). A runtime with a job waits by the rule of the jobs (jobs.BlocksRestart), with its limit.
func (s *Server) engineBusy(ctx context.Context) string {
	var engines []model.Engine
	if err := s.nodeCall(ctx, http.MethodGet, "/api/v1/engines", &engines); err != nil {
		return ""
	}
	for _, e := range engines {
		if e.JobID == "" && (e.Status == model.EngineInstalling || e.Status == model.EngineStarting) {
			return "The runtime " + e.Name + " is being set up"
		}
	}
	return ""
}

// LocalNode implements hub.Backend: the Node API without a link scope.
func (s *Server) LocalNode() (string, http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.node == nil {
		return s.nodeID, nil
	}
	return s.nodeID, http.HandlerFunc(s.serveNode)
}

// OpenLocalPort implements hub.PortOpener: a tunnel connection to a den
// port of the local node, without a link scope.
func (s *Server) OpenLocalPort(ctx context.Context, den string, port int) (forward.Conn, error) {
	s.mu.Lock()
	n := s.node
	s.mu.Unlock()
	if n == nil {
		return nil, &hub.Error{Status: http.StatusServiceUnavailable, Code: model.ErrUnavailable, Message: "the runner is off on this node"}
	}
	po, ok := n.closer.(interface {
		OpenPort(ctx context.Context, id string, port int, kind string, idle time.Duration) (runner.PortConn, error)
	})
	if !ok {
		return nil, &hub.Error{Status: http.StatusServiceUnavailable, Code: model.ErrUnavailable, Message: "this node cannot open ports"}
	}
	return po.OpenPort(ctx, den, port, runner.PortTunnel, 0)
}

// OpenLocalUDP implements hub.PortOpener: one UDP flow to a den port of
// the local node, without a link scope.
func (s *Server) OpenLocalUDP(ctx context.Context, den string, port, idleSec int) (forward.DatagramConn, error) {
	s.mu.Lock()
	n := s.node
	s.mu.Unlock()
	if n == nil {
		return nil, &hub.Error{Status: http.StatusServiceUnavailable, Code: model.ErrUnavailable, Message: "the runner is off on this node"}
	}
	po, ok := n.closer.(interface {
		OpenUDP(ctx context.Context, id string, port int, idle time.Duration) (runner.UDPConn, error)
	})
	if !ok {
		return nil, &hub.Error{Status: http.StatusServiceUnavailable, Code: model.ErrUnavailable, Message: "this node cannot open ports"}
	}
	c, err := po.OpenUDP(ctx, den, port, time.Duration(idleSec)*time.Second)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Links implements hub.Backend: the links with their tunnel state. It
// re-reads config.json, which `knoll profile rename` may have changed.
func (s *Server) Links() []model.NodeLink {
	if err := s.reloadLinks(); err != nil {
		s.log.Warn("read links", "err", err)
	}
	s.mu.Lock()
	links := append([]StoredLink(nil), s.links...)
	on := s.node != nil
	s.mu.Unlock()
	out := make([]model.NodeLink, 0, len(links))
	for _, l := range links {
		nl := l.public()
		if !on {
			nl.Error = "the runner is off"
		} else if st, ok := s.tunnels.Status(l.ID); ok {
			nl.Connected, nl.Error = st.Connected, st.LastError
		}
		out = append(out, nl)
	}
	return out
}

// HostTeam implements hub.Backend. A profile with this relay URL shows the node as this machine (isAt), except when
// the relay has no public URL and listens on one address that is not loopback.
func (s *Server) HostTeam(ctx context.Context) *model.HostTeam {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return nil
	}
	id, name, ok := host.relay.LocalTeam(ctx)
	if !ok {
		return nil
	}
	relayURL := cmp.Or(host.cfg.Relay.PublicURL, LocalURLFor(host.addr))
	if u, err := tunnel.NormalizeRelayURL(relayURL, true); err == nil {
		relayURL = u
	}
	return &model.HostTeam{RelayURL: relayURL, TeamID: id, TeamName: name, NodeID: s.nodeID}
}

// LinkOn implements hub.Backend: a saved link whose tunnel is connected now, or the node of the relay
// in this process. A link stays saved after its relay removed the node, and then the node id is free there.
func (s *Server) LinkOn(ctx context.Context, p profiles.Entry, team string) (string, hub.LinkProof) {
	if team == "" {
		return "", hub.NoProof
	}
	s.mu.Lock()
	links := append([]StoredLink(nil), s.links...)
	s.mu.Unlock()
	atProfile := func(u string) bool { return tunnel.SameRelay(u, p.RelayURL) }
	links = slices.DeleteFunc(links, func(l StoredLink) bool {
		st, ok := s.tunnels.Status(l.ID)
		return l.TeamID != team || l.NodeID != s.nodeID || !ok || !st.Connected
	})
	for _, l := range links {
		if atProfile(l.RelayURL) {
			return l.ID, hub.ProofLinkURL
		}
	}
	if link, on := s.HostLink(ctx, p); on == team {
		return link, hub.ProofLinkURL
	}
	for _, l := range links {
		if s.proofs.confirmed(ctx, l, p.RelayURL) {
			return l.ID, hub.ProofOtherURL
		}
	}
	for _, l := range links {
		if slices.ContainsFunc(l.PastURLs, atProfile) {
			return l.ID, hub.ProofPastURL
		}
	}
	return "", hub.NoProof
}

// HostLink implements hub.Backend. While the relay is off, or starts again, it has the link and no team.
func (s *Server) HostLink(ctx context.Context, p profiles.Entry) (link, team string) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil && host.isAt(p.RelayURL) {
		team = host.relay.HostTeam(ctx, p.Session)
	}
	return HostLinkID, team
}

// isAt reports whether relayURL is the public URL of the relay, or its listener on loopback.
// A server at another URL can have a token of this relay and is no proof.
func (h *hostRelay) isAt(relayURL string) bool {
	if h.cfg.Relay.PublicURL != "" && tunnel.SameRelay(relayURL, h.cfg.Relay.PublicURL) {
		return true
	}
	norm, err := tunnel.NormalizeRelayURL(relayURL, true)
	if err != nil {
		return false
	}
	u, err := url.Parse(norm)
	host, port, addrErr := net.SplitHostPort(h.addr)
	if err != nil || addrErr != nil || u.Scheme != "http" || u.Path != "" || cmp.Or(u.Port(), "80") != port {
		return false
	}
	at, listens := net.ParseIP(u.Hostname()), net.ParseIP(host)
	switch {
	case u.Hostname() == "localhost":
		return listens.IsLoopback() || listens.IsUnspecified()
	case listens.IsUnspecified():
		return at.IsLoopback() && (at.To4() != nil || listens.To4() == nil)
	}
	return listens.IsLoopback() && listens.Equal(at)
}

// loadFileConfig reads config.json for reloadLinks. Tests replace it.
var loadFileConfig = ReadFileConfig

func (s *Server) reloadLinks() error {
	s.tunnelMu.Lock()
	defer s.tunnelMu.Unlock()
	fc, err := loadFileConfig(s.home)
	if err != nil {
		return err
	}
	s.mu.Lock()
	old := s.links
	s.links = fc.Links
	s.mu.Unlock()
	s.setTunnels()
	// A link that comes back, for example with a restored file, keeps its dens: a removal that waits ends.
	var back []string
	for _, l := range fc.Links {
		if !hasLink(old, l.ID) {
			back = append(back, l.ID)
		}
	}
	if len(back) > 0 {
		if err := clearRemoved(s.ctx, s.home, back...); err != nil {
			s.log.Warn("keep the dens of a link that is back", "links", back, "err", err)
		}
	}
	return nil
}

// CreateLink implements hub.Backend: register this node in a team and
// connect the link's tunnel. Linking the same team again renews the token.
func (s *Server) CreateLink(ctx context.Context, req model.LinkRequest) (model.NodeLink, error) {
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	return s.createLink(ctx, req)
}

// createLink is CreateLink for a caller that holds linkMu.
func (s *Server) createLink(ctx context.Context, req model.LinkRequest) (model.NodeLink, error) {
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg.NoRunner {
		return model.NodeLink{}, hub.Conflict("the runner is off: there is no node to link")
	}
	reg := model.RegisterNodeRequest{NodeID: s.nodeID, Name: cfg.NodeName, OS: runtime.GOOS, Arch: runtime.GOARCH}
	l, err := registerLink(ctx, s.home, cfg.InsecureRelay, reg, req)
	if err != nil {
		return model.NodeLink{}, err
	}
	if l, err = saveLink(s.home, l); err != nil {
		return model.NodeLink{}, err
	}
	if err := s.reloadLinks(); err != nil {
		return model.NodeLink{}, err
	}
	return s.awaitLink(ctx, l), nil
}

// awaitLink gives the state of l, with the tunnel up when it comes up quickly.
func (s *Server) awaitLink(ctx context.Context, l StoredLink) model.NodeLink {
	deadline := time.Now().Add(5 * time.Second)
	for {
		nl := l.public()
		for _, cur := range s.Links() {
			if cur.ID == l.ID {
				nl = cur
			}
		}
		if _, h := s.LocalNode(); h == nil || nl.Connected || time.Now().After(deadline) || ctx.Err() != nil {
			return nl
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// SetLinkURL implements hub.Backend: move a link to a new URL of its relay
// and reconnect its tunnel. The link keeps its id, token, owner and dens.
func (s *Server) SetLinkURL(ctx context.Context, id, relayURL string) (model.NodeLink, error) {
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	s.mu.Lock()
	insecure := s.cfg.InsecureRelay
	s.mu.Unlock()
	l, moved, err := moveLink(ctx, s.home, insecure, id, relayURL)
	if err != nil {
		return model.NodeLink{}, err
	}
	if err := s.reloadLinks(); err != nil {
		return model.NodeLink{}, err
	}
	if !moved {
		ctx, cancel := context.WithCancel(ctx)
		cancel() // no reconnect to wait for
		return s.awaitLink(ctx, l), nil
	}
	s.log.Info("link moved to a new relay URL", "link", id, "relay", l.RelayURL)
	return s.awaitLink(ctx, l), nil
}

// DeleteLink implements hub.Backend: unregister the node from the link's
// team, close the tunnel and delete the link's dens. A lost link has only dens.
func (s *Server) DeleteLink(_ context.Context, id string, counted []string) error {
	s.linkMu.Lock()
	gone, err := s.removeLinks([]string{id}, counted, rmLinkYes(id))
	s.linkMu.Unlock()
	return errors.Join(err, s.deleteDens(gone))
}

// removal is a removal of links that runs: their gates are closed.
type removal struct {
	ids    []string
	reopen []string            // the links whose gate it closed
	dens   map[string][]string // the dens of each link at its start
}

// goneLink is a removed link whose dens must still go. noProof: the dens have no mark in knoll.db.
type goneLink struct {
	id      string
	dens    []string
	noProof error
}

// removeLinks removes links, but not their dens: the caller gives the result to deleteDens after it unlocked
// linkMu. counted and yes: see checkCounted. Callers hold linkMu.
func (s *Server) removeLinks(ids, counted []string, yes string) ([]goneLink, error) {
	r, err := s.beginRemoval(ids, counted, yes)
	if err != nil {
		return nil, err
	}
	return s.finishRemoval(r)
}

// beginRemoval closes the gates of links and reads their dens. After an error the gates are as before. Else the
// caller must call finishRemoval. Callers hold linkMu.
func (s *Server) beginRemoval(ids, counted []string, yes string) (r removal, err error) {
	for _, id := range ids {
		if id == "" || id == HostLinkID { // the gates of the local dens and of the relay of this process
			return r, hub.NotFound("no link %q", id)
		}
	}
	s.tunnelMu.Lock() // setTunnels must not open a gate with an older view
	s.setRemoving(ids, false)
	r = removal{ids: ids, reopen: s.gate.Close(ids...)}
	s.tunnelMu.Unlock()
	defer func() {
		if err != nil {
			s.endRemoval(r.ids, r.reopen)
		}
	}()
	if r.dens, err = densOfLinks(s.ctx, s.home); err != nil {
		return r, err
	}
	for _, id := range ids {
		if err := checkCounted(id, r.dens[id], counted, yes); err != nil {
			return r, err
		}
	}
	return r, nil
}

// finishRemoval closes the tunnels of the links and removes the links. Only Close stops it, not a caller that
// leaves, also when that caller waited for linkMu. Callers hold linkMu.
func (s *Server) finishRemoval(r removal) ([]goneLink, error) {
	defer func() { s.endRemoval(r.ids, r.reopen) }()
	s.tunnelMu.Lock()
	s.setRemoving(r.ids, true)
	s.setTunnels()
	s.tunnelMu.Unlock()
	var gone []goneLink
	var errs []error
	for _, id := range r.ids {
		noProof, err := s.deleteLink(id, r.dens[id])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		gone = append(gone, goneLink{id, r.dens[id], noProof})
		if noProof == nil { // else the dens can stay as a lost link
			r.reopen = slices.DeleteFunc(r.reopen, func(o string) bool { return o == id })
		}
	}
	return gone, errors.Join(errs...)
}

func (s *Server) setRemoving(ids []string, noTunnel bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		s.removing[id] = noTunnel
	}
}

// endRemoval opens the gates reopen, and the gates and the tunnels of the links that config.json still has.
func (s *Server) endRemoval(ids, reopen []string) {
	s.mu.Lock()
	for _, id := range ids {
		delete(s.removing, id)
	}
	s.mu.Unlock()
	s.gate.Open(reopen...)
	if err := s.reloadLinks(); err != nil {
		s.log.Warn("read links", "err", err)
		s.applyTunnels()
	}
}

// deleteLink removes link id from the relay, config.json and this server. noProof: see removeLink.
func (s *Server) deleteLink(id string, dens []string) (noProof, err error) {
	s.mu.Lock()
	insecure := s.cfg.InsecureRelay
	s.mu.Unlock()
	noProof, err = removeLink(s.removeCtx, s.home, insecure, id, dens)
	if err != nil {
		return nil, err
	}
	// Not reloadLinks: when it cannot read the file, the server would keep the removed link.
	s.tunnelMu.Lock()
	s.mu.Lock()
	s.links = slices.DeleteFunc(slices.Clone(s.links), func(l StoredLink) bool { return l.ID == id })
	s.mu.Unlock()
	s.tunnelMu.Unlock()
	return noProof, nil
}

// deleteDens deletes the dens of removed links. Callers do not hold linkMu.
func (s *Server) deleteDens(gone []goneLink) error {
	var errs []error
	for _, g := range gone {
		errs = append(errs, s.deleteLinkDens(s.ctx, g))
		if g.noProof == nil {
			continue
		}
		if lost, err := findLostLink(s.ctx, s.home, g.id); lost != nil || err != nil {
			errs = append(errs, g.noProof) // no start deletes the dens that stay
			continue
		}
		s.log.Warn("the removal of a link has no proof in knoll.db, but no den of the link is left", "link", g.id, "err", g.noProof)
	}
	return errors.Join(errs...)
}

// DeleteProfileLinks implements hub.Backend.
func (s *Server) DeleteProfileLinks(_ context.Context, profile string, counted []string) error {
	gone, err := s.removeProfileLinks(profile, counted)
	return errors.Join(err, s.deleteDens(gone))
}

func (s *Server) removeProfileLinks(profile string, counted []string) ([]goneLink, error) {
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	if err := s.reloadLinks(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	var ids []string
	for _, l := range s.links {
		if l.Profile == profile {
			ids = append(ids, l.ID)
		}
	}
	s.mu.Unlock()
	if len(ids) == 0 {
		return nil, nil
	}
	return s.removeLinks(ids, counted, rmProfileYes(profile))
}

// nodeCallError is an error answer of the local Node API.
type nodeCallError struct {
	status      int
	detail, msg string
}

func (e *nodeCallError) Error() string { return e.msg }

// nodeCall calls the local Node API in ctx (which carries the link scope).
func (s *Server) nodeCall(ctx context.Context, method, path string, out any) error {
	_, h := s.LocalNode()
	if h == nil {
		return errors.New("the runner is off")
	}
	req, err := http.NewRequestWithContext(ctx, method, path, nil)
	if err != nil {
		return err
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	h.ServeHTTP(rec, req)
	if rec.status >= 300 {
		var body model.ErrorBody
		_ = json.Unmarshal(rec.body.Bytes(), &body)
		return &nodeCallError{status: rec.status, detail: body.Error.Detail,
			msg: fmt.Sprintf("%s %s: status %d: %s", method, path, rec.status, strings.TrimSpace(rec.body.String()))}
	}
	if out != nil {
		return json.Unmarshal(rec.body.Bytes(), out)
	}
	return nil
}

// deleteLinkDens deletes the dens of a removed link. What stays goes when its engine answers (watchOrphans) or at the
// next start, for example without a runner, or while another engine is in use than the one that has the containers.
// Links and dens can change at the same time, so checkOrphan looks at each den again, directly before its delete.
func (s *Server) deleteLinkDens(ctx context.Context, g goneLink) error {
	if g.id == "" || g.id == HostLinkID {
		return fmt.Errorf("%q is not the id of a node link", g.id) // the scope "" has every local den
	}
	if _, h := s.LocalNode(); h == nil {
		return nil
	}
	ctx = runner.WithReachableOnly(runner.WithLink(ctx, g.id))
	var errs []error
	for _, den := range g.dens {
		var stop error
		err := s.nodeCall(runner.WithDeleteCheck(ctx, func() error {
			stop = s.checkOrphan(ctx, g, den)
			return stop
		}), http.MethodDelete, "/api/v1/dens/"+url.PathEscape(den), nil)
		if stop != nil {
			return errors.Join(append(errs, stop)...)
		}
		var ne *nodeCallError
		if errors.As(err, &ne) && ne.detail == model.DetailEngineNotReady {
			s.log.Warn("the runtime of a den of a removed link does not answer; Knoll deletes the den when it answers", "link", g.id, "den", den)
			continue
		}
		if ne != nil && ne.detail == model.DetailEngineOther {
			s.log.Warn("another engine is in use than the one that has a den of a removed link; Knoll deletes the den when its engine is in use. "+
				"When its engine is gone, run `knoll den rm --forget`", "link", g.id, "den", den)
			continue
		}
		if ne != nil && ne.status == http.StatusNotFound {
			continue // a user or another removal deleted it before, or it moved
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// checkOrphan gives an error when den of the removed link g, and the dens after it, must stay: config.json has the
// link again or cannot be read, or the den lost its mark.
func (s *Server) checkOrphan(ctx context.Context, g goneLink, den string) error {
	fc, err := ReadFileConfig(s.home)
	if err != nil {
		return fmt.Errorf("the other dens of link %s stay, because Knoll cannot read config.json: %w", g.id, err)
	}
	if hasLink(fc.Links, g.id) {
		return errors.Join(hub.Conflict("config.json has link %s again, so the other dens of the link stay", g.id), clearRemoved(ctx, s.home, g.id))
	}
	if g.noProof != nil {
		return nil
	}
	uses, err := store.LinkUses(ctx, dbPath(s.home))
	if err != nil {
		return fmt.Errorf("the other dens of link %s stay: %w", g.id, err)
	}
	if !slices.ContainsFunc(uses, func(u store.LinkUse) bool { return u.LinkID == g.id && slices.Contains(u.Removed, den) }) {
		return hub.Conflict("config.json had link %s again, so the other dens of the link stay", g.id)
	}
	return nil
}

// fillTeams completes links and profiles without a team (migrated while
// their relay did not answer) from the profile's default team. It retries
// every interval until done.
func (s *Server) fillTeams(ctx context.Context, interval time.Duration) {
	for {
		if s.fillTeamsOnce(ctx) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (s *Server) fillTeamsOnce(ctx context.Context) (done bool) {
	s.mu.Lock()
	var missing []StoredLink
	for _, l := range s.links {
		if l.TeamID == "" && l.Profile != "" {
			missing = append(missing, l)
		}
	}
	insecure := s.cfg.InsecureRelay
	s.mu.Unlock()
	if len(missing) == 0 {
		return true
	}
	ps, err := profiles.Open(s.home)
	if err != nil {
		return true
	}
	done = true
	for _, l := range missing {
		e, err := ps.Get(l.Profile)
		if err != nil {
			continue // the profile is gone: nothing to ask
		}
		api, err := relayAPI(e.RelayURL, e.Session, insecure)
		if err != nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		me, err := api.Me(cctx)
		cancel()
		if err != nil || me.Team == nil {
			done = false
			continue
		}
		team := *me.Team
		err = UpdateFileConfig(s.home, func(fc *FileConfig) error {
			for i := range fc.Links {
				if fc.Links[i].ID == l.ID && fc.Links[i].TeamID == "" {
					fc.Links[i].TeamID, fc.Links[i].TeamName = team.ID, team.Name
				}
			}
			return nil
		})
		if err != nil {
			done = false
			continue
		}
		if e.Team == "" {
			e.Team = team.ID
			if err := ps.Put(e); err != nil {
				s.log.Warn("save profile team", "profile", e.Name, "err", err)
			}
		}
		s.log.Info("link team filled in", "link", l.ID, "team", team.Name)
	}
	if err := s.reloadLinks(); err != nil {
		return false
	}
	return done
}

// UpdateSettings implements hub.Backend: it applies in without a restart. Nil pointers and empty strings keep the value.
// Clients send back what they read, so the value of a flag or a variable goes to config.json only when it changes.
func (s *Server) UpdateSettings(ctx context.Context, in model.Settings) (model.Settings, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	old, oldOnboarded, oldNotch, oldInstall := s.cfg, s.onboarded, s.notchView, s.installCLI
	s.mu.Unlock()

	next := old
	if v := strings.TrimSpace(in.NodeName); v != "" {
		if len(v) > 100 {
			return model.Settings{}, hub.BadRequest("node name is too long")
		}
		next.NodeName = v
	}
	if in.RelayHost != nil {
		next.RelayHost = *in.RelayHost
	}
	if v := strings.TrimSpace(in.RelayListen); v != "" && v != s.RelayAddr() { // the address in use is no change
		next.RelayListen = v
	}
	option := func(dst, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	option(&next.Relay.PublicURL, in.PublicURL)
	option(&next.Relay.RoutesURL, in.RoutesURL)
	option(&next.Relay.TrustedProxy, in.TrustedProxy)
	if in.RunnerEnabled != nil {
		next.NoRunner = !*in.RunnerEnabled
	}
	if in.DefaultRuntime != "" {
		next.Runtime = in.DefaultRuntime
	}
	if err := next.Validate(); err != nil {
		return model.Settings{}, hub.BadRequest("%v", err)
	}
	var token *string
	if in.UpdateToken != nil {
		t, err := checkUpdateToken(*in.UpdateToken)
		if err != nil {
			return model.Settings{}, err
		}
		token = &t
	}
	if (in.UpdateMode != "" && !update.ValidMode(in.UpdateMode)) || (in.UpdateChannel != "" && !update.ValidChannel(in.UpdateChannel)) {
		return model.Settings{}, hub.BadRequest("update mode must be auto, ask or off and channel stable or beta")
	}
	if n := in.NotchMaxItems; n != nil && (*n < model.NotchMaxItemsMin || *n > model.NotchMaxItemsMax) {
		return model.Settings{}, hub.BadRequest("notch_max_items must be between %d and %d", model.NotchMaxItemsMin, model.NotchMaxItemsMax)
	}
	if err := ValidateImageSettings(in.ImageUpdateMode, in.ImageSource); err != nil {
		return model.Settings{}, hub.BadRequest("%v", err)
	}
	pick := func(p *bool, cur bool) bool {
		if p != nil {
			return *p
		}
		return cur
	}
	onboarded, notch, install := pick(in.Onboarded, oldOnboarded), pick(in.NotchView, oldNotch), pick(in.InstallCLI, oldInstall)
	s.mu.Lock()
	s.onboarded, s.notchView, s.installCLI = onboarded, notch, install
	s.mu.Unlock()
	if err := s.apply(next); err != nil {
		s.mu.Lock()
		s.onboarded, s.notchView, s.installCLI = oldOnboarded, oldNotch, oldInstall
		s.mu.Unlock()
		if rerr := s.apply(old); rerr != nil {
			s.log.Error("roll back settings", "err", rerr)
		}
		return model.Settings{}, hub.Conflict("%v", err)
	}
	if err := UpdateFileConfig(s.home, func(f *FileConfig) error {
		plain := Defaults(s.home) // without flags and variables
		plain.NodeName = s.hostName
		f.applyTo(&plain)
		setChanged(&f.RelayListen, old.RelayListen, next.RelayListen) // no change: it can come from a flag, or startHost saved it
		saveOption(&f.NodeName, in.NodeName != "", old.NodeName, next.NodeName, plain.NodeName)
		saveOption(&f.PublicURL, in.PublicURL != nil, old.Relay.PublicURL, next.Relay.PublicURL, plain.Relay.PublicURL)
		saveOption(&f.RoutesURL, in.RoutesURL != nil, old.Relay.RoutesURL, next.Relay.RoutesURL, plain.Relay.RoutesURL)
		saveOption(&f.TrustedProxy, in.TrustedProxy != nil, old.Relay.TrustedProxy, next.Relay.TrustedProxy, plain.Relay.TrustedProxy)
		saveOption(&f.Runtime, in.DefaultRuntime != "", old.Runtime, next.Runtime, plain.Runtime)
		saveOption(&f.RelayHost, in.RelayHost != nil, old.RelayHost, next.RelayHost, plain.RelayHost)
		saveOption(&f.NoRunner, in.RunnerEnabled != nil, old.NoRunner, next.NoRunner, plain.NoRunner)
		f.Onboarded = onboarded
		f.NotchView = &notch
		f.InstallCLI = &install
		if in.NotchMaxItems != nil {
			f.NotchMaxItems = in.NotchMaxItems
		}
		if in.NotchPreviews != nil {
			f.NotchPreviews = in.NotchPreviews
		}
		if in.ImageUpdateMode != "" {
			f.ImageUpdateMode = in.ImageUpdateMode
		}
		if in.ImageSource != "" {
			f.ImageSource = in.ImageSource
		}
		if in.AgentsAutoUpdate != nil {
			f.AgentsAutoUpdate = in.AgentsAutoUpdate
		}
		if in.EngineAutoUpdate != nil {
			f.EngineAutoUpdate = in.EngineAutoUpdate
		}
		if in.StartAtLogin != nil {
			f.StartAtLogin = in.StartAtLogin
		}
		return nil
	}); err != nil {
		return model.Settings{}, err
	}
	if err := update.SaveSettings(s.home, in.UpdateMode, in.UpdateChannel, token); err != nil {
		return model.Settings{}, err
	}
	if token != nil {
		s.tokenChanged()
	} else if s.updates != nil {
		s.updates.SettingsChanged()
	}
	st := s.Settings()
	if old.SettingsChanged != nil {
		old.SettingsChanged()
	}
	return st, nil
}

// recorder is a minimal in-memory ResponseWriter for in-process Node API calls.
type recorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.body.Write(b)
}

// ensureSecretFile reads a hex value from path or creates it with n random bytes.
func ensureSecretFile(path string, n int) (string, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if v := strings.TrimSpace(string(b)); v != "" {
			return v, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	v := hex.EncodeToString(buf)
	// A fresh machine has no $KNOLL_HOME yet, for example on the first
	// `knoll link add` before any `knoll serve`.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := configfile.WriteAtomic(path, []byte(v+"\n"), 0o600); err != nil {
		return "", err
	}
	return v, nil
}

func defaultNodeName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "node"
	}
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	return h
}
