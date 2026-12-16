//go:build desktop

package main

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/mburakdonmez/knoll/desktop/internal/launch"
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

// startServer starts the Knoll server in this process with the desktop's
// own local endpoints and updater. When that fails because `knoll serve`
// already runs with the same home, it attaches to that server instead; stop
// is nil then. stop installs an update that auto mode downloaded; settingsChanged runs after each settings change.
// hubStuck runs when the self-check finds the local listener of the in-process server stuck.
func startServer(ctx context.Context, cfg config, handlers map[string]http.Handler, updates *update.Config, settingsChanged func(),
	hubStuck func(*server.Server, string)) (hub *launch.Hub, stop func() error, err error) {
	cfg.ExtraHandlers = handlers
	cfg.Updates = updates
	cfg.SettingsChanged = settingsChanged
	cfg.HubStuck = hubStuck
	srv, err := server.Start(ctx, cfg)
	if err == nil {
		stop = func() error {
			err := srv.Close()
			if m := srv.Updates(); m != nil {
				m.InstallAtQuit()
			}
			return err
		}
		return launch.NewHub(srv.LocalURL(), srv.LocalToken()), stop, nil
	}
	hub, attachErr := launch.Attach(ctx, cfg.Home, cfg.Listen)
	if attachErr != nil {
		slog.Info("no running Knoll server to attach to", "err", attachErr)
		return nil, nil, err
	}
	slog.Warn("server did not start; using the Knoll server that already runs", "url", hub.Base(), "start_err", err)
	return hub, nil, nil
}
