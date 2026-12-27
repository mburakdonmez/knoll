//go:build desktop

package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/mburakdonmez/knoll/desktop/internal/launch"
	"github.com/mburakdonmez/knoll/internal/launchd"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

type config = server.Config

// loadConfig reads the server config. On error it still fills Home when it
// can, so the app can write its log and show the error.
func loadConfig() (config, error) {
	cfg, err := server.ConfigFromEnv()
	if cfg.Home == "" {
		if h, herr := server.HomeFromEnv(); herr == nil {
			cfg.Home = h
		}
	}
	return cfg, err
}

// serviceInstalled reports whether the file of the launchd service of this user is there.
func serviceInstalled() bool {
	u, err := launchd.ThisUser()
	return err != nil || u.Installed()
}

// waitForService returns the server of the installed launchd service, or nil when this app runs the server itself.
// waited is false when no service is installed.
func (d *desktop) waitForService(cfg config) (hub *launch.Hub, waited bool) {
	u, err := launchd.ThisUser()
	if runtime.GOOS != "darwin" || err != nil || !u.Look(d.ctx, cfg.Home).Installed {
		return nil, false
	}
	const waiting = "Waiting for the Knoll service…"
	slog.Info("the launchd service runs the server: waiting for it", "service", launchd.Label)
	d.status.Store(&pageStatus{Text: waiting})
	d.showStatus(launch.Status{Engine: waiting})
	shown := ""
	hub = launch.ServiceWait{
		User: u,
		Home: cfg.Home,
		Attach: func() (*launch.Hub, error) {
			listen := cfg.Listen
			if fc, err := server.ReadFileConfig(cfg.Home); err == nil && fc.Listen != "" {
				listen = fc.Listen // the service writes its real address there
			}
			return launch.Attach(d.ctx, cfg.Home, listen)
		},
		Show: func(text string) {
			if text != shown {
				shown = text
				slog.Warn("the launchd service does not answer", "page", text)
				d.status.Store(&pageStatus{Text: text, Error: true})
			}
		},
		Now:  time.Now,
		Poll: 2 * time.Second,
	}.Run(d.ctx)
	if hub == nil && d.ctx.Err() == nil {
		slog.Info("the launchd service does not run: starting the server in this app")
		d.status.Store(&pageStatus{Text: "Starting Knoll…"})
		d.showStatus(launch.Status{Engine: "Runtime: checking…"})
	}
	return hub, true
}

// takeOver starts this app again, because its service is gone. The new copy runs the server itself.
func (d *desktop) takeOver() error {
	l, err := selfRelaunch(os.Getpid(), !d.window.IsVisible())
	if err != nil {
		return err
	}
	if _, err := update.StartDetached(l); err != nil {
		return err
	}
	slog.Info("the launchd service is not installed any more: starting the app again, to run the server in it")
	d.quit()
	return nil
}

// quitHandler serves POST /api/v1/desktop/quit: a quit without a question, for `knoll move-server`.
func (d *desktop) quitHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		slog.Info("a request quits the app")
		w.WriteHeader(http.StatusAccepted)
		go d.quit()
	})
}

// startServer starts the Knoll server srv in this process. When a server with the same home already runs, hub is a front
// of that server (launch.ServeFront), and srv is nil. running is that server when the caller knows it.
func startServer(ctx context.Context, cfg config, running *launch.Hub, windows launch.WindowHandlers, updates *update.Config,
	settingsChanged func(), hubStuck func(*server.Server, string)) (hub *launch.Hub, srv *server.Server, err error) {
	if running == nil { // look first: a start waits for the lock of a server that runs
		running, _ = launch.Attach(ctx, cfg.Home, cfg.Listen)
	}
	if running != nil {
		slog.Info("using the Knoll server that already runs", "url", running.Base())
		// The front keeps its port until the process ends: the windows close after ctx, and they still send the token.
		hub, err = launch.ServeFront(context.WithoutCancel(ctx), running, windows)
		return hub, nil, err
	}
	cfg.ExtraHandlers = windows.Routes()
	cfg.Updates = updates
	cfg.SettingsChanged = settingsChanged
	cfg.HubStuck = hubStuck
	srv, err = server.Start(ctx, cfg)
	if err == nil {
		return launch.NewHub(srv.LocalURL(), srv.LocalToken()), srv, nil
	}
	running, attachErr := launch.Attach(ctx, cfg.Home, cfg.Listen)
	if attachErr != nil {
		slog.Info("no running Knoll server to attach to", "err", attachErr)
		return nil, nil, err
	}
	slog.Warn("server did not start; using the Knoll server that runs now", "url", running.Base(), "start_err", err)
	hub, err = launch.ServeFront(context.WithoutCancel(ctx), running, windows)
	return hub, nil, err
}
