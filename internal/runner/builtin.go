package runner

import (
	"context"
	"errors"
	"slices"

	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
)

// builtinManager returns the built-in engine of this OS; off: the engine that touches nothing (--builtin-engine=off).
func builtinManager(home string, off bool) EngineManager {
	if off {
		return engine.Off()
	}
	return engine.NewBuiltin(home)
}

// engineErr maps an engine manager error to an API error: bad requests stay
// 400, everything else means the action is not allowed in the current state.
// A cancel stays a cancel: the job queue looks for it.
func engineErr(err error) error {
	var e *Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &e), errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, engine.ErrBadRequest):
		return badRequest("%v", err)
	}
	return conflict("%v", err)
}

// startBuiltinAtBoot starts the built-in engine when it is the default engine
// and stopped: the engine does not start with the machine. Start downloads
// nothing; only install does. An engine whose ping proves nothing can run and hang: its card has no action start.
func (r *Runner) startBuiltinAtBoot(ctx context.Context) {
	if r.def != model.EngineBuiltin || r.deps.builtin == nil {
		return
	}
	if info := r.builtinInfo(ctx, true); info.Status != model.EngineStopped || !slices.Contains(info.Actions, model.EngineActionStart) {
		return
	}
	if err := r.deps.builtin.Do(ctx, model.EngineActionRequest{Action: model.EngineActionStart}); err != nil {
		r.log.Warn("start the built-in engine", "err", err)
		return
	}
	r.log.Info("starting the built-in engine (the default runtime)")
}
