package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	// configDockerGVisor is the gVisor that this node set up in its Docker engine (gvisorRecord).
	configDockerGVisor = "docker_gvisor"

	// labelGVisorCheck marks the test container of a gVisor action (value: the node id).
	labelGVisorCheck = "knoll.gvisor-check"
	gvisorCheckTime  = 30 * time.Second
	// gvisorWait is how long a gVisor action waits for Docker after a restart (a VM restart is slow).
	gvisorWait = 3 * time.Minute
	// gvisorTTL is how long the detected driver and its config read stay valid.
	gvisorTTL       = 30 * time.Second
	gvisorReadLimit = 10 * time.Second
)

// gvisorRecord is what Knoll installed in the Docker engine, in config.json.
type gvisorRecord struct {
	Setup   string    `json:"setup"`
	Version string    `json:"version"`
	Runsc   string    `json:"runsc"`
	Config  string    `json:"config"`
	At      time.Time `json:"at"`
}

// gvisorCache is the detected gVisor driver of the Docker engine and its last config read.
type gvisorCache struct {
	key  string
	host string // the endpoint of the engine that d is for
	at   time.Time
	d    engine.GVisorDriver
	cfg  engine.GVisorConfig
	err  error
	// running is the last count of the containers that run.
	running int
}

func gvisorAction(action string) bool {
	switch action {
	case model.EngineActionAddGVisor, model.EngineActionUpdateGVisor, model.EngineActionRemoveGVisor:
		return true
	}
	return false
}

// gvisorDriver is the gVisor driver of the Docker engine e and its config. One read runs at a time, because it can start
// a process: the callers wait for it with their own context. For a slow engine it gives only what is known.
func (r *Runner) gvisorDriver(ctx context.Context, e liveEngine) gvisorCache {
	if r.deps.gvisorEnv == nil || r.deps.detectGVisor == nil {
		return gvisorCache{}
	}
	info := e.info
	f := engine.DockerFacts{
		Host: e.endpoint, OperatingSystem: info.OperatingSystem, Name: info.Name, KernelVersion: info.KernelVersion,
		Labels: info.Labels, Rootless: info.Rootless, Arch: info.Arch,
	}
	key := fmt.Sprintf("%s|%s|%s|%s|%t|%s", f.Host, f.OperatingSystem, f.Name, f.KernelVersion, f.Rootless, f.Arch)
	for {
		r.engineMu.Lock()
		known, read := r.gv, r.gvRead
		if known.key == key && (e.slow || time.Since(known.at) < gvisorTTL) {
			r.engineMu.Unlock()
			return known
		}
		if read == nil && !e.slow {
			if done, ok := r.track(); ok {
				read = make(chan struct{})
				r.gvRead = read
				go func(drops int) {
					defer done()
					r.readGVisor(key, f, drops)
				}(r.gvDrops)
			}
		}
		r.engineMu.Unlock()
		if e.slow || read == nil {
			return gvisorCache{}
		}
		select {
		case <-read: // it can be of another engine, or from before a change: look again
		case <-ctx.Done():
			return gvisorCache{}
		}
	}
}

// readGVisor is the read of gvisorDriver.
func (r *Runner) readGVisor(key string, f engine.DockerFacts, drops int) {
	ctx, cancel := context.WithTimeout(r.ctx, gvisorReadLimit) // the config can be in a VM that hangs
	defer cancel()
	c := gvisorCache{key: key, host: f.Host, d: r.deps.detectGVisor(ctx, r.deps.gvisorEnv, f)}
	if c.d != nil {
		c.cfg, c.err = engine.ReadGVisorConfig(ctx, c.d)
	}
	c.at = time.Now()
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	if r.gvDrops == drops {
		r.gv = c
	}
	close(r.gvRead)
	r.gvRead = nil
}

func (r *Runner) dropGVisorCache() {
	r.engineMu.Lock()
	r.gv = gvisorCache{}
	r.gvDrops++
	r.engineMu.Unlock()
}

// gvisorCard is the gVisor state and actions of the Docker engine e.
func (r *Runner) gvisorCard(ctx context.Context, e liveEngine) (*model.EngineGVisor, []string) {
	gv := r.gvisorDriver(ctx, e)
	d, cfg, err := gv.d, gv.cfg, gv.err
	if d == nil {
		return nil, nil
	}
	live := e.info.HasRuntime(model.RuntimeRunsc)
	// Present: runsc runs and the config keeps it (a runsc without a config entry is gone at the next restart).
	g := &model.EngineGVisor{Setup: d.Flavor(), Name: d.Name(), Config: d.ConfigPath(), Latest: engine.GVisorRelease(), Present: live && cfg.Present, Problem: d.Problem()}
	switch {
	case err != nil && g.Problem == "":
		g.Problem = "Knoll cannot read the daemon config: " + err.Error()
	case live && cfg.Present && !cfg.Ours:
		return g, nil // the user set up runsc: Knoll does not change it
	case !live && cfg.Present && !cfg.Ours:
		if g.Problem == "" {
			g.Problem = "The daemon config has a runsc runtime that Knoll did not set up. Restart Docker to use it."
		}
	}
	g.Version = cfg.Version
	if g.Problem != "" {
		return g, nil
	}
	if _, busy := r.runtimeJob(model.EngineDocker); busy {
		return g, []string{model.EngineActionCancel}
	}
	var actions []string
	if !live || !cfg.Present { // runsc that runs without a config entry is gone at the next restart
		actions = append(actions, model.EngineActionAddGVisor)
	}
	if cfg.Ours && cfg.Version != g.Latest {
		actions = append(actions, model.EngineActionUpdateGVisor)
	}
	if cfg.Ours {
		actions = append(actions, model.EngineActionRemoveGVisor)
	}
	g.Running = gv.running
	if e.slow {
		return g, actions
	}
	cs, err := ask(ctx, callWait, func(ctx context.Context) ([]backend.Container, error) { return e.be.List(ctx, nil) })
	if err != nil {
		return g, actions
	}
	g.Running = 0
	for _, c := range cs {
		if c.Running {
			g.Running++
		}
	}
	r.engineMu.Lock()
	r.gv.running = g.Running
	r.engineMu.Unlock()
	return g, actions
}

// enqueueGVisor queues a gVisor action of the Docker engine.
func (r *Runner) enqueueGVisor(ctx context.Context, action string) (string, error) {
	if j, ok := r.jobs.Find(model.JobRuntime, model.EngineDocker, action); ok {
		return j.ID, nil
	}
	e, err := r.findEngine(ctx, model.EngineDocker)
	if err != nil {
		return "", err
	}
	if !slices.Contains(e.Actions, action) {
		switch {
		case e.GVisor == nil:
			return "", conflict("Knoll does not know how to add gVisor to this Docker engine. Add the runsc runtime to its daemon config yourself")
		case e.GVisor.Problem != "":
			return "", conflict("%s", e.GVisor.Problem)
		case e.GVisor.Present && e.GVisor.Version == "":
			return "", conflict("this Docker engine already has gVisor, set up outside Knoll: Knoll does not change it")
		}
		return "", conflict("the Docker runtime cannot %s now", strings.ReplaceAll(action, "_", " "))
	}
	r.engineMu.Lock()
	d, host, identity := r.gv.d, r.gv.host, r.conns[model.EngineDocker].identity
	same := host == r.conns[model.EngineDocker].host
	r.engineMu.Unlock()
	if d == nil || !same {
		return "", conflict("Docker changed: check the Docker runtime again")
	}
	j, err := r.enqueue(jobs.Spec{
		Kind: model.JobRuntime, Title: gvisorTitle(action), Engine: model.EngineDocker, Target: action, Heavy: true,
		Key: "runtime/" + model.EngineDocker + "/" + action,
		Run: r.jobRun(func(ctx context.Context, report func(*model.Progress)) error {
			return r.runGVisor(ctx, d, host, identity, action, report)
		}),
	})
	return j.ID, err
}

func gvisorTitle(action string) string {
	switch action {
	case model.EngineActionUpdateGVisor:
		return "Update gVisor in Docker"
	case model.EngineActionRemoveGVisor:
		return "Remove gVisor from Docker"
	}
	return "Add gVisor to Docker"
}

func gvisorSteps(env *engine.GVisorEnv, d engine.GVisorDriver, action string) []engine.Step {
	restart := []engine.Step{
		{ID: "restart", Label: "Restart " + d.Name(), Secs: 10},
		{ID: "wait", Label: "Wait for Docker", Secs: 10},
	}
	if action == model.EngineActionRemoveGVisor {
		return append(append([]engine.Step{{ID: "config", Label: "Remove runsc from the daemon config", Secs: 1}}, restart...),
			engine.Step{ID: "cleanup", Label: "Delete gVisor", Secs: 1})
	}
	var size int64
	if env.DownloadSize != nil {
		size = env.DownloadSize(d.Arch())
	}
	steps := []engine.Step{
		{ID: "download", Label: "gVisor", Bytes: size},
		{ID: "install", Label: "Unpack gVisor", Secs: 3},
		{ID: "config", Label: "Add runsc to the daemon config", Secs: 1},
	}
	return append(append(steps, restart...), engine.Step{ID: "verify", Label: "Test a gVisor container", Secs: 5})
}

// runGVisor runs a gVisor action with driver d, made for the engine at host with this identity. A failure after the config change puts the old config back and restarts Docker again.
func (r *Runner) runGVisor(ctx context.Context, d engine.GVisorDriver, host, identity, action string, report func(*model.Progress)) (err error) {
	env := r.deps.gvisorEnv
	ctx = engine.AllowRoot(ctx)
	defer r.dropGVisorCache()
	t := engine.NewTracker(gvisorSteps(env, d, action))
	stop := reportLoop(ctx, report, t.Snapshot)
	defer stop()
	defer func() {
		if err != nil {
			t.FailActive()
		}
	}()
	step := func(id string, fn func() error) error {
		t.Begin(id)
		if err := fn(); err != nil {
			return err
		}
		t.Done(id)
		return nil
	}
	// Pin the Docker probe to the engine that restarts: the wait and the check must not attach
	// to another engine that answers meanwhile.
	e, err := r.engineNow(ctx, model.EngineDocker, time.Now())
	r.engineMu.Lock()
	switch {
	case err != nil:
		err = fmt.Errorf("Docker does not answer: check the Docker runtime again: %w", err)
	case e.endpoint != host || e.info.Identity != identity || r.conns[model.EngineDocker].conn != e.conn:
		err = errors.New("Knoll uses another Docker engine now than the one of this job. Nothing changed. Check the Docker runtime, then start the action again")
	default:
		r.dockerPin = host
	}
	r.engineMu.Unlock()
	if err != nil {
		return err
	}
	defer func() {
		r.engineMu.Lock()
		r.dockerPin = ""
		r.engineMu.Unlock()
	}()
	before, err := engine.ReadGVisorConfig(ctx, d)
	if err != nil {
		return err
	}
	r.log.Info("gvisor job", "action", action, "setup", d.Flavor(), "config", d.ConfigPath())
	if action == model.EngineActionRemoveGVisor {
		return r.removeGVisor(ctx, d, before, step)
	}

	release := engine.GVisorRelease()
	var tarball, runsc string
	if err := step("download", func() (err error) { tarball, err = env.Download(ctx, d.Arch(), t, "download"); return err }); err != nil {
		return err
	}
	if err := step("install", func() (err error) { runsc, err = d.Install(ctx, tarball, release); return err }); err != nil {
		return err
	}
	// dropNew deletes the new release after a failure, and keeps the release that the old config uses.
	dropNew := func() {
		if before.Ours && before.Version == release {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		if err := d.Prune(cctx, before.Version); err != nil {
			r.log.Warn("delete gVisor", "err", err)
		}
	}
	var restore engine.Restore
	if err := step("config", func() (err error) { restore, _, err = engine.ConfigureGVisor(ctx, d, runsc); return err }); err != nil {
		dropNew()
		return err
	}
	err = r.restartAndWait(ctx, d, step, func(info backend.EngineInfo) bool { return info.HasRuntime(model.RuntimeRunsc) })
	if err == nil {
		err = step("verify", func() error { return r.testRunsc(ctx, model.EngineDocker) })
	}
	if err != nil {
		r.rollbackGVisor(ctx, d, restore, func(info backend.EngineInfo) bool {
			return info.HasRuntime(model.RuntimeRunsc) == before.Present
		})
		dropNew()
		return fmt.Errorf("%w. Knoll put the old daemon config back", err)
	}
	if err := d.Prune(ctx, release); err != nil {
		r.log.Warn("delete old gVisor releases", "err", err)
	}
	rec := gvisorRecord{Setup: d.Flavor(), Version: release, Runsc: runsc, Config: d.ConfigPath(), At: time.Now().UTC()}
	if err := configfile.Set(r.cfg.Home, configDockerGVisor, rec); err != nil {
		return err
	}
	r.log.Info("gvisor added to Docker", "setup", d.Flavor(), "version", release, "runsc", runsc)
	return nil
}

func (r *Runner) removeGVisor(ctx context.Context, d engine.GVisorDriver, before engine.GVisorConfig, step func(string, func() error) error) error {
	var restore engine.Restore
	if err := step("config", func() (err error) { restore, _, err = engine.UnconfigureGVisor(ctx, d); return err }); err != nil {
		return err
	}
	noRunsc := func(info backend.EngineInfo) bool { return !info.HasRuntime(model.RuntimeRunsc) }
	if err := r.restartAndWait(ctx, d, step, noRunsc); err != nil {
		r.rollbackGVisor(ctx, d, restore, func(info backend.EngineInfo) bool { return info.HasRuntime(model.RuntimeRunsc) == before.Present })
		return fmt.Errorf("%w. Knoll put the old daemon config back", err)
	}
	if err := step("cleanup", func() error { return d.Prune(ctx, "") }); err != nil {
		return err
	}
	r.engineMu.Lock()
	var err error
	if r.isolation[model.EngineDocker] == model.RuntimeRunsc {
		err = r.saveIsolationLocked(model.EngineDocker, model.RuntimeAuto)
	}
	r.engineMu.Unlock()
	if err != nil {
		return err
	}
	if err := configfile.Set(r.cfg.Home, configDockerGVisor, nil); err != nil {
		return err
	}
	r.log.Info("gvisor removed from Docker", "setup", d.Flavor())
	return nil
}

// restartAndWait restarts Docker and waits until it answers with want.
func (r *Runner) restartAndWait(ctx context.Context, d engine.GVisorDriver, step func(string, func() error) error, want func(backend.EngineInfo) bool) error {
	if err := step("restart", func() error { return d.Restart(ctx) }); err != nil {
		return err
	}
	return step("wait", func() error { return r.waitDocker(ctx, want) })
}

// rollbackGVisor puts the daemon config back and restarts Docker again. It runs after a cancel too.
func (r *Runner) rollbackGVisor(ctx context.Context, d engine.GVisorDriver, restore engine.Restore, want func(backend.EngineInfo) bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gvisorWait+cleanupTimeout)
	defer cancel()
	if err := restore(ctx); err != nil {
		r.log.Error("put the daemon config back", "config", d.ConfigPath(), "err", err)
		return
	}
	if err := d.Restart(ctx); err != nil {
		r.log.Error("restart Docker after the rollback", "err", err)
		return
	}
	if err := r.waitDocker(ctx, want); err != nil {
		r.log.Error("wait for Docker after the rollback", "err", err)
	}
}

// waitDocker waits until the Docker engine answers with want, for example after a restart.
func (r *Runner) waitDocker(ctx context.Context, want func(backend.EngineInfo) bool) error {
	since := time.Now()
	deadline := since.Add(gvisorWait)
	for {
		e, err := r.engineNow(ctx, model.EngineDocker, since)
		info := e.info
		if err == nil && want(info) {
			return nil
		}
		if err == nil {
			since = time.Now() // the engine from before the restart answered
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("Docker did not answer after the restart: %w", err)
			}
			return fmt.Errorf("Docker answers with the runtimes %s after the restart", strings.Join(info.Runtimes, ", "))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(preparePoll):
		}
	}
}

// testRunsc starts a short container with runsc from a knoll image on engine id. Without a knoll
// image, the runtime list of the engine (Docker) or the runsc version (built-in) is the check.
func (r *Runner) testRunsc(ctx context.Context, id string) error {
	_, be, _, err := r.engineBackend(ctx, id)
	if err != nil {
		return err
	}
	image := ""
	for _, kind := range []model.DenKind{model.KindShell, model.KindDesktop} {
		ims, err := be.ListImages(ctx, images.Repository+string(kind))
		if err != nil {
			return err
		}
		if len(ims) > 0 && len(ims[0].Tags) > 0 {
			image = ims[0].Tags[0]
			break
		}
	}
	if image == "" {
		r.log.Info("no knoll image on the runtime: no gVisor test container", "engine", id)
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 2*gvisorCheckTime)
	defer cancel()
	cid, err := be.Create(cctx, backend.Spec{
		Name:       "knoll-gvisor-check-" + newID(),
		Image:      image,
		Entrypoint: []string{"sleep", "120"},
		Labels:     helperLabels(map[string]string{labelGVisorCheck: r.nodeID}),
		Runtime:    model.RuntimeRunsc,
		Helper:     true,
	})
	if err != nil {
		return fmt.Errorf("create a gVisor container: %w", err)
	}
	defer func() {
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), gvisorCheckTime)
		defer rcancel()
		if err := be.Remove(rctx, cid); err != nil {
			r.log.Warn("remove the gVisor test container", "id", cid, "err", err)
		}
	}()
	if err := be.Start(cctx, cid); err != nil {
		return fmt.Errorf("start a gVisor container: %w", err)
	}
	var out bytes.Buffer
	res, err := be.Exec(cctx, cid, backend.ExecOptions{Cmd: []string{"uname", "-r"}, Stdout: &out, Stderr: &out, Timeout: gvisorCheckTime})
	if err != nil {
		return fmt.Errorf("run a process in a gVisor container: %w", err)
	}
	if res.ExitCode != 0 || res.TimedOut {
		return fmt.Errorf("a process in a gVisor container failed (exit %d): %s", res.ExitCode, strings.TrimSpace(out.String()))
	}
	c, err := be.Inspect(cctx, cid)
	if err != nil {
		return err
	}
	if c.Runtime != model.RuntimeRunsc {
		return errors.New("the test container does not run with runsc")
	}
	r.log.Info("gvisor container works", "image", image, "kernel", strings.TrimSpace(out.String()))
	return nil
}
