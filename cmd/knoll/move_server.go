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

// state is what the command finds before a move.
type state struct {
	svc     *launchd.Service
	on      bool // the service is installed, not off
	options launchd.Options
	now     answer
	appOpen bool // Knoll 0.3.2 and older do not tell it
}

// look finds the state, and fails when no move is possible.
func (m *serverMove) look(ctx context.Context) (st state, err error) {
	_, onErr := os.Stat(m.user.Plist())
	_, offErr := os.Stat(m.user.OffPlist())
	file := m.user.Plist()
	switch {
	case onErr == nil && offErr == nil:
		return st, fmt.Errorf("both %s and %s are there, and nothing changed. Remove the file that is not the one of your service, then run the command again", m.user.Plist(), m.user.OffPlist())
	case onErr != nil && offErr != nil:
		return st, fmt.Errorf("no launchd service of knoll serve is there (%s), and nothing changed", m.user.Plist())
	case onErr != nil:
		file = m.user.OffPlist()
	}
	st.on = onErr == nil
	if st.svc, err = m.user.Read(ctx, file); err != nil {
		return st, err
	}
	switch {
	case st.svc.Label != launchd.Label:
		return st, fmt.Errorf("%s has the label %q, not %s", file, st.svc.Label, launchd.Label)
	case !launchd.SameFolder(st.svc.Home, m.home):
		return st, fmt.Errorf("the service uses the folder %s, and this command uses %s. Set KNOLL_HOME to the folder of the service", st.svc.Home, m.home)
	case !launchd.SameFolder(st.svc.Home, m.user.KnollHome()):
		return st, fmt.Errorf("the service uses the folder %s, but the app always uses %s", st.svc.Home, m.user.KnollHome())
	case !m.gui():
		return st, errors.New("nobody is logged in to the desktop of this Mac as this user. Log in, then run the command again")
	}
	if st.options, err = st.svc.Options(m.home); err != nil {
		return st, err
	}
	if st.appOpen, err = locked(server.DesktopLockPath(m.home)); err != nil {
		return st, err
	}
	st.now, err = m.ask(ctx)
	return st, err
}

var (
	errNoServer    = errors.New("no Knoll server answers") // nothing listens on the address of the server
	errAppOpen     = errors.New("Knoll is open. Quit it first (menu bar icon, Quit Knoll), then run the command again")
	errOtherServer = errors.New("the knoll serve that answers is not in the app and not in the service. Stop it, then run the command again")
)

// locked reports whether a process has the lock file path.
func locked(path string) (bool, error) {
	unlock, err := configfile.TryLock(path)
	switch {
	case err == nil:
		unlock()
		return false, nil
	case errors.Is(err, configfile.ErrLocked):
		return true, nil
	}
	return false, fmt.Errorf("cannot see if Knoll uses %s: %w", path, err)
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
	runs, err := locked(server.LockPath(m.home))
	if err != nil {
		return err
	}
	if !runs {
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

// answer is what the server of this home says. pid is 0 when no server runs.
type answer struct {
	version  string
	pid      int
	settings model.Settings
}

func (m *serverMove) ask(ctx context.Context) (a answer, err error) {
	var me model.Me
	err = m.call(ctx, http.MethodGet, "/api/v1/me", &me)
	if errors.Is(err, errNoServer) {
		return a, nil
	}
	if err == nil {
		err = m.call(ctx, http.MethodGet, "/api/v1/settings", &a.settings)
	}
	if err != nil {
		return answer{}, fmt.Errorf("the server does not answer correctly: %w", err)
	}
	a.version, a.pid = me.Version, me.PID
	return a, nil
}

// ofService reports whether the server a is the one of the service. Without a process id of launchctl, its job is enough.
func (m *serverMove) ofService(ctx context.Context, a answer) bool {
	loaded, pid := m.user.Job(ctx)
	return loaded && (pid == 0 || pid == a.pid)
}

// askNode fails when the runner of the server a is on, and the node of this home does not answer.
func (m *serverMove) askNode(ctx context.Context, a answer) error {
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

// waitEnd waits until no server uses the port and the folder, and no app is open. It sends nothing to a server that ends.
// quit: an app is open, and its server gets the order to quit.
func (m *serverMove) waitEnd(ctx context.Context, quit bool) error {
	return m.wait(ctx, m.stopWait, func() error {
		if quit { // also after a Ctrl-C: the way back must know that the app quits
			quit = m.call(context.WithoutCancel(ctx), http.MethodPost, "/api/v1/desktop/quit", nil) != nil
		}
		for _, path := range []string{server.LockPath(m.home), server.DesktopLockPath(m.home)} {
			if runs, err := locked(path); err != nil || runs {
				return cmp.Or(err, fmt.Errorf("a Knoll process did not end: it uses %s", path))
			}
		}
		return m.refused()
	})
}

// waitAnswer waits for the server in the app or in the service, and for its relay. old is the process of the server
// before the move: its answer does not count. When no server answers, start runs before the next look.
func (m *serverMove) waitAnswer(ctx context.Context, inApp bool, old int, cfg server.Config, start func()) (a answer, err error) {
	err = m.wait(ctx, m.answerWait, func() (err error) {
		a, err = m.ask(ctx)
		switch {
		case a.pid == 0:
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
		return relayAnswers(server.LocalURLFor(cmp.Or(cfg.RelayListen, server.DefaultRelayListen)))
	})
	return a, err
}

func relayAnswers(url string) error {
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(url + "/healthz")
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

// sameVersion fails when the service and the app do not have one version: an older one cannot open the relay.db of a newer one.
func (m *serverMove) sameVersion(ctx context.Context, st state) (err error) {
	service, app := st.now.version, st.now.version
	if !st.now.settings.InApp {
		bin := filepath.Join(m.app, "Contents", "Resources", "bin", "knoll")
		if _, err := os.Stat(bin); err != nil {
			return fmt.Errorf("Knoll.app is not at %s. Install it, or give its path with --app", m.app)
		}
		if app, err = m.binaryVersion(ctx, bin); err != nil {
			return err
		}
	}
	if st.now.pid == 0 || st.now.settings.InApp {
		if service, err = m.binaryVersion(ctx, st.svc.Program); err != nil {
			return err
		}
	}
	s, sok := update.ParseVersion(service)
	a, aok := update.ParseVersion(app)
	todo := "Install the same version of both"
	switch {
	case strings.TrimPrefix(service, "v") == strings.TrimPrefix(app, "v"):
		return nil
	case sok && aok && s.Compare(a) < 0:
		todo = "Run `" + st.svc.Program + " update --version " + a.String() + "`" // the PATH can have the knoll of the app
	case sok && aok && s.Compare(a) > 0:
		todo = "Update the app"
	}
	return fmt.Errorf("the service has Knoll %s, and the app has %s. %s, then run the command again", service, app, todo)
}

// startService puts the file of the service in place, and loads it until its server answers: launchd refuses a service
// whose old process did not end.
func (m *serverMove) startService(ctx context.Context, old int, cfg server.Config) (a answer, err error) {
	if err := move(m.user.OffPlist(), m.user.Plist()); err != nil {
		return a, err
	}
	var loadErr error
	a, err = m.waitAnswer(ctx, false, old, cfg, func() {
		if !m.user.Loaded(ctx) {
			_, loadErr = m.user.Run(ctx, "/bin/launchctl", "bootstrap", m.user.Domain(), m.user.Plist())
		}
	})
	if err != nil {
		err = oneLine(err, loadErr)
	}
	return a, err
}

// bootout takes the service from launchd. The end of its server decides, not the error.
func (m *serverMove) bootout(ctx context.Context) error {
	_, err := m.user.Run(ctx, "/bin/launchctl", "bootout", m.user.Target())
	return err
}

// stillRuns reports whether the process old of the service goes on after a bootout with the error stopErr. The error is
// no proof: launchd can have the order, and a server that ends can take connections until its recordings are complete.
// So old must be the job and take connections for 30 s (60 polls).
func (m *serverMove) stillRuns(ctx context.Context, stopErr error, old int) bool {
	ctx = context.WithoutCancel(ctx)
	return stopErr != nil && old != 0 && m.wait(ctx, 60*m.poll, func() error {
		if m.ofService(ctx, answer{pid: old}) && m.refused() != nil {
			return stopErr
		}
		return nil
	}) != nil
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

// openApp opens the app and waits for its server.
func (m *serverMove) openApp(ctx context.Context, old int, cfg server.Config) (a answer, err error) {
	// open gives its own environment to the app: the variables of this terminal must not change the options.
	args := []string{"-i", "HOME=" + m.user.Home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, k := range []string{"USER", "LOGNAME", "TMPDIR"} {
		if v := os.Getenv(k); v != "" {
			args = append(args, k+"="+v)
		}
	}
	if _, err := m.user.Run(ctx, "/usr/bin/env", append(args, "/usr/bin/open", "-g", m.app)...); err != nil {
		return a, err
	}
	return m.waitAnswer(ctx, true, old, cfg, func() {})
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
			for k := range after {
				if _, was := before[k]; !was && k != "links" && k != "listen" {
					delete(raw, k)
				}
			}
			for k, v := range before {
				if k != "links" && k != "listen" && string(after[k]) != string(v) {
					raw[k] = v
				}
			}
			return nil
		})
	}, nil
}

func (m *serverMove) toApp(ctx context.Context) error {
	st, err := m.look(ctx)
	if err != nil {
		return err
	}
	switch now := st.now; {
	case now.settings.InApp && !st.on:
		say(m.out, "The app runs the server already.\n")
		m.loginState(ctx)
		return m.nameDifferent(st.options)
	case now.settings.InApp || st.appOpen:
		return errAppOpen
	case now.pid == 0 && st.on:
		return m.serviceDown(ctx, errNoServer)
	case now.pid != 0 && !m.ofService(ctx, now):
		return errOtherServer
	case now.pid != 0:
		if err := m.askNode(ctx, now); err != nil {
			return err
		}
	}
	if err := m.sameVersion(ctx, st); err != nil {
		return err
	}
	file, err := server.ReadFileConfig(m.home)
	if err != nil {
		return err
	}
	appCfg, err := launchd.FileOnly(m.home, file.WithOptions(st.options.Config))
	if misfits := st.options.Diff(appCfg); len(misfits) > 0 {
		return fmt.Errorf("the app cannot have these options of the service, because config.json has no key for them: %s", strings.Join(misfits, ", "))
	}
	if err != nil {
		return err
	}
	if !st.on { // the user can have changed the options of the app after a move
		if err := m.nameDifferent(st.options); err != nil {
			return err
		}
	}
	if err := m.confirm("Move the server into the app? The relay and the node are away for some seconds, and running jobs stop."); err != nil {
		return err
	}

	undo, err := m.writeOptions(st.options.Config)
	if err != nil {
		return err
	}
	say(m.out, "The options of the service are in %s.\n", configfile.Path(m.home))
	if err := move(m.user.Plist(), m.user.OffPlist()); err != nil {
		return oneLine(err, undo())
	}
	stopErr := m.bootout(ctx)
	if m.stillRuns(ctx, stopErr, st.now.pid) {
		say(m.out, "The move failed. Putting the options back.\n")
		return fmt.Errorf("the move failed, and the service still runs (process %d): %w", st.now.pid,
			oneLine(stopErr, undo(), move(m.user.OffPlist(), m.user.Plist())))
	}
	if err := m.waitEnd(ctx, false); err != nil {
		return m.backToService(ctx, oneLine(err, stopErr), undo, st.now.pid, st.options.Config)
	}
	say(m.out, "The service is off. Its file is now %s.\n", m.user.OffPlist())
	a, err := m.openApp(ctx, st.now.pid, st.options.Config)
	if err != nil {
		err = fmt.Errorf("%w, see the log of the app: %s", err, filepath.Join(m.home, "logs", "desktop.log"))
		return m.backToService(ctx, err, undo, st.now.pid, st.options.Config)
	}
	say(m.out, "The app runs the server now (process %d).\n", a.pid)
	m.loginState(ctx)
	say(m.out, "The way back is: knoll move-server --to service\n")
	return nil
}

// backToService puts the service back after a move to the app failed with cause. old is the process of its server.
func (m *serverMove) backToService(ctx context.Context, cause error, undo func() error, old int, cfg server.Config) error {
	canceled := ctx.Err() != nil
	ctx = context.WithoutCancel(ctx) // Ctrl-C must not leave this Mac without a server
	say(m.out, "The move failed. Putting the service back.\n")
	var endErr error
	// An app whose server did not start in time cannot get the order to quit. After a Ctrl-C, its server can still start.
	if runs, _ := locked(server.LockPath(m.home)); runs || canceled {
		open, _ := locked(server.DesktopLockPath(m.home))
		endErr = m.waitEnd(ctx, open)
	}
	cause = oneLine(cause, undo())
	if _, err := m.startService(ctx, old, cfg); err != nil {
		return withHint(fmt.Errorf("the move failed (%w), and the service does not run again (%w)", cause, oneLine(err, endErr)),
			"To start the service:\n1. Quit Knoll.\n2. If this file is there, rename it: mv %s %s\n3. %s",
			m.user.OffPlist(), m.user.Plist(), m.user.StartCommand(m.user.Loaded(ctx)))
	}
	return fmt.Errorf("the move failed, and the service runs again: %w. If Knoll is open, quit it, then run the command again", cause)
}

func (m *serverMove) toService(ctx context.Context) error {
	st, err := m.look(ctx)
	if err != nil {
		return err
	}
	switch now := st.now; {
	case now.pid == 0 && st.appOpen:
		return errAppOpen
	case now.pid == 0 || now.settings.InApp:
	case m.ofService(ctx, now):
		if err := move(m.user.OffPlist(), m.user.Plist()); err != nil { // off after an interrupted move to the app
			return err
		}
		say(m.out, "The service runs the server already.\n")
		return nil
	default:
		return errOtherServer
	}
	if err := m.sameVersion(ctx, st); err != nil {
		return err
	}
	if err := m.nameDifferent(st.options); err != nil {
		return err
	}
	if err := m.confirm("Move the server into the service? The relay and the node are away for some seconds, and running jobs stop."); err != nil {
		return err
	}

	if st.now.pid != 0 {
		var stopErr error
		if m.user.Loaded(ctx) { // else the service takes the lock when the app quits, and the wait does not see the end
			stopErr = m.bootout(ctx)
		}
		if err := m.waitEnd(ctx, true); err != nil {
			return m.backToApp(ctx, oneLine(err, stopErr), st)
		}
		say(m.out, "The app gave the server up.\n")
	}
	a, err := m.startService(ctx, st.now.pid, st.options.Config)
	if err != nil && st.now.pid == 0 && st.on { // no app ran the server, so there is no way back to it
		return m.serviceDown(ctx, err)
	}
	if err != nil {
		return m.backToApp(ctx, err, st)
	}
	say(m.out, "The service runs the server now (process %d).\n", a.pid)
	say(m.out, "You can open Knoll again: the app then uses the server of the service.\n")
	return nil
}

// backToApp puts the app back after a move to the service failed with cause. st is the state before the move.
func (m *serverMove) backToApp(ctx context.Context, cause error, st state) error {
	ctx = context.WithoutCancel(ctx)
	say(m.out, "The move failed. Putting the app back.\n")
	stopErr := cmp.Or(move(m.user.Plist(), m.user.OffPlist()), m.bootout(ctx))
	endErr := m.waitEnd(ctx, false)
	fc, err := server.ReadFileConfig(m.home)
	if err == nil {
		appCfg, _ := launchd.FileOnly(m.home, fc) // the options of the app can be other ones
		_, err = m.openApp(ctx, st.now.pid, appCfg)
	}
	if err != nil {
		return withHint(fmt.Errorf("the move failed (%w), and the app does not run the server again (%w)", cause, oneLine(err, stopErr, endErr)),
			"To start the server in the app:\n1. launchctl bootout %s\n2. If this file is there, rename it: mv %s %s\n3. Quit Knoll if it is open, then open it.",
			m.user.Target(), m.user.Plist(), m.user.OffPlist())
	}
	if st.on {
		say(m.out, "The service is off now, also at the next login. Its file is %s.\n", m.user.OffPlist())
		m.loginState(ctx)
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
		Message string `json:"message"`
	}
	if err := m.call(ctx, http.MethodGet, "/api/v1/desktop/start-at-login", &st); err != nil {
		say(m.out, "Start at login: unknown (%v). Look at Settings, Start at login.\n", err)
		return
	}
	say(m.out, "Start at login: %s\n", st.Message)
}
