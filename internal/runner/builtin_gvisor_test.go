package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// gvisorEngine is a running built-in engine with an older gVisor that UpdateGVisor replaces.
type gvisorEngine struct {
	*fakeEngine
	gmu     sync.Mutex
	release string // installed gVisor
	fail    error  // UpdateGVisor fails with it
	// canceled makes UpdateGVisor wait for a cancel and gives its error. It sends to running first.
	canceled func(ctx context.Context) error
	running  chan struct{}
	updates  int
	tested   int // test calls that passed
}

func newGVisorEngine() *gvisorEngine {
	return &gvisorEngine{fakeEngine: &fakeEngine{status: model.EngineRunning}, release: "20261019.0"}
}

func (g *gvisorEngine) Info(ctx context.Context) model.Engine {
	e := g.fakeEngine.Info(ctx)
	g.gmu.Lock()
	defer g.gmu.Unlock()
	v := model.EngineVersion{Component: model.ComponentGVisor, Name: "gVisor", Installed: g.release, Pinned: engine.GVisorRelease(),
		Outdated: g.release != engine.GVisorRelease(), Action: model.EngineActionUpdateGVisor}
	e.Versions = []model.EngineVersion{v}
	if v.Outdated && e.Status == model.EngineRunning {
		e.Actions = append(e.Actions, model.EngineActionUpdateGVisor)
	}
	return e
}

func (g *gvisorEngine) GVisorUpdateSteps() []engine.Step {
	return []engine.Step{{ID: "swap", Label: "Switch runsc", Secs: 1}, {ID: "verify", Label: "Test", Secs: 1}}
}

func (g *gvisorEngine) UpdateGVisor(ctx context.Context, t *engine.Tracker, test func(context.Context) error) (engine.GVisorUpdate, error) {
	g.gmu.Lock()
	g.updates++
	res, fail, canceled := engine.GVisorUpdate{From: g.release, To: engine.GVisorRelease()}, g.fail, g.canceled
	g.gmu.Unlock()
	t.Begin("swap")
	if canceled != nil {
		g.running <- struct{}{}
		<-ctx.Done()
		return res, canceled(ctx)
	}
	if fail != nil {
		return res, fail
	}
	t.Done("swap")
	t.Begin("verify")
	if err := test(ctx); err != nil {
		return res, err
	}
	t.Done("verify")
	g.gmu.Lock()
	g.tested++
	g.release = res.To
	g.gmu.Unlock()
	return res, nil
}

func (g *gvisorEngine) outdate() {
	g.gmu.Lock()
	defer g.gmu.Unlock()
	g.release = "20261019.0"
}

func (g *gvisorEngine) count() (updates, tested int) {
	g.gmu.Lock()
	defer g.gmu.Unlock()
	return g.updates, g.tested
}

func newGVisorRunner(t *testing.T, home, version string, g *gvisorEngine) *Runner {
	t.Helper()
	d := fakeDeps(nil, seedImages(newFake()), nil)
	d.builtin = g
	return newEngineTestRunner(t, home, d, Config{Version: version})
}

func shortIdleWait(t *testing.T) {
	poll, wait := gvisorIdlePoll, gvisorIdleWait
	gvisorIdlePoll, gvisorIdleWait = 5*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { gvisorIdlePoll, gvisorIdleWait = poll, wait })
}

func lastRun(t *testing.T, r *Runner) model.EngineUpdateRun {
	t.Helper()
	last := r.lastGVisorUpdate()
	if last == nil {
		t.Fatal("no gVisor update recorded")
	}
	return *last
}

// waitRun waits until r recorded an update run for version and its job ended.
func waitRun(t *testing.T, r *Runner, version string) model.EngineUpdateRun {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		last := r.lastGVisorUpdate()
		_, busy := r.runtimeJob(model.EngineBuiltin)
		if last != nil && last.Version == version && !busy {
			return *last
		}
		if time.Now().After(deadline) {
			t.Fatalf("no gVisor update of %s recorded: %+v", version, last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAutoGVisorUpdateOncePerVersion(t *testing.T) {
	home := t.TempDir()
	g := newGVisorEngine()
	r := newGVisorRunner(t, home, "0.2.25", g)
	ctx := context.Background()
	// The start connects to the running built-in engine, and that starts the check.
	run := waitRun(t, r, "0.2.25")
	if !run.Auto || run.From != "20261019.0" || run.To != engine.GVisorRelease() || run.Error != "" {
		t.Fatalf("record = %+v", run)
	}
	if u, tested := g.count(); u != 1 || tested != 1 {
		t.Fatalf("updates %d tested %d", u, tested)
	}

	// Once per Knoll version: an outdated gVisor again does not queue a second automatic update.
	g.outdate()
	if id, err := r.autoUpdateGVisor(ctx); id != "" || err != nil {
		t.Fatalf("second check of 0.2.25 queued %q %v", id, err)
	}
	r.Close()

	// The next Knoll version checks again.
	r2 := newGVisorRunner(t, home, "0.2.26", g)
	if run := waitRun(t, r2, "0.2.26"); run.Error != "" || !run.Auto {
		t.Fatalf("0.2.26 record = %+v", run)
	}
	if u, _ := g.count(); u != 2 {
		t.Fatalf("updates = %d", u)
	}
}

func TestAutoGVisorUpdateFailureIsRecorded(t *testing.T) {
	g := newGVisorEngine()
	g.fail = errors.New("the sandbox did not start. Knoll put gVisor 20261019.0 back")
	r := newGVisorRunner(t, t.TempDir(), "0.2.25", g)
	ctx := context.Background()
	run := waitRun(t, r, "0.2.25")
	if !run.Auto || run.Error == "" || run.From != "20261019.0" {
		t.Fatalf("record = %+v", run)
	}
	b, err := r.findEngine(ctx, model.EngineBuiltin)
	if err != nil {
		t.Fatal(err)
	}
	if b.AutoUpdate == nil || !b.AutoUpdate.On || b.AutoUpdate.Last == nil || b.AutoUpdate.Last.Error != run.Error ||
		!slices.Contains(b.Actions, model.EngineActionUpdateGVisor) || !slices.Contains(b.Actions, model.EngineActionSetAutoUpdate) {
		t.Fatalf("card: auto %+v actions %v", b.AutoUpdate, b.Actions)
	}
	// No automatic retry in this version; the button works.
	if id, _ := r.autoUpdateGVisor(ctx); id != "" {
		t.Fatal("automatic retry after a failure")
	}
	g.gmu.Lock()
	g.fail = nil
	g.gmu.Unlock()
	e, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionUpdateGVisor})
	if err != nil || e.JobID == "" {
		t.Fatalf("update_gvisor: %+v %v", e, err)
	}
	if j := waitJob(t, r, e.JobID); j.State != model.JobDone {
		t.Fatalf("manual job = %s: %s", j.State, j.Error)
	}
	if run := lastRun(t, r); run.Auto || run.Error != "" {
		t.Fatalf("manual record = %+v", run)
	}
}

func TestAutoGVisorUpdateWaitsForIdle(t *testing.T) {
	shortIdleWait(t)
	logs := captureLog(t)
	g := newGVisorEngine()
	g.status = model.EngineStopped // no check at the start
	r := newGVisorRunner(t, t.TempDir(), "0.2.25", g)
	ctx := context.Background()
	rec := store.Record{Den: model.Den{ID: "idb1", Name: "b1", Kind: model.KindShell, Engine: model.EngineBuiltin,
		State: model.StateStopped, CreatedAt: time.Now()}}
	if err := r.store.Insert(ctx, rec); err != nil {
		t.Fatal(err)
	}
	unlock := r.lock(rec.ID) // b1 starts
	g.mu.Lock()
	g.status = model.EngineRunning
	g.mu.Unlock()
	// The first attach to the running engine (this list, or a late probe of the runner start) starts one check.
	if _, err := r.Engines(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the check of the attach gives up", func() bool {
		return strings.Contains(logs.String(), "auto gVisor update waits for the next start")
	})
	if idle, why := r.builtinIdle(ctx); idle || why == "" {
		t.Fatalf("idle while b1 starts: %v %q", idle, why)
	}
	if id, err := r.autoUpdateGVisor(ctx); id != "" || err != nil {
		t.Fatalf("queued while busy: %q %v", id, err)
	}
	if u, _ := g.count(); u != 0 || r.lastGVisorUpdate() != nil {
		t.Fatalf("a busy engine got an update (%d) or a record", u)
	}
	unlock()
	if idle, _ := r.builtinIdle(ctx); !idle {
		t.Fatal("not idle after the start")
	}
	id, err := r.autoUpdateGVisor(ctx)
	if err != nil || id == "" {
		t.Fatalf("idle engine: %q %v", id, err)
	}
	waitJob(t, r, id)
}

func TestAutoGVisorUpdateSetting(t *testing.T) {
	g := newGVisorEngine()
	g.status = model.EngineStopped // no check at the start
	r := newGVisorRunner(t, t.TempDir(), "0.2.25", g)
	ctx := context.Background()
	if _, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionSetAutoUpdate}); Code(err) != model.ErrBadRequest {
		t.Fatalf("set_auto_update without a value: %v", err)
	}
	e, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionSetAutoUpdate, AutoUpdate: new(false)})
	if err != nil || e.AutoUpdate == nil || e.AutoUpdate.On {
		t.Fatalf("off: %+v %v", e.AutoUpdate, err)
	}
	var on bool
	if ok, _ := configfile.Get(r.cfg.Home, configEngineAutoUpdate, &on); !ok || on {
		t.Fatal("engine_auto_update not saved")
	}
	// Running only now: the check of an attach (a late probe of the runner start) sees the setting off.
	g.mu.Lock()
	g.status = model.EngineRunning
	g.mu.Unlock()
	if id, err := r.autoUpdateGVisor(ctx); id != "" || err != nil {
		t.Fatalf("setting off queued %q %v", id, err)
	}
	if u, _ := g.count(); u != 0 {
		t.Fatal("updated with the setting off")
	}
}

// A canceled gVisor update shows as canceled. When Knoll interrupted it, the next start does it again. When the user
// canceled it, it counts as done for this version, as an image update (#108).
func TestAutoGVisorUpdateCanceled(t *testing.T) {
	errs := map[string]func(ctx context.Context) error{
		"download": func(ctx context.Context) error { return fmt.Errorf("download runsc: %w", ctx.Err()) },
		"command": func(context.Context) error {
			return errors.New("place gVisor: signal: killed. Knoll put gVisor 20261019.0 back")
		},
	}
	ways := map[string]func(q *jobs.Queue, r *Runner, id string) error{
		"user": func(q *jobs.Queue, _ *Runner, id string) error {
			_, err := q.Cancel(context.Background(), id)
			return err
		},
	}
	for name, closes := range closeWays {
		ways[name] = func(q *jobs.Queue, r *Runner, _ string) error { return closes(q, r) }
	}
	for way, cancel := range ways {
		for what, err := range errs {
			t.Run(way+", "+what, func(t *testing.T) {
				home := t.TempDir()
				g := newGVisorEngine()
				g.canceled, g.running = err, make(chan struct{}, 1)
				q := jobs.New("node")
				t.Cleanup(q.Close)
				d := fakeDeps(nil, seedImages(newFake()), nil)
				d.builtin = g
				r := newEngineTestRunner(t, home, d, Config{Version: "0.2.25", Jobs: q})
				within(t, "the update", g.running)
				id := q.List()[0].ID
				if err := cancel(q, r, id); err != nil {
					t.Fatal(err)
				}
				if j, _ := q.Get(id); j.State != model.JobCanceled {
					t.Errorf("the job is %s: %s", j.State, j.Error)
				}
				last := r.lastGVisorUpdate()
				r.Close()
				g.gmu.Lock()
				g.canceled = nil
				g.gmu.Unlock()
				r2 := newGVisorRunner(t, home, "0.2.25", g)
				if way == "user" {
					if last == nil || !last.Auto || !strings.Contains(last.Error, "canceled") {
						t.Errorf("recorded %+v", last)
					}
					waitEngine(t, r2, model.EngineBuiltin)
					if id, err := r2.autoUpdateGVisor(context.Background()); id != "" || err != nil {
						t.Errorf("the next start updates again: %q %v", id, err)
					}
					return
				}
				if last != nil {
					t.Fatalf("an interrupted update is recorded: %+v", last)
				}
				if run := waitRun(t, r2, "0.2.25"); run.Error != "" || !run.Auto {
					t.Errorf("the update of the next start: %+v", run)
				}
			})
		}
	}
}

// slowEngine is a built-in engine whose start ends only with its context: at the call, or at the look after it.
type slowEngine struct {
	*fakeEngine
	at      string        // "do" or "info"
	started chan struct{} // closed by Do
}

func (e *slowEngine) Do(ctx context.Context, req model.EngineActionRequest) error {
	if req.Action != model.EngineActionStart {
		return e.fakeEngine.Do(ctx, req)
	}
	close(e.started)
	if e.at == "do" {
		<-ctx.Done()
		return fmt.Errorf("look at the engine: %w", ctx.Err())
	}
	return nil
}

func (e *slowEngine) Info(ctx context.Context) model.Engine {
	out := e.fakeEngine.Info(ctx)
	select {
	case <-e.started:
	default:
		return out
	}
	if e.at == "info" {
		<-ctx.Done()
		out.Status = model.EngineError // as the probe of the engine with an ended context
	}
	return out
}

// A canceled start of the built-in engine shows as canceled too.
func TestRuntimeJobCanceled(t *testing.T) {
	for _, at := range []string{"do", "info"} {
		t.Run(at, func(t *testing.T) {
			e := &slowEngine{fakeEngine: &fakeEngine{status: model.EngineStopped}, at: at, started: make(chan struct{})}
			d := fakeDeps(newFake(), nil, nil)
			d.builtin = e
			r := newEngineTestRunner(t, tempHome(t), d, Config{})
			j, err := r.enqueueRuntime(model.EngineBuiltin, model.EngineActionStart, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			within(t, "the start", e.started)
			if j, err = r.Jobs().Cancel(context.Background(), j.ID); err != nil || j.State != model.JobCanceled {
				t.Errorf("the job is %s: %s, %v", j.State, j.Error, err)
			}
		})
	}
}
