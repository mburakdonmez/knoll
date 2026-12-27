package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/relay"
	"github.com/mburakdonmez/knoll/internal/secrets"
	"github.com/mburakdonmez/knoll/internal/update"
)

// Config of a `knoll serve` process: one field per row of the
// Configuration table in docs/ARCHITECTURE.md.
type Config struct {
	Home          string // KNOLL_HOME, --home
	Listen        string // KNOLL_LISTEN, --listen
	RelayHost     bool   // KNOLL_RELAY_HOST, --relay-host
	RelayListen   string // KNOLL_RELAY_LISTEN, --relay-listen; "": see RelayListenFor
	InsecureRelay bool   // KNOLL_INSECURE_RELAY, --insecure-relay
	NoRunner      bool   // KNOLL_NO_RUNNER, --no-runner
	BuiltinEngine string // KNOLL_BUILTIN_ENGINE, --builtin-engine, config builtin_engine: "on" (default) or "off"
	Runtime       string // KNOLL_RUNTIME, --runtime
	NodeName      string // KNOLL_NODE_NAME, --node-name
	// Metrics is KNOLL_METRICS, --metrics, config metrics: "on" (default) or
	// "off" (no collection; the metrics endpoints answer with empty data).
	Metrics string
	// MetricsHistoryDays keeps the hourly metrics history this long
	// (KNOLL_METRICS_HISTORY_DAYS, --metrics-history-days, config metrics_history_days; 0: 365).
	MetricsHistoryDays int
	// PortIdleTimeout closes forwarded port connections without traffic
	// (KNOLL_PORT_IDLE_TIMEOUT, --port-idle-timeout; 0: the 1h default, negative: never).
	PortIdleTimeout time.Duration
	Relay           RelayConfig

	// ExtraHandlers are mounted on the local listener only, behind the local
	// token, keyed by ServeMux pattern (the desktop app adds its endpoints).
	ExtraHandlers map[string]http.Handler

	// Updates turns on the updater (/api/v1/updates) with this plan and
	// restart hook; Start fills Home, Version, RelayHost and Busy. Nil: no updater.
	Updates *update.Config

	// SettingsChanged runs after each successful PUT /api/v1/settings (the desktop app applies notch_view at once).
	SettingsChanged func()

	// AgentCommand is the knoll binary that AI agents run for MCP (the
	// desktop app: its command on the PATH). Nil: agents.DefaultCommand.
	AgentCommand func() string

	// HubStuck turns on the self-check of the local listener (SelfCheck). It
	// runs once when /healthz has not answered for about 2 minutes, after the
	// goroutine dump went to $KNOLL_HOME/logs/hub-stuck-<time>.txt. Nil: no self-check.
	HubStuck func(s *Server, dump string)
}

// RelayConfig is what the relay host of this process uses. A change
// restarts the relay.
type RelayConfig struct {
	PublicURL           string  // KNOLL_PUBLIC_URL, --public-url; SMTP needs it
	TrustedProxy        string  // KNOLL_TRUSTED_PROXY, --trusted-proxy: proxies whose X-Forwarded-* headers count
	RoutesURL           string  // KNOLL_ROUTES_URL, --routes-url: the routes host
	RelayPorts          string  // KNOLL_RELAY_PORTS, --relay-ports: the relay port range, "20000-20099"
	Signup              string  // KNOLL_SIGNUP, --signup: open, invite, closed
	OwnerEmail          string  // KNOLL_OWNER_EMAIL, --owner-email
	Plans               bool    // KNOLL_PLANS, --plans on|off
	FreeMembers         int     // KNOLL_FREE_MEMBERS, --free-members
	FreeNodes           int     // KNOLL_FREE_NODES, --free-nodes
	FreeDens            int     // KNOLL_FREE_DENS, --free-dens
	FreeSeats           int     // KNOLL_FREE_SEATS, --free-seats
	SeatMembers         int     // KNOLL_SEAT_MEMBERS, --seat-members
	SeatNodes           int     // KNOLL_SEAT_NODES, --seat-nodes
	SeatDens            int     // KNOLL_SEAT_DENS, --seat-dens
	SeatPriceUSD        float64 // KNOLL_SEAT_PRICE_USD, --seat-price-usd
	FreeTeamsPerUser    int     // KNOLL_FREE_TEAMS_PER_USER, --free-teams-per-user
	StripeSecretKey     string  // KNOLL_STRIPE_SECRET_KEY
	StripeWebhookSecret string  // KNOLL_STRIPE_WEBHOOK_SECRET
	StripePriceID       string  // KNOLL_STRIPE_PRICE_ID
	SMTPURL             string  // KNOLL_SMTP_URL, --smtp-url
	SMTPFrom            string  // KNOLL_SMTP_FROM, --smtp-from
	// EmailVerification is KNOLL_REQUIRE_EMAIL_VERIFICATION, --require-email-verification: "on", "off",
	// or "" for on when SMTP is set (VerifyEmail).
	EmailVerification     string
	SecretsStore          string // KNOLL_SECRETS_STORE, --secrets-store: auto (default), off or a store kind
	SecretsPassphraseFile string // KNOLL_SECRETS_PASSPHRASE_FILE, --secrets-passphrase-file
	SecretVersions        int    // KNOLL_SECRETS_VERSIONS, --secrets-versions; 0: the default
}

// Defaults of the Configuration table.
const (
	DefaultListen = "127.0.0.1:7777"
	// DefaultRelayListen is the relay listener of a new relay: this machine only.
	DefaultRelayListen = "127.0.0.1:7780"
	// LegacyRelayListen is the relay listener of a relay home made before DefaultRelayListen.
	LegacyRelayListen = "0.0.0.0:7780"
	// savedOpenListen is how the listener on 0.0.0.0:7780 names itself on most systems. A user seldom writes it, so
	// startHost warns when config.json has it.
	savedOpenListen = "[::]:7780"
)

// Plan defaults of the Configuration table.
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

// DefaultHome is ~/.knoll.
func DefaultHome() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home directory: %w", err)
	}
	return filepath.Join(h, ".knoll"), nil
}

// HomeFromEnv is $KNOLL_HOME or ~/.knoll.
func HomeFromEnv() (string, error) {
	if h := os.Getenv("KNOLL_HOME"); h != "" {
		return h, nil
	}
	return DefaultHome()
}

// Defaults returns the defaults of the Configuration table for home.
func Defaults(home string) Config {
	return Config{
		Home:    home,
		Listen:  DefaultListen,
		Runtime: model.RuntimeAuto,
		Relay: RelayConfig{
			Signup:      "open",
			FreeMembers: DefaultFreeMembers, FreeNodes: DefaultFreeNodes, FreeDens: DefaultFreeDens, FreeSeats: DefaultFreeSeats,
			SeatMembers: DefaultSeatMembers, SeatNodes: DefaultSeatNodes, SeatDens: DefaultSeatDens,
			SeatPriceUSD: DefaultSeatPriceUSD, FreeTeamsPerUser: DefaultFreeTeamsPerUser,
		},
	}
}

// ConfigFromEnv reads defaults, then $KNOLL_HOME/config.json (migrated from
// phase 1 first), then the environment. Empty variables count as unset.
func ConfigFromEnv() (Config, error) {
	home, err := HomeFromEnv()
	if err != nil {
		return Config{}, err
	}
	cfg := Defaults(home)
	if err := Migrate(context.Background(), home); err != nil {
		return cfg, err
	}
	fc, err := ReadFileConfig(home)
	if err != nil {
		return cfg, err
	}
	fc.applyTo(&cfg)
	if err := applyEnv(&cfg); err != nil {
		return cfg, err
	}
	return cfg, cfg.Validate()
}

func applyEnv(cfg *Config) error {
	str := func(key string, dst *string) {
		if v := os.Getenv(key); v != "" {
			*dst = v
		}
	}
	var errs []error
	boolean := func(key string, dst *bool) {
		if v := os.Getenv(key); v != "" {
			b, err := ParseBool(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", key, err))
			}
			*dst = b
		}
	}
	integer := func(key string, dst *int) {
		if v := os.Getenv(key); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %q is not a number", key, v))
			}
			*dst = n
		}
	}
	str("KNOLL_LISTEN", &cfg.Listen)
	boolean("KNOLL_RELAY_HOST", &cfg.RelayHost)
	str("KNOLL_RELAY_LISTEN", &cfg.RelayListen)
	boolean("KNOLL_INSECURE_RELAY", &cfg.InsecureRelay)
	boolean("KNOLL_NO_RUNNER", &cfg.NoRunner)
	str("KNOLL_RUNTIME", &cfg.Runtime)
	str("KNOLL_BUILTIN_ENGINE", &cfg.BuiltinEngine)
	str("KNOLL_NODE_NAME", &cfg.NodeName)
	str("KNOLL_METRICS", &cfg.Metrics)
	integer("KNOLL_METRICS_HISTORY_DAYS", &cfg.MetricsHistoryDays)
	if v := os.Getenv("KNOLL_PORT_IDLE_TIMEOUT"); v != "" {
		d, err := ParseIdleTimeout(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("KNOLL_PORT_IDLE_TIMEOUT: %w", err))
		}
		cfg.PortIdleTimeout = d
	}
	r := &cfg.Relay
	str("KNOLL_PUBLIC_URL", &r.PublicURL)
	str("KNOLL_ROUTES_URL", &r.RoutesURL)
	str("KNOLL_RELAY_PORTS", &r.RelayPorts)
	str("KNOLL_SIGNUP", &r.Signup)
	str("KNOLL_OWNER_EMAIL", &r.OwnerEmail)
	boolean("KNOLL_PLANS", &r.Plans)
	integer("KNOLL_FREE_MEMBERS", &r.FreeMembers)
	integer("KNOLL_FREE_NODES", &r.FreeNodes)
	integer("KNOLL_FREE_DENS", &r.FreeDens)
	integer("KNOLL_FREE_SEATS", &r.FreeSeats)
	integer("KNOLL_SEAT_MEMBERS", &r.SeatMembers)
	integer("KNOLL_SEAT_NODES", &r.SeatNodes)
	integer("KNOLL_SEAT_DENS", &r.SeatDens)
	if v := os.Getenv("KNOLL_SEAT_PRICE_USD"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			errs = append(errs, fmt.Errorf("KNOLL_SEAT_PRICE_USD: %q is not a number", v))
		}
		r.SeatPriceUSD = f
	}
	integer("KNOLL_FREE_TEAMS_PER_USER", &r.FreeTeamsPerUser)
	str("KNOLL_STRIPE_SECRET_KEY", &r.StripeSecretKey)
	str("KNOLL_STRIPE_WEBHOOK_SECRET", &r.StripeWebhookSecret)
	str("KNOLL_STRIPE_PRICE_ID", &r.StripePriceID)
	str("KNOLL_SMTP_URL", &r.SMTPURL)
	str("KNOLL_SMTP_FROM", &r.SMTPFrom)
	if v := os.Getenv("KNOLL_REQUIRE_EMAIL_VERIFICATION"); v != "" {
		b, err := ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("KNOLL_REQUIRE_EMAIL_VERIFICATION: %w", err))
		}
		r.EmailVerification = OnOff(b)
	}
	str("KNOLL_TRUSTED_PROXY", &r.TrustedProxy)
	str("KNOLL_SECRETS_STORE", &r.SecretsStore)
	str("KNOLL_SECRETS_PASSPHRASE_FILE", &r.SecretsPassphraseFile)
	integer("KNOLL_SECRETS_VERSIONS", &r.SecretVersions)
	return errors.Join(errs...)
}

// ParseIdleTimeout reads a port idle timeout: a duration such as 30m, or
// "0" or "off" for none (returned as -1).
func ParseIdleTimeout(s string) (time.Duration, error) {
	if s == "0" || strings.EqualFold(s, "off") {
		return -1, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%q is not a duration such as 30m, 2h or off", s)
	}
	return d, nil
}

// OnOff is "on" for true and "off" for false.
func OnOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// VerifyEmail reports whether new users must confirm their email: by default, when SMTP is set.
func (r RelayConfig) VerifyEmail() bool {
	if r.EmailVerification == "" {
		return r.SMTPURL != ""
	}
	return r.EmailVerification == "on"
}

// RelayListenFor is listen (--relay-listen) when set. Else it is DefaultRelayListen for a new relay, and
// LegacyRelayListen for a home that has a relay.db already, so that an update keeps such a relay reachable.
// startHost saves the address of a new relay.
func RelayListenFor(home, listen string) string {
	if listen != "" {
		return listen
	}
	if _, err := os.Stat(filepath.Join(home, "relay.db")); err == nil {
		return LegacyRelayListen
	}
	return DefaultRelayListen
}

// saveRelayListen saves addr as relay_listen in config.json.
func saveRelayListen(home, addr string) error {
	err := UpdateFileConfig(home, func(f *FileConfig) error { f.RelayListen = addr; return nil })
	if err != nil {
		return fmt.Errorf("the relay does not start, because Knoll cannot save its address: %w", err)
	}
	return nil
}

// ParseBool accepts strconv booleans plus on/off and yes/no (for --plans on).
func ParseBool(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "yes":
		return true, nil
	case "off", "no":
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%q is not on/off or a boolean", v)
	}
	return b, nil
}

// Validate checks every field.
func (c Config) Validate() error {
	var errs []error
	if c.BuiltinEngine != "" && c.BuiltinEngine != "on" && c.BuiltinEngine != "off" {
		errs = append(errs, fmt.Errorf("builtin engine %q: want on or off", c.BuiltinEngine))
	}
	if c.Metrics != "" && c.Metrics != "on" && c.Metrics != "off" {
		errs = append(errs, fmt.Errorf("metrics %q: want on or off", c.Metrics))
	}
	if c.MetricsHistoryDays < 0 || c.MetricsHistoryDays > 3650 {
		errs = append(errs, errors.New("metrics history days must be from 1 to 3650 (0 takes the default 365)"))
	}
	if c.Home == "" {
		errs = append(errs, errors.New("home is empty"))
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("listen %q: %w", c.Listen, err))
	}
	if c.RelayHost && c.RelayListen != "" {
		if _, _, err := net.SplitHostPort(c.RelayListen); err != nil {
			errs = append(errs, fmt.Errorf("relay listen %q: %w", c.RelayListen, err))
		}
	}
	if !validRuntime(c.Runtime) {
		errs = append(errs, fmt.Errorf("runtime must be auto, runc or runsc, got %q", c.Runtime))
	}
	r := c.Relay
	switch r.Signup {
	case "open", "invite", "closed":
	default:
		errs = append(errs, fmt.Errorf("signup must be open, invite or closed, got %q", r.Signup))
	}
	for name, n := range map[string]int{
		"free members": r.FreeMembers, "free nodes": r.FreeNodes, "free dens": r.FreeDens, "free seats": r.FreeSeats,
		"seat members": r.SeatMembers, "seat nodes": r.SeatNodes, "seat dens": r.SeatDens, "free teams per user": r.FreeTeamsPerUser,
	} {
		if n < 0 {
			errs = append(errs, fmt.Errorf("%s must not be negative", name))
		}
	}
	if r.SeatPriceUSD < 0 {
		errs = append(errs, errors.New("seat price must not be negative"))
	}
	if r.PublicURL != "" && !strings.HasPrefix(r.PublicURL, "https://") && !strings.HasPrefix(r.PublicURL, "http://") {
		errs = append(errs, fmt.Errorf("public URL %q must start with https:// or http://", r.PublicURL))
	}
	if r.RoutesURL != "" && !strings.HasPrefix(r.RoutesURL, "https://") && !strings.HasPrefix(r.RoutesURL, "http://") {
		errs = append(errs, fmt.Errorf("routes URL %q must start with https:// or http://", r.RoutesURL))
	}
	if r.RelayPorts != "" {
		if err := relay.CheckPortRange(r.RelayPorts); err != nil {
			errs = append(errs, err)
		}
	}
	switch r.EmailVerification {
	case "", "off":
	case "on":
		if r.SMTPURL == "" {
			errs = append(errs, errors.New("email verification needs an SMTP URL"))
		}
	default:
		errs = append(errs, fmt.Errorf("email verification %q: want on or off", r.EmailVerification))
	}
	if r.SMTPURL != "" && r.PublicURL == "" {
		errs = append(errs, errors.New("an SMTP URL needs a public URL (--public-url or KNOLL_PUBLIC_URL): links in emails use only it"))
	}
	if err := relay.CheckTrustedProxy(r.TrustedProxy); err != nil {
		errs = append(errs, err)
	}
	if r.SecretsStore != "" && r.SecretsStore != secrets.SettingOff && !slices.Contains(secrets.Kinds, r.SecretsStore) {
		errs = append(errs, fmt.Errorf("secrets store must be off or one of %s, got %q", strings.Join(secrets.Kinds, ", "), r.SecretsStore))
	}
	if r.SecretVersions < 0 || r.SecretVersions > 1000 {
		errs = append(errs, errors.New("secret versions must be from 1 to 1000 (0 takes the default)"))
	}
	return errors.Join(errs...)
}

func validRuntime(r string) bool {
	return r == model.RuntimeAuto || r == model.RuntimeRunc || r == model.RuntimeRunsc
}

// FileConfig is the part of $KNOLL_HOME/config.json this package owns.
// Keys of other parts (engine, docker_endpoint, ...) are kept on write.
type FileConfig struct {
	Listen        string       `json:"listen,omitempty"`
	NodeName      string       `json:"node_name,omitempty"`
	RelayHost     bool         `json:"relay_host,omitempty"`
	RelayListen   string       `json:"relay_listen,omitempty"`
	PublicURL     string       `json:"public_url,omitempty"`
	RoutesURL     string       `json:"routes_url,omitempty"`
	RelayPorts    string       `json:"relay_ports,omitempty"`
	Signup        string       `json:"signup,omitempty"`
	OwnerEmail    string       `json:"owner_email,omitempty"`
	InsecureRelay bool         `json:"insecure_relay,omitempty"`
	NoRunner      bool         `json:"no_runner,omitempty"`
	BuiltinEngine string       `json:"builtin_engine,omitempty"` // "off": the runner never touches the built-in engine
	Runtime       string       `json:"runtime,omitempty"`
	Onboarded     bool         `json:"onboarded,omitempty"`
	NotchView     *bool        `json:"notch_view,omitempty"`
	NotchMaxItems *int         `json:"notch_max_items,omitempty"`
	NotchPreviews *bool        `json:"notch_previews,omitempty"`
	InstallCLI    *bool        `json:"install_cli,omitempty"`
	Links         []StoredLink `json:"links,omitempty"`
	// The runner reads these two keys from config.json.
	ImageUpdateMode string `json:"image_update_mode,omitempty"`
	ImageSource     string `json:"image_source,omitempty"`
	// The relay host's secret manager.
	SecretsStore          string `json:"secrets_store,omitempty"`
	SecretsPassphraseFile string `json:"secrets_passphrase_file,omitempty"`
	SecretVersions        int    `json:"secrets_versions,omitempty"`
	// AgentsAutoUpdate refreshes the agent skills that Knoll installed after an update (default on).
	AgentsAutoUpdate *bool `json:"agents_auto_update,omitempty"`
	// EngineAutoUpdate updates gVisor of the built-in runtime after an update (default on). The runner reads it.
	EngineAutoUpdate *bool `json:"engine_auto_update,omitempty"`
	// StartAtLogin: the desktop app starts at login (default off).
	StartAtLogin *bool `json:"start_at_login,omitempty"`
	// Metrics turns the metrics collector of the node on or off (default on).
	Metrics            string `json:"metrics,omitempty"`
	MetricsHistoryDays int    `json:"metrics_history_days,omitempty"`
}

// fileKeys are the keys FileConfig owns in config.json.
var fileKeys = []string{
	"listen", "node_name", "relay_host", "relay_listen", "public_url", "signup", "owner_email",
	"insecure_relay", "no_runner", "runtime", "onboarded", "notch_view", "notch_max_items", "notch_previews", "install_cli", "links",
	"image_update_mode", "image_source", "secrets_store", "secrets_passphrase_file", "secrets_versions", "agents_auto_update", "engine_auto_update", "start_at_login",
	"metrics", "metrics_history_days",
}

// AgentsAutoUpdateOn is agents_auto_update, default on.
func (fc FileConfig) AgentsAutoUpdateOn() bool {
	return fc.AgentsAutoUpdate == nil || *fc.AgentsAutoUpdate
}

// EngineAutoUpdateOn is engine_auto_update, default on.
func (fc FileConfig) EngineAutoUpdateOn() bool {
	return fc.EngineAutoUpdate == nil || *fc.EngineAutoUpdate
}

// StartAtLoginOn is start_at_login, default off.
func (fc FileConfig) StartAtLoginOn() bool {
	return fc.StartAtLogin != nil && *fc.StartAtLogin
}

// ValidateImageSettings checks image_update_mode (auto, ask, off) and
// image_source (release, build). An empty value is valid: it keeps the setting.
func ValidateImageSettings(mode, source string) error {
	switch mode {
	case "", model.UpdateModeAuto, model.UpdateModeAsk, model.UpdateModeOff:
	default:
		return fmt.Errorf("image update mode %q must be auto, ask or off", mode)
	}
	switch source {
	case "", model.ImageSourceRelease, model.ImageSourceBuild:
	default:
		return fmt.Errorf("image source %q must be release or build", source)
	}
	return nil
}

// imageSettings are the image_update_mode and image_source of fc, with the defaults ask and release.
func (fc FileConfig) imageSettings() (mode, source string) {
	mode, source = fc.ImageUpdateMode, fc.ImageSource
	if mode != model.UpdateModeAuto && mode != model.UpdateModeOff {
		mode = model.UpdateModeAsk
	}
	if source != model.ImageSourceBuild {
		source = model.ImageSourceRelease
	}
	return mode, source
}

// notchList is the notch view list size (default 5, kept in range) and the
// desktop previews switch (default on).
func (fc FileConfig) notchList() (*int, *bool) {
	n, previews := model.NotchMaxItemsDefault, true
	if fc.NotchMaxItems != nil {
		n = min(max(*fc.NotchMaxItems, model.NotchMaxItemsMin), model.NotchMaxItemsMax)
	}
	if fc.NotchPreviews != nil {
		previews = *fc.NotchPreviews
	}
	return &n, &previews
}

func (fc FileConfig) applyTo(cfg *Config) {
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&cfg.Listen, fc.Listen)
	set(&cfg.NodeName, fc.NodeName)
	set(&cfg.RelayListen, fc.RelayListen)
	set(&cfg.Runtime, fc.Runtime)
	set(&cfg.Relay.PublicURL, fc.PublicURL)
	set(&cfg.Relay.RoutesURL, fc.RoutesURL)
	set(&cfg.Relay.RelayPorts, fc.RelayPorts)
	set(&cfg.Relay.Signup, fc.Signup)
	set(&cfg.Relay.OwnerEmail, fc.OwnerEmail)
	set(&cfg.Relay.SecretsStore, fc.SecretsStore)
	set(&cfg.Relay.SecretsPassphraseFile, fc.SecretsPassphraseFile)
	if fc.SecretVersions != 0 {
		cfg.Relay.SecretVersions = fc.SecretVersions
	}
	cfg.RelayHost = cfg.RelayHost || fc.RelayHost
	cfg.InsecureRelay = cfg.InsecureRelay || fc.InsecureRelay
	cfg.NoRunner = cfg.NoRunner || fc.NoRunner
	if cfg.BuiltinEngine == "" {
		cfg.BuiltinEngine = fc.BuiltinEngine
	}
	set(&cfg.Metrics, fc.Metrics)
	if fc.MetricsHistoryDays != 0 {
		cfg.MetricsHistoryDays = fc.MetricsHistoryDays
	}
}

// ReadFileConfig reads config.json; a missing file is an empty config.
func ReadFileConfig(home string) (FileConfig, error) {
	raw, err := configfile.Read(home)
	if err != nil {
		return FileConfig{}, err
	}
	return decodeFileConfig(home, raw)
}

func decodeFileConfig(home string, raw map[string]json.RawMessage) (FileConfig, error) {
	owned := map[string]json.RawMessage{}
	for _, k := range fileKeys {
		if v, ok := raw[k]; ok {
			owned[k] = v
		}
	}
	var fc FileConfig
	b, err := json.Marshal(owned)
	if err != nil {
		return fc, err
	}
	if err := json.Unmarshal(b, &fc); err != nil {
		return fc, fmt.Errorf("parse %s: %w", configfile.Path(home), err)
	}
	if err := checkLinkIDs(fc.Links); err != nil {
		return fc, fmt.Errorf("%s: %w. Correct the file, or restore a copy of it. Knoll keeps all dens", configfile.Path(home), err)
	}
	return fc, nil
}

// checkLinkIDs refuses the links of a damaged file. A link id is the scope of its dens: "" is the scope of
// the local dens, "host" of the dens of the relay of this process, and two links must not share one.
func checkLinkIDs(links []StoredLink) error {
	for i, l := range links {
		switch {
		case l.ID == "":
			return fmt.Errorf("entry %d of links has no id", i+1)
		case l.ID == HostLinkID:
			return fmt.Errorf("entry %d of links has the id %q, which Knoll reserves", i+1, l.ID)
		case hasLink(links[:i], l.ID):
			return fmt.Errorf("two entries of links have the id %q", l.ID)
		}
	}
	return nil
}

// UpdateFileConfig applies fn to the keys FileConfig owns in config.json,
// through configfile.Update, so keys of other parts are kept.
func UpdateFileConfig(home string, fn func(*FileConfig) error) error {
	return configfile.Update(home, func(raw map[string]json.RawMessage) error {
		fc, err := decodeFileConfig(home, raw)
		if err != nil {
			return err
		}
		if err := fn(&fc); err != nil {
			return err
		}
		return encodeFileConfig(raw, fc)
	})
}

func encodeFileConfig(raw map[string]json.RawMessage, fc FileConfig) error {
	for _, k := range fileKeys {
		delete(raw, k)
	}
	b, err := json.Marshal(fc)
	if err != nil {
		return err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	for k, v := range m {
		raw[k] = v
	}
	return nil
}

// ReadLocalToken reads $KNOLL_HOME/local-token.
func ReadLocalToken(home string) (string, error) {
	b, err := os.ReadFile(filepath.Join(home, "local-token"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// LocalURLFor turns a listen address into a URL a local client can dial.
func LocalURLFor(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}
