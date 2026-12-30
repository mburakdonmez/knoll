package runner

import (
	"context"
	"fmt"
	goruntime "runtime"
	"slices"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// How often a runtime job polls the engine during an engine action.
const preparePoll = 300 * time.Millisecond

// engineWait is how long a runtime job waits for a started engine to answer.
var engineWait = time.Minute // tests make it shorter

// Prepare queues the jobs of POST /api/v1/prepare: a runtime job when needed,
// then download + load or build per image that is not ready, after it.
func (r *Runner) Prepare(ctx context.Context, req model.PrepareRequest) (model.PrepareResponse, error) {
	out := model.PrepareResponse{Jobs: []model.Job{}}
	var kinds []model.DenKind
	for _, k := range req.Images {
		if !knownKind(k) {
			return out, badRequest("no image for kind %q (use desktop or shell)", k)
		}
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	source, err := r.sourceOf(req.Source)
	if err != nil {
		return out, err
	}
	id := ""
	if req.Engine != nil {
		id = req.Engine.ID
	}
	if id == "" {
		if id, err = r.defaultEngine(ctx); err != nil {
			return out, err
		} else if id == "" {
			return out, badRequest("no default runtime yet: name the runtime to prepare")
		}
	}
	eng, err := r.findEngine(ctx, id)
	if err != nil {
		return out, err
	}
	if eng.Status == model.EngineUnsupported {
		return out, conflict("The %s runtime cannot run here: %s", engineName(id), eng.Detail)
	}
	makeDefault := req.Engine != nil && req.Engine.MakeDefault
	var res *model.EngineResources
	if req.Engine != nil {
		res = req.Engine.Resources
	}

	// Docker cannot be started by Knoll: it must answer now.
	_, be, info, berr := r.engineBackend(ctx, id)
	if berr != nil && id == model.EngineDocker {
		e, err := r.EngineAction(ctx, id, model.EngineActionRequest{Action: model.EngineActionRefresh})
		if err != nil {
			return out, err
		}
		if _, be, info, berr = r.engineBackend(ctx, id); berr != nil {
			return out, conflict("Docker does not answer: %s", e.Detail)
		}
	}

	// Plan the images. With source release, refuse at once when the release
	// has no image that is needed: there is no silent fallback to build.
	arch := goruntime.GOARCH // the built-in engine runs the host architecture
	if berr == nil {
		if info.OS != "" && info.OS != "linux" && len(kinds) > 0 {
			return out, conflict("The %s runtime runs %s containers: den images need Linux containers", engineName(id), info.OS)
		}
		arch = info.Arch
	}
	var needed []model.DenKind
	for _, k := range kinds {
		if berr == nil {
			if st, _, err := engineState(ctx, be, k); err != nil {
				return out, err
			} else if st == model.ImageReady {
				r.img.clearFailed(id, k)
				continue
			}
		}
		needed = append(needed, k)
	}
	var rel *releaseInfo
	ims := map[model.DenKind]releaseImage{}
	if source == model.ImageSourceRelease && len(needed) > 0 {
		rel = r.img.releaseInfo(ctx)
		for _, k := range needed {
			im, err := rel.find(k, arch)
			if err != nil {
				return out, releaseMissing(err)
			}
			ims[k] = im
		}
	}

	// The runtime: an engine that answers needs at most set_default, which is instant.
	var after []string
	if berr == nil {
		if makeDefault {
			if _, err := r.EngineAction(ctx, id, model.EngineActionRequest{Action: model.EngineActionSetDefault}); err != nil {
				return out, err
			}
		}
	} else {
		var actions []string
		switch {
		case makeDefault:
			actions = []string{model.EngineActionSetDefault}
		case slices.Contains(eng.Actions, model.EngineActionInstall):
			actions = []string{model.EngineActionInstall, model.EngineActionStart}
		default:
			actions = []string{model.EngineActionStart}
		}
		for _, a := range actions {
			j, err := r.enqueueRuntime(id, a, res, after)
			if err != nil {
				return out, err
			}
			out.Jobs = append(out.Jobs, j)
			after = []string{j.ID}
		}
	}
	for _, k := range needed {
		js, err := r.img.enqueue(id, k, source, rel, ims[k], after)
		if err != nil {
			return out, err
		}
		out.Jobs = append(out.Jobs, js...)
	}
	r.log.Info("prepare queued", "engine", id, "images", needed, "source", source, "jobs", len(out.Jobs))
	return out, nil
}

// findEngine is one row of Engines.
func (r *Runner) findEngine(ctx context.Context, id string) (model.Engine, error) {
	engines, err := r.Engines(ctx)
	if err != nil {
		return model.Engine{}, err
	}
	for _, e := range engines {
		if e.ID == id {
			return e, nil
		}
	}
	return model.Engine{}, notFound("no runtime %q (use docker or builtin)", id)
}

// runtimeTitle is the job title of an engine action, for example "Install Built-in runtime".
func runtimeTitle(id, action string) string {
	name := "Docker"
	if id == model.EngineBuiltin {
		name = "Built-in"
	}
	verb := "Set up"
	switch action {
	case model.EngineActionInstall:
		verb = "Install"
	case model.EngineActionStart:
		verb = "Start"
	}
	return verb + " " + name + " runtime"
}

// runtimeJob is the queued or running runtime job of engine id.
func (r *Runner) runtimeJob(id string) (model.Job, bool) {
	for _, j := range r.jobs.List() {
		if j.Kind == model.JobRuntime && j.Engine == id && (j.State == model.JobQueued || j.State == model.JobRunning) {
			return j, true
		}
	}
	return model.Job{}, false
}

// enqueueRuntime queues an install, start or set_default of the built-in engine.
func (r *Runner) enqueueRuntime(id, action string, res *model.EngineResources, after []string) (model.Job, error) {
	return r.enqueue(jobs.Spec{
		Kind: model.JobRuntime, Title: runtimeTitle(id, action), Engine: id, Target: action, Heavy: true,
		After: after, Key: "runtime/" + id + "/" + action,
		Run: r.jobRun(func(ctx context.Context, report func(*model.Progress)) error {
			return r.runRuntime(ctx, id, action, res, report)
		}),
	})
}

// runRuntime runs one action of the built-in engine and copies its progress
// until the engine is no longer busy. On cancel it cancels the engine action.
func (r *Runner) runRuntime(ctx context.Context, id, action string, res *model.EngineResources, report func(*model.Progress)) error {
	m := r.deps.builtin
	if m == nil {
		return fmt.Errorf("this build of Knoll has no built-in engine")
	}
	r.log.Info("runtime job", "engine", id, "action", action)
	if err := m.Do(ctx, model.EngineActionRequest{Action: action, Resources: res}); err != nil {
		return engineErr(err)
	}
	r.engineMu.Lock()
	clear(r.conns[id].quiet) // Knoll starts it: a refused connection is a proof again
	r.engineMu.Unlock()
	if action == model.EngineActionSetDefault {
		r.engineMu.Lock()
		err := r.setDefaultLocked(model.EngineBuiltin)
		r.engineMu.Unlock()
		if err != nil {
			return err
		}
	}
	tick := time.NewTicker(preparePoll)
	defer tick.Stop()
	for {
		eng := m.Info(ctx)
		if eng.Progress != nil && len(eng.Progress.Steps) > 0 {
			report(eng.Progress)
		}
		switch eng.Status {
		case model.EngineInstalling, model.EngineStarting, model.EngineStopping:
		case model.EngineError:
			if ctx.Err() != nil { // a look with an ended context says nothing about the engine
				return ctx.Err()
			}
			return fmt.Errorf("%s runtime: %s", engineName(id), eng.Detail)
		default:
			if action == model.EngineActionInstall {
				return nil
			}
			return r.waitEngine(ctx, id)
		}
		select {
		case <-ctx.Done():
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			if err := m.Do(cctx, model.EngineActionRequest{Action: model.EngineActionCancel}); err != nil {
				r.log.Warn("cancel runtime action", "engine", id, "err", err)
			}
			cancel()
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// waitEngine waits until engine id answers.
func (r *Runner) waitEngine(ctx context.Context, id string) error {
	start := time.Now()
	deadline := start.Add(engineWait)
	for {
		_, err := r.engineNow(ctx, id, start)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			r.log.Warn("the runtime did not answer after its start", "engine", id, "err", err)
			if _, err := r.readyEngine(ctx, id); err != nil {
				return err // teams see the error of a job: no endpoint
			}
			return engineSilent(id)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(preparePoll):
		}
	}
}
