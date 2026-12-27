package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/launchd"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

func init() {
	if runtime.GOOS == "darwin" {
		rootCmd.AddCommand(moveServerCommand())
	}
}

func moveServerCommand() *cobra.Command {
	var to, app string
	var yes bool
	cmd := &cobra.Command{
		Use:   "move-server --to app|service",
		Short: "Move the Knoll server of this Mac between the launchd service and the desktop app",
		Long: `Move the Knoll server of this Mac between the launchd service of
install.sh --service and the desktop app. Both use the same ~/.knoll, so the
relay, the users, the nodes, the dens and the secrets stay.

--to app writes the options of the service into config.json, turns the service
off and opens the app. --to service is the way back. When a step fails, the
command puts the old server back.`,
		Example: `  knoll move-server --to app
  knoll move-server --to service`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := newServerMove(cmd, app, yes)
			if err != nil {
				return err
			}
			switch to {
			case "app":
				return m.toApp(contextOf(cmd))
			case "service":
				return m.toService(contextOf(cmd))
			}
			return errors.New("give --to app or --to service")
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "app or service")
	cmd.Flags().StringVar(&app, "app", "", "the path of Knoll.app (default /Applications/Knoll.app, then ~/Applications/Knoll.app)")
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask")
	return cmd
}

// serverMove moves the server of one user between the launchd service and the app.
type serverMove struct {
	out     io.Writer
	confirm func(question string) error
	user    launchd.User   // the files of the service
	run     launchd.Runner // launchctl, open and the knoll binaries
	uid     int
	home    string // the state folder
	app     string // Knoll.app
	gui     func() bool

	poll       time.Duration
	stopWait   time.Duration // for the end of the old server
	answerWait time.Duration // for the answer of the new one
}

func newServerMove(cmd *cobra.Command, app string, yes bool) (*serverMove, error) {
	if os.Getuid() == 0 {
		return nil, errors.New("run this command as the user of the service, without sudo")
	}
	u, err := launchd.ThisUser()
	if err != nil {
		return nil, err
	}
	home, err := server.HomeFromEnv()
	if err != nil {
		return nil, err
	}
	if app == "" {
		app = "/Applications/Knoll.app"
		if _, err := os.Stat(app); err != nil {
			app = filepath.Join(u.Home, "Applications", "Knoll.app")
		}
	}
	if app, err = filepath.Abs(app); err != nil {
		return nil, err
	}
	return &serverMove{
		out: cmd.OutOrStdout(), confirm: func(q string) error { return confirm(cmd, yes, q) }, user: u, run: launchd.Exec, uid: os.Getuid(),
		home: home, app: app, gui: update.HostGUILogin, poll: 500 * time.Millisecond, stopWait: time.Minute, answerWait: 90 * time.Second,
	}, nil
}

func (m *serverMove) domain() string { return fmt.Sprintf("gui/%d", m.uid) }

// service reads the installed service, or the service that is off.
func (m *serverMove) service(ctx context.Context) (svc *launchd.Service, on bool, err error) {
	_, onErr := os.Stat(m.user.Plist())
	_, offErr := os.Stat(m.user.OffPlist())
	file := m.user.Plist()
	switch {
	case onErr == nil && offErr == nil:
		return nil, false, fmt.Errorf("both %s and %s are there, and nothing changed. Remove the file that is not the one of your service, then run the command again", m.user.Plist(), m.user.OffPlist())
	case onErr != nil && offErr != nil:
		return nil, false, fmt.Errorf("no launchd service of knoll serve is there (%s), and nothing changed", m.user.Plist())
	case onErr != nil:
		file = m.user.OffPlist()
	}
	if svc, err = m.user.Read(ctx, file); err != nil {
		return nil, false, err
	}
	switch {
	case svc.Label != launchd.Label:
		return nil, false, fmt.Errorf("%s has the label %q, not %s", file, svc.Label, launchd.Label)
	case len(svc.Args) == 0 || svc.Args[0] != "serve":
		return nil, false, fmt.Errorf("%s does not start knoll serve", file)
	case !launchd.SameFolder(svc.Home, m.home):
		return nil, false, fmt.Errorf("the service uses the folder %s, and this command uses %s. Set KNOLL_HOME to the folder of the service", svc.Home, m.home)
	case !launchd.SameFolder(svc.Home, m.user.KnollHome()):
		return nil, false, fmt.Errorf("the service uses the folder %s, but the app always uses %s", svc.Home, m.user.KnollHome())
	case !m.gui():
		return nil, false, errors.New("nobody is logged in to the desktop of this Mac as this user. Log in, then run the command again")
	}
	return svc, onErr == nil, nil
}

// plainEnv are variables of a service that change nothing in the app.
var plainEnv = []string{"KNOLL_HOME", "PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "TMPDIR"}

// options is the Config of the service. misfits names the options that config.json cannot give to the app, without
// their values.
func (m *serverMove) options(svc *launchd.Service) (cfg server.Config, misfits []string, err error) {
	file, err := server.ReadFileConfig(m.home)
	if err != nil {
		return cfg, nil, err
	}
	known := map[string]bool{}
	for _, k := range plainEnv {
		known[k] = true
	}
	// As in serveConfig, a flag can repair a wrong variable: applyServeFlags checks the result.
	cfg, _ = server.ConfigFor(m.home, file, func(k string) string { known[k] = true; return svc.Env[k] })
	f := pflag.NewFlagSet("serve", pflag.ContinueOnError)
	addServeFlags(f)
	if err := f.Parse(svc.Args[1:]); err != nil {
		return cfg, nil, fmt.Errorf("read the options of the service: %w", err)
	}
	if err := applyServeFlags(f, &cfg); err != nil {
		return cfg, nil, fmt.Errorf("read the options of the service: %w", err)
	}
	inApp, err := server.ConfigFor(m.home, file.WithOptions(cfg), noEnv)
	misfits = server.OptionDiff(cfg, inApp)
	if err != nil && len(misfits) == 0 {
		return cfg, nil, err
	}
	for k := range svc.Env {
		if !known[k] && !strings.HasPrefix(k, "LC_") {
			misfits = append(misfits, k)
		}
	}
	slices.Sort(misfits)
	return cfg, misfits, nil
}

// noEnv is the environment of the app: macOS gives it no variables of a shell.
func noEnv(string) string { return "" }

// answer is what the server of this home says.
type answer struct {
	api     *localAPI
	version string
	pid     int
	node    string // the id of the local node, "" when the server has none
	inApp   bool
}

// ask returns nil when no server answers with the local token of this home.
func (m *serverMove) ask(ctx context.Context) *answer {
	fc, err := server.ReadFileConfig(m.home)
	if err != nil {
		return nil
	}
	token, err := server.ReadLocalToken(m.home)
	if err != nil {
		return nil
	}
	a := &answer{api: &localAPI{url: server.LocalURLFor(cmp.Or(fc.Listen, server.DefaultListen)), token: token, http: &http.Client{Timeout: 10 * time.Second}}}
	var me model.Me
	var nodes []model.NodeSummary
	if a.api.do(ctx, http.MethodGet, "/api/v1/me", nil, &me) != nil || a.api.do(ctx, http.MethodGet, "/api/v1/nodes", nil, &nodes) != nil {
		return nil
	}
	a.version, a.pid = me.Version, me.PID
	if i := slices.IndexFunc(nodes, func(n model.NodeSummary) bool { return n.Local }); i >= 0 {
		a.node = nodes[i].ID
	}
	a.inApp = a.api.do(ctx, http.MethodGet, "/api/v1/desktop/cli", nil, new(json.RawMessage)) == nil
	return a
}

// wait polls until cond returns nil. After limit, it returns the last error of cond.
func (m *serverMove) wait(ctx context.Context, limit time.Duration, cond func() error) error {
	deadline := time.Now().Add(limit)
	for {
		err := cond()
		if err == nil || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.poll):
		}
	}
}

// waitEnd waits until no server uses the port and the folder.
func (m *serverMove) waitEnd(ctx context.Context, listen string) error {
	return m.wait(ctx, m.stopWait, func() error {
		if c, err := net.DialTimeout("tcp", strings.TrimPrefix(server.LocalURLFor(listen), "http://"), time.Second); err == nil {
			c.Close()
			return fmt.Errorf("the old server still listens on %s", listen)
		}
		unlock, err := configfile.TryLock(server.LockPath(m.home))
		if errors.Is(err, configfile.ErrLocked) {
			return errors.New("the old server did not end")
		}
		if err == nil {
			unlock()
		}
		return nil // also on a disk without locks
	})
}

// waitAnswer waits for the server in the app or in the service, with the node of before, and for its relay.
func (m *serverMove) waitAnswer(ctx context.Context, limit time.Duration, inApp bool, node string, cfg server.Config) (a *answer, err error) {
	err = m.wait(ctx, limit, func() error {
		switch a = m.ask(ctx); {
		case a == nil:
			return errors.New("the server does not answer")
		case a.inApp != inApp:
			return errors.New("another Knoll server answers")
		case node != "" && a.node != node:
			return errors.New("the server does not show the node of this Mac")
		case !cfg.RelayHost:
			return nil
		}
		return relayAnswers(ctx, server.LocalURLFor(cmp.Or(cfg.RelayListen, server.DefaultRelayListen)))
	})
	return a, err
}

func relayAnswers(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("the relay does not answer: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the relay answers with HTTP %d", resp.StatusCode)
	}
	return nil
}

// binaryVersion is the version of the knoll binary bin.
func (m *serverMove) binaryVersion(ctx context.Context, bin string) (string, error) {
	out, err := m.run(ctx, bin, "--version")
	f := strings.Fields(out)
	if err != nil || len(f) == 0 {
		return "", fmt.Errorf("cannot read the version of %s: %w", bin, cmp.Or(err, errors.New("no output")))
	}
	return f[len(f)-1], nil
}

func (m *serverMove) appVersion(ctx context.Context) (string, error) {
	bin := filepath.Join(m.app, "Contents", "Resources", "bin", "knoll")
	if _, err := os.Stat(bin); err != nil {
		return "", fmt.Errorf("Knoll.app is not at %s. Install it, or give its path with --app", m.app)
	}
	return m.binaryVersion(ctx, bin)
}

func sameVersion(a, b string) bool { return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v") }

// startService puts the file of the service in place and loads it. An error of launchctl also comes when launchd has
// the service already, so the answer of the server decides.
func (m *serverMove) startService(ctx context.Context) error {
	if err := move(m.user.OffPlist(), m.user.Plist()); err != nil {
		return err
	}
	_, err := m.run(ctx, "/bin/launchctl", "bootstrap", m.domain(), m.user.Plist())
	return err
}

// stopService turns the service off, also for the next login. The end of its server decides, not the error.
func (m *serverMove) stopService(ctx context.Context) error {
	if err := move(m.user.Plist(), m.user.OffPlist()); err != nil {
		return err
	}
	_, err := m.run(ctx, "/bin/launchctl", "bootout", m.domain()+"/"+launchd.Label)
	return err
}

// move renames from to to. It does nothing when an interrupted command did it before.
func move(from, to string) error {
	if _, err := os.Stat(from); err != nil {
		if _, terr := os.Stat(to); terr == nil {
			return nil
		}
	}
	return os.Rename(from, to)
}

// openApp opens the app and waits for its server. An app that was about to quit can miss the first open.
func (m *serverMove) openApp(ctx context.Context, node string, cfg server.Config) (a *answer, err error) {
	for range 2 {
		if _, err = m.run(ctx, "/usr/bin/open", "-g", m.app); err != nil {
			return nil, err
		}
		if a, err = m.waitAnswer(ctx, m.answerWait/2, true, node, cfg); err == nil || ctx.Err() != nil {
			break
		}
	}
	return a, err
}

// quitApp makes the app give the server up.
func (m *serverMove) quitApp(ctx context.Context, a *answer, listen string) error {
	if err := a.api.do(ctx, http.MethodPost, "/api/v1/desktop/quit", nil, nil); err != nil {
		return fmt.Errorf("the app does not quit: %w", err)
	}
	return m.waitEnd(ctx, listen)
}

// writeOptions saves the options of the service for the app. undo puts back only the keys that it changed.
func (m *serverMove) writeOptions(cfg server.Config) (undo func() error, err error) {
	before, err := configfile.Read(m.home)
	if err != nil {
		return nil, err
	}
	if err := server.UpdateFileConfig(m.home, func(fc *server.FileConfig) error {
		on := true
		*fc = fc.WithOptions(cfg)
		fc.StartAtLogin = &on
		return nil
	}); err != nil {
		return nil, err
	}
	after, err := configfile.Read(m.home)
	if err != nil {
		return nil, err
	}
	return func() error {
		return configfile.Update(m.home, func(raw map[string]json.RawMessage) error {
			for k, v := range after {
				old, was := before[k]
				switch {
				case k == "links" || k == "listen" || string(old) == string(v):
				case was:
					raw[k] = old
				default:
					delete(raw, k)
				}
			}
			for k, v := range before {
				if _, still := after[k]; !still {
					raw[k] = v
				}
			}
			return nil
		})
	}, nil
}

func (m *serverMove) toApp(ctx context.Context) error {
	svc, on, err := m.service(ctx)
	if err != nil {
		return err
	}
	now := m.ask(ctx)
	switch {
	case now != nil && now.inApp && !on:
		say(m.out, "The app runs the server already.\n")
		m.loginState(ctx, now)
		return nil
	case now != nil && now.inApp:
		return errors.New("the server that answers is the one of the app, not the one of the service. Quit Knoll, then run the command again")
	case now == nil && on:
		return fmt.Errorf("the service does not answer. Start it with: launchctl kickstart %s/%s", m.domain(), launchd.Label)
	}
	appVersion, err := m.appVersion(ctx)
	if err != nil {
		return err
	}
	var version, node string
	if now != nil {
		version, node = now.version, now.node
	} else if version, err = m.binaryVersion(ctx, svc.Program); err != nil { // an interrupted move: no server runs
		return err
	}
	if !sameVersion(version, appVersion) {
		return fmt.Errorf("the service has Knoll %s, and the app has %s. Update the older one, then run the command again", version, appVersion)
	}
	cfg, misfits, err := m.options(svc)
	if err != nil {
		return err
	}
	if len(misfits) > 0 {
		return fmt.Errorf("the app cannot have these options of the service, because config.json has no key for them: %s", strings.Join(misfits, ", "))
	}
	if err := m.confirm("Move the server into the app? The relay and the node are away for some seconds, and running jobs stop."); err != nil {
		return err
	}

	undo, err := m.writeOptions(cfg)
	if err != nil {
		return err
	}
	say(m.out, "The options of the service are in %s.\n", configfile.Path(m.home))
	if err := move(m.user.Plist(), m.user.OffPlist()); err != nil {
		return oneLine(err, undo())
	}
	stopErr := m.stopService(ctx)
	if err := m.waitEnd(ctx, cfg.Listen); err != nil {
		return m.backToService(ctx, oneLine(err, stopErr), undo, node, cfg)
	}
	say(m.out, "The service is off. Its file is now %s.\n", m.user.OffPlist())
	a, err := m.openApp(ctx, node, cfg)
	if err != nil {
		return m.backToService(ctx, err, undo, node, cfg)
	}
	say(m.out, "The app runs the server now (process %d).\n", a.pid)
	m.loginState(ctx, a)
	say(m.out, "The way back is: knoll move-server --to service\n")
	return nil
}

// backToService puts the service back after a move to the app failed with cause.
func (m *serverMove) backToService(ctx context.Context, cause error, undo func() error, node string, cfg server.Config) error {
	ctx = context.WithoutCancel(ctx) // Ctrl-C must not leave this Mac without a server
	say(m.out, "The move failed. Putting the service back.\n")
	var errs []error
	if a := m.ask(ctx); a != nil && a.inApp {
		errs = append(errs, m.quitApp(ctx, a, cfg.Listen))
	}
	errs = append(errs, undo(), m.startService(ctx))
	if _, err := m.waitAnswer(ctx, m.answerWait, false, node, cfg); err != nil {
		return withHint(fmt.Errorf("the move failed (%w), and the service does not answer (%w)", cause, oneLine(append(errs, err)...)),
			"To start the service:\n1. Quit Knoll.\n2. If this file is there, rename it: mv %s %s\n3. launchctl bootstrap %s %s",
			m.user.OffPlist(), m.user.Plist(), m.domain(), m.user.Plist())
	}
	return fmt.Errorf("the move failed, and the service runs again: %w", cause)
}

func (m *serverMove) toService(ctx context.Context) error {
	svc, on, err := m.service(ctx)
	if err != nil {
		return err
	}
	now := m.ask(ctx)
	if now != nil && !now.inApp {
		if on {
			say(m.out, "The service runs the server already.\n")
			return nil
		}
		return errors.New("a knoll serve that is not in the app answers. Stop it, then run the command again")
	}
	version, err := m.binaryVersion(ctx, svc.Program)
	if err != nil {
		return err
	}
	var appVersion, node string
	if now != nil {
		appVersion, node = now.version, now.node
	} else if appVersion, err = m.appVersion(ctx); err != nil {
		return err
	}
	if !sameVersion(version, appVersion) {
		return fmt.Errorf("the service has Knoll %s, and the app has %s. Run `knoll update` first, because an older version cannot open the relay.db of a newer one", version, appVersion)
	}
	cfg, _, err := m.options(svc)
	if err != nil {
		return err
	}
	if err := m.confirm("Move the server into the service? The relay and the node are away for some seconds, and running jobs stop."); err != nil {
		return err
	}

	if now != nil {
		if err := m.quitApp(ctx, now, strings.TrimPrefix(now.api.url, "http://")); err != nil {
			return m.backToApp(ctx, err, node, cfg)
		}
		say(m.out, "The app gave the server up.\n")
	}
	startErr := m.startService(ctx)
	a, err := m.waitAnswer(ctx, m.answerWait, false, node, cfg)
	if err != nil {
		return m.backToApp(ctx, oneLine(err, startErr), node, cfg)
	}
	say(m.out, "The service runs the server now (process %d).\n", a.pid)
	say(m.out, "You can open Knoll again: the app then uses the server of the service.\n")
	return nil
}

// backToApp puts the app back after a move to the service failed with cause.
func (m *serverMove) backToApp(ctx context.Context, cause error, node string, cfg server.Config) error {
	ctx = context.WithoutCancel(ctx)
	if a := m.ask(ctx); a != nil && a.inApp {
		return fmt.Errorf("the app did not give the server up, and it runs the server: %w", cause)
	}
	say(m.out, "The move failed. Putting the app back.\n")
	stopErr := m.stopService(ctx)
	endErr := m.waitEnd(ctx, cfg.Listen)
	appCfg := cfg
	if fc, err := server.ReadFileConfig(m.home); err == nil {
		appCfg, _ = server.ConfigFor(m.home, fc, noEnv) // the options of the app can be other ones
	}
	if _, err := m.openApp(ctx, node, appCfg); err != nil {
		return withHint(fmt.Errorf("the move failed (%w), and the app does not answer (%w)", cause, oneLine(err, stopErr, endErr)),
			"To start the server in the app:\n1. launchctl bootout %s/%s\n2. If this file is there, rename it: mv %s %s\n3. Open Knoll.",
			m.domain(), launchd.Label, m.user.Plist(), m.user.OffPlist())
	}
	return fmt.Errorf("the move failed, and the app runs the server again: %w", cause)
}

// oneLine joins errors into one line of text.
func oneLine(errs ...error) error {
	var texts []string
	for _, err := range errs {
		if err != nil {
			texts = append(texts, err.Error())
		}
	}
	return errors.New(strings.Join(texts, ", "))
}

// loginState tells if the app starts at login: macOS can wait for the user to allow it.
func (m *serverMove) loginState(ctx context.Context, a *answer) {
	var st struct {
		State   string `json:"state"`
		Message string `json:"message"`
	}
	if err := a.api.do(ctx, http.MethodGet, "/api/v1/desktop/start-at-login", nil, &st); err != nil {
		say(m.out, "Start at login: unknown (%v). Look at Settings, Start at login.\n", err)
		return
	}
	say(m.out, "Start at login: %s\n", st.Message)
}
