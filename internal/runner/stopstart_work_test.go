package runner

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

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
