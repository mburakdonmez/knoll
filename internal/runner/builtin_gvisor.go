package runner

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// config.json keys of the gVisor update of the built-in engine.
const (
	configEngineAutoUpdate = "engine_auto_update"    // bool, default on
	configBuiltinGVisor    = "builtin_gvisor_update" // model.EngineUpdateRun: the last update
)

// How the automatic gVisor update waits for an idle built-in engine.
var (
	gvisorIdlePoll = 15 * time.Second
	gvisorIdleWait = 30 * time.Minute
)

// gvisorUpdater is a built-in engine that can replace its runsc (internal/engine).
type gvisorUpdater interface {
	GVisorUpdateSteps() []engine.Step
	UpdateGVisor(ctx context.Context, t *engine.Tracker, test func(context.Context) error) (engine.GVisorUpdate, error)
}

// engineAutoUpdateOn is the setting engine_auto_update, default on.
func (r *Runner) engineAutoUpdateOn() bool {
	var on *bool
	if _, err := configfile.Get(r.cfg.Home, configEngineAutoUpdate, &on); err != nil {
		r.log.Warn("read engine_auto_update", "err", err)
	}
	return on == nil || *on
}

func (r *Runner) setEngineAutoUpdate(on *bool) error {
	if on == nil {
		return badRequest("set_auto_update needs auto_update (true or false)")
	}
	return configfile.Set(r.cfg.Home, configEngineAutoUpdate, *on)
}

// lastGVisorUpdate is the last gVisor update of the built-in engine on this node, nil before the first.
func (r *Runner) lastGVisorUpdate() *model.EngineUpdateRun {
	var run model.EngineUpdateRun
	ok, err := configfile.Get(r.cfg.Home, configBuiltinGVisor, &run)
	if err != nil {
		r.log.Warn("read the last gVisor update", "err", err)
	}
	if !ok || err != nil {
		return nil
	}
	return &run
}

func installedGVisor(vs []model.EngineVersion) string {
	for _, v := range vs {
		if v.Component == model.ComponentGVisor {
			return v.Installed
		}
	}
	return ""
}

// enqueueBuiltinGVisor queues the gVisor update of the built-in engine; auto: after a Knoll update.
func (r *Runner) enqueueBuiltinGVisor(ctx context.Context, auto bool) (string, error) {
	u, ok := r.deps.builtin.(gvisorUpdater)
	if !ok {
		return "", conflict("this built-in runtime cannot update gVisor")
	}
	if j, ok := r.jobs.Find(model.JobRuntime, model.EngineBuiltin, model.EngineActionUpdateGVisor); ok {
		return j.ID, nil
	}
	info := r.deps.builtin.Info(ctx)
	if !slices.Contains(info.Actions, model.EngineActionUpdateGVisor) {
		if info.Status != model.EngineRunning {
			return "", conflict("start the Built-in runtime first: gVisor updates while it runs (%s)", info.Status)
		}
		return "", conflict("the Built-in runtime has gVisor %s already, or it is busy", engine.GVisorRelease())
	}
	from := installedGVisor(info.Versions)
	j, err := r.enqueue(jobs.Spec{
		Kind: model.JobRuntime, Title: "Update gVisor of the Built-in runtime", Engine: model.EngineBuiltin,
		Target: model.EngineActionUpdateGVisor, Heavy: true,
		Key: "runtime/" + model.EngineBuiltin + "/" + model.EngineActionUpdateGVisor,
		Run: r.jobRun(func(ctx context.Context, report func(*model.Progress)) error {
			return r.runBuiltinGVisor(ctx, u, from, auto, report)
		}),
	})
	return j.ID, err
}

// runBuiltinGVisor runs the update with a test container on the built-in engine, and records the result. A cancel by the
// user is a result, as for the auto image update. When Knoll or the runner stops, it records nothing, and the next start
// updates again.
func (r *Runner) runBuiltinGVisor(ctx context.Context, u gvisorUpdater, from string, auto bool, report func(*model.Progress)) error {
	t := engine.NewTracker(u.GVisorUpdateSteps())
	stop := reportLoop(ctx, report, t.Snapshot)
	defer stop()
	to := engine.GVisorRelease()
	r.log.Info("gvisor job", "engine", model.EngineBuiltin, "from", from, "to", to, "auto", auto)
	res, err := u.UpdateGVisor(ctx, t, func(ctx context.Context) error { return r.testRunsc(ctx, model.EngineBuiltin) })
	run := model.EngineUpdateRun{From: cmp.Or(res.From, from), To: to, At: time.Now().UTC(), Auto: auto, Version: r.cfg.Version}
	switch {
	case err == nil:
	case ctx.Err() != nil: // a command that the cancel ended can give another error
		r.log.Info("gvisor update of the built-in runtime canceled", "from", run.From, "to", to, "auto", auto, "err", err)
		if r.shuttingDown() {
			return ctx.Err()
		}
		run.Error = "the job was canceled (" + err.Error() + ")"
		err = ctx.Err()
	default:
		t.FailActive()
		err = engineErr(err)
		run.Error = err.Error()
	}
	if serr := configfile.Set(r.cfg.Home, configBuiltinGVisor, run); serr != nil {
		r.log.Warn("record the gVisor update", "err", serr)
	}
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("gvisor update of the built-in runtime failed", "from", run.From, "to", to, "auto", auto, "err", err)
		}
		return err
	}
	r.log.Info("gvisor of the built-in runtime updated", "from", run.From, "to", to, "auto", auto)
	return nil
}

// builtinIdle reports whether no den of the built-in engine is created, started or stopped now,
// and no runtime job of it waits; else why not.
func (r *Runner) builtinIdle(ctx context.Context) (bool, string) {
	if j, ok := r.runtimeJob(model.EngineBuiltin); ok {
		return false, j.Title
	}
	creating := r.creatingDens() // before the read, see busyOf
	recs, err := r.store.List(ctx)
	if err != nil {
		return false, err.Error()
	}
	busy := r.busyOf(recs, creating)
	for _, rec := range recs {
		if busy[rec.ID] && rec.Engine == model.EngineBuiltin {
			return false, "den " + rec.Name + " starts or changes"
		}
	}
	return true, ""
}

// autoUpdateGVisor queues the gVisor update of the built-in engine once per Knoll version, when
// engine_auto_update is on and the engine runs an older gVisor and is idle. A failure stays
// recorded until the next Knoll version: Update gVisor on the card tries again.
func (r *Runner) autoUpdateGVisor(ctx context.Context) (string, error) {
	if _, ok := r.deps.builtin.(gvisorUpdater); !ok || !r.engineAutoUpdateOn() {
		return "", nil
	}
	if last := r.lastGVisorUpdate(); last != nil && last.Version == r.cfg.Version && last.To == engine.GVisorRelease() {
		return "", nil
	}
	deadline := time.Now().Add(gvisorIdleWait)
	for {
		e := r.deps.builtin.Info(ctx)
		if e.Status != model.EngineRunning || !slices.Contains(e.Actions, model.EngineActionUpdateGVisor) {
			return "", nil // current, or not running: the next start checks again
		}
		idle, why := r.builtinIdle(ctx)
		if idle {
			break
		}
		if time.Now().After(deadline) {
			r.log.Info("auto gVisor update waits for the next start of the built-in runtime: it stays busy", "why", why)
			return "", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(gvisorIdlePoll):
		}
	}
	r.log.Info("auto gVisor update queued", "engine", model.EngineBuiltin, "to", engine.GVisorRelease(), "version", r.cfg.Version)
	return r.enqueueBuiltinGVisor(ctx, true)
}
