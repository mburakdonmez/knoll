package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
)

// shortLimits makes the limits for an engine that does not answer short. Call it before the runner starts. The limits
// stay far above the time of a call to a fake engine, also on a computer with much load.
func shortLimits(t *testing.T, silent time.Duration) {
	old := []time.Duration{callWait, probeTimeout, silentAfter, tryLimit, tryPause, readLimit, answerCheck, adoptRetry}
	callWait, probeTimeout, silentAfter, tryLimit = 300*time.Millisecond, 200*time.Millisecond, silent, 200*time.Millisecond
	tryPause, readLimit, answerCheck, adoptRetry = 10*time.Millisecond, 600*time.Millisecond, 50*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() {
		callWait, probeTimeout, silentAfter, tryLimit, tryPause, readLimit, answerCheck, adoptRetry = old[0], old[1], old[2], old[3], old[4], old[5], old[6], old[7]
	})
}

// A slow engine answers, but late. It keeps its dens and its connection, and the late answer counts.
func TestSlowEngineIsNotAway(t *testing.T) {
	shortLimits(t, time.Minute)
	ctx := context.Background()
	h := newHang()
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
	t.Cleanup(h.answer)
	waitStarted(t, h.fakeBackend)
	b := denIn(t, r, "dev", model.EngineDocker)
	before := stored(t, r, b.ID)
	if _, err := r.Info(ctx); err != nil { // the last known state of the images
		t.Fatal(err)
	}
	h.hang("info", "list", "images")
	expireInfo(r)
	for range 3 {
		if got := listed(t, r, b.ID); got.State != model.StateRunning || got.Error != "" {
			t.Fatalf("the den shows %s %q", got.State, got.Error)
		}
		mustInTime(t, "exec", func(ctx context.Context) error {
			_, err := r.Exec(ctx, b.ID, model.ExecRequest{Shell: "true"})
			return err
		})
		mustInTime(t, "the node info", func(ctx context.Context) error {
			n, err := r.Info(ctx)
			if err == nil && (!n.Ready || !n.Engine(model.EngineDocker).Ready) {
				t.Errorf("node info %+v", n)
			}
			return err
		})
	}
	es := mustEngines(t, r)
	if d := engineByID(t, es, model.EngineDocker); d.Status != model.EngineRunning || d.NoAnswerSince != nil {
		t.Errorf("card %+v", d)
	}
	h.hmu.Lock()
	tries := h.most["info"]
	h.hmu.Unlock()
	if tries != 1 || h.hanging("info") != 1 {
		t.Errorf("%d info calls, %d still wait, want the first one only", tries, h.hanging("info"))
	}
	h.answer()
	waitFor(t, "the late answer", func() bool {
		r.engineMu.Lock()
		defer r.engineMu.Unlock()
		c := r.conns[model.EngineDocker]
		return c.look == nil && c.fresh()
	})
	sameRecord(t, r, before)
}

// The engine answers again: Knoll sees it without a call of a user. Calls to a silent engine do not wait before that.
func TestSilentEngineComesBackByItself(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	h := newHang()
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
	t.Cleanup(h.answer)
	b := denIn(t, r, "dev", model.EngineDocker)
	h.hang()
	expireInfo(r)
	waitSilent(t, r, b.ID)
	if d := engineByID(t, mustEngines(t, r), model.EngineDocker); d.NoAnswerSince == nil || time.Since(*d.NoAnswerSince) > time.Minute {
		t.Errorf("card %+v", d)
	}
	start := time.Now()
	for range 50 {
		listed(t, r, b.ID)
	}
	if d := time.Since(start); d > 25*callWait {
		t.Errorf("50 lists of a silent engine took %s", d)
	}
	h.answer()
	waitFor(t, "the end of the look", func() bool { return !r.knownSilent(model.EngineDocker) })
	if got := listed(t, r, b.ID); got.State != model.StateRunning {
		t.Errorf("the den shows %s %q", got.State, got.Error)
	}
}

// silentManager is a built-in engine whose manager does not know if it runs, or does not answer itself.
type silentManager struct {
	*fakeEngine
	silent chan struct{} // closed: the engine answers
	waits  bool          // the manager waits for the engine
}

func (m *silentManager) wait(ctx context.Context) error {
	if m.waits {
		return waitCall(ctx, m.silent)
	}
	select {
	case <-m.silent:
		return nil
	default:
		return engine.ErrNoAnswer
	}
}

func (m *silentManager) Info(ctx context.Context) model.Engine {
	if m.waits {
		_ = m.wait(ctx)
	}
	return m.fakeEngine.Info(ctx)
}

func (m *silentManager) DockerHost(ctx context.Context) (string, error) {
	if err := m.wait(ctx); err != nil {
		return "", err
	}
	return m.fakeEngine.DockerHost(ctx)
}

// Knoll starts while the built-in engine does not answer. Its dens stay, and Docker works.
func TestSilentBuiltinManager(t *testing.T) {
	for name, waits := range map[string]bool{"no answer": false, "the manager waits": true} {
		t.Run(name, func(t *testing.T) {
			shortLimits(t, 300*time.Millisecond)
			home := tempHome(t)
			docker, builtin := seedImages(newFake()), secondEngine()
			d := fakeDeps(docker, builtin, &fakeEngine{status: model.EngineRunning})
			r := newEngineTestRunner(t, home, d, Config{})
			b, own := denIn(t, r, "far", model.EngineBuiltin), denIn(t, r, "own", model.EngineDocker)
			before := stored(t, r, b.ID)
			r.Close()

			m := &silentManager{fakeEngine: &fakeEngine{status: model.EngineRunning}, silent: make(chan struct{}), waits: waits}
			d.builtin = m
			r = startRunner(t, home, d)
			waitFor(t, "a den that says that its runtime does not answer", func() bool {
				got := listed(t, r, b.ID)
				return got.State == model.StateStopped && strings.HasPrefix(got.Error, "The Built-in (gVisor) runtime does not answer.")
			})
			if got := listed(t, r, own.ID); got.State != model.StateRunning {
				t.Errorf("the den in Docker shows %s %q", got.State, got.Error)
			}
			mustInTime(t, "the engine list", func(ctx context.Context) error {
				es, err := r.Engines(ctx)
				if err != nil {
					return err
				}
				e := engineByID(t, es, model.EngineBuiltin)
				if e.Status != model.EngineError || e.NoAnswerSince == nil || engineByID(t, es, model.EngineDocker).Status != model.EngineRunning {
					t.Errorf("engines %+v", es)
				}
				return nil
			})
			wantSilent(t, "delete", inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, b.ID) }))
			sameRecord(t, r, before)
			close(m.silent)
			waitFor(t, "the true state", func() bool { return listed(t, r, b.ID).State == model.StateRunning })
			sameRecord(t, r, before)
		})
	}
}
