package runner

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
)

// actManager is a built-in engine whose stop can be refused, whose ping can be refused or give no answer.
type actManager struct {
	*fakeEngine
	noStop, refused, late atomic.Bool
}

func (m *actManager) DockerHost(ctx context.Context) (string, error) {
	host, err := m.fakeEngine.DockerHost(ctx)
	switch {
	case errors.Is(err, engine.ErrBusy):
	case m.refused.Load():
		return "", awayErr("connection refused")
	case m.late.Load():
		return "", engine.ErrNoAnswer
	}
	return host, err
}

func (m *actManager) Info(ctx context.Context) model.Engine {
	e := m.fakeEngine.Info(ctx)
	if m.late.Load() && e.Status == model.EngineStopped { // as the real manager on Linux and Windows
		e.Actions = []string{model.EngineActionStop, model.EngineActionRemove, model.EngineActionRefresh}
	}
	return e
}

func (m *actManager) Do(ctx context.Context, req model.EngineActionRequest) error {
	if req.Action == model.EngineActionStop && m.noStop.Load() {
		return engine.ErrConflict
	}
	return m.fakeEngine.Do(ctx, req)
}

func (m *actManager) set(status, target model.EngineStatus, hold bool) {
	m.fakeEngine.mu.Lock()
	defer m.fakeEngine.mu.Unlock()
	m.status, m.target, m.hold = status, target, hold
}

func actRunner(t *testing.T, home string) (*actManager, deps, *Runner, model.Den) {
	shortLimits(t, 300*time.Millisecond)
	m := &actManager{fakeEngine: &fakeEngine{status: model.EngineRunning}}
	d := fakeDeps(seedImages(newFake()), secondEngine(), m.fakeEngine)
	d.builtin = m
	r := newEngineTestRunner(t, home, d, Config{})
	return m, d, r, denIn(t, r, "far", model.EngineBuiltin)
}

// While Knoll starts or stops an engine, the engine comes back soon: a delete does not forget its dens. Only the user can.
func TestDeleteWhileKnollStartsTheEngine(t *testing.T) {
	ctx := context.Background()
	refused := func(t *testing.T, r *Runner, id string) {
		t.Helper()
		before := stored(t, r, id)
		err := inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, id) })
		if err == nil || ErrorDetail(err).Detail != model.DetailEngineNotReady || !strings.Contains(err.Error(), "starts or stops now") || !strings.Contains(err.Error(), "--forget") {
			t.Fatalf("delete = %v", err)
		}
		sameRecord(t, r, before)
	}
	t.Run("a start of the user", func(t *testing.T) {
		m, _, r, b := actRunner(t, tempHome(t))
		if _, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionStop}); err != nil {
			t.Fatal(err)
		}
		m.set(model.EngineStopped, "", true)
		if _, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionStart}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the start", func() bool { return m.fakeEngine.Info(ctx).Status == model.EngineStarting })
		refused(t, r, b.ID)
		m.finish()
		waitFor(t, "the delete", func() bool { return r.Delete(ctx, b.ID) == nil })
	})
	for _, status := range []model.EngineStatus{model.EngineStarting, model.EngineStopping, model.EngineInstalling} {
		t.Run("no job, "+string(status), func(t *testing.T) {
			m, _, r, b := actRunner(t, tempHome(t))
			m.set(status, model.EngineRunning, true)
			expireInfo(r)
			refused(t, r, b.ID)
			if got := listed(t, r, b.ID); got.Error != "The Built-in (gVisor) runtime is not running." {
				t.Errorf("the den shows %q", got.Error)
			}
			if err := r.Forget(ctx, b.ID); err != nil || !isGone(r, b.ID) {
				t.Errorf("forget = %v", err)
			}
		})
	}
	t.Run("stopped, and nothing runs", func(t *testing.T) {
		m, _, r, b := actRunner(t, tempHome(t))
		m.set(model.EngineStopped, "", false)
		expireInfo(r)
		if err := r.Delete(ctx, b.ID); err != nil || !isGone(r, b.ID) {
			t.Errorf("delete = %v", err)
		}
	})
	t.Run("the start of Knoll", func(t *testing.T) {
		home := tempHome(t)
		m, d, r, b := actRunner(t, home)
		if err := r.setDefault(model.EngineBuiltin); err != nil {
			t.Fatal(err)
		}
		r.Close()
		m.set(model.EngineStopped, "", true)
		r = startRunner(t, home, d)
		waitFor(t, "the start", func() bool { return m.fakeEngine.Info(ctx).Status == model.EngineStarting })
		refused(t, r, b.ID)
	})
	t.Run("a job restarts Docker", func(t *testing.T) {
		shortLimits(t, time.Minute)
		hs, d := hangEndpoints(hostA)
		r := newEngineTestRunner(t, tempHome(t), d, Config{})
		b := denIn(t, r, "dev", "")
		r.engineMu.Lock()
		r.dockerPin = hostA
		r.engineMu.Unlock()
		hs[hostA].fail(r, noSocketErr())
		refused(t, r, b.ID)
	})
}

func (r *Runner) setDefault(id string) error {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	return r.setDefaultLocked(id)
}

// Knoll starts, and its default engine hangs. The ping proves nothing, so Knoll does not start the engine.
func TestStartOfKnollDoesNotStartAnEngineThatHangs(t *testing.T) {
	home := tempHome(t)
	m, d, r, b := actRunner(t, home)
	if err := r.setDefault(model.EngineBuiltin); err != nil {
		t.Fatal(err)
	}
	r.Close()
	m.late.Store(true)
	m.set(model.EngineStopped, model.EngineRunning, true)
	r = startRunner(t, home, d)
	before := stored(t, r, b.ID)
	waitFor(t, "the silence", func() bool { return listed(t, r, b.ID).Error == "The Built-in (gVisor) runtime does not answer." })
	wantSilent(t, "delete", r.Delete(context.Background(), b.ID))
	sameRecord(t, r, before)
	if s := m.fakeEngine.Info(context.Background()).Status; s != model.EngineStopped {
		t.Errorf("Knoll started the engine: %s", s)
	}
}

// A stop that the manager refuses changes nothing: the engine can still hang.
func TestRefusedStopKeepsTheSilence(t *testing.T) {
	ctx := context.Background()
	m, _, r, b := actRunner(t, tempHome(t))
	before := stored(t, r, b.ID)
	m.late.Store(true)
	expireInfo(r)
	waitFor(t, "the silence", func() bool { return listed(t, r, b.ID).Error == "The Built-in (gVisor) runtime does not answer." })
	m.refused.Store(true)
	m.noStop.Store(true)
	if _, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionStop}); err == nil {
		t.Fatal("the stop worked")
	}
	for range 3 {
		wantSilent(t, "delete", inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, b.ID) }))
		time.Sleep(callWait / 2)
	}
	sameRecord(t, r, before)
	m.noStop.Store(false)
	if _, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionStop}); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(ctx, b.ID); err != nil || !isGone(r, b.ID) {
		t.Errorf("delete after the stop = %v", err)
	}
}

// Until its first look ends, the engine in use can be the home of each den. Knoll does not leave it for a silent endpoint
// that answers in this time, and not when it hangs.
func TestFirstLookKeepsTheEngine(t *testing.T) {
	for _, name := range []string{"the endpoint before it answers", "it hangs after its info"} {
		t.Run(name, func(t *testing.T) {
			shortLimits(t, time.Minute)
			shortWantedRetry(t, time.Millisecond)
			hangs := name == "it hangs after its info"
			if hangs {
				silentAfter = 300 * time.Millisecond
			}
			hs, d := hangEndpoints(hostA, hostB)
			for _, h := range hs {
				t.Cleanup(h.answer)
			}
			home := tempHome(t)
			hs[hostA].infoErr = noSocketErr()
			r := newEngineTestRunner(t, home, d, Config{})
			b := denIn(t, r, "dev", "")
			if h := dockerHost(r); h != hostB {
				t.Fatalf("setup: %s", h)
			}
			r.Close()
			hs[hostA].infoErr = nil
			hs[hostA].hang("info")
			hs[hostB].hang("list")
			r = startRunner(t, home, d)
			waitFor(t, "the first list", func() bool { return hs[hostB].hanging("list") > 0 })
			if hangs {
				hs[hostB].hang()
			}
			hs[hostA].answer()
			for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				listed(t, r, b.ID)
				if h := dockerHost(r); h != hostB {
					t.Fatalf("Knoll went to %s", h)
				}
			}
			hs[hostB].answer()
			waitFor(t, "the true state", func() bool { return listed(t, r, b.ID).State == model.StateRunning })
			if h := dockerHost(r); h != hostB {
				t.Fatalf("Knoll went to %s", h)
			}
		})
	}
}

// The engine in use is slow. A den of another engine still shows that.
func TestElsewhereWhileTheEngineIsSlow(t *testing.T) {
	shortLimits(t, time.Minute)
	hs, d := hangEndpoints(hostA, hostB)
	for _, h := range hs {
		t.Cleanup(h.answer)
	}
	r := newEngineTestRunner(t, tempHome(t), d, Config{})
	b := denIn(t, r, "dev", "")
	if _, err := r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: hostB}); err != nil {
		t.Fatal(err)
	}
	own := denIn(t, r, "own", "")
	for _, call := range []string{"", "info", "list"} {
		if call != "" {
			hs[hostB].hang(call)
			expireInfo(r)
		}
		if got := listed(t, r, b.ID); got.State != model.StateStopped || !got.EngineOther {
			t.Errorf("%q hangs: the den shows %s, other engine %v", call, got.State, got.EngineOther)
		}
		if got := listed(t, r, own.ID); got.State != model.StateRunning {
			t.Errorf("%q hangs: the den of this engine shows %s %q", call, got.State, got.Error)
		}
		if e := engineByID(t, mustEngines(t, r), model.EngineDocker); len(e.OtherEngines) != 1 || e.Dens.Running != 1 {
			t.Errorf("%q hangs: other engines %+v, dens %+v", call, e.OtherEngines, e.Dens)
		}
		hs[hostB].answer()
	}
}

// Many engine lists at the same time make one read of the Docker config. A caller that goes away does not end it.
func TestOneGVisorReadAtATime(t *testing.T) {
	d := fakeDeps(seedImages(newFake()), nil, nil)
	var reads atomic.Int32
	block := make(chan struct{})
	d.gvisorEnv = &engine.GVisorEnv{}
	d.detectGVisor = func(ctx context.Context, _ *engine.GVisorEnv, _ engine.DockerFacts) engine.GVisorDriver {
		reads.Add(1)
		_ = waitCall(ctx, block)
		return nil
	}
	r := newEngineTestRunner(t, tempHome(t), d, Config{})
	gone, end := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := range 40 {
		ctx := context.Background()
		if i%2 == 0 {
			ctx = gone
		}
		wg.Go(func() { _, _ = r.Engines(ctx) })
	}
	waitFor(t, "a read", func() bool { return reads.Load() > 0 })
	time.Sleep(200 * time.Millisecond) // the other lists come to the read
	end()
	time.Sleep(50 * time.Millisecond)
	close(block)
	wg.Wait()
	mustEngines(t, r)
	if n := reads.Load(); n != 1 {
		t.Errorf("%d reads, want 1", n)
	}
	r.dropGVisorCache() // Check again
	mustEngines(t, r)
	if n := reads.Load(); n != 2 {
		t.Errorf("%d reads after Check again, want 2", n)
	}
}

// One container does not answer its inspect. The other dens of the engine work, and Knoll asks the container again later.
func TestOneContainerWithoutAnAnswer(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	ctx := context.Background()
	h := newHang()
	t.Cleanup(h.answer)
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
	bad, good := denIn(t, r, "bad", model.EngineDocker), denIn(t, r, "good", model.EngineDocker)
	h.hang()
	expireInfo(r)
	waitSilent(t, r, good.ID)
	if err := r.Forget(ctx, bad.ID); err != nil {
		t.Fatal(err)
	}
	h.hmu.Lock()
	h.hangs["inspect"] = make(chan struct{})
	close(h.hangs[""])
	delete(h.hangs, "")
	h.hmu.Unlock()
	waitFor(t, "the den that works", func() bool { return listed(t, r, good.ID).State == model.StateRunning })
	if _, err := r.Exec(ctx, good.ID, model.ExecRequest{Shell: "true"}); err != nil {
		t.Errorf("exec = %v", err)
	}
	if !isGone(r, bad.ID) {
		t.Fatal("the container answered")
	}
	h.answer()
	waitFor(t, "the den of the other container", func() bool { expireInfo(r); listed(t, r, good.ID); return !isGone(r, bad.ID) })
}

// Teams see the error of a job, so it has no endpoint of the computer.
func TestJobErrorHasNoEndpoint(t *testing.T) {
	old := engineWait
	engineWait = 50 * time.Millisecond
	t.Cleanup(func() { engineWait = old })
	bad := newFake()
	bad.infoErr = backend.WithProof(errors.New("Cannot connect to the Docker daemon at unix:///fake/builtin.sock"), backend.ErrAway)
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(seedImages(newFake()), bad, &fakeEngine{status: model.EngineRunning}), Config{})
	err := r.waitEngine(context.Background(), model.EngineBuiltin)
	if err == nil || strings.Contains(err.Error(), "sock") || !strings.Contains(err.Error(), "Built-in (gVisor) runtime") {
		t.Errorf("waitEngine = %v", err)
	}
}
