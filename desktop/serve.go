//go:build desktop

package main

import (
	"context"
	"log/slog"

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

// startServer starts the Knoll server in this process. stop is Server.Quit: it also installs a downloaded update.
// When `knoll serve` already runs with the same home, hub is a front of that server (launch.ServeFront), and stop is nil.
func startServer(ctx context.Context, cfg config, windows launch.WindowHandlers, updates *update.Config, settingsChanged func(),
	hubStuck func(*server.Server, string)) (hub *launch.Hub, stop func() error, err error) {
	cfg.ExtraHandlers = windows.Routes()
	cfg.Updates = updates
	cfg.SettingsChanged = settingsChanged
	cfg.HubStuck = hubStuck
	srv, err := server.Start(ctx, cfg)
	if err == nil {
		return launch.NewHub(srv.LocalURL(), srv.LocalToken()), srv.Quit, nil
	}
	running, attachErr := launch.Attach(ctx, cfg.Home, cfg.Listen)
	if attachErr != nil {
		slog.Info("no running Knoll server to attach to", "err", attachErr)
		return nil, nil, err
	}
	slog.Warn("server did not start; using the Knoll server that already runs", "url", running.Base(), "start_err", err)
	// The front keeps its port until the process ends: the windows close after ctx, and they still send the token.
	hub, err = launch.ServeFront(context.WithoutCancel(ctx), running, windows)
	return hub, nil, err
}
