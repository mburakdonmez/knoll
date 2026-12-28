package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// A stop or a delete that Knoll refuses ends no start.
func TestRefusedStopEndsNothing(t *testing.T) {
	refused := errors.New("the link is back")
	other := WithLink(context.Background(), "link-2")
	for name, call := range map[string]func(r *Runner, id string) error{
		"stop through another link":   func(r *Runner, id string) error { return callOp(r, other, "stop", id) },
		"delete through another link": func(r *Runner, id string) error { return callOp(r, other, "delete", id) },
		"delete that its check stops": func(r *Runner, id string) error {
			return r.Delete(WithDeleteCheck(linkedCtx(), func() error { return refused }), id)
		},
		"stop during a copy": func(r *Runner, id string) error {
			r.mu.Lock()
			r.snapshotting[id] = cloneSnap{job: "j"}
			r.mu.Unlock()
			defer func() {
				r.mu.Lock()
				delete(r.snapshotting, id)
				r.mu.Unlock()
			}()
			return both(callOp(r, linkedCtx(), "stop", id), callOp(r, linkedCtx(), "delete", id))
		},
		"stop and delete in another engine": func(r *Runner, id string) error {
			home := homeIdentity(storedRec(r, id))
			_ = r.store.SetHomeEngine(context.Background(), id, "engine-other")
			defer r.store.SetHomeEngine(context.Background(), id, home)
			be := r.conns[model.EngineDocker].be.(*stepEngine)
			be.set(func() { be.conts, be.away = map[string]*fakeContainer{}, be.conts })
			defer be.set(func() { be.conts, be.away = be.away, nil })
			return both(callOp(r, linkedCtx(), "stop", id), callOp(r, linkedCtx(), "delete", id))
		},
	} {
		for _, op := range []string{"start", "restart"} {
			t.Run(name+", "+op, func(t *testing.T) {
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				b := e.stepDen(t, r, op, false, true)
				in, open := e.pause("relay")
				defer open()
				opEnd := async(func() error { return callOp(r, linkedCtx(), op, b.ID) })
				within(t, "the wait for the relay", in)
				if err := within(t, name, async(func() error { return call(r, b.ID) })); err == nil {
					t.Fatal("the call worked")
				}
				open()
				if err := within(t, "the end of the "+op, opEnd); err != nil {
					t.Fatalf("the refused call ended the %s: %v", op, err)
				}
				e.wantDen(t, r, b.ID, model.StateRunning)
			})
		}
	}
}

// both is nil when one of the calls worked.
func both(a, b error) error {
	if a == nil || b == nil {
		return nil
	}
	return errors.Join(a, b)
}

func storedRec(r *Runner, id string) store.Record {
	rec, _ := r.store.Get(context.Background(), id)
	return rec
}

// A stop also ends a start that waits for the lock, and one that comes while the stop waits.
func TestStopEndsWaitingStarts(t *testing.T) {
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", false, true)
	ctx := linkedCtx()
	in, open := e.pause("stop")
	defer open()
	first := async(func() error { return callOp(r, ctx, "restart", b.ID) })
	within(t, "the stop of the restart", in)
	second := async(func() error { return callOp(r, ctx, "start", b.ID) })
	waitFor(t, "a start that waits", func() bool { return startWaits(r, b.ID) })
	stop := async(func() error { return callOp(r, ctx, "stop", b.ID) })
	waitsForLock(t, r, b.ID)
	wantEnded(t, "start", "stop", within(t, "the start that waits", second))
	third := async(func() error { return callOp(r, ctx, "start", b.ID) })
	wantEnded(t, "start", "stop", within(t, "the new start", third))
	open()
	wantEnded(t, "restart", "stop", within(t, "the restart", first))
	if err := within(t, "the stop", stop); err != nil {
		t.Fatal(err)
	}
	e.wantDen(t, r, b.ID, model.StateStopped)
}

// The caller of a stop goes away. At a step of the engine, the stop did nothing. At a safe step the start ended, and then
// the container does not run without its secrets.
func TestStopWhoseCallerGoesAway(t *testing.T) {
	for _, step := range []string{"start", "injection"} {
		for _, by := range []string{"stop", "delete"} {
			t.Run(by+" at "+step, func(t *testing.T) {
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				b := e.stepDen(t, r, "start", false, true)
				in, open := e.pause(step)
				defer open()
				opEnd := async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })
				within(t, "the step "+step, in)
				if step == "injection" {
					in, open = e.pause("stop") // of the container without its secrets
					defer open()
				}
				ctx, cancel := context.WithCancel(linkedCtx())
				byEnd := async(func() error { return callOp(r, ctx, by, b.ID) })
				waitsForLock(t, r, b.ID)
				if step == "injection" {
					within(t, "the stop of the container", in)
				}
				cancel()
				// A call that ended the start did something: it gets an entry in the activity log.
				if err := within(t, by, byEnd); SkipEvent(err) != (step == "start") || step == "injection" && !strings.Contains(err.Error(), "the "+by+" ended a start") {
					t.Fatalf("%s: %v", by, err)
				}
				open()
				err, want := within(t, "the end of the start", opEnd), model.StateStopped
				if step == "start" {
					want = model.StateRunning
					if err != nil {
						t.Fatal(err)
					}
				} else {
					wantEnded(t, "start", by, err)
				}
				e.wantDen(t, r, b.ID, want)
			})
		}
	}
}

// Each call that waits for the lock of a den ends when its caller goes away, and then it changes nothing.
func TestWaitForTheLockEndsWithTheCaller(t *testing.T) {
	on := true
	for name, call := range map[string]func(r *Runner, ctx context.Context, id string) error{
		"start":   func(r *Runner, ctx context.Context, id string) error { return callOp(r, ctx, "start", id) },
		"restart": func(r *Runner, ctx context.Context, id string) error { return callOp(r, ctx, "restart", id) },
		"stop":    func(r *Runner, ctx context.Context, id string) error { return callOp(r, ctx, "stop", id) },
		"delete":  func(r *Runner, ctx context.Context, id string) error { return callOp(r, ctx, "delete", id) },
		"forget":  func(r *Runner, ctx context.Context, id string) error { return r.Forget(ctx, id) },
		"set": func(r *Runner, ctx context.Context, id string) error {
			_, _, err := r.Update(ctx, id, model.UpdateDenRequest{DeleteOnStop: &on})
			return err
		},
		"secrets": func(r *Runner, ctx context.Context, id string) error {
			_, err := r.SetSecrets(ctx, id, model.DenSecretsRequest{})
			return err
		},
		"port": func(r *Runner, ctx context.Context, id string) error {
			_, err := r.SetPort(ctx, id, 8080, model.PortProtocolTCP, model.PortRequest{}, "local")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", false, true)
			before := stored(t, r, b.ID)
			unlock := sync.OnceFunc(r.lock(b.ID))
			defer unlock()
			ctx, cancel := context.WithCancel(linkedCtx())
			end := async(func() error { return call(r, ctx, b.ID) })
			time.Sleep(20 * time.Millisecond) // it waits by then
			cancel()
			if err := within(t, "the end of the call", end); !errors.Is(err, context.Canceled) {
				t.Fatalf("%v, want canceled", err)
			}
			unlock()
			r.lock(b.ID)()
			sameRecord(t, r, before)
			if rec := stored(t, r, b.ID); rec.DeleteOnStop || len(rec.Secrets) != 2 {
				t.Fatalf("the call changed the den: %+v", rec)
			}
			if ps, err := r.store.Ports(ctx, b.ID); err == nil && len(ps) != 0 {
				t.Fatalf("ports %v", ps)
			}
			wantCalls(t, e.fakeBackend)
		})
	}
}

// The recovery of an interrupted clone starts the source again. A stop or a delete ends this, and then it does not come back.
func TestStopEndsTheStartOfACloneSource(t *testing.T) {
	noSweep(t)
	for _, step := range []string{"start", "ready"} {
		for _, by := range []string{"stop", "delete"} {
			t.Run(by+" at "+step, func(t *testing.T) {
				ctx := linkedCtx()
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				b := e.stepDen(t, r, "start", false, false)
				identity := e.info.Identity
				d := cloneData{SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker, HomesKnown: true, SourceHome: identity, TargetHome: identity, SourceStopped: true}
				if err := r.putPhase(ctx, newID(), b.ID, store.CloneLocal, phaseSourceStopped, &d); err != nil {
					t.Fatal(err)
				}
				in, open := e.pause(step)
				defer open()
				r.recoverClonesSoon()
				within(t, "the step "+step, in)
				byEnd := async(func() error { return callOp(r, ctx, by, b.ID) })
				if step == "start" {
					waitsForLock(t, r, b.ID)
					open()
				}
				if err := within(t, by, byEnd); err != nil {
					t.Fatal(err)
				}
				open()
				waitFor(t, "the end of the journal row", func() bool { rows, err := r.store.Clones(ctx); return err == nil && len(rows) == 0 })
				want := model.StateStopped
				if by == "delete" {
					want = ""
				}
				e.wantDen(t, r, b.ID, want)
			})
		}
	}
}

// The background work that puts the secrets back waits for the relay. A stop does not wait for it.
func TestStopEndsTheInjectionInTheBackground(t *testing.T) {
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", false, true)
	e.fs.wipe()
	in, open := e.pause("relay")
	defer open()
	r.scheduleReinject(e, []store.Record{stored(t, r, b.ID)})
	within(t, "the wait for the relay", in)
	if err := within(t, "the stop", async(func() error { return callOp(r, linkedCtx(), "stop", b.ID) })); err != nil {
		t.Fatal(err)
	}
	e.wantDen(t, r, b.ID, model.StateStopped)
}

// The stop fails after it ended a restart. The den shows what the engine says, and a temporary den stays.
func TestStopThatFailsAfterItEndedARestart(t *testing.T) {
	noSweep(t)
	for _, temporary := range []bool{false, true} {
		t.Run(fmt.Sprintf("temporary %v", temporary), func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", temporary, true)
			in, open := e.pause("ready")
			defer open()
			opEnd := async(func() error { return callOp(r, linkedCtx(), "restart", b.ID) })
			within(t, "the wait until the den is ready", in)
			e.set(func() { e.stopErr = errors.New("the engine cannot stop it") })
			err := within(t, "the stop", async(func() error { return callOp(r, linkedCtx(), "stop", b.ID) }))
			if err == nil || !strings.Contains(err.Error(), "cannot stop it") {
				t.Fatalf("stop: %v", err)
			}
			wantEnded(t, "restart", "stop", within(t, "the restart", opEnd))
			open()
			getDen(t, r, b.ID)
			e.wantDen(t, r, b.ID, model.StateRunning)
		})
	}
}
