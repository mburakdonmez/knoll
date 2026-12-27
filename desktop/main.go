//go:build desktop

// Command Knoll is the desktop app. It runs the Knoll server in this
// process and shows the local UI in a native window with a tray menu.
package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/mburakdonmez/knoll/desktop/internal/autostart"
	"github.com/mburakdonmez/knoll/desktop/internal/clipath"
	"github.com/mburakdonmez/knoll/desktop/internal/launch"
	"github.com/mburakdonmez/knoll/desktop/internal/session"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

var (
	//go:embed loading.html
	loadingPage []byte
	//go:embed assets/icon.svg
	iconSVG []byte
	//go:embed build/appicon.png
	appIcon []byte
	//go:embed build/tray.png
	trayIcon []byte
	//go:embed build/tray-template.png
	trayTemplateIcon []byte
)

// appID is the bundle identifier, the Linux application id and the single instance key.
const appID = "com.mburakdonmez.knoll"

func main() { os.Exit(run()) }

type desktop struct {
	app    *application.App
	window *application.WebviewWindow
	home   string
	ctx    context.Context
	cancel context.CancelFunc

	quitting    atomic.Bool
	asking      atomic.Bool                   // the question before a quit is open
	sessionEnds atomic.Bool                   // Windows ends the session of the user
	srv         atomic.Pointer[server.Server] // the server in this process; nil when attached to another one
	watcher     *launch.Watcher               // starts the app again after a crash; nil when it cannot

	status  atomic.Pointer[pageStatus] // shown by the startup page
	hub     atomic.Pointer[launch.Hub]
	cli     atomic.Pointer[clipath.Manager]   // nil until the bundled knoll is located
	login   atomic.Pointer[autostart.Manager] // nil until start, and in a hidden test run
	started chan struct{}                     // closed when startup ends, with or without a server
	refresh chan struct{}                     // asks statusLoop for an early tick

	mu           sync.Mutex
	stop         func() error // closes the in-process server; nil when attached to another one
	closed       bool
	shutdownOnce sync.Once

	menu       *application.Menu
	tray       *application.SystemTray
	notch      *launch.NotchController // nil until the server answers, and off macOS
	label      string                  // KNOLL_DESKTOP_LABEL: marks every window and dialog
	autoClose  time.Duration           // KNOLL_DESKTOP_TEST_AUTOCLOSE: quit this long after startup
	hidden     bool                    // KNOLL_DESKTOP_TEST_HIDDEN=1: no Dock icon, window, tray or dialog
	background bool                    // autostart.BackgroundFlag: the window stays hidden until the user opens it
}

type pageStatus struct {
	Text  string `json:"text"`
	Error bool   `json:"error"`
}

// removeCLIFlag makes the app remove the knoll command it installed and exit. Uninstallers run it.
const removeCLIFlag = "--remove-cli"

func run() int {
	if len(os.Args) == 2 && os.Args[1] == removeCLIFlag {
		return removeCLI()
	}
	if len(os.Args) == 2 && os.Args[1] == launch.WatchFlag {
		return runWatcher()
	}
	cfg, cfgErr := loadConfig()
	home := cfg.Home
	if home == "" {
		home = filepath.Join(os.TempDir(), "knoll-desktop") // no user home directory: log somewhere visible
	}
	var out io.Writer = os.Stderr
	if f, err := launch.OpenLog(home); err != nil {
		fmt.Fprintln(os.Stderr, "knoll desktop: cannot open log file:", err)
	} else {
		defer f.Close()
		// The file comes first: a GUI process on Windows has no stderr, and MultiWriter stops at the first error.
		out = io.MultiWriter(f, os.Stderr)
	}
	logger := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	if pid, rest := update.TakeWaitFlag(os.Args[1:]); pid > 0 {
		os.Args = append(os.Args[:1:1], rest...)
		slog.Info("updated: waiting for the previous version to quit", "pid", pid)
		if !update.WaitPID(pid, time.Minute) {
			slog.Warn("the previous version still runs", "pid", pid)
		}
	}
	// os.Args keeps the flag: the single-instance handoff sends it to a running copy.
	background := autostart.HasBackgroundFlag(os.Args[1:])
	slog.Info("knoll desktop starting", "version", buildinfo.Version, "home", home, "os", runtime.GOOS, "arch", runtime.GOARCH, "background", background)

	d := &desktop{
		home:       home,
		started:    make(chan struct{}),
		refresh:    make(chan struct{}, 1),
		label:      os.Getenv("KNOLL_DESKTOP_LABEL"),
		hidden:     os.Getenv("KNOLL_DESKTOP_TEST_HIDDEN") == "1",
		background: background,
		watcher:    newWatcher(),
	}
	policy := application.ActivationPolicyRegular
	if d.hidden {
		policy = application.ActivationPolicyAccessory // no Dock icon, never activated
		slog.Info("test mode: no visible window, tray or dialog")
	}
	if v := os.Getenv("KNOLL_DESKTOP_TEST_AUTOCLOSE"); v != "" {
		if dur, err := time.ParseDuration(v); err == nil && dur > 0 {
			d.autoClose = dur
		} else {
			slog.Warn("ignoring KNOLL_DESKTOP_TEST_AUTOCLOSE", "value", v)
		}
	}
	d.ctx, d.cancel = context.WithCancel(context.Background())
	d.status.Store(&pageStatus{Text: "Starting Knoll…"})
	title, bannerJS := "Knoll", ""
	if d.label != "" {
		title, bannerJS = d.label, launch.BannerJS(d.label)
	}

	d.app = application.New(application.Options{
		Name:        "Knoll",
		Description: "Isolated dens for people and AI agents",
		Icon:        appIcon,
		Logger:      logger,
		Assets:      application.AssetOptions{Handler: d.startupPage()},
		Mac:         application.MacOptions{ActivationPolicy: policy},
		Windows: application.WindowsOptions{
			DisableQuitOnLastWindowClosed: true,
			WebviewUserDataPath:           filepath.Join(home, "webview"),
			WndProcInterceptor:            d.windowsMessage,
		},
		Linux: application.LinuxOptions{ProgramName: "knoll-desktop", ApplicationID: appID},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: instanceID(d.hidden, d.label),
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				bg := autostart.HasBackgroundFlag(data.Args)
				slog.Info("second start", "background", bg)
				if !bg {
					d.showWindow()
				}
			},
		},
		ShouldQuit: func() bool { return d.mayQuit(d.sessionEnds.Load() || session.Ends()) },
		OnShutdown: d.shutdown,
		// Own handler: the default one cannot quit while a dialog sheet is open.
		DisableDefaultSignalHandler: true,
		// Run does not return on every platform; this hook does run before the process ends.
		PostShutdown: func() { slog.Info("knoll desktop stopped") },
	})
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		s := <-sigs
		slog.Info("signal received; quitting", "signal", s)
		d.quit()
	}()
	// macOS starts a login item with no arguments: the window waits for the launch to tell which start it is.
	waitLaunch := !d.hidden && !d.background && autostart.WatchLaunch(d.launchFinished)

	d.window = d.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             "main",
		Title:            title,
		Width:            1280,
		Height:           820,
		MinWidth:         760,
		MinHeight:        520,
		URL:              "/",
		JS:               bannerJS,
		BackgroundColour: application.NewRGB(0xf7, 0xf4, 0xee),
		Hidden:           d.hidden || d.background || waitLaunch,
	})
	// macOS and Windows keep running in the tray when the window closes. Linux
	// quits, because not every Linux desktop shows tray icons.
	d.window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		switch {
		case d.quitting.Load():
		case runtime.GOOS != "linux":
			e.Cancel()
			d.window.Hide()
		case !d.mayQuit(false):
			e.Cancel()
		}
	})
	d.app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) { d.showWindow() })
	d.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go d.start(cfg, cfgErr)
	})
	if !d.hidden {
		d.setupTray()
	}

	if err := d.app.Run(); err != nil {
		slog.Error("desktop app failed", "err", err)
		return 1
	}
	return 0
}

func removeCLI() int {
	opts, err := clipath.DetectOptions(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "knoll desktop:", err)
		return 1
	}
	st := clipath.Apply(opts, false)
	json.NewEncoder(os.Stdout).Encode(st)
	if st.State == clipath.StateError {
		return 1
	}
	return 0
}

// startupPage serves the page the window shows until the server answers.
func (d *desktop) startupPage() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(loadingPage)
	})
	mux.HandleFunc("GET /icon.svg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Write(iconSVG)
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(d.status.Load())
	})
	return mux
}

func (d *desktop) setupTray() {
	d.menu = d.app.NewMenu()
	d.fillMenu(launch.Status{Engine: "Runtime: checking…"})
	d.tray = d.app.SystemTray.New()
	if runtime.GOOS == "darwin" {
		d.tray.SetTemplateIcon(trayTemplateIcon)
	} else {
		d.tray.SetIcon(trayIcon)
		d.tray.OnClick(d.showWindow) // left click opens the window, right click the menu
	}
	d.tray.SetTooltip(d.name())
	d.tray.SetMenu(d.menu)
}

// fillMenu rebuilds the tray menu: profiles (current one checked), the teams this machine is shared with, runtime.
func (d *desktop) fillMenu(st launch.Status) {
	m := d.menu
	m.Clear()
	if d.label != "" {
		m.Add(d.label).SetEnabled(false)
	}
	m.Add("Open Knoll").OnClick(func(*application.Context) { d.showWindow() })
	m.AddSeparator()
	m.Add("Profiles").SetEnabled(false)
	for _, p := range st.Profiles {
		m.AddCheckbox(p.Label, p.Current).OnClick(func(*application.Context) { go d.useProfile(p.Name) })
	}
	m.Add("Add profile…").OnClick(func(*application.Context) { d.openPage("/profiles?add=1") })
	m.AddSeparator()
	if st.Relay != "" {
		m.Add(st.Relay).SetEnabled(false)
	}
	for _, l := range st.Links {
		m.Add(l).OnClick(func(*application.Context) { d.openPage("/settings#shared-with") })
	}
	m.Add("Share this machine with a team…").OnClick(func(*application.Context) { d.openPage("/settings#shared-with") })
	m.Add(st.Engine).SetEnabled(false)
	m.AddSeparator()
	if st.UpdateTo != "" {
		m.Add(st.UpdateTo).OnClick(func(*application.Context) { d.openPage("/settings#updates") })
	}
	if st.Updates {
		m.Add("Check for updates…").OnClick(func(*application.Context) { go d.checkUpdates() })
	}
	m.Add("Open logs folder").OnClick(func(*application.Context) {
		if err := d.app.Browser.OpenFile(filepath.Join(d.home, "logs")); err != nil {
			slog.Warn("cannot open logs folder", "err", err)
		}
	})
	m.Add("Quit Knoll").OnClick(func(*application.Context) {
		if d.mayQuit(false) {
			d.quit()
		}
	})
	m.Update()
}

// instanceID is the single instance key. A hidden or labelled test run uses its
// own, so it never hands over to (and shows the window of) the user's running app.
func instanceID(hidden bool, label string) string {
	switch {
	case hidden:
		return appID + ".test"
	case label != "":
		sum := sha256.Sum256([]byte(label))
		return fmt.Sprintf("%s.label-%x", appID, sum[:8])
	}
	return appID
}

// checkUpdates runs a check and shows the result in Settings.
func (d *desktop) checkUpdates() {
	if hub := d.hub.Load(); hub != nil {
		ctx, cancel := context.WithTimeout(d.ctx, time.Minute)
		defer cancel()
		if _, err := hub.CheckUpdates(ctx); err != nil {
			slog.Warn("update check failed", "err", err)
		}
	}
	d.wake()
	d.openPage("/settings#updates")
}

func (d *desktop) useProfile(name string) {
	if hub := d.hub.Load(); hub != nil {
		ctx, cancel := context.WithTimeout(d.ctx, 10*time.Second)
		defer cancel()
		if err := hub.UseProfile(ctx, name); err != nil {
			slog.Warn("cannot switch profile", "profile", name, "err", err)
		}
	}
	d.wake()
}

// wake asks statusLoop for an early tick.
func (d *desktop) wake() {
	select {
	case d.refresh <- struct{}{}:
	default:
	}
}

// openPage shows page ("/profiles?add=1") in the app window.
func (d *desktop) openPage(page string) {
	if hub := d.hub.Load(); hub != nil && !d.hidden {
		d.window.SetURL(launch.WindowURL(hub.Base(), hub.Token(), runtime.GOOS, page))
	}
	d.showWindow()
}

// openFromNotch opens page in the app window, or only shows the window for "".
func (d *desktop) openFromNotch(page string) {
	if page == "" {
		d.showWindow()
		return
	}
	d.openPage(page)
}

func (d *desktop) showWindow() {
	if d.hidden {
		return
	}
	if d.window.IsMinimised() {
		d.window.UnMinimise()
	}
	d.window.Show()
	d.window.Focus()
}

// windowsMessage sees each message of Windows. WM_ENDSESSION comes at a logout, restart or shutdown, before the toolkit quits.
func (d *desktop) windowsMessage(_ uintptr, msg uint32, _, _ uintptr) (uintptr, bool) {
	const wmEndSession = 0x0016
	if msg == wmEndSession {
		d.sessionEnds.Store(true)
	}
	return 0, false
}

// mayQuit reports whether the app quits now. When the user must decide first, it opens the question and returns at once.
func (d *desktop) mayQuit(sessionEnds bool) bool {
	q := launch.Quit{RelayHere: d.hostsRelay(), Decided: d.quitting.Load(), SessionEnds: sessionEnds, Hidden: d.hidden}
	if q.Ask() {
		go d.askQuit()
		return false
	}
	d.quitting.Store(true)
	return true
}

// askQuit asks before the relay stops. Cancel is the button of Escape.
func (d *desktop) askQuit() {
	d.showWindow()
	if !d.asking.CompareAndSwap(false, true) {
		return
	}
	title, msg := d.labelled(launch.QuitTitle, launch.QuitMessage)
	dlg := d.app.Dialog.Question().SetTitle(title).SetMessage(msg).AttachToWindow(d.window)
	dlg.AddButton("Quit").OnClick(func() {
		d.asking.Store(false)
		slog.Info("the user quits the app and its relay")
		go d.quit()
	})
	cancel := dlg.AddButton("Cancel").SetAsCancel().OnClick(func() { d.asking.Store(false) })
	if runtime.GOOS != "darwin" { // on macOS, the default button loses the Escape key
		cancel.SetAsDefault()
	}
	dlg.Show()
}

// quitGrace is how long quit waits for the toolkit before it exits on its own.
const quitGrace = 3 * time.Second

// quit makes the toolkit quit, without a question. AppKit ignores that while a dialog sheet is
// open, so after quitGrace the app stops the server and exits by itself.
func (d *desktop) quit() {
	d.quitting.Store(true)
	time.AfterFunc(quitGrace, func() {
		slog.Warn("toolkit did not quit in time (a dialog is open?); exiting")
		d.shutdown()
		os.Exit(0)
	})
	d.app.Quit()
}

// autoQuit quits after KNOLL_DESKTOP_TEST_AUTOCLOSE. Test runs use it so no window stays open.
func (d *desktop) autoQuit() {
	if d.autoClose <= 0 {
		return
	}
	time.AfterFunc(d.autoClose, func() {
		slog.Info("test auto-close", "after", d.autoClose)
		d.quit()
	})
}

// start runs the server (or attaches to a running one) and points the window at it.
func (d *desktop) start(cfg config, cfgErr error) {
	defer close(d.started)
	if cfgErr != nil {
		d.fail("Knoll cannot read its configuration", cfgErr)
		return
	}
	go d.locateCLI()
	roothelper.DefaultExe = clipath.Bundled()
	d.setupLogin()
	plan := update.Plan{Method: model.UpdateMethodNone, Detail: "Knoll cannot find its own files"}
	if env, err := update.HostEnv(true, ""); err == nil {
		plan = update.Detect(env)
	} else {
		slog.Warn("updates are off: cannot find this app", "err", err)
	}
	slog.Info("update method", "method", plan.Method, "kind", plan.Kind, "target", plan.Target, "detail", plan.Detail)
	service, loss := d.waitForService(cfg)
	if d.ctx.Err() != nil {
		return // the app quits
	}
	if loss != nil && service == nil { // config.json can be a new one
		loss = nil
		if cfg, cfgErr = loadConfig(); cfgErr != nil {
			d.fail("Knoll cannot read its configuration", cfgErr)
			return
		}
	}
	cfg.AgentCommand = d.agentCommand
	hub, srv, err := startServer(d.ctx, cfg, service, launch.WindowHandlers{
		CLI:               d.cliHandler(),
		StartAtLogin:      d.loginHandler(),
		OpenLoginItems:    d.openLoginItemsHandler(),
		OpenURL:           d.openURLHandler(),
		SaveDialog:        d.saveDialogHandler(),
		ScreenWindow:      d.screenWindowHandler(),
		CloseScreenWindow: d.closeScreenWindowHandler(),
		Clipboard:         d.clipboardHandler(),
		Quit:              d.quitHandler(),
	}, &update.Config{Plan: plan, Desktop: true, Args: relaunchArgs(), Quit: d.quit, UpdaterExe: clipath.Bundled()}, d.wake, d.hubStuck)
	if err != nil {
		d.fail("Knoll cannot start its server", err)
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		if srv != nil {
			srv.Quit()
		}
		return
	}
	if srv != nil {
		d.stop = srv.Quit // it also installs a downloaded update
	}
	d.mu.Unlock()
	d.srv.Store(srv)
	d.hub.Store(hub)

	slog.Info("opening UI", "url", hub.Base())
	d.status.Store(&pageStatus{Text: "Opening Knoll…"})
	d.window.SetURL(launch.WindowURL(hub.Base(), hub.Token(), runtime.GOOS, "/"))
	d.notch = newNotchView(d, hub)
	go d.statusLoop(hub, loss)
	go d.firstRootSetup()
	d.autoQuit()
}

func (d *desktop) fail(title string, err error) {
	slog.Error(title, "err", err)
	msg := fmt.Sprintf("%s:\n%v\n\nLog: %s", title, err, filepath.Join(d.home, "logs", "desktop.log"))
	d.status.Store(&pageStatus{Text: msg, Error: true})
	if d.hidden {
		d.autoQuit()
		return
	}
	title, msg = d.labelled(title, msg)
	d.showWindow()
	d.app.Dialog.Error().SetTitle(title).SetMessage(msg).AttachToWindow(d.window).Show()
	d.autoQuit()
}

// name is the app name, or the test label when KNOLL_DESKTOP_LABEL is set.
func (d *desktop) name() string {
	if d.label != "" {
		return d.label
	}
	return "Knoll"
}

// labelled puts the test label on a dialog title and on the first line of its message.
func (d *desktop) labelled(title, msg string) (string, string) {
	if d.label == "" {
		return title, msg
	}
	return d.label, d.label + "\n\n" + title + "\n\n" + msg
}

// showStatus shows st in the tray menu and its tooltip.
func (d *desktop) showStatus(st launch.Status) {
	if d.tray == nil {
		return
	}
	d.fillMenu(st)
	tip := d.name()
	if st.Relay != "" {
		tip += "\n" + st.Relay
	}
	d.tray.SetTooltip(tip + "\n" + st.Engine)
}

// showBlocked shows the startup page with why this app does not run the server, or the UI again for "".
func (d *desktop) showBlocked(hub *launch.Hub, why string) {
	if why == "" {
		d.hub.Store(hub)
		d.window.SetURL(launch.WindowURL(hub.Base(), hub.Token(), runtime.GOOS, "/"))
		return
	}
	slog.Warn("the launchd service is gone, and this app does not run the server", "why", why)
	d.hub.Store(nil) // the tray items then only open the window
	d.status.Store(&pageStatus{Text: launch.GoneText(why), Error: true})
	d.window.SetURL("/")
}

// statusLoop refreshes the tray lines, the notch view and the knoll command
// every 5 s, and at once after a settings change (notch_view, install_cli).
// loss is not nil when hub is the server of the launchd service.
func (d *desktop) statusLoop(hub *launch.Hub, loss *launch.ServiceLoss) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	var last launch.Status
	first := true
	blocked := "" // why this app does not run the server in place of the service
	for {
		d.syncWatcher()
		ctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
		snap, err := hub.Snapshot(ctx)
		cancel()
		takeOver, why := loss.Poll(d.ctx, err)
		if takeOver && d.ctx.Err() == nil {
			if err := d.takeOver(); err != nil {
				slog.Error("cannot start the app again", "err", err)
			} else {
				return
			}
		}
		if why != blocked && d.ctx.Err() == nil {
			blocked = why
			d.showBlocked(hub, why)
		}
		var st launch.Status
		if err != nil {
			if d.ctx.Err() != nil {
				return
			}
			st = launch.Status{Engine: cmp.Or(why, "Knoll server not answering")}
			slog.Warn("status poll failed", "err", err)
		} else {
			st = launch.Describe(snap)
			if d.notch != nil {
				d.notch.Update(launch.NotchSettings(snap.Settings), launch.RunningDens(snap.Nodes))
			}
			d.syncCLI(snap.Settings.InstallCLI)
			d.syncLogin(snap.Settings.StartAtLogin)
		}
		if first || !st.Equal(last) {
			d.showStatus(st)
			last, first = st, false
		}
		select {
		case <-d.ctx.Done():
			return
		case <-t.C:
		case <-d.refresh:
		}
	}
}

// locateCLI finds the bundled knoll. On macOS it also asks a login shell
// for the PATH, which may take a few seconds.
func (d *desktop) locateCLI() {
	// A hidden test run must not change the PATH of the user who runs it, unless the test asks for it.
	if d.hidden && os.Getenv("KNOLL_DESKTOP_TEST_CLI") != "1" {
		slog.Info("test mode: the knoll command is not managed (set KNOLL_DESKTOP_TEST_CLI=1)")
		return
	}
	opts, err := clipath.DetectOptions(d.ctx)
	if err != nil {
		slog.Warn("cannot locate the bundled knoll command", "err", err)
	}
	slog.Info("bundled knoll command", "source", opts.Source, "package", opts.PackageManaged)
	d.cli.Store(clipath.NewManager(opts))
	d.wake()
}

// agentCommand is the knoll that AI agents run (clipath.Manager.AgentCommand);
// "" until the command is located and the first Sync ran.
func (d *desktop) agentCommand() string {
	m := d.cli.Load()
	if m == nil {
		return ""
	}
	return m.AgentCommand()
}

// syncCLI applies Settings.install_cli and logs every change of the result.
func (d *desktop) syncCLI(installCLI *bool) clipath.Status {
	m := d.cli.Load()
	if m == nil {
		return clipath.Status{Enabled: clipath.Enabled(installCLI), State: clipath.StatePending, Message: "The app is still looking for its knoll command."}
	}
	before := m.Status()
	st := m.Sync(clipath.Enabled(installCLI))
	if st != before {
		slog.Info("knoll command", "enabled", st.Enabled, "state", st.State, "path", st.Path, "target", st.Target, "note", st.PathNote, "message", st.Message)
	}
	return st
}

// cliHandler serves GET /api/v1/desktop/cli. It applies
// install_cli first, so the answer right after a settings change is current.
func (d *desktop) cliHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := clipath.Status{State: clipath.StatePending, Message: "Knoll is still starting."}
		if hub := d.hub.Load(); hub != nil {
			s, err := hub.Settings(r.Context())
			if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			st = d.syncCLI(s.InstallCLI)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(st)
	})
}

// openURLHandler serves POST /api/v1/desktop/open-url: the webview cannot open
// new windows, so the UI asks the app to open http(s) links in the default browser.
func (d *desktop) openURLHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		u, err := url.Parse(req.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			http.Error(w, "only http and https links can be opened", http.StatusBadRequest)
			return
		}
		if err := d.app.Browser.OpenURL(u.String()); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// shutdown stops the in-process server. The toolkit and the forced exit in quit may both call it.
func (d *desktop) shutdown() { d.shutdownOnce.Do(d.stopServer) }

func (d *desktop) stopServer() {
	d.quitting.Store(true)
	if d.watcher != nil {
		d.watcher.End()
	}
	d.cancel()
	select {
	case <-d.started:
	case <-time.After(10 * time.Second):
		slog.Warn("shutdown: server still starting")
	}
	d.mu.Lock()
	d.closed = true
	stop := d.stop
	d.stop = nil
	d.mu.Unlock()
	if stop == nil {
		return
	}
	done := make(chan error, 1)
	go func() { done <- stop() }()
	select {
	case err := <-done:
		if err != nil {
			slog.Warn("server close", "err", err)
		} else {
			slog.Info("server stopped")
		}
	case <-time.After(20 * time.Second):
		slog.Error("server close timed out")
	}
}
