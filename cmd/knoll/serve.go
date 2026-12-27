package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

func init() {
	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the runner, the local UI and API, the node links and optionally a relay",
		Long: `Run Knoll on this machine.

Flags win over KNOLL_* environment variables, which win over
$KNOLL_HOME/config.json, which wins over defaults. Stripe keys are read
only from KNOLL_STRIPE_SECRET_KEY, KNOLL_STRIPE_WEBHOOK_SECRET and
KNOLL_STRIPE_PRICE_ID.`,
		Args: cobra.NoArgs,
		RunE: runServe,
	}
	addServeFlags(serveCmd.Flags())

	uiCmd := &cobra.Command{
		Use:   "ui",
		Short: "Print (or open) the URL of the local UI of a running `knoll serve`",
		Args:  cobra.NoArgs,
		RunE:  runUI,
	}
	uiCmd.Flags().String("home", "", "state directory (env KNOLL_HOME, default ~/.knoll)")
	uiCmd.Flags().Bool("open", false, "open the URL in the default browser")

	rootCmd.AddCommand(serveCmd, uiCmd)
}

func addServeFlags(f *pflag.FlagSet) {
	d := server.Defaults("")
	f.String("home", "", "state directory (env KNOLL_HOME, default ~/.knoll)")
	f.String("listen", server.DefaultListen, "local UI and hub API address (env KNOLL_LISTEN)")
	f.Bool("relay-host", false, "also run a relay in this process (env KNOLL_RELAY_HOST)")
	f.String("relay-listen", "", "relay listener address; without one, the relay takes "+server.DefaultRelayListen+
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

// serveConfig is ConfigFromEnv with the changed flags of cmd on top.
func serveConfig(cmd *cobra.Command) (server.Config, error) {
	f := cmd.Flags()
	if f.Changed("home") {
		h, _ := f.GetString("home")
		os.Setenv("KNOLL_HOME", h)
	}
	cfg, err := server.ConfigFromEnv()
	// A validation error (Home set) may be fixed by flags; Validate runs again below.
	if err != nil && cfg.Home == "" {
		return cfg, err
	}
	err = applyServeFlags(f, &cfg)
	return cfg, err
}

// applyServeFlags puts the flags of f that the user gave over cfg, and checks the result.
func applyServeFlags(f *pflag.FlagSet, cfg *server.Config) (err error) {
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
		if cfg.PortIdleTimeout, err = server.ParseIdleTimeout(v); err != nil {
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
		if r.Plans, err = server.ParseBool(v); err != nil {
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
		r.EmailVerification = server.OnOff(v)
	}
	str("trusted-proxy", &r.TrustedProxy)
	str("secrets-store", &r.SecretsStore)
	str("secrets-passphrase-file", &r.SecretsPassphraseFile)
	integer("secrets-versions", &r.SecretVersions)
	return cfg.Validate()
}

func runServe(cmd *cobra.Command, _ []string) error {
	cfg, err := serveConfig(cmd)
	if err != nil {
		return err
	}
	restart := make(chan update.Launch, 1)
	service := update.DetectService()
	var svcRestart update.ServiceRestart
	if env, err := update.HostEnv(false, service); err == nil {
		cfg.Updates = &update.Config{Plan: update.Detect(env), Args: os.Args[1:]}
		if service != "" {
			svcRestart = update.DetectServiceRestart()
			cfg.Updates.Service = svcRestart.Restart
		}
		if service == "" || svcRestart.ExitCode != 0 || len(svcRestart.Command) > 0 {
			cfg.Updates.Restart = func(l update.Launch) {
				select {
				case restart <- l:
				default:
				}
			}
		}
	}
	cfg.HubStuck = func(s *server.Server, dump string) {
		say(cmd.ErrOrStderr(), "knoll: the local listener %s stopped answering; goroutine dump: %s. Exiting with code %d, so a service manager starts Knoll again.\n",
			s.LocalURL(), dump, exitHubStuck)
		closeWithin(s, 15*time.Second)
		os.Exit(exitHubStuck)
	}
	s, err := server.Start(cmd.Context(), cfg)
	if err != nil {
		goesBackNotice(cmd.ErrOrStderr(), cfg.Home, true)
		return err
	}
	out := cmd.OutOrStdout()
	say(out, "Knoll %s is running at %s\n", buildinfo.Version, s.LocalURL())
	if addr := s.RelayAddr(); addr != "" {
		say(out, "Relay host listens on %s\n", addr)
	}
	if code := s.RelaySetupCode(); code != "" {
		say(out, "The relay has no owner yet. Owner setup code: %s\n", code)
		sayln(out, "The owner account (the first account, or the --owner-email account) must give this code. It is also in", s.RelaySetupCodeFile())
	}
	sayln(out, "Open the UI: knoll ui --open")
	select {
	case <-cmd.Context().Done():
	case l := <-restart:
		if cmd.Context().Err() != nil {
			break // both came: the stop wins
		}
		sayln(out, "Restarting into the new version")
		if err := s.Close(); err != nil {
			sayln(cmd.ErrOrStderr(), "knoll: close:", err)
		}
		if service != "" {
			return restartService(svcRestart)
		}
		if cmd.Context().Err() == nil {
			return execLaunch(l)
		}
	}
	sayln(out, "Stopping")
	return stopServe(cmd.ErrOrStderr(), cfg.Home, s.Close) // a second Close does nothing
}

// stopServe closes the server with closeServer. The notice comes before it, because the updater can wait for this process. An
// update job can still start its updater until closeServer ends the job queue: then the notice comes after it.
func stopServe(w io.Writer, home string, closeServer func() error) error {
	told := stopNotice(w, home)
	err := closeServer()
	if !told {
		stopNotice(w, home)
	}
	return err
}

// stopNotice tells the user of a `knoll serve` in a terminal what its update does after this stop, and tells the updater
// when the user stops the server. It reports whether an update of this server runs.
func stopNotice(w io.Writer, home string) bool {
	if goesBackNotice(w, home, false) {
		return true
	}
	switch f, err := update.UserStops(home, os.Getpid()); {
	case f == nil:
		return false
	case err != nil:
		say(w, "The update to v%s goes on, and it can start Knoll in the background: the updater does not know of this stop (%v)\n", f.Run.To, err)
	default:
		say(w, "The update to v%s goes on, but it does not start Knoll. To use Knoll again, run knoll serve.\n", f.Run.To)
		say(w, "The log of the update is %s\n", update.UpdaterLog(home))
	}
	return true
}

// goesBackNotice tells the user of a `knoll serve` in a terminal that it ends because its update failed, and that the
// old version goes on in the background. failed: this server did not start. It reports whether that is so.
func goesBackNotice(w io.Writer, home string, failed bool) bool {
	f := update.GoesBack(home, os.Getpid(), failed)
	if f == nil {
		return false
	}
	if f.Run.From == f.Run.To {
		say(w, "The update to v%s failed, and Knoll has no copy of another version to go back to. Knoll starts v%[1]s again in the background, not in this terminal.\n", f.Run.To)
	} else {
		say(w, "The update to v%s failed. Knoll goes back to v%s, which then runs in the background, not in this terminal.\n", f.Run.To, f.Run.From)
	}
	say(w, "To find its process id, run knoll ui --open and select Settings, Updates, or read %s\n", update.UpdaterLog(home))
	return true
}

// restartService ends `knoll serve` under a service manager, which then
// starts the new binary.
func restartService(r update.ServiceRestart) error {
	if len(r.Command) > 0 {
		if _, err := update.StartDetached(update.Launch{Path: r.Command[0], Args: r.Command[1:]}); err != nil {
			return fmt.Errorf("restart the service: %w", err)
		}
		time.Sleep(30 * time.Second) // the command stops this process
	}
	os.Exit(update.ExitCodeRestart)
	return nil
}

// exitHubStuck is the exit code of `knoll serve` after its self-check found
// the local listener stuck (EX_SOFTWARE). systemd Restart=on-failure and launchd KeepAlive start it again.
const exitHubStuck = 70

// closeWithin closes s, or gives up after d: a stuck server may not close.
func closeWithin(s *server.Server, d time.Duration) {
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
	}
}

// homeDir is --home when given, else KNOLL_HOME or ~/.knoll.
func homeDir(cmd *cobra.Command) (string, error) {
	if f := cmd.Flags().Lookup("home"); f != nil && f.Changed {
		return f.Value.String(), nil
	}
	return server.HomeFromEnv()
}

// localAPI talks to the hub of a running local server.
type localAPI struct {
	url   string
	token string
	http  *http.Client
}

// localServer returns the API of the local server of home, which can be stopped, or nil when none ran yet.
func localServer(home string) (*localAPI, error) {
	fc, err := server.ReadFileConfig(home)
	if err != nil {
		return nil, err
	}
	token, err := server.ReadLocalToken(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	listen := os.Getenv("KNOLL_LISTEN")
	if listen == "" {
		listen = fc.Listen
	}
	if listen == "" {
		listen = server.DefaultListen
	}
	return &localAPI{url: server.LocalURLFor(listen), token: token, http: &http.Client{Timeout: 60 * time.Second}}, nil
}

// runningServer returns the local server of home, or nil when none answers.
func runningServer(ctx context.Context, home string) (*localAPI, error) {
	api, err := localServer(home)
	if api == nil || err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var s model.Settings
	if err := api.do(ctx, http.MethodGet, "/api/v1/settings", nil, &s); err != nil {
		return nil, nil
	}
	return api, nil
}

func (a *localAPI) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.url+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var eb model.ErrorBody
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(b, &eb) == nil && eb.Error.Message != "" {
			return fmt.Errorf("%s (%s)", eb.Error.Message, eb.Error.Code)
		}
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func runUI(cmd *cobra.Command, _ []string) error {
	home, err := homeDir(cmd)
	if err != nil {
		return err
	}
	api, err := runningServer(cmd.Context(), home)
	if err != nil {
		return err
	}
	if api == nil {
		return fmt.Errorf("no running `knoll serve` for %s: start it first", home)
	}
	u := api.url + "/#token=" + api.token
	sayln(cmd.OutOrStdout(), u)
	if open, _ := cmd.Flags().GetBool("open"); open {
		return openBrowser(u)
	}
	return nil
}

func openBrowser(u string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", u)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		c = exec.Command("xdg-open", u)
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("open browser: %w", err)
	}
	go c.Wait()
	return nil
}
