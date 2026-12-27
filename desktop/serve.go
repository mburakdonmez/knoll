//go:build desktop

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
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

// serviceInstalled reports whether the launchd service of this user runs `knoll serve` with the home of this app.
func (d *desktop) serviceInstalled() bool { return launchd.Installed(d.ctx, d.home) }

// waitForService returns the server of the installed launchd service, or nil when no service is installed.
func (d *desktop) waitForService(cfg config) *launch.Hub {
	if !d.serviceInstalled() {
		return nil
	}
	slog.Info("the launchd service runs the server: waiting for it", "service", launchd.Label)
	d.status.Store(&pageStatus{Text: "Waiting for the Knoll service…"})
	hub := launch.ServiceWait{
		Installed: d.serviceInstalled,
		Attach: func() (*launch.Hub, error) {
			listen := cfg.Listen
			if fc, err := server.ReadFileConfig(cfg.Home); err == nil && fc.Listen != "" {
				listen = fc.Listen // the service writes its real address there
			}
			return launch.Attach(d.ctx, cfg.Home, listen)
		},
		Slow: func() {
			slog.Warn("the launchd service does not answer")
			d.status.Store(&pageStatus{Text: serviceHelp(), Error: true})
		},
		SlowAfter: time.Minute,
		Poll:      2 * time.Second,
	}.Run(d.ctx)
	if hub == nil {
		d.status.Store(&pageStatus{Text: "Starting Knoll…"})
	}
	return hub
}

// serviceHelp is what the user can do when the service does not answer.
func serviceHelp() string {
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	text := "The Knoll service does not answer. Knoll waits for it.\n\nTo start the service, run this command in a terminal:\n" +
		"launchctl kickstart " + domain + "/" + launchd.Label
	if u, err := launchd.ThisUser(); err == nil {
		text += "\n\nTo run the server in this app, turn the service off:\n" +
			"mv " + u.Plist() + " " + u.OffPlist() + "\nlaunchctl bootout " + domain + "/" + launchd.Label
	}
	return text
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
