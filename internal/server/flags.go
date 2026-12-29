package server

import (
	"fmt"

	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/model"
)

// AddFlags adds the flags of `knoll serve` to f.
func AddFlags(f *pflag.FlagSet) {
	d := Defaults("")
	f.String("home", "", "state directory (env KNOLL_HOME, default ~/.knoll)")
	f.String("listen", DefaultListen, "local UI and hub API address (env KNOLL_LISTEN)")
	f.Bool("relay-host", false, "also run a relay in this process (env KNOLL_RELAY_HOST)")
	f.String("relay-listen", "", "relay listener address; without one, the relay takes "+DefaultRelayListen+
		" (this machine only) and saves it in config.json; 0.0.0.0:7780 lets other machines connect (env KNOLL_RELAY_LISTEN)")
	f.String("public-url", "", "public base URL of this relay host; links in emails use only it, so SMTP needs it (env KNOLL_PUBLIC_URL)")
	f.String("trusted-proxy", "", "reverse proxies whose X-Forwarded-For, -Host and -Proto count: IPs or CIDRs, comma-separated, like 127.0.0.1 (env KNOLL_TRUSTED_PROXY)")
	f.String("routes-url", "", "routes URL: https://*.<domain> (a host for each HTTP route), https://<host>:<from>-<to> (a port for each route) or https://<host> (one shared origin, one team only) (env KNOLL_ROUTES_URL)")
	f.String("relay-ports", "", "relay port range for relay port entrances, like 20000-20099; empty = none (env KNOLL_RELAY_PORTS)")
	f.Bool("no-runner", false, "do not run dens here, for a relay-only deploy (env KNOLL_NO_RUNNER)")
	f.String("runtime", model.RuntimeAuto, "default runtime of new dens: auto, runc or runsc (env KNOLL_RUNTIME)")
	f.String("builtin-engine", "on", "off: never probe, install, start, upgrade or reload the built-in engine; use only the Docker engines you give (env KNOLL_BUILTIN_ENGINE)")
	f.String("signup", d.Relay.Signup, "relay signup: open, invite or closed (env KNOLL_SIGNUP)")
	f.String("owner-email", "", "relay operator; owns the team of this host's node; default the first user (env KNOLL_OWNER_EMAIL)")
	f.Bool("insecure-relay", false, "allow http:// relay URLs that are not loopback (env KNOLL_INSECURE_RELAY)")
	f.String("node-name", "", "name of this node, default the host name (env KNOLL_NODE_NAME)")
	f.String("metrics", "on", "off: do not collect the resource use of dens and of this node (env KNOLL_METRICS)")
	f.Int("metrics-history-days", 365, "keep the hourly resource history this many days (env KNOLL_METRICS_HISTORY_DAYS)")
	f.String("port-idle-timeout", "1h", "close forwarded port connections without traffic for this long; off: never (env KNOLL_PORT_IDLE_TIMEOUT)")
	f.String("plans", "off", "on: plan limits per team (hosted cloud); off: every team is unlimited (env KNOLL_PLANS)")
	f.Int("free-members", d.Relay.FreeMembers, "free plan: members of a team (env KNOLL_FREE_MEMBERS)")
	f.Int("free-nodes", d.Relay.FreeNodes, "free plan: nodes of a team (env KNOLL_FREE_NODES)")
	f.Int("free-dens", d.Relay.FreeDens, "free plan: dens of a team (env KNOLL_FREE_DENS)")
	f.Int("free-seats", d.Relay.FreeSeats, "free seats added to the first purchase (env KNOLL_FREE_SEATS)")
	f.Int("seat-members", d.Relay.SeatMembers, "members one seat gives (env KNOLL_SEAT_MEMBERS)")
	f.Int("seat-nodes", d.Relay.SeatNodes, "nodes one seat gives (env KNOLL_SEAT_NODES)")
	f.Int("seat-dens", d.Relay.SeatDens, "dens one seat gives (env KNOLL_SEAT_DENS)")
	f.Float64("seat-price-usd", d.Relay.SeatPriceUSD, "price of one seat per month (env KNOLL_SEAT_PRICE_USD)")
	f.Int("free-teams-per-user", d.Relay.FreeTeamsPerUser, "free teams one user may own with plans on (env KNOLL_FREE_TEAMS_PER_USER)")
	f.String("smtp-url", "", "smtp(s)://user:pass@host:port for emails (env KNOLL_SMTP_URL)")
	f.String("smtp-from", "", "sender address of emails (env KNOLL_SMTP_FROM)")
	f.Bool("require-email-verification", false, "new users must confirm their email; needs SMTP; default on with SMTP (env KNOLL_REQUIRE_EMAIL_VERIFICATION)")
	f.String("secrets-store", "", "store of the relay's secrets master key: auto (default), file, file:plain, keychain, dpapi, secret-service, systemd-creds or off (env KNOLL_SECRETS_STORE)")
	f.String("secrets-passphrase-file", "", "passphrase file of the file secrets store (env KNOLL_SECRETS_PASSPHRASE_FILE)")
	f.Int("secrets-versions", 0, "versions kept per team secret, default 10 (env KNOLL_SECRETS_VERSIONS)")
}

// ApplyFlags puts the flags of f that the user gave over cfg, and checks the result.
func ApplyFlags(f *pflag.FlagSet, cfg *Config) (err error) {
	str := func(name string, dst *string) {
		if f.Changed(name) {
			*dst, _ = f.GetString(name)
		}
	}
	boolean := func(name string, dst *bool) {
		if f.Changed(name) {
			*dst, _ = f.GetBool(name)
		}
	}
	integer := func(name string, dst *int) {
		if f.Changed(name) {
			*dst, _ = f.GetInt(name)
		}
	}
	str("listen", &cfg.Listen)
	boolean("relay-host", &cfg.RelayHost)
	str("relay-listen", &cfg.RelayListen)
	boolean("insecure-relay", &cfg.InsecureRelay)
	boolean("no-runner", &cfg.NoRunner)
	str("runtime", &cfg.Runtime)
	str("builtin-engine", &cfg.BuiltinEngine)
	str("node-name", &cfg.NodeName)
	str("metrics", &cfg.Metrics)
	integer("metrics-history-days", &cfg.MetricsHistoryDays)
	if f.Changed("port-idle-timeout") {
		v, _ := f.GetString("port-idle-timeout")
		if cfg.PortIdleTimeout, err = ParseIdleTimeout(v); err != nil {
			return fmt.Errorf("--port-idle-timeout: %w", err)
		}
	}
	r := &cfg.Relay
	str("public-url", &r.PublicURL)
	str("routes-url", &r.RoutesURL)
	str("relay-ports", &r.RelayPorts)
	str("signup", &r.Signup)
	str("owner-email", &r.OwnerEmail)
	if f.Changed("plans") {
		v, _ := f.GetString("plans")
		if r.Plans, err = ParseBool(v); err != nil {
			return fmt.Errorf("--plans: %w", err)
		}
	}
	integer("free-members", &r.FreeMembers)
	integer("free-nodes", &r.FreeNodes)
	integer("free-dens", &r.FreeDens)
	integer("free-seats", &r.FreeSeats)
	integer("seat-members", &r.SeatMembers)
	integer("seat-nodes", &r.SeatNodes)
	integer("seat-dens", &r.SeatDens)
	if f.Changed("seat-price-usd") {
		r.SeatPriceUSD, _ = f.GetFloat64("seat-price-usd")
	}
	integer("free-teams-per-user", &r.FreeTeamsPerUser)
	str("smtp-url", &r.SMTPURL)
	str("smtp-from", &r.SMTPFrom)
	if f.Changed("require-email-verification") {
		v, _ := f.GetBool("require-email-verification")
		r.EmailVerification = OnOff(v)
	}
	str("trusted-proxy", &r.TrustedProxy)
	str("secrets-store", &r.SecretsStore)
	str("secrets-passphrase-file", &r.SecretsPassphraseFile)
	integer("secrets-versions", &r.SecretVersions)
	return cfg.Validate()
}
