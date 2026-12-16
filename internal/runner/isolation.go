package runner

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// configEngineIsolation is the default isolation of each engine: {"docker": "runsc"}.
const configEngineIsolation = "engine_isolation"

// loadIsolations reads the default isolation of each engine. It runs before the runner starts.
func (r *Runner) loadIsolations() error {
	iso := map[string]string{}
	if _, err := configfile.Get(r.cfg.Home, configEngineIsolation, &iso); err != nil {
		return fmt.Errorf("runner: read config.json: %w", err)
	}
	for id, rt := range iso {
		if !knownEngine(id) || (rt != model.RuntimeRunc && rt != model.RuntimeRunsc) {
			r.log.Warn("ignoring an unknown engine isolation in config.json", "engine", id, "isolation", rt)
			delete(iso, id)
		}
	}
	r.isolation = iso
	return nil
}

// isolationDefaultLocked is the isolation of a create on engine id that names none:
// the choice of the engine, else the node setting. Callers hold engineMu.
func (r *Runner) isolationDefaultLocked(id string) string {
	if rt := r.isolation[id]; rt != "" {
		return rt
	}
	return r.cfg.DefaultRuntime
}

func (r *Runner) isolationDefault(id string) string {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	return r.isolationDefaultLocked(id)
}

// effectiveIsolation is the isolation that a create without one gets on an engine ("" when none).
func effectiveIsolation(def string, info backend.EngineInfo) string {
	rt, err := selectIsolation("", def, info)
	if err != nil {
		return ""
	}
	return rt
}

// setIsolation saves the default isolation of engine id: runc or runsc, or auto to follow the node setting.
func (r *Runner) setIsolation(ctx context.Context, id, rt string) error {
	switch rt {
	case model.RuntimeRunc, model.RuntimeRunsc, model.RuntimeAuto:
	default:
		return badRequest("isolation must be runc, runsc or auto (got %q)", rt)
	}
	_, _, info, err := r.engineBackend(ctx, id)
	if err != nil {
		return err
	}
	if rt != model.RuntimeAuto && !info.HasRuntime(rt) {
		return conflict("the %s runtime has no %s (it has: %s)", engineName(id), rt, strings.Join(usableIsolations(info), ", "))
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	return r.saveIsolationLocked(id, rt)
}

// saveIsolationLocked writes the isolation of engine id; auto removes it. Callers hold engineMu.
func (r *Runner) saveIsolationLocked(id, rt string) error {
	next := maps.Clone(r.isolation)
	if next == nil {
		next = map[string]string{}
	}
	if rt == model.RuntimeAuto {
		delete(next, id)
	} else {
		next[id] = rt
	}
	var v any = next
	if len(next) == 0 {
		v = nil
	}
	if err := configfile.Set(r.cfg.Home, configEngineIsolation, v); err != nil {
		return fmt.Errorf("save the isolation: %w", err)
	}
	r.isolation = next
	r.log.Info("engine isolation", "engine", id, "isolation", rt)
	return nil
}
