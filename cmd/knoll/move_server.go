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
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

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
			// A closed output must not end the move between two servers, and a terminal that closes is a Ctrl-C.
			signal.Ignore(syscall.SIGPIPE)
			ctx, stop := signal.NotifyContext(contextOf(cmd), syscall.SIGHUP)
			defer stop()
			cmd.SetContext(ctx)
			m, err := newServerMove(cmd, app, yes)
			if err != nil {
				return err
			}
			switch to {
			case "app":
				return m.toApp(ctx)
			case "service":
				return m.toService(ctx)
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
	user    launchd.User // the files of the service, and the runner of launchctl, open and the knoll binaries
	home    string       // the state folder
	app     string       // Knoll.app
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
		out: cmd.OutOrStdout(), confirm: func(q string) error { return confirm(cmd, yes, q) }, user: u,
		home: home, app: app, gui: update.HostGUILogin, poll: 500 * time.Millisecond, stopWait: time.Minute, answerWait: 90 * time.Second,
	}, nil
}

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

// errNoServer: nothing listens on the address of the server.
var errNoServer = errors.New("no Knoll server answers")

// locked reports whether a server uses the state folder.
func (m *serverMove) locked() (bool, error) {
	unlock, err := configfile.TryLock(server.LockPath(m.home))
	switch {
	case err == nil:
		unlock()
		return false, nil
	case errors.Is(err, configfile.ErrLocked):
		return true, nil
	}
	return false, fmt.Errorf("cannot see if a server uses the folder %s: %w", m.home, err)
}

// refused returns nil when nothing listens on the address of the server. A timeout is no proof of that.
func (m *serverMove) refused() error {
	url, err := m.url()
	if err != nil {
		return err
	}
	c, err := net.DialTimeout("tcp", strings.TrimPrefix(url, "http://"), 5*time.Second)
	if err == nil {
		c.Close()
		return fmt.Errorf("a program still listens on %s", url)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return nil
	}
	return err
}

// url is the address of the server: it writes the real one into config.json.
func (m *serverMove) url() (string, error) {
	fc, err := server.ReadFileConfig(m.home)
	return server.LocalURLFor(cmp.Or(fc.Listen, server.DefaultListen)), err
}

// call sends one request with the local token. Only a program that has the lock of the state folder gets the token.
func (m *serverMove) call(ctx context.Context, method, path string, out any) error {
	locked, err := m.locked()
	if err != nil {
		return err
	}
	if !locked {
		if err := m.refused(); err != nil {
			return fmt.Errorf("%w, and it does not lock the folder %s. When it is Knoll 0.3.2 or older, update it first", err, m.home)
		}
		return errNoServer
	}
	url, err := m.url()
	if err != nil {
		return err
	}
	token, err := server.ReadLocalToken(m.home)
	if err != nil {
		return err
	}
	api := &localAPI{url: url, token: token, http: &http.Client{Timeout: 30 * time.Second}}
	if err = api.do(ctx, method, path, nil, out); errors.Is(err, syscall.ECONNREFUSED) {
		return errNoServer
	}
	return err
}

// answer is what the server of this home says.
type answer struct {
	version  string
	pid      int
	settings model.Settings
}

// ask returns nil when no server runs.
func (m *serverMove) ask(ctx context.Context) (*answer, error) {
	var me model.Me
	var s model.Settings
	err := m.call(ctx, http.MethodGet, "/api/v1/me", &me)
	if errors.Is(err, errNoServer) {
		return nil, nil
	}
	if err == nil {
		err = m.call(ctx, http.MethodGet, "/api/v1/settings", &s)
	}
	if err != nil {
		return nil, fmt.Errorf("the server does not answer correctly: %w", err)
	}
	return &answer{version: me.Version, pid: me.PID, settings: s}, nil
}

// askNode fails when the runner of the server a is on, and the node of this home does not answer.
func (m *serverMove) askNode(ctx context.Context, a *answer) error {
	if on := a.settings.RunnerEnabled; on != nil && !*on {
		return nil
	}
	id, err := os.ReadFile(filepath.Join(m.home, "node-id"))
	if err == nil { // not through the node list: the hub asks every relay for it
		err = m.call(ctx, http.MethodGet, "/api/v1/nodes/"+strings.TrimSpace(string(id))+"/api/v1/node", nil)
	}
	if err != nil {
		return fmt.Errorf("the node of this Mac does not answer: %w", err)
	}
	return nil
}

// process is the process id of the server a, or 0 without a server.
func (a *answer) process() int {
	if a == nil {
		return 0
	}
	return a.pid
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

// waitEnd waits until no server uses the port and the folder. It sends nothing to a server that ends.
// quit: the server is the one of an app that this command opened, and it gets the order to quit.
func (m *serverMove) waitEnd(ctx context.Context, quit bool) error {
	return m.wait(ctx, m.stopWait, func() error {
		var s model.Settings
		if quit && m.call(ctx, http.MethodGet, "/api/v1/settings", &s) == nil {
			quit = s.InApp && m.call(ctx, http.MethodPost, "/api/v1/desktop/quit", nil) != nil
		}
		if locked, err := m.locked(); err != nil || locked {
			return cmp.Or(err, errors.New("the old server did not end"))
		}
		return m.refused()
	})
}

// waitAnswer waits for the server in the app or in the service, and for its relay. old is the process of the server
// before the move: its answer does not count. When no server answers, start runs before the next look.
func (m *serverMove) waitAnswer(ctx context.Context, limit time.Duration, inApp bool, old int, cfg server.Config, start func()) (a *answer, err error) {
	err = m.wait(ctx, limit, func() error {
		var err error
		a, err = m.ask(ctx)
		switch {
		case a == nil:
			start()
			return cmp.Or(err, errNoServer)
		case a.pid == old:
			return fmt.Errorf("the old server (process %d) still answers", old)
		case a.settings.InApp != inApp:
			return errors.New("another Knoll server answers")
		}
		if err := m.askNode(ctx, a); err != nil || !cfg.RelayHost {
			return err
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
	out, err := m.user.Run(ctx, bin, "--version")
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

// sameVersion fails when the service and the app do not have one version: an older one cannot open the relay.db of a newer one.
func sameVersion(service, app string) error {
	s, sok := update.ParseVersion(service)
	a, aok := update.ParseVersion(app)
	todo := "Install the same version of both"
	switch {
	case strings.TrimPrefix(service, "v") == strings.TrimPrefix(app, "v"):
		return nil
	case sok && aok && s.Compare(a) < 0:
		todo = "Run `knoll update --version " + a.String() + "`"
	case sok && aok && s.Compare(a) > 0:
		todo = "Update the app"
	}
	return fmt.Errorf("the service has Knoll %s, and the app has %s. %s, then run the command again", service, app, todo)
}

// startService puts the file of the service in place, and loads it until its server answers: launchd refuses a service
// whose old process did not end.
func (m *serverMove) startService(ctx context.Context, old int, cfg server.Config) (*answer, error) {
	if err := move(m.user.OffPlist(), m.user.Plist()); err != nil {
		return nil, err
	}
	var loadErr error
	a, err := m.waitAnswer(ctx, m.answerWait, false, old, cfg, func() {
		if !m.user.Loaded(ctx) {
			_, loadErr = m.user.Run(ctx, "/bin/launchctl", "bootstrap", m.user.Domain(), m.user.Plist())
		}
	})
	if err != nil {
		return nil, oneLine(err, loadErr)
	}
	return a, nil
}

// stopService turns the service off, also for the next login. The end of its server decides, not the error.
func (m *serverMove) stopService(ctx context.Context) error {
	if err := move(m.user.Plist(), m.user.OffPlist()); err != nil {
		return err
	}
	_, err := m.user.Run(ctx, "/bin/launchctl", "bootout", m.user.Target())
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
func (m *serverMove) openApp(ctx context.Context, old int, cfg server.Config) (a *answer, err error) {
	// open gives its own environment to the app: the variables of this terminal must not change the options.
	args := []string{"-i", "HOME=" + m.user.Home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, k := range []string{"USER", "LOGNAME", "TMPDIR"} {
		if v := os.Getenv(k); v != "" {
			args = append(args, k+"="+v)
		}
	}
	args = append(args, "/usr/bin/open", "-g", m.app)
	for range 2 {
		if _, err = m.user.Run(ctx, "/usr/bin/env", args...); err != nil {
			return nil, err
		}
		if a, err = m.waitAnswer(ctx, m.answerWait/2, true, old, cfg, func() {}); err == nil || ctx.Err() != nil {
			break
		}
	}
	return a, err
}

// sameRelay fails when the server with the settings s does not have the relay options r.
func sameRelay(s model.Settings, r server.RelayConfig) error {
	var names []string
	for _, o := range []struct {
		name string
		is   *string
		want string
	}{{"--public-url", s.PublicURL, r.PublicURL}, {"--routes-url", s.RoutesURL, r.RoutesURL}, {"--trusted-proxy", s.TrustedProxy, r.TrustedProxy}} {
		if o.is == nil || *o.is != o.want {
			names = append(names, o.name)
		}
	}
	if len(names) > 0 {
		return fmt.Errorf("the app does not have these options of the service: %s", strings.Join(names, ", "))
	}
	return nil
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
	now, err := m.ask(ctx)
	if err != nil {
		return err
	}
	o, err := svc.Options(m.home)
	if err != nil {
		return err
	}
	switch {
	case now != nil && now.settings.InApp && !on:
		say(m.out, "The app runs the server already.\n")
		m.loginState(ctx)
		return m.nameDifferent(o)
	case now != nil && now.settings.InApp:
		return errors.New("the server that answers is the one of the app, not the one of the service. Quit Knoll, then run the command again")
	case now != nil && !m.user.Loaded(ctx):
		return errors.New("the knoll serve that answers is not in the app and not in the service. Stop it, then run the command again")
	case now == nil && on:
		return m.serviceDown(ctx, errNoServer)
	case now != nil:
		if err := m.askNode(ctx, now); err != nil {
			return err
		}
	}
	appVersion, err := m.appVersion(ctx)
	if err != nil {
		return err
	}
	var version string
	if now != nil {
		version = now.version
	} else if version, err = m.binaryVersion(ctx, svc.Program); err != nil { // an interrupted move: no server runs
		return err
	}
	if err := sameVersion(version, appVersion); err != nil {
		return err
	}
	file, err := server.ReadFileConfig(m.home)
	if err != nil {
		return err
	}
	appCfg, err := launchd.FileOnly(m.home, file.WithOptions(o.Config))
	if misfits := o.Diff(appCfg); len(misfits) > 0 {
		return fmt.Errorf("the app cannot have these options of the service, because config.json has no key for them: %s", strings.Join(misfits, ", "))
	}
	if err != nil {
		return err
	}
	if !on { // the user can have changed the options of the app after a move
		if err := m.nameDifferent(o); err != nil {
			return err
		}
	}
	if err := m.confirm("Move the server into the app? The relay and the node are away for some seconds, and running jobs stop."); err != nil {
		return err
	}

	undo, err := m.writeOptions(o.Config)
	if err != nil {
		return err
	}
	say(m.out, "The options of the service are in %s.\n", configfile.Path(m.home))
	if err := move(m.user.Plist(), m.user.OffPlist()); err != nil {
		return oneLine(err, undo())
	}
	stopErr := m.stopService(ctx)
	if err := m.waitEnd(ctx, false); err != nil {
		return m.backToService(ctx, oneLine(err, stopErr), undo, now.process(), o.Config, false)
	}
	say(m.out, "The service is off. Its file is now %s.\n", m.user.OffPlist())
	a, err := m.openApp(ctx, now.process(), o.Config)
	if err == nil {
		err = sameRelay(a.settings, o.Config.Relay)
	}
	if err != nil {
		return m.backToService(ctx, err, undo, now.process(), o.Config, true)
	}
	say(m.out, "The app runs the server now (process %d).\n", a.pid)
	m.loginState(ctx)
	say(m.out, "The way back is: knoll move-server --to service\n")
	return nil
}

// backToService puts the service back after a move to the app failed with cause. old is the process of its server.
// opened: the command opened the app.
func (m *serverMove) backToService(ctx context.Context, cause error, undo func() error, old int, cfg server.Config, opened bool) error {
	ctx = context.WithoutCancel(ctx) // Ctrl-C must not leave this Mac without a server
	say(m.out, "The move failed. Putting the service back.\n")
	move(m.user.OffPlist(), m.user.Plist()) // first, so that no app takes the server over; startService gives the error
	endErr := m.waitEnd(ctx, opened)
	undoErr := undo()
	if _, err := m.startService(ctx, old, cfg); err != nil {
		return withHint(fmt.Errorf("the move failed (%w), and the service does not run again (%w)", cause, oneLine(err, endErr, undoErr)),
			"To start the service:\n1. Quit Knoll.\n2. If this file is there, rename it: mv %s %s\n3. %s",
			m.user.OffPlist(), m.user.Plist(), m.user.StartCommand(m.user.Loaded(ctx)))
	}
	if undoErr != nil {
		return fmt.Errorf("the move failed (%w), and the service runs again, but config.json keeps the new options (%w)", cause, undoErr)
	}
	return fmt.Errorf("the move failed, and the service runs again: %w", cause)
}

func (m *serverMove) toService(ctx context.Context) error {
	svc, on, err := m.service(ctx)
	if err != nil {
		return err
	}
	now, err := m.ask(ctx)
	if err != nil {
		return err
	}
	if now != nil && !now.settings.InApp {
		if on && m.user.Loaded(ctx) {
			say(m.out, "The service runs the server already.\n")
			return nil
		}
		return errors.New("a knoll serve that is not in the app answers. Stop it, then run the command again")
	}
	version, err := m.binaryVersion(ctx, svc.Program)
	if err != nil {
		return err
	}
	var appVersion string
	if now != nil {
		appVersion = now.version
	} else if appVersion, err = m.appVersion(ctx); err != nil {
		return err
	}
	if err := sameVersion(version, appVersion); err != nil {
		return err
	}
	o, err := svc.Options(m.home)
	if err != nil {
		return err
	}
	if err := m.nameDifferent(o); err != nil {
		return err
	}
	if err := m.confirm("Move the server into the service? The relay and the node are away for some seconds, and running jobs stop."); err != nil {
		return err
	}

	if now != nil {
		// Also after a Ctrl-C: the way back must know that the app quits.
		if err := m.call(context.WithoutCancel(ctx), http.MethodPost, "/api/v1/desktop/quit", nil); err != nil {
			return fmt.Errorf("the app does not quit: %w", err)
		}
		if err := m.waitEnd(ctx, false); err != nil {
			return m.backToApp(ctx, err, now.process())
		}
		say(m.out, "The app gave the server up.\n")
	}
	a, err := m.startService(ctx, now.process(), o.Config)
	if err != nil && now == nil && on { // no app ran the server, so there is no way back to it
		return m.serviceDown(ctx, err)
	}
	if err != nil {
		return m.backToApp(ctx, err, now.process())
	}
	say(m.out, "The service runs the server now (process %d).\n", a.pid)
	say(m.out, "You can open Knoll again: the app then uses the server of the service.\n")
	return nil
}

// backToApp puts the app back after a move to the service failed with cause. old is the process of its server.
func (m *serverMove) backToApp(ctx context.Context, cause error, old int) error {
	ctx = context.WithoutCancel(ctx)
	say(m.out, "The move failed. Putting the app back.\n")
	stopErr := m.stopService(ctx)
	endErr := m.waitEnd(ctx, false)
	fc, err := server.ReadFileConfig(m.home)
	if err == nil {
		appCfg, _ := launchd.FileOnly(m.home, fc) // the options of the app can be other ones
		_, err = m.openApp(ctx, old, appCfg)
	}
	if err != nil {
		return withHint(fmt.Errorf("the move failed (%w), and the app does not run the server again (%w)", cause, oneLine(err, stopErr, endErr)),
			"To start the server in the app:\n1. launchctl bootout %s\n2. If this file is there, rename it: mv %s %s\n3. Quit Knoll if it is open, then open it.",
			m.user.Target(), m.user.Plist(), m.user.OffPlist())
	}
	return fmt.Errorf("the move failed, and the app runs the server again: %w", cause)
}

// serviceDown is the error of an installed service that does not answer.
func (m *serverMove) serviceDown(ctx context.Context, cause error) error {
	return fmt.Errorf("the service is installed, but it does not run (%w). Its log is %s. Start it with: %s",
		cause, m.user.Log(), m.user.StartCommand(m.user.Loaded(context.WithoutCancel(ctx))))
}

// nameDifferent prints the names of the options that differ.
func (m *serverMove) nameDifferent(o launchd.Options) error {
	differ, err := o.DiffFile(m.home)
	if err == nil && len(differ) > 0 {
		say(m.out, "These options are different in the service and in config.json, and a move uses the ones of the service: %s\n", strings.Join(differ, ", "))
	}
	return err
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
func (m *serverMove) loginState(ctx context.Context) {
	var st struct {
		State   string `json:"state"`
		Message string `json:"message"`
	}
	if err := m.call(ctx, http.MethodGet, "/api/v1/desktop/start-at-login", &st); err != nil {
		say(m.out, "Start at login: unknown (%v). Look at Settings, Start at login.\n", err)
		return
	}
	say(m.out, "Start at login: %s\n", st.Message)
}
