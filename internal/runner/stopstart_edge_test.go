package runner

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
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

// waitsInLock waits until a goroutine of a clone job waits for the lock of its source.
func waitsInLock(t *testing.T) {
	t.Helper()
	buf := make([]byte, 4<<20)
	waitFor(t, "a clone job that waits for the lock", func() bool {
		for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if head, _, _ := strings.Cut(g, "\n"); strings.Contains(head, "[select") && strings.Contains(g, "(*Runner).take(") && strings.Contains(g, "snapshotSource") {
				return true
			}
		}
		return false
	})
}

// A clone job waited for the lock before the stop. When it copies, the stop or the delete answers 409 at once.
func TestStopBehindACloneJob(t *testing.T) {
	for _, by := range []string{"stop", "delete"} {
		t.Run(by, func(t *testing.T) {
			ctx := context.Background()
			e := newStepEngine()
			e.fakeBackend = cloneFake()
			r := e.runner(t, tempHome(t))
			src := cloneSourceDen(t, r, e.fakeBackend, "dev")
			block := make(chan struct{})
			copied := sync.OnceFunc(func() { close(block) })
			defer copied()
			e.set(func() { e.commitBlock = block })
			unlock := r.lock(src.ID)
			res, err := r.Clone(ctx, src.ID, model.CloneRequest{Name: "copy"})
			if err != nil {
				t.Fatal(err)
			}
			waitsInLock(t)
			end := async(func() error { return callOp(r, ctx, by, src.ID) })
			waitsForLock(t, r, src.ID)
			unlock()
			err = within(t, "the "+by, end)
			copied()
			if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "den dev is being copied for a clone") {
				t.Fatalf("%s: %v", by, err)
			}
			waitState(t, r, res.Clone.ID, model.StateRunning)
			waitState(t, r, src.ID, model.StateRunning)
		})
	}
}

// The limit of a stop counts only during the engine call. A restart that still deletes the secret files is not the runtime.
func TestLimitOfAStopCountsTheEngineCall(t *testing.T) {
	shortStopWait(t)
	for _, by := range []string{"stop", "delete"} {
		t.Run(by, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", false, true)
			in, open := e.pause("sweep")
			defer open()
			restart := async(func() error { return callOp(r, linkedCtx(), "restart", b.ID) })
			within(t, "the delete of the secret files", in)
			end := async(func() error { return callOp(r, linkedCtx(), by, b.ID) })
			waitsForLock(t, r, b.ID)
			select {
			case err := <-end:
				t.Fatalf("the %s ended before the engine call: %v", by, err)
			case <-time.After(3 * stopWait):
			}
			open()
			wantEnded(t, "restart", by, within(t, "the restart", restart))
			if err := within(t, by, end); err != nil {
				t.Fatal(err)
			}
			if calls := e.takeCalls(); by == "stop" && len(calls) != 1 {
				t.Fatalf("engine calls %v, want one stop", calls)
			}
		})
	}
	// The limit starts with an engine call that begins while the stop waits.
	t.Run("a call that begins later", func(t *testing.T) {
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "start", false, true)
		in, _ := e.pause("injection")
		start := async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })
		within(t, "the injection", in)
		_, open := e.pause("stop") // of the container without its secrets
		defer open()
		err := within(t, "the stop", async(func() error { return callOp(r, linkedCtx(), "stop", b.ID) }))
		if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "stops its container") {
			t.Fatalf("stop: %v", err)
		}
		open()
		wantEnded(t, "start", "stop", within(t, "the start", start))
		e.wantDen(t, r, b.ID, model.StateStopped)
	})
}

// The creation writes only what it finds out. Secrets that the user attaches meanwhile stay.
func TestSecretsAttachedDuringACreation(t *testing.T) {
	for _, step := range []string{"pull", "create", "ready", "ready of a clone"} {
		t.Run(step, func(t *testing.T) {
			ctx := linkedCtx()
			e := newStepEngine()
			at, clone := strings.CutSuffix(step, " of a clone")
			if clone {
				e.fakeBackend = cloneFake()
			}
			r := e.runner(t, tempHome(t))
			var src store.Record
			if clone {
				src = cloneSourceDen(t, r, e.fakeBackend, "dev")
			}
			in, open := e.pause(at)
			defer open()
			var id string
			if clone {
				res, err := r.Clone(context.Background(), src.ID, model.CloneRequest{Name: "copy", Live: true})
				if err != nil {
					t.Fatal(err)
				}
				id = res.Clone.ID
			} else {
				b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev", Image: "example/dev:1"})
				if err != nil {
					t.Fatal(err)
				}
				id = b.ID
			}
			within(t, "the step "+step, in)
			if clone { // it is a local den
				if err := r.store.SetSecrets(ctx, id, secretRefs(), "g", "u"); err != nil {
					t.Fatal(err)
				}
			} else if _, err := r.SetSecrets(ctx, id, model.DenSecretsRequest{Secrets: secretRefs()}); err != nil {
				t.Fatal(err)
			}
			open()
			waitState(t, r, id, model.StateRunning)
			waitFor(t, "the end of the creation", func() bool { return !r.isCreating(id) })
			rec := stored(t, r, id)
			if len(rec.Secrets) != 2 || rec.SecretsGrant == "" || rec.ContainerID == "" || !rec.Managed {
				t.Fatalf("%d secrets, grant %q, container %q, managed %v", len(rec.Secrets), rec.SecretsGrant, rec.ContainerID, rec.Managed)
			}
		})
	}
}

// The caller of a delete goes away while the creation still ends. Then the den says that its creation was canceled.
func TestCallerOfADeleteGoesAwayWhileTheCreationEnds(t *testing.T) {
	noSweep(t)
	old := homeSaved
	t.Cleanup(func() { homeSaved = old })
	in, block := make(chan struct{}), make(chan struct{})
	homeSaved = func(context.Context, string) { close(in); <-block }
	e := newStepEngine()
	r := e.runner(t, tempHome(t))
	b, err := r.Create(linkedCtx(), model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	within(t, "the creation", in)
	ctx, cancel := context.WithCancel(linkedCtx())
	del := async(func() error { return r.Delete(ctx, b.ID) })
	time.Sleep(20 * time.Millisecond) // it waits by then
	cancel()
	if err := within(t, "the delete", del); err == nil || SkipEvent(err) { // it did something: it gets an entry in the activity log
		t.Fatalf("delete: %v", err)
	}
	close(block)
	waitFor(t, "the end of the creation", func() bool { return stored(t, r, b.ID).State != model.StateCreating })
	if rec := stored(t, r, b.ID); rec.State != model.StateError || rec.Error != msgCreationCanceled {
		t.Fatalf("the den shows %s %q", rec.State, rec.Error)
	}
	if err := r.Delete(linkedCtx(), b.ID); err != nil {
		t.Fatal(err)
	}
	e.wantDen(t, r, b.ID, "")
}
