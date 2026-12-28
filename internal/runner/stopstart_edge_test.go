package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

func shortReinject(t *testing.T, all time.Duration) {
	t.Helper()
	a, b, c := reinjectFor, reinjectLast, reinjectPause
	reinjectFor, reinjectLast, reinjectPause = all, time.Second, 10*time.Millisecond
	t.Cleanup(func() { reinjectFor, reinjectLast, reinjectPause = a, b, c })
}

func (e *stepEngine) injected() bool {
	_, in := e.fs.snapshot()
	return in
}

func (e *stepEngine) onDisk() bool {
	e.smu.Lock()
	defer e.smu.Unlock()
	return e.disk[stepFile]
}

// The caller of another team gets the same 404 at each moment, at once, and no entry comes in the activity log.
func TestCallsOfAnotherTeam(t *testing.T) {
	on, off := true, false
	other := WithSecretsGrant(WithLink(context.Background(), "link-2"), "g2", "u2")
	set := func(v *bool) func(r *Runner, id string) error {
		return func(r *Runner, id string) error {
			_, _, err := r.Update(other, id, model.UpdateDenRequest{DeleteOnStop: v})
			return err
		}
	}
	calls := map[string]func(r *Runner, id string) error{
		"start":   func(r *Runner, id string) error { return callOp(r, other, "start", id) },
		"restart": func(r *Runner, id string) error { return callOp(r, other, "restart", id) },
		"stop":    func(r *Runner, id string) error { return callOp(r, other, "stop", id) },
		"delete":  func(r *Runner, id string) error { return callOp(r, other, "delete", id) },
		"on":      set(&on), "off": set(&off), "no change": set(nil),
		"secrets": func(r *Runner, id string) error {
			_, err := r.SetSecrets(other, id, model.DenSecretsRequest{Secrets: secretRefs()})
			return err
		},
		"wrong secrets": func(r *Runner, id string) error {
			_, err := r.SetSecrets(other, id, model.DenSecretsRequest{Secrets: []model.SecretRef{{Secret: "x"}}})
			return err
		},
	}
	want := func(t *testing.T, r *Runner, id string) {
		t.Helper()
		for name, call := range calls {
			err := within(t, name, async(func() error { return call(r, id) }))
			if Code(err) != model.ErrNotFound || err.Error() != fmt.Sprintf("no den %q on this node", id) || !SkipEvent(err) {
				t.Errorf("%s: %v (%s)", name, err, Code(err))
			}
		}
	}
	t.Run("a stop waits", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", false, true)
		in, open := e.pause("stop")
		defer open()
		restart := async(func() error { return callOp(r, linkedCtx(), "restart", b.ID) })
		within(t, "the stop of the restart", in)
		stop := async(func() error { return callOp(r, linkedCtx(), "stop", b.ID) })
		waitsForLock(t, r, b.ID)
		want(t, r, b.ID)
		open()
		wantEnded(t, "restart", "stop", within(t, "the restart", restart))
		if err := within(t, "the stop", stop); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a clone copies the den", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", false, true)
		r.mu.Lock()
		r.snapshotting[b.ID] = cloneSnap{job: "j"}
		r.mu.Unlock()
		want(t, r, b.ID)
	})
	// The start waits for a move. After the move, the new team stops the den.
	t.Run("a start from before a move", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "start", false, false)
		unlock := r.lock(b.ID)
		start := async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })
		waitFor(t, "a start that waits", func() bool { return startWaits(r, b.ID) })
		if err := r.store.MoveLink(context.Background(), testLink, "link-2", []string{b.ID}); err != nil {
			t.Fatal(err)
		}
		stop := async(func() error { return callOp(r, other, "stop", b.ID) })
		if err := within(t, "the start", start); Code(err) != model.ErrNotFound || strings.Contains(err.Error(), "dev") {
			t.Errorf("start: %v", err)
		}
		unlock()
		if err := within(t, "the stop", stop); err != nil {
			t.Fatal(err)
		}
	})
}

// givenUp makes op give up its start call. The engine finishes the call after open.
func (e *stepEngine) givenUp(t *testing.T, r *Runner, op, id string) (open func()) {
	t.Helper()
	limit := restartStartLimit
	restartStartLimit = 50 * time.Millisecond
	t.Cleanup(func() { restartStartLimit = limit })
	in, open := e.pause("start")
	t.Cleanup(open)
	ctx, cancel := context.WithCancel(linkedCtx())
	defer cancel()
	end := async(func() error { return callOp(r, ctx, op, id) })
	within(t, "the start call", in)
	if op == "start" {
		cancel()
	}
	if err := within(t, "the end of the "+op, end); err == nil {
		t.Fatal("the call has no error")
	}
	return open
}

// A temporary den whose start call takes long is not deleted: a time limit is no proof that its container does not run.
func TestTemporaryDenStaysWhileTheEngineStartsIt(t *testing.T) {
	noSweep(t)
	for _, tc := range []string{"it runs", "it does not run", "a start comes"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", true, false)
			open := e.givenUp(t, r, "restart", b.ID)
			r.sweepDeleteOnStop(ctx)
			getDen(t, r, b.ID)
			if tc == "a start comes" {
				start := async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })
				waitFor(t, "the start", func() bool { return startWaits(r, b.ID) })
				open()
				if err := within(t, "the start", start); err != nil {
					t.Fatal(err)
				}
			}
			open()
			e.late.Wait()
			if tc == "it does not run" { // it started, and then its main process ended
				e.exit(b.ID)
				waitFor(t, "the delete", func() bool { r.sweepDeleteOnStop(ctx); return isGone(r, b.ID) })
				wantGone(t, r, e.fakeBackend, b.ID, "its main process ended")
				return
			}
			r.sweepDeleteOnStop(ctx)
			if c, den := denContainer(e.fakeBackend, b.ID), getDen(t, r, b.ID); c == nil || !c.Running || den.State != model.StateRunning || den.Error != "" {
				t.Fatalf("container %+v, the den shows %s %q", c, den.State, den.Error)
			}
		})
	}
}

// The engine finishes a start call that Knoll gave up. The den gets its secrets, and its due secret files go.
func TestSecretsAfterAStartThatKnollGaveUp(t *testing.T) {
	noSweep(t)
	shortReinject(t, time.Minute)
	for _, op := range []string{"start", "restart"} {
		t.Run(op, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, op, false, true)
			open := e.givenUp(t, r, op, b.ID)
			e.smu.Lock()
			e.disk[stepFile] = true
			e.smu.Unlock()
			if err := r.store.PutSecretFile(context.Background(), store.SecretFile{DenID: b.ID, Path: stepFile, Inode: "1", DeleteAt: time.Now().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			open()
			waitFor(t, "the secrets", e.injected)
			waitFor(t, "the delete of the due file", func() bool { return !e.onDisk() && len(pendingFiles(t, r, b.ID)) == 0 })
			e.wantDen(t, r, b.ID, model.StateRunning)
		})
	}
}

// A stop ends an injection into a container that ran before, and then the stop fails. The secrets come back.
func TestSecretsAfterAStopThatFails(t *testing.T) {
	shortReinject(t, time.Minute)
	for _, by := range []string{"stop", "delete"} {
		for _, step := range []string{"inspect", "relay", "write", "write of a start"} {
			t.Run(by+" at "+step, func(t *testing.T) {
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				b := e.stepDen(t, r, "restart", false, true)
				at, start := strings.CutSuffix(step, " of a start")
				var in chan struct{}
				var open func()
				var startEnd chan error
				if start {
					if err := r.store.SetState(context.Background(), b.ID, model.StateError, msgTestNotReady); err != nil {
						t.Fatal(err)
					}
					in, open = e.pause(at)
					startEnd = async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })
				} else {
					e.fs.wipe()
					in, open = e.pause(at)
					r.scheduleReinject(e, []store.Record{stored(t, r, b.ID)})
				}
				defer open()
				within(t, "the step "+at, in)
				ctx, cancel := context.WithCancel(linkedCtx())
				defer cancel()
				e.set(func() { e.stopErr = errors.New("the engine cannot stop it") })
				if by == "delete" { // its check fails after it got the lock
					n := 0
					ctx = WithDeleteCheck(ctx, func() error {
						if n++; n > 1 {
							return errors.New("the link is back")
						}
						return nil
					})
				}
				if err := within(t, by, async(func() error { return callOp(r, ctx, by, b.ID) })); err == nil {
					t.Fatalf("the %s worked", by)
				}
				open()
				if start {
					wantEnded(t, "start", by, within(t, "the start", startEnd))
				}
				waitFor(t, "the secrets", e.injected)
				if rec := stored(t, r, b.ID); strings.Contains(rec.Error, msgNotInjected) {
					t.Fatalf("the den shows %q", rec.Error)
				}
			})
		}
	}
}

// Other work holds the lock longer than the time of the injection. That is no failed injection.
func TestLongWaitOfTheInjection(t *testing.T) {
	shortReinject(t, 20*time.Millisecond)
	for _, wiped := range []bool{false, true} {
		t.Run(fmt.Sprintf("the secrets are gone: %v", wiped), func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", false, true)
			if wiped {
				e.fs.wipe()
			}
			unlock := r.lock(b.ID)
			end := async(func() error { r.reinject(e, b.ID); return nil })
			time.Sleep(3 * reinjectFor)
			unlock()
			_ = within(t, "the injection", end)
			if rec := stored(t, r, b.ID); rec.Error != "" || !e.injected() {
				t.Fatalf("the den shows %q, secrets in place: %v", rec.Error, e.injected())
			}
		})
	}
}
