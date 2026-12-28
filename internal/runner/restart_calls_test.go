package runner

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// stopLost restarts temporary den id. The connection of the stop call closes, so the den gets a mark (markRestart). The
// engine stops the container after open.
func (e *stepEngine) stopLost(t *testing.T, r *Runner, id string) (open func()) {
	t.Helper()
	_, open = e.pause("stop")
	t.Cleanup(open)
	e.smu.Lock()
	e.drops = true
	e.smu.Unlock()
	if err := callOp(r, linkedCtx(), "restart", id); err == nil {
		t.Fatal("the restart worked")
	}
	if stored(t, r, id).RestartFrom == "" {
		t.Fatal("the den has no mark")
	}
	return open
}

// "Remove from Knoll only" deletes no files. This stays true for a temporary den that does not run when it comes back.
func TestForgottenTemporaryDenKeepsItsFiles(t *testing.T) {
	noSweep(t)
	for name, marked := range map[string]bool{"it runs": false, "after a restart without an answer": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", true, false)
			if marked {
				e.stopLost(t, r, b.ID)()
				e.late.Wait()
			}
			if err := r.store.Forget(ctx, b.ID); err != nil {
				t.Fatal(err)
			}
			e.exit(b.ID)
			r.Close()
			r = e.runner(t, r.cfg.Home)
			waitFor(t, "the den", func() bool { _, err := r.Get(ctx, b.ID); return err == nil })
			for range 3 {
				r.sweepDeleteOnStop(ctx)
			}
			if rec, c := stored(t, r, b.ID), denContainer(e.fakeBackend, b.ID); rec.DeleteOnStop || !c.restart {
				t.Errorf("delete_on_stop %v, the engine starts the container again: %v", rec.DeleteOnStop, c.restart)
			}
			if got := leftIn(e.fakeBackend); got != "1 containers, 1 volumes" {
				t.Error(got)
			}
		})
	}
}

// Another engine answers, so Knoll refuses the delete. The den keeps its mark, and its files stay in its own engine.
func TestRefusedDeleteKeepsTheMark(t *testing.T) {
	noSweep(t)
	ctx := context.Background()
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", true, true)
	e.stopLost(t, r, b.ID)()
	e.late.Wait()
	home := homeIdentity(stored(t, r, b.ID))
	if err := r.store.SetHomeEngine(ctx, b.ID, "engine-other"); err != nil {
		t.Fatal(err)
	}
	e.set(func() { e.conts, e.away = map[string]*fakeContainer{}, e.conts })
	err := callOp(r, linkedCtx(), "delete", b.ID)
	e.set(func() { e.conts, e.away = e.away, nil })
	if !isEngineOther(err) {
		t.Fatalf("delete: %v", err)
	}
	if err := r.store.SetHomeEngine(ctx, b.ID, home); err != nil {
		t.Fatal(err)
	}
	e.wantStays(t, r, b.ID)
}

// Each den in knoll.db that Knoll creates has a creation that a delete can end, also directly after the insert. The clock
// stops Create there: Create asks for the time when it saves the first use of the new den (touch).
func TestDeleteDirectlyAfterTheInsert(t *testing.T) {
	noSweep(t)
	shortLate(t)
	ctx := linkedCtx()
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	in, gate := make(chan string, 1), make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	defer open()
	var once sync.Once
	clock := r.now
	r.now = func() time.Time {
		if recs, err := r.store.List(ctx); err == nil && len(recs) > 0 {
			once.Do(func() { in <- recs[0].ID; <-gate })
		}
		return clock()
	}
	made := async(func() error {
		_, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
		return err
	})
	id := within(t, "the insert", in)
	if !r.isCreating(id) {
		t.Fatal("knoll.db has the den, and a delete cannot end its creation")
	}
	deleted := async(func() error { return callOp(r, ctx, "delete", id) })
	open()
	if err := within(t, "the create call", made); err != nil {
		t.Fatal(err)
	}
	if err := within(t, "the delete", deleted); err != nil {
		t.Fatal(err)
	}
	e.wantDen(t, r, id, "")
}

// A stop ends a restart before the engine gets the stop call, and then its caller goes away. The den continues as each
// temporary den.
func TestRestartThatEndsBeforeItsStopCall(t *testing.T) {
	noSweep(t)
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", true, false)
	in, open := e.pause("sweep")
	defer open()
	restart := async(func() error { return callOp(r, linkedCtx(), "restart", b.ID) })
	within(t, "the delete of the secret files", in)
	leaves := r.denLock(b.ID).stopComes(&stopWaiter{by: "stop"})
	open()
	wantEnded(t, "restart", "stop", within(t, "the restart", restart))
	leaves()
	if from := stored(t, r, b.ID).RestartFrom; from != "" {
		t.Errorf("the den has the mark %q", from)
	}
	e.exit(b.ID)
	r.sweepDeleteOnStop(context.Background())
	wantGone(t, r, e.fakeBackend, b.ID, "its main process ended")
}

// The user turns the setting on for a den that has it already. This does not end the mark.
func TestOnKeepsTheMark(t *testing.T) {
	noSweep(t)
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", true, true)
	open := e.stopLost(t, r, b.ID)
	if err := setTemporary(r, linkedCtx(), b.ID, true); err != nil {
		t.Fatal(err)
	}
	open()
	e.late.Wait()
	e.wantStays(t, r, b.ID)
}
