package runner

import (
	"context"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// runscArgsSource is a built-in engine that tells since when (engine clock)
// dockerd starts runsc with the current arguments. Zero: not known.
type runscArgsSource interface{ RunscArgsSince() time.Time }

const msgRestartRunsc = "Restart this den so that sudo works in it."

// markRestartNeeded flags the running runsc dens of the built-in engine
// whose container started before the runsc arguments changed.
func (r *Runner) markRestartNeeded(ctx context.Context, be backend.Backend, recs []store.Record) {
	src, ok := r.deps.builtin.(runscArgsSource)
	if !ok || be == nil {
		return
	}
	since := src.RunscArgsSince()
	if since.IsZero() {
		return
	}
	running := map[string]bool{}
	for i := range recs {
		rec := &recs[i]
		if rec.Engine != model.EngineBuiltin || rec.Isolation != model.RuntimeRunsc || rec.State != model.StateRunning || rec.ContainerID == "" {
			continue
		}
		running[rec.ContainerID] = true
		if r.startedBefore(ctx, be, rec.ContainerID, since) {
			rec.RestartNeeded = msgRestartRunsc
		}
	}
	r.mu.Lock()
	for id := range r.started {
		if !running[id] {
			delete(r.started, id)
		}
	}
	r.mu.Unlock()
}

// startedBefore tells whether container id started before since. A start
// at or after since stays cached: a later restart only moves it later.
func (r *Runner) startedBefore(ctx context.Context, be backend.Backend, id string, since time.Time) bool {
	r.mu.Lock()
	at, ok := r.started[id]
	r.mu.Unlock()
	if ok && !at.Before(since) {
		return false
	}
	c, err := inspect(ctx, be, id)
	if err != nil || c.StartedAt.IsZero() {
		return false
	}
	r.mu.Lock()
	r.started[id] = c.StartedAt
	r.mu.Unlock()
	return c.StartedAt.Before(since)
}
