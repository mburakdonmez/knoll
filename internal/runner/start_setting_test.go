package runner

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

func setTemporary(r *Runner, ctx context.Context, id string, on bool) error {
	_, _, err := r.Update(ctx, id, model.UpdateDenRequest{DeleteOnStop: &on})
	return err
}

// After an answer of success, a den that the user keeps is kept: an open call that turns the setting on does not win.
func TestKeepWinsOverAnOpenChange(t *testing.T) {
	noSweep(t)
	wantOff := func(t *testing.T, e *stepEngine, r *Runner, id string) {
		t.Helper()
		if rec, c := stored(t, r, id), denContainer(e.fakeBackend, id); rec.DeleteOnStop || !c.restart {
			t.Fatalf("delete_on_stop %v, the engine starts the container again: %v", rec.DeleteOnStop, c.restart)
		}
		e.wantKept(t, r, id)
	}
	for _, leaves := range []bool{false, true} {
		t.Run(fmt.Sprintf("the engine is slow, the caller leaves %v", leaves), func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", false, false)
			in, open := e.pause("setting")
			defer open()
			ctx, cancel := context.WithCancel(linkedCtx())
			defer cancel()
			on := async(func() error { return setTemporary(r, ctx, b.ID, true) })
			within(t, "the change in the engine", in)
			if leaves {
				cancel()
			}
			off := async(func() error { return setTemporary(r, linkedCtx(), b.ID, false) })
			select {
			case err := <-off:
				t.Errorf("off answered during the other change: %v", err)
				off <- err
			case <-time.After(100 * time.Millisecond):
			}
			open()
			_ = within(t, "on", on)
			if err := within(t, "off", off); err != nil {
				t.Fatal(err)
			}
			e.late.Wait()
			wantOff(t, e, r, b.ID)
		})
	}
	t.Run("the engine does not end the change", func(t *testing.T) {
		shortStopWait(t)
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", false, false)
		in, open := e.pause("setting")
		defer open()
		on := async(func() error { return setTemporary(r, linkedCtx(), b.ID, true) })
		within(t, "the change in the engine", in)
		for _, call := range []chan error{on, async(func() error { return setTemporary(r, linkedCtx(), b.ID, false) })} {
			if err := within(t, "the answer", call); err == nil || !strings.Contains(err.Error(), "did not") {
				t.Fatalf("the call says %v", err)
			}
		}
		open()
		e.late.Wait()
		waitFor(t, "off", func() bool { return setTemporary(r, linkedCtx(), b.ID, false) == nil })
		wantOff(t, e, r, b.ID)
	})
	t.Run("the change waits for a restart", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", false, false)
		unlock := r.lock(b.ID)
		on := async(func() error { return setTemporary(r, linkedCtx(), b.ID, true) })
		time.Sleep(50 * time.Millisecond) // it waits by then
		if err := within(t, "off", async(func() error { return setTemporary(r, linkedCtx(), b.ID, false) })); err != nil {
			t.Fatal(err)
		}
		unlock()
		if err := within(t, "on", on); Code(err) != model.ErrConflict {
			t.Errorf("on: %v", err)
		}
		wantOff(t, e, r, b.ID)
	})
	t.Run("the engine did a change that failed", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", false, false)
		if err := e.fakeBackend.SetRestart(context.Background(), denContainer(e.fakeBackend, b.ID).ID, false); err != nil {
			t.Fatal(err)
		}
		if err := setTemporary(r, linkedCtx(), b.ID, false); err != nil {
			t.Fatal(err)
		}
		wantOff(t, e, r, b.ID)
	})
}

// Close does not wait for an engine that does not end a change of the setting. The next change repairs the restart policy.
func TestCloseDuringAChangeOfTheSetting(t *testing.T) {
	noSweep(t)
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b := e.stepDen(t, r, "restart", false, false)
	in, open := e.pause("setting")
	defer open()
	on := async(func() error { return setTemporary(r, linkedCtx(), b.ID, true) })
	within(t, "the change in the engine", in)
	_ = within(t, "Close", async(r.Close))
	if err := within(t, "the change", on); err == nil {
		t.Fatal("the change worked")
	}
	open()
	e.late.Wait()
	r = e.runner(t, r.cfg.Home)
	if err := setTemporary(r, linkedCtx(), b.ID, false); err != nil {
		t.Fatal(err)
	}
	e.wantKept(t, r, b.ID)
}

// The engine does not end a start call. When the container runs, the call did its work. When not, each call answers soon.
func TestStartCallThatNeverEnds(t *testing.T) {
	noSweep(t)
	for _, op := range []string{"stop", "restart", "start"} {
		for _, runs := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the container runs %v", op, runs), func(t *testing.T) {
				shortStopWait(t)
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				b := e.stepDen(t, r, "start", false, false)
				open := e.givenUp(t, r, "start", b.ID)
				if runs {
					if err := e.fakeBackend.Start(context.Background(), denContainer(e.fakeBackend, b.ID).ID); err != nil {
						t.Fatal(err)
					}
				}
				restartStartLimit = time.Minute
				e.pause("") // later calls work, and the first one stays open
				err := within(t, "the "+op, async(func() error { return callOp(r, linkedCtx(), op, b.ID) }))
				if runs {
					if err != nil {
						t.Fatalf("%s: %v", op, err)
					}
				} else if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "restart Knoll on the node") {
					t.Fatalf("%s: %v", op, err)
				}
				if op == "stop" && runs { // the old call counts no more
					if err := within(t, "a start", async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })); err != nil {
						t.Fatal(err)
					}
				}
				open()
				e.late.Wait()
			})
		}
	}
}

func injections() (n int) {
	buf := make([]byte, 4<<20)
	return strings.Count(string(buf[:runtime.Stack(buf, true)]), "(*Runner).reinject(")
}

// Each start that fails gives a reason for the background injection. One runs for each den.
func TestOneBackgroundInjection(t *testing.T) {
	r, _, fs, b := secretDen(t, model.StateError, false)
	fs.fail()
	for range 10 {
		if err := callOp(r, linkedCtx(), "start", b.ID); err == nil {
			t.Fatal("the start worked")
		}
	}
	if n := injections(); n != 1 {
		t.Fatalf("%d background injections", n)
	}
}

// The container runs without its secrets, and the den is in the state error: no den list starts the injection.
func TestSecretsOfADenInError(t *testing.T) {
	noSweep(t)
	shortReinject(t, time.Minute)
	for _, why := range []string{"the engine cannot stop it", "the start has no answer"} {
		t.Run(why, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "start", false, true)
			if err := r.store.SetState(context.Background(), b.ID, model.StateError, msgTestNotReady); err != nil {
				t.Fatal(err)
			}
			step := "write"
			if why != "the engine cannot stop it" {
				step = "start"
				e.smu.Lock()
				e.drops = true
				e.smu.Unlock()
			}
			in, open := e.pause(step)
			defer open()
			start := async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })
			within(t, "the step "+step, in)
			if step == "write" {
				e.set(func() { e.stopErr = errors.New(why) })
				if err := within(t, "the stop", async(func() error { return callOp(r, linkedCtx(), "stop", b.ID) })); err == nil {
					t.Fatal("the stop worked")
				}
			}
			if err := within(t, "the start", start); err == nil {
				t.Fatal("the start worked")
			}
			time.Sleep(50 * time.Millisecond) // the engine starts it after the first look
			open()
			waitFor(t, "the secrets", e.injected)
		})
	}
}

// The user detaches the secrets while Knoll pulls the image. The den does not get them.
func TestSecretsDetachedDuringACreation(t *testing.T) {
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	in, open := e.pause("pull")
	defer open()
	b, err := r.Create(linkedCtx(), model.CreateDenRequest{Kind: model.KindShell, Name: "dev", Image: "example/dev:1", Secrets: secretRefs()})
	if err != nil {
		t.Fatal(err)
	}
	within(t, "the pull", in)
	if _, err := r.SetSecrets(linkedCtx(), b.ID, model.DenSecretsRequest{}); err != nil {
		t.Fatal(err)
	}
	open()
	if den := waitState(t, r, b.ID, model.StateRunning); len(den.Secrets) != 0 || e.injected() {
		t.Fatalf("the den shows %d secrets, secrets in the container: %v", len(den.Secrets), e.injected())
	}
}

// The delete of a due secret file hangs after a start. A stop ends it.
func TestStopEndsTheDeleteOfSecretFiles(t *testing.T) {
	old := secretSweepLimit
	secretSweepLimit = 50 * time.Millisecond
	t.Cleanup(func() { secretSweepLimit = old })
	for _, by := range []string{"stop", "delete"} {
		t.Run(by, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "start", false, true)
			if err := r.store.PutSecretFile(context.Background(), store.SecretFile{DenID: b.ID, Path: stepFile, Inode: "1", DeleteAt: time.Now().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			in, open := e.pause("sweep")
			defer open()
			start := async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })
			within(t, "the delete of the file", in)
			end := async(func() error { return callOp(r, linkedCtx(), by, b.ID) })
			wantEnded(t, "start", by, within(t, "the start", start))
			if err := within(t, by, end); err != nil {
				t.Fatal(err)
			}
		})
	}
}
