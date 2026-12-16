package runner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// gvisorEngine is a running built-in engine with an older gVisor that UpdateGVisor replaces.
type gvisorEngine struct {
	*fakeEngine
	gmu     sync.Mutex
	release string // installed gVisor
	fail    error  // UpdateGVisor fails with it
	updates int
	tested  int // test calls that passed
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
	res, fail := engine.GVisorUpdate{From: g.release, To: engine.GVisorRelease()}, g.fail
	g.gmu.Unlock()
	t.Begin("swap")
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
