package runner

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func keepDen(r *Runner, id string) error {
	off := false
	den, changed, err := r.Update(linkedCtx(), id, model.UpdateDenRequest{DeleteOnStop: &off})
	if err == nil && (!changed || den.DeleteOnStop) {
		return fmt.Errorf("changed %v, the answer has delete_on_stop %v", changed, den.DeleteOnStop)
	}
	return err
}

// wantKept checks that a den that the user kept stays with its container and its files, also after a stop, a sweep and a
// restart of Knoll.
func (e *stepEngine) wantKept(t *testing.T, r *Runner, id string) {
	t.Helper()
	ctx := linkedCtx()
	for _, when := range []string{"at the end", "after a restart of Knoll", "after a stop"} {
		r.sweepDeleteOnStop(ctx)
		if den := getDen(t, r, id); den.DeleteOnStop {
			t.Fatalf("%s: the den is temporary", when)
		}
		if got := leftIn(e.fakeBackend); got != "1 containers, 1 volumes" {
			t.Fatalf("%s: %s", when, got)
		}
		if c := denContainer(e.fakeBackend, id); !c.restart {
			t.Fatalf("%s: the runtime does not start the den again", when)
		}
		if when == "after a stop" {
			return
		}
		r.Close()
		r = e.runner(t, r.cfg.Home)
		if when == "after a restart of Knoll" {
			if den, err := r.Stop(ctx, id); err != nil || den.Deleted || den.State != model.StateStopped {
				t.Fatalf("stop of the den: %+v, %v", den, err)
			}
		}
	}
}

// The user can keep a temporary den as long as its container exists.
func TestKeepADenThatIsNotRunning(t *testing.T) {
	noSweep(t)
	for name, change := range map[string]func(e *stepEngine, r *Runner, id string) error{
		"in error, the container runs": func(_ *stepEngine, r *Runner, id string) error {
			return r.store.SetState(context.Background(), id, model.StateError, msgTestNotReady)
		},
		"in error, the container does not run": func(e *stepEngine, r *Runner, id string) error {
			e.exit(id)
			return r.store.SetState(context.Background(), id, model.StateError, msgTestNotReady)
		},
		"the container ended a moment ago": func(e *stepEngine, _ *Runner, id string) error {
			e.exit(id)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", true, true)
			if err := change(e, r, b.ID); err != nil {
				t.Fatal(err)
			}
			before := stored(t, r, b.ID)
			if err := keepDen(r, b.ID); err != nil {
				t.Fatalf("keep: %v", err)
			}
			if rec := stored(t, r, b.ID); before.State == model.StateError && (rec.State != before.State || rec.Error != before.Error) {
				t.Fatalf("the den shows %s %q", rec.State, rec.Error)
			}
			e.wantKept(t, r, b.ID)
		})
	}
}

func TestKeepThatIsRefused(t *testing.T) {
	noSweep(t)
	on := true
	t.Run("a den that Knoll creates", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		in, open := e.pause("ready")
		defer open()
		b, err := r.Create(linkedCtx(), model.CreateDenRequest{Kind: model.KindShell, Name: "dev", DeleteOnStop: true})
		if err != nil {
			t.Fatal(err)
		}
		within(t, "the wait until the den is ready", in)
		if err := keepDen(r, b.ID); Code(err) != model.ErrConflict {
			t.Fatalf("keep: %v", err)
		}
	})
	t.Run("the container is gone", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", true, false)
		if err := e.Remove(context.Background(), denContainer(e.fakeBackend, b.ID).ID); err != nil {
			t.Fatal(err)
		}
		if err := keepDen(r, b.ID); Code(err) != model.ErrConflict {
			t.Fatalf("keep: %v", err)
		}
		if !stored(t, r, b.ID).DeleteOnStop {
			t.Fatal("the refused call changed the den")
		}
	})
	t.Run("turn on in error", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", false, false)
		if err := r.store.SetState(context.Background(), b.ID, model.StateError, msgTestNotReady); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.Update(linkedCtx(), b.ID, model.UpdateDenRequest{DeleteOnStop: &on}); Code(err) != model.ErrConflict {
			t.Fatalf("turn on: %v", err)
		}
	})
	// The delete came first: the keep has no success, and the den goes.
	t.Run("Knoll deletes the den", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", true, false)
		in, block := make(chan struct{}, 1), make(chan struct{})
		release := sync.OnceFunc(func() { close(block) })
		defer release()
		e.set(func() { e.onRemove = func() { in <- struct{}{}; <-block } })
		e.exit(b.ID)
		swept := async(func() error { r.sweepDeleteOnStop(context.Background()); return nil })
		within(t, "the delete", in)
		err := within(t, "the keep", async(func() error { return keepDen(r, b.ID) }))
		release()
		if Code(err) != model.ErrConflict {
			t.Fatalf("keep: %v", err)
		}
		_ = within(t, "the sweep", swept)
		wantGone(t, r, e.fakeBackend, b.ID, "")
	})
}

// A keep during a start or a restart works at once, and the den stays whatever the start or restart does after it.
func TestKeepDuringAStart(t *testing.T) {
	noSweep(t)
	for op, steps := range map[string][]string{"start": {"relay", "start", "injection", "ready"}, "restart": {"relay", "stop", "start", "injection", "ready"}} {
		for _, step := range steps {
			for _, end := range []string{"works", "fails", "is stopped"} {
				t.Run(fmt.Sprintf("%s at %s, the %s %s", op, step, op, end), func(t *testing.T) {
					ctx := linkedCtx()
					e := newStepEngine()
					r := e.runner(t, tempHome(t))
					b := e.stepDen(t, r, op, true, true)
					in, open := e.pause(step)
					defer open()
					var got model.Den
					opEnd := async(func() (err error) {
						if op == "start" {
							got, err = r.Start(ctx, b.ID)
						} else {
							got, err = r.Restart(ctx, b.ID)
						}
						return err
					})
					within(t, "the step "+step, in)
					if err := within(t, "the keep", async(func() error { return keepDen(r, b.ID) })); err != nil {
						t.Fatalf("keep: %v", err)
					}
					var stop chan error
					switch end {
					case "fails":
						e.smu.Lock()
						e.dies = true
						e.smu.Unlock()
					case "is stopped":
						stop = async(func() error { return callOp(r, ctx, "stop", b.ID) })
						if step == "start" || step == "stop" {
							waitsForLock(t, r, b.ID)
						}
					}
					if end != "is stopped" || step == "start" || step == "stop" {
						open()
					}
					err := within(t, "the end of the "+op, opEnd)
					switch end {
					case "works":
						if err != nil || got.DeleteOnStop || got.State != model.StateRunning {
							t.Fatalf("%s: %+v, %v", op, got, err)
						}
					case "fails":
						if Code(err) != model.ErrUnavailable {
							t.Fatalf("%s: %v", op, err)
						}
						if rec := stored(t, r, b.ID); rec.State != model.StateError {
							t.Fatalf("the den shows %s %q", rec.State, rec.Error)
						}
					case "is stopped":
						wantEnded(t, op, "stop", err)
						if err := within(t, "the stop", stop); err != nil {
							t.Fatal(err)
						}
					}
					open()
					e.late.Wait()
					e.wantKept(t, r, b.ID)
				})
			}
		}
	}
}

// The user keeps the den while a stop of it runs. The stop does not delete it then.
func TestKeepDuringAStop(t *testing.T) {
	noSweep(t)
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", true, true)
	in, open := e.pause("stop")
	defer open()
	var got model.Den
	stop := async(func() (err error) { got, err = r.Stop(linkedCtx(), b.ID); return err })
	within(t, "the stop of the container", in)
	if err := within(t, "the keep", async(func() error { return keepDen(r, b.ID) })); err != nil {
		t.Fatalf("keep: %v", err)
	}
	open()
	if err := within(t, "the stop", stop); err != nil || got.Deleted || got.DeleteOnStop || got.State != model.StateStopped {
		t.Fatalf("stop: %+v, %v", got, err)
	}
	e.wantKept(t, r, b.ID)
}

// A den that is kept already has nothing to change, so the call does not wait for a start.
func TestSecondKeepDoesNotWait(t *testing.T) {
	noSweep(t)
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", true, false)
	if err := keepDen(r, b.ID); err != nil {
		t.Fatal(err)
	}
	defer r.lock(b.ID)()
	off := false
	if err := within(t, "the second keep", async(func() error {
		den, changed, err := r.Update(linkedCtx(), b.ID, model.UpdateDenRequest{DeleteOnStop: &off})
		if err == nil && (changed || den.DeleteOnStop) {
			err = fmt.Errorf("changed %v, delete_on_stop %v", changed, den.DeleteOnStop)
		}
		return err
	})); err != nil {
		t.Fatal(err)
	}
}

// The caller goes away while the engine changes the restart policy. The policy and the setting still agree.
func TestSettingWhoseCallerGoesAway(t *testing.T) {
	noSweep(t)
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("on %v", on), func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", !on, false)
			in, open := e.pause("setting")
			defer open()
			ctx, cancel := context.WithCancel(linkedCtx())
			end := async(func() error {
				_, _, err := r.Update(ctx, b.ID, model.UpdateDenRequest{DeleteOnStop: &on})
				return err
			})
			within(t, "the change in the engine", in)
			cancel()
			time.Sleep(20 * time.Millisecond) // the old code ended the call here
			open()
			_ = within(t, "the change", end)
			e.late.Wait()
			c := denContainer(e.fakeBackend, b.ID)
			if rec := stored(t, r, b.ID); rec.DeleteOnStop != on || c.restart == on {
				t.Fatalf("delete_on_stop %v, the engine starts the container again: %v", rec.DeleteOnStop, c.restart)
			}
		})
	}
}

// A change of the secrets that read the den before the keep does not turn the setting on again.
func TestKeepAndSetSecretsAtTheSameTime(t *testing.T) {
	noSweep(t)
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", true, true)
	for range 20 {
		if err := r.store.SetDeleteOnStop(linkedCtx(), b.ID, true); err != nil {
			t.Fatal(err)
		}
		set := async(func() error {
			_, err := r.SetSecrets(linkedCtx(), b.ID, model.DenSecretsRequest{Secrets: secretRefs()})
			return err
		})
		if err := keepDen(r, b.ID); err != nil {
			t.Fatal(err)
		}
		if err := within(t, "the change of the secrets", set); err != nil {
			t.Fatal(err)
		}
		if rec := stored(t, r, b.ID); rec.DeleteOnStop || len(rec.Secrets) != 2 {
			t.Fatalf("delete_on_stop %v, %d secrets", rec.DeleteOnStop, len(rec.Secrets))
		}
	}
}
