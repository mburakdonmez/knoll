package roothelper

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
)

// ErrRestart ends Serve after helper.update: the service manager starts the new binary.
var ErrRestart = errors.New("the helper binary changed: restart")

// Serve runs the helper of the config at path with handlers until ctx ends, or until a handler asks
// for a restart (ErrRestart).
func Serve(ctx context.Context, path string, handlers Handlers, version string, log *slog.Logger) error {
	c, err := LoadConfig(path)
	if err != nil {
		return err
	}
	l, err := Listen(c)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var restart atomic.Bool
	s := &Server{Config: c, Handlers: handlers, Version: version, Log: log, AfterReply: func() { restart.Store(true); cancel() }}
	log.Info("Knoll root helper serves", "socket", c.Socket, "version", version, "users", len(c.Users), "ops", s.Ops())
	err = s.Serve(ctx, l)
	if restart.Load() {
		return ErrRestart
	}
	return err
}
