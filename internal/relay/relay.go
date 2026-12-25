// Package relay is the relay host: users, teams and permissions, login
// forms, node registration per team, the node tunnel endpoint, and the
// proxy that routes /api/v1/nodes/{id}/... to a node through its tunnel
// after a permission check.
package relay

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/billing"
	"github.com/mburakdonmez/knoll/internal/mailer"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/portlink"
	"github.com/mburakdonmez/knoll/internal/secrets"
	"github.com/mburakdonmez/knoll/internal/update"
)

// Plan defaults (docs/ARCHITECTURE.md, Configuration).
const (
	DefaultFreeMembers      = 2
	DefaultFreeNodes        = 3
	DefaultFreeDens         = 5
	DefaultFreeSeats        = 2
	DefaultSeatMembers      = 1
	DefaultSeatNodes        = 10
	DefaultSeatDens         = 100
	DefaultSeatPriceUSD     = 5
	DefaultFreeTeamsPerUser = 1
)

// Config of a relay host: every relay row of the Configuration table.
// Zero plan numbers take the defaults above.
type Config struct {
	Home string // directory of relay.db
	Name string // shown by /api/v1/relay/info and in emails
	// PublicURL is the base URL of links. Emails use only it, so SMTP needs it. "" = from the request for answers to the caller.
	PublicURL string
	// TrustedProxy lists the reverse proxies (IPs or CIDRs, comma-separated) whose X-Forwarded-* headers count. "" = none.
	TrustedProxy string
	Signup       string // "open" (default), "invite" or "closed"
	// OwnerEmail is the relay operator (admin API) and owns the team of the
	// host's own node. Empty means the first user. This email may sign up
	// when signup is not open.
	OwnerEmail string
	Version    string

	Plans            bool // false: every team is unlimited
	FreeMembers      int
	FreeNodes        int
	FreeDens         int
	FreeSeats        int
	SeatMembers      int
	SeatNodes        int
	SeatDens         int
	SeatPriceUSD     float64
	FreeTeamsPerUser int

	StripeSecretKey     string
	StripeWebhookSecret string
	StripePriceID       string
	StripeAPIBase       string // tests; default Stripe

	SMTPURL                  string // smtp(s)://user:pass@host:port
	SMTPFrom                 string
	RequireEmailVerification bool // needs SMTP; server.RelayConfig turns it on by default with SMTP

	Mail         mailer.Sender // tests: replaces SMTPURL
	PollInterval time.Duration // node poll interval, default 15 s
	Now          func() time.Time
	Logger       *slog.Logger
	// Updater updates the relay host's Knoll for the operator. Nil: the
	// admin update endpoints answer 404.
	Updater Updater

	// SecretsStore is where the master key of team secrets lives: auto
	// (default), off, file, file:plain, keychain, dpapi, secret-service or
	// systemd-creds. A store that the operator chose (relay_settings) replaces it.
	SecretsStore          string
	SecretsPassphraseFile string // passphrase of the file store
	SecretVersions        int    // versions kept per secret; 0: model.SecretDefaultKeep
	// SecretsOptions replaces the store options (tests). Nil: Dir is Home/relay.
	SecretsOptions *secrets.Options
	// ReleaseSource is where the relay reads its release files. Nil: the update settings of Home.
	ReleaseSource func() *update.Source
	// Sleep waits d before a TOTP code of the next period (tests: a fake clock). Nil: a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// ClockSource reads the time of a trusted host for the clock check. Nil: the Date of ReleaseSource.
	ClockSource func(ctx context.Context) (host string, date time.Time, err error)

	// RoutesURL is the routes host (--routes-url): https://*.domain (a host
	// for each route), https://host:a-b (a port for each route) or
	// https://host (one shared origin). "" = no routes. A stored value wins.
	RoutesURL string
	// LocalURL is the URL of the relay listener: the base of the route
	// login page when PublicURL is empty.
	LocalURL string
	// RouteRootCAs verifies https origins of routes with TLS verify on
	// (tests). Nil: the system roots.
	RouteRootCAs *x509.CertPool
	// RelayPorts is the range of relay ports (--relay-ports, "20000-20099").
	// "" = no relay ports. A value that the operator stored replaces it.
	RelayPorts string
	// RelayPortsHost is the address that relay ports bind (the host of --relay-listen).
	RelayPortsHost string
}

// Updater is the Knoll updater of the relay host process.
// It runs the same upgrade as a node: the release the operator saw (version), and the release files of
// the operator's hub (from_hub).
type Updater interface {
	Status() *model.UpdateStatus // nil: the process has no updater
	Upgrade(ctx context.Context, req model.UpgradeRequest) (model.UpgradeResponse, error)
	// ReceiveFile hands one release file (the body of r) to the upgrade job that waits for it.
	ReceiveFile(w http.ResponseWriter, r *http.Request, name string)
}

// LocalNode is the node of the process that hosts the relay. It joins the
// operator's first owned team through an in-process connection.
type LocalNode struct {
	ID      string
	Name    string
	OS      string
	Arch    string
	Handler http.Handler // the Node API, rooted at "/"
}

// Relay is a running relay host.
type Relay struct {
	cfg      Config
	log      *slog.Logger
	store    *store
	mail     *mailer.Mailer
	billing  billing.Provider // nil when billing is off
	limiter  *rateLimiter     // logins, signups, codes: per client IP
	secrets  *secrets.Manager // master key of team secrets
	mailRate *rateLimiter     // emails per recipient

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	ports  portlink.Tokens[portGrant] // the tokens of /p/<token>/

	mu        sync.Mutex
	links     map[nodeKey]*link
	teamLocks map[string]*sync.Mutex
	inflight  map[string]int // reserved den creates per team
	local     *LocalNode
	// signupStored is the signup mode stored in relay.db; "" means the flag applies.
	signupStored string
	// secretsStored is the key store stored in relay.db ("" : the flag
	// applies), with its passphrase file (knoll admin secrets migrate).
	secretsStored, secretsPassFile string
	unlockRate                     *rateLimiter // passphrase guesses of the whole relay
	localKey                       *nodeKey
	useGrants                      map[string]*useGrant   // one-time grants of secret uses in flight
	clones                         map[string]*cloneGrant // clones to another node in flight, by clone id
	closed                         bool
	releases                       releaseCache // the app release of cfg.Version
	imageRelease                   releaseCache // images-<images.Version>
	clock                          clockState   // the last clock check

	entr          entranceRuntime               // relay entrances in memory
	routeCodes    portlink.Tokens[routeCode]    // one-time route login codes
	routeSessions portlink.Tokens[routeSession] // route visitors
	routesStored  string                        // stored routes URL; "": the flag applies
	modesStored   []string                      // stored entrance modes; nil: the defaults
	noOwnerCheck  bool                          // tests: measure routes without the owner check
	portsStored   string                        // stored relay port range; "": the flag applies
	limits        limitSet                      // team limits of public and link entrances
	rports        relayPortSet                  // listening relay ports
	setupCode     string                        // owner setup code while the relay has no owner
	proxies       []netip.Prefix                // TrustedProxy
	rtports       routePortSet                  // listening ports of the routes URL (port mode)
}

// New opens (or creates, or migrates) relay.db in cfg.Home.
func New(cfg Config) (*Relay, error) {
	if cfg.Home == "" {
		return nil, errors.New("relay: Home is required")
	}
	switch cfg.Signup {
	case "":
		cfg.Signup = "open"
	case "open", "invite", "closed":
	default:
		return nil, fmt.Errorf("relay: signup must be open, invite or closed, got %q", cfg.Signup)
	}
	for _, v := range []int{cfg.FreeMembers, cfg.FreeNodes, cfg.FreeDens, cfg.FreeSeats, cfg.SeatMembers, cfg.SeatNodes, cfg.SeatDens, cfg.FreeTeamsPerUser} {
		if v < 0 {
			return nil, errors.New("relay: plan numbers must not be negative")
		}
	}
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&cfg.FreeMembers, DefaultFreeMembers)
	def(&cfg.FreeNodes, DefaultFreeNodes)
	def(&cfg.FreeDens, DefaultFreeDens)
	def(&cfg.FreeSeats, DefaultFreeSeats)
	def(&cfg.SeatMembers, DefaultSeatMembers)
	def(&cfg.SeatNodes, DefaultSeatNodes)
	def(&cfg.SeatDens, DefaultSeatDens)
	def(&cfg.FreeTeamsPerUser, DefaultFreeTeamsPerUser)
	if cfg.SeatPriceUSD == 0 {
		cfg.SeatPriceUSD = DefaultSeatPriceUSD
	}
	if cfg.PublicURL != "" {
		u, err := url.Parse(cfg.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("relay: public URL %q must be http(s)://host[:port]", cfg.PublicURL)
		}
		cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	}
	if cfg.RoutesURL != "" {
		v, err := checkRoutesURL(cfg.RoutesURL, cfg.PublicURL)
		if err != nil {
			return nil, fmt.Errorf("relay: %w", err)
		}
		cfg.RoutesURL = v
	}
	if _, _, err := parsePortRange(cfg.RelayPorts); err != nil {
		return nil, fmt.Errorf("relay: %w", err)
	}
	if err := checkRouteRanges(cfg.RoutesURL, cfg.RelayPorts); err != nil {
		return nil, fmt.Errorf("relay: %w", err)
	}
	if cfg.Name == "" {
		cfg.Name = "Knoll relay"
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 15 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	log := cfg.Logger.With("component", "relay")
	cfg.OwnerEmail = normalizeEmail(cfg.OwnerEmail)

	var mail *mailer.Mailer
	if cfg.Mail != nil {
		mail = mailer.WithSender(cfg.Mail, log)
	} else {
		var err error
		if mail, err = mailer.New(cfg.SMTPURL, cfg.SMTPFrom, log); err != nil {
			return nil, fmt.Errorf("relay: %w", err)
		}
	}
	if mail.Configured() && cfg.PublicURL == "" {
		return nil, errors.New("relay: email (SMTP) needs a public URL (--public-url): links in emails never come from the request")
	}
	proxies, err := parseTrustedProxy(cfg.TrustedProxy)
	if err != nil {
		return nil, fmt.Errorf("relay: %w", err)
	}
	if cfg.RequireEmailVerification && !mail.Configured() {
		return nil, errors.New("relay: email verification needs SMTP (KNOLL_SMTP_URL)")
	}

	if err := os.MkdirAll(cfg.Home, 0o700); err != nil {
		return nil, fmt.Errorf("relay: create home: %w", err)
	}
	st, err := openStore(cfg.Home, cfg.Now)
	if err != nil {
		return nil, err
	}
	rl := &Relay{
		cfg:       cfg,
		log:       log,
		store:     st,
		mail:      mail,
		limiter:   newRateLimiter(10, time.Minute, cfg.Now),
		mailRate:  newRateLimiter(5, time.Hour, cfg.Now),
		links:     map[nodeKey]*link{},
		teamLocks: map[string]*sync.Mutex{},
		inflight:  map[string]int{},
	}
	if rl.signupStored, err = loadSignup(st); err != nil {
		st.close()
		return nil, fmt.Errorf("relay: %w", err)
	}
	if rl.secretsStored, rl.secretsPassFile, err = loadSecretsSetting(st); err != nil {
		st.close()
		return nil, fmt.Errorf("relay: %w", err)
	}
	if rl.routesStored, rl.modesStored, err = loadEntranceSettings(st); err != nil {
		st.close()
		return nil, fmt.Errorf("relay: %w", err)
	}
	if rl.portsStored, _, err = st.setting(context.Background(), settingRelayPorts); err != nil {
		st.close()
		return nil, fmt.Errorf("relay: %w", err)
	}
	rl.proxies = proxies
	if rl.setupCode, err = rl.loadSetupCode(context.Background()); err != nil {
		st.close()
		return nil, fmt.Errorf("relay: %w", err)
	}
	if rl.limits.def, err = loadLimitDefault(st); err != nil {
		st.close()
		return nil, fmt.Errorf("relay: %w", err)
	}
	rl.routeCodes.TTL, rl.routeSessions.TTL = routeCodeTTL, routeSessionIdle
	rl.unlockRate = newRateLimiter(unlockTries, time.Minute, cfg.Now)
	if cfg.Plans && cfg.StripeSecretKey != "" && cfg.StripeWebhookSecret != "" && cfg.StripePriceID != "" {
		rl.billing, err = billing.New(billing.Config{
			SecretKey: cfg.StripeSecretKey, WebhookSecret: cfg.StripeWebhookSecret, PriceID: cfg.StripePriceID,
			PublicURL: cfg.PublicURL, APIBase: cfg.StripeAPIBase,
		}, billingStore{st})
		if err != nil {
			st.close()
			return nil, fmt.Errorf("relay: billing: %w", err)
		}
	}
	if cfg.SecretVersions <= 0 {
		rl.cfg.SecretVersions = model.SecretDefaultKeep
	}
	rl.ctx, rl.cancel = context.WithCancel(context.Background())
	rl.secrets = rl.openSecrets(rl.ctx)
	if err := rl.startRelayPorts(rl.ctx); err != nil {
		rl.log.Warn("start relay ports", "err", err)
	}
	if err := rl.applyRoutes(rl.ctx); err != nil {
		rl.log.Warn("start routes ports", "err", err)
	}
	if rl.routesSpec().mode == routesShared {
		rl.log.Warn("the routes URL is one shared origin: routes run only while the relay has one team. Use https://*.<domain> or https://<host>:<from>-<to>",
			"routes_url", rl.routesURL())
	}
	return rl, nil
}

// Close disconnects every node and closes the database.
func (rl *Relay) Close() error {
	rl.mu.Lock()
	if rl.closed {
		rl.mu.Unlock()
		return nil
	}
	rl.closed = true
	links := make([]*link, 0, len(rl.links))
	for _, l := range rl.links {
		links = append(links, l)
	}
	rl.links = map[nodeKey]*link{}
	rl.mu.Unlock()

	rl.cancel()
	rl.stopRelayPorts()
	rl.stopRoutePorts()
	for _, l := range links {
		l.close()
	}
	rl.entr.mu.Lock()
	for id, t := range rl.entr.grace {
		t.Stop()
		delete(rl.entr.grace, id)
	}
	rl.entr.mu.Unlock()
	rl.wg.Wait()
	return rl.store.close()
}

// Catalog is the relay's plan catalog.
func (rl *Relay) Catalog() model.PlanCatalog {
	c := rl.cfg
	return model.PlanCatalog{
		Enabled: c.Plans, FreeMembers: c.FreeMembers, FreeNodes: c.FreeNodes, FreeDens: c.FreeDens, FreeSeats: c.FreeSeats,
		SeatMembers: c.SeatMembers, SeatNodes: c.SeatNodes, SeatDens: c.SeatDens, SeatPriceUSD: c.SeatPriceUSD,
		Billing: rl.billing != nil,
	}
}

// Info is GET /api/v1/relay/info for anyone. See infoFor for the operator.
func (rl *Relay) Info() model.RelayInfo {
	setup := rl.SetupCode() != ""
	info := model.RelayInfo{
		Name: rl.cfg.Name, Version: rl.cfg.Version, Signup: rl.signup(), Plans: rl.Catalog(),
		EmailLogin: rl.mail.Configured(), DeviceLogin: true, APIFeatures: model.RelayFeatures(),
		Secrets:         &model.SecretsInfo{Enabled: rl.secrets.Enabled(), Locked: rl.secrets.Locked()},
		Entrances:       rl.entranceInfo(),
		OwnerSetup:      setup && rl.cfg.OwnerEmail == "",
		OwnerSetupEmail: setup && rl.cfg.OwnerEmail != "",
	}
	if rl.cfg.Updater != nil {
		if st := rl.cfg.Updater.Status(); st != nil {
			info.Latest = st.Latest
		}
	}
	return info
}

// validSignup reports whether mode is a signup mode.
func validSignup(mode string) bool { return mode == "open" || mode == "invite" || mode == "closed" }

// loadSignup reads the stored signup mode. An unknown stored value is ignored.
func loadSignup(st *store) (string, error) {
	v, ok, err := st.setting(context.Background(), settingSignup)
	if err != nil || !ok || !validSignup(v) {
		return "", err
	}
	return v, nil
}

// loadSecretsSetting reads the stored key store and its passphrase file.
// An unknown stored store is ignored.
func loadSecretsSetting(st *store) (kind, passFile string, err error) {
	v, ok, err := st.setting(context.Background(), settingSecretsStore)
	if err != nil || !ok || !slices.Contains(secrets.Kinds, v) {
		return "", "", err
	}
	passFile, _, err = st.setting(context.Background(), settingSecretsPassFile)
	return v, passFile, err
}

// signup is the signup mode that applies now: the stored value, else the flag.
func (rl *Relay) signup() string {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.signupStored != "" {
		return rl.signupStored
	}
	return rl.cfg.Signup
}

func (rl *Relay) teamLock(teamID string) *sync.Mutex {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	m, ok := rl.teamLocks[teamID]
	if !ok {
		m = &sync.Mutex{}
		rl.teamLocks[teamID] = m
	}
	return m
}

func (rl *Relay) getLink(key nodeKey) *link {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return rl.links[key]
}

func (rl *Relay) teamLinks(teamID string) []*link {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	var out []*link
	for k, l := range rl.links {
		if teamID == "" || k.team == teamID {
			out = append(out, l)
		}
	}
	return out
}

// addLink makes l the live link of its registration, replacing (and
// closing) an older one, and polls it until it ends.
func (rl *Relay) addLink(l *link) error {
	rl.mu.Lock()
	if rl.closed {
		rl.mu.Unlock()
		l.close()
		return errors.New("relay is closed")
	}
	old := rl.links[l.key]
	rl.links[l.key] = l
	rl.wg.Add(1)
	rl.mu.Unlock()
	if old != nil {
		old.close()
	}
	rl.log.Info("node online", "team", l.key.team, "node", l.key.node, "local", l.local)
	go rl.watch(l)
	return nil
}

func (rl *Relay) removeLink(l *link) {
	rl.mu.Lock()
	if rl.links[l.key] == l {
		delete(rl.links, l.key)
	}
	rl.mu.Unlock()
	l.close()
}

// closeRegistration drops the live link of (team, node), if any.
func (rl *Relay) closeRegistration(key nodeKey) {
	rl.mu.Lock()
	l := rl.links[key]
	if rl.localKey != nil && *rl.localKey == key {
		rl.localKey = nil
	}
	rl.mu.Unlock()
	if l != nil {
		rl.removeLink(l)
	}
}

// watch polls a link every PollInterval and removes it when it ends.
func (rl *Relay) watch(l *link) {
	defer rl.wg.Done()
	defer func() {
		rl.removeLink(l)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := rl.store.touchNode(ctx, l.key.team, l.key.node, nil); err != nil && !errors.Is(err, context.Canceled) {
			rl.log.Debug("record last seen", "node", l.key.node, "err", err)
		}
		rl.log.Info("node offline", "team", l.key.team, "node", l.key.node)
	}()
	t := time.NewTicker(rl.cfg.PollInterval)
	defer t.Stop()
	for {
		rl.refresh(rl.ctx, l)
		rl.expireCloneGrants()
		select {
		case <-t.C:
		case <-l.done:
			return
		case <-rl.ctx.Done():
			return
		}
	}
}

// refresh polls the node's info and den list and syncs den_meta.
func (rl *Relay) refresh(ctx context.Context, l *link) {
	info, err := l.poll(ctx, rl.cfg.Now)
	if err != nil {
		if ctx.Err() == nil {
			rl.log.Debug("node poll failed", "node", l.key.node, "err", err)
		}
		return
	}
	if err := rl.store.touchNode(ctx, l.key.team, l.key.node, info); err != nil && ctx.Err() == nil {
		rl.log.Warn("record node poll", "node", l.key.node, "err", err)
	}
	listedAt := rl.cfg.Now()
	ids, err := l.denIDs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			rl.log.Debug("node den list failed", "node", l.key.node, "err", err)
		}
		return
	}
	gone, err := rl.store.syncDens(ctx, l.key.team, l.key.node, ids, listedAt)
	if err != nil && ctx.Err() == nil {
		rl.log.Warn("sync dens", "node", l.key.node, "err", err)
	}
	for _, den := range gone {
		if err := rl.forgetDen(ctx, l.key.team, l.key.node, den); err != nil && ctx.Err() == nil {
			rl.log.Warn("forget a den", "node", l.key.node, "den", den, "err", err)
		}
	}
}

// operator is the relay operator: OwnerEmail, else the first user.
func (rl *Relay) operator(ctx context.Context) (userRow, error) {
	if rl.cfg.OwnerEmail != "" {
		u, _, err := rl.store.userByEmail(ctx, rl.cfg.OwnerEmail)
		return u, err
	}
	return rl.store.firstUser(ctx)
}

func (rl *Relay) isOperator(ctx context.Context, userID string) (bool, error) {
	op, err := rl.operator(ctx)
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	return err == nil && op.ID == userID, err
}

// AttachLocal joins the host's own node to the operator's first owned team
// over in-process pipes (same HTTP/1.1 path as a tunnel), now or when the
// operator signs up. It replaces a previous one.
func (rl *Relay) AttachLocal(n LocalNode) error {
	if n.ID == "" || n.Handler == nil {
		return errors.New("relay: local node needs an id and a handler")
	}
	rl.DetachLocal()
	rl.mu.Lock()
	nn := n
	rl.local = &nn
	rl.mu.Unlock()
	return rl.bindLocal(rl.ctx)
}

// DetachLocal disconnects the host's own node. Its registration stays, so
// it shows as offline.
func (rl *Relay) DetachLocal() {
	rl.mu.Lock()
	rl.local = nil
	key := rl.localKey
	rl.localKey = nil
	var l *link
	if key != nil {
		l = rl.links[*key]
	}
	rl.mu.Unlock()
	if l != nil && l.local {
		rl.removeLink(l)
	}
}

// HostTeam is the team of the node of this relay process, or "" when it is in no team or
// token is not a session or API token of this relay.
func (rl *Relay) HostTeam(ctx context.Context, token string) string {
	rl.mu.Lock()
	key := rl.localKey
	rl.mu.Unlock()
	if key == nil || token == "" {
		return ""
	}
	if _, err := rl.callerOf(ctx, token); err != nil {
		return ""
	}
	return key.team
}

// LocalTeam is the team of the node of this relay process, for the user of this machine: it asks for no token.
// ok is false when the node is in no team.
func (rl *Relay) LocalTeam(ctx context.Context) (id, name string, ok bool) {
	rl.mu.Lock()
	key := rl.localKey
	rl.mu.Unlock()
	if key == nil {
		return "", "", false
	}
	t, err := rl.store.team(ctx, key.team)
	if err != nil {
		rl.log.Warn("read the team of the host node", "team", key.team, "err", err)
		return "", "", false
	}
	return t.ID, t.Name, true
}

func (rl *Relay) bindLocal(ctx context.Context) error {
	rl.mu.Lock()
	n := rl.local
	bound := rl.localKey != nil
	rl.mu.Unlock()
	if n == nil || bound {
		return nil
	}
	op, err := rl.operator(ctx)
	if errors.Is(err, errNotFound) {
		rl.log.Info("host node waits for the relay operator to sign up", "owner", rl.cfg.OwnerEmail)
		return nil
	}
	if err != nil {
		return err
	}
	owned, err := rl.store.ownedTeams(ctx, rl.store.db, op.ID)
	if err != nil {
		return err
	}
	if len(owned) == 0 {
		rl.log.Info("host node waits for the relay operator to own a team")
		return nil
	}
	team := owned[0].ID
	req := model.RegisterNodeRequest{NodeID: n.ID, Name: n.Name, OS: n.OS, Arch: n.Arch}
	// The token is never used: the host's node does not dial a tunnel. The host process owns its node id.
	if _, err := rl.store.registerNode(ctx, team, op.ID, req, 0, true); err != nil {
		return fmt.Errorf("register host node: %w", err)
	}
	key := nodeKey{team: team, node: n.ID}
	pl := newPipeListener()
	srv := &http.Server{Handler: n.Handler, ReadHeaderTimeout: 30 * time.Second, ErrorLog: slog.NewLogLogger(rl.log.Handler(), slog.LevelDebug)}
	done := make(chan struct{})
	var once sync.Once
	closeFn := func() error {
		once.Do(func() {
			pl.Close()
			srv.Close()
			close(done)
		})
		return nil
	}
	go func() {
		if err := srv.Serve(pl); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			rl.log.Warn("host node server stopped", "err", err)
		}
	}()
	l := newLink(key, pl.dial, closeFn, done)
	l.local = true

	rl.mu.Lock()
	if rl.local != n || rl.localKey != nil {
		rl.mu.Unlock()
		closeFn()
		return nil
	}
	rl.localKey = &key
	rl.mu.Unlock()
	return rl.addLink(l)
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}
