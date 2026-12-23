package runner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

const msgTestNotReady = "not ready after 1m0s"

// failedDen creates a shell den in the state error whose container runs,
// and forgets the engine calls of the creation.
func failedDen(t *testing.T, r *Runner, f *fakeBackend, name string, temporary bool) model.Den {
	t.Helper()
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: name, DeleteOnStop: temporary})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	if err := r.store.SetState(ctx, b.ID, model.StateError, msgTestNotReady); err != nil {
		t.Fatal(err)
	}
	f.takeCalls()
	b, err = r.Get(ctx, b.ID)
	if err != nil || b.State != model.StateError {
		t.Fatalf("a den that is not ready: %+v %v", b, err)
	}
	return b
}

// takeCalls returns the start and stop calls since the last takeCalls.
func (f *fakeBackend) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func (f *fakeBackend) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func wantCalls(t *testing.T, f *fakeBackend, want ...string) {
	t.Helper()
	if got := f.takeCalls(); !slices.Equal(got, want) {
		t.Fatalf("engine calls %v, want %v", got, want)
	}
}

// neverReady makes the readiness check of shell dens fail after a short time.
func neverReady(t *testing.T, f *fakeBackend) {
	t.Helper()
	f.set(func() {
		f.execHook = func(context.Context, backend.ExecOptions) (backend.ExecResult, error) {
			return backend.ExecResult{ExitCode: 1}, nil
		}
	})
}

// shortReady shortens the wait for a shell den. Call it before newTestRunner.
func shortReady(t *testing.T) {
	t.Helper()
	old := readyShell
	readyShell = 50 * time.Millisecond
	t.Cleanup(func() { readyShell = old })
}

func TestRestartAfterStartWasNotReady(t *testing.T) {
	shortReady(t)
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	if _, err := r.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	neverReady(t, f)
	if _, err := r.Start(ctx, b.ID); Code(err) != model.ErrUnavailable {
		t.Fatalf("start of a den that is never ready: %v", err)
	}
	if got, _ := r.Get(ctx, b.ID); got.State != model.StateError || !denContainer(f, b.ID).Running {
		t.Fatalf("want the state error and a running container: %+v", got)
	}
	f.set(func() { f.execHook = nil })
	f.takeCalls()

	got, err := r.Restart(ctx, b.ID)
	if err != nil || got.State != model.StateRunning || got.Error != "" {
		t.Fatalf("restart: %+v %v", got, err)
	}
	wantCalls(t, f, "stop", "start")
	if got, _ := r.Get(ctx, b.ID); got.State != model.StateRunning || got.Error != "" {
		t.Fatalf("after the restart: %+v", got)
	}
}

func TestRestartInErrorWithoutRunningContainer(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*Runner, *fakeBackend, model.Den) {
		f := seedImages(newFake())
		r := newTestRunner(t, tempHome(t), f, Config{})
		return r, f, failedDen(t, r, f, "dev", false)
	}

	t.Run("stopped", func(t *testing.T) {
		r, f, b := setup(t)
		c := denContainer(f, b.ID)
		f.set(func() { c.Running = false })
		got, err := r.Restart(ctx, b.ID)
		if err != nil || got.State != model.StateRunning {
			t.Fatalf("restart: %+v %v", got, err)
		}
		wantCalls(t, f, "start")
	})

	t.Run("gone", func(t *testing.T) {
		r, f, b := setup(t)
		c := denContainer(f, b.ID)
		f.set(func() { delete(f.conts, c.ID) })
		_, startErr := r.Start(ctx, b.ID)
		f.takeCalls()
		_, err := r.Restart(ctx, b.ID)
		if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "delete it and create it again") || err.Error() != startErr.Error() {
			t.Fatalf("restart: %v, want the conflict of Start: %v", err, startErr)
		}
		if calls := f.takeCalls(); slices.Contains(calls, "stop") {
			t.Fatalf("engine calls %v: nothing to stop", calls)
		}
	})

	t.Run("never created", func(t *testing.T) {
		r, f, b := setup(t)
		c := denContainer(f, b.ID)
		f.set(func() { delete(f.conts, c.ID) })
		rec, err := r.store.Get(ctx, b.ID)
		if err != nil {
			t.Fatal(err)
		}
		rec.ContainerID = ""
		if err := r.store.Update(ctx, rec); err != nil {
			t.Fatal(err)
		}
		_, startErr := r.Start(ctx, b.ID)
		_, err = r.Restart(ctx, b.ID)
		if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "delete it and create it again") || err.Error() != startErr.Error() {
			t.Fatalf("restart: %v, want the conflict of Start: %v", err, startErr)
		}
		wantCalls(t, f)
	})
}

// wantUntouched checks that den id is still in the state error and that its
// container runs since at.
func wantUntouched(t *testing.T, r *Runner, f *fakeBackend, id string, at time.Time) {
	t.Helper()
	got, err := r.Get(context.Background(), id)
	if err != nil || got.State != model.StateError || got.Error != msgTestNotReady {
		t.Fatalf("the den changed: %+v %v", got, err)
	}
	if c := denContainer(f, id); c == nil || !c.Running || !c.StartedAt.Equal(at) {
		t.Fatal("the container changed")
	}
}

func TestInErrorWhenTheEngineDoesNotAnswer(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		temporary bool
		call      func(*Runner, string) (model.Den, error)
	}{
		{"restart", false, func(r *Runner, id string) (model.Den, error) { return r.Restart(ctx, id) }},
		{"restart of a temporary den", true, func(r *Runner, id string) (model.Den, error) { return r.Restart(ctx, id) }},
		{"start of a temporary den", true, func(r *Runner, id string) (model.Den, error) { return r.Start(ctx, id) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := seedImages(newFake())
			r := newTestRunner(t, tempHome(t), f, Config{})
			b := failedDen(t, r, f, "dev", tc.temporary)
			at := denContainer(f, b.ID).StartedAt
			f.set(func() { f.inspectErr = fmt.Errorf("%w: no answer", backend.ErrUnavailable) })
			if _, err := tc.call(r, b.ID); Code(err) != model.ErrUnavailable || !strings.Contains(err.Error(), "no answer") {
				t.Fatalf("got %v, want the error of the engine", err)
			}
			wantCalls(t, f)
			f.set(func() { f.inspectErr = nil })
			wantUntouched(t, r, f, b.ID, at)
		})
	}
}

func TestRestartEndsWhenTheStopFails(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		t.Run(fmt.Sprintf("temporary %v", temporary), func(t *testing.T) {
			f := seedImages(newFake())
			r := newTestRunner(t, tempHome(t), f, Config{})
			b := failedDen(t, r, f, "dev", temporary)
			at := denContainer(f, b.ID).StartedAt
			f.set(func() { f.stopErr = fmt.Errorf("%w: the stop failed", backend.ErrUnavailable) })
			if _, err := r.Restart(context.Background(), b.ID); err == nil || !strings.Contains(err.Error(), "the stop failed") {
				t.Fatalf("restart: %v, want the error of the stop", err)
			}
			wantCalls(t, f, "stop")
			wantUntouched(t, r, f, b.ID, at)
		})
	}
}

func TestRestartsAtTheSameTime(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := failedDen(t, r, f, "dev", false)
	block := make(chan struct{})
	f.set(func() {
		f.startBlock = block
		f.execHook = func(context.Context, backend.ExecOptions) (backend.ExecResult, error) {
			f.set(func() { f.calls = append(f.calls, "ready") })
			return backend.ExecResult{}, nil
		}
	})
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := r.Restart(ctx, b.ID)
			errs <- err
		}()
	}
	// The first one is between its stop and its start. Give the other one time to get in.
	time.Sleep(100 * time.Millisecond)
	close(block)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	wantCalls(t, f, "stop", "start", "ready", "stop", "start", "ready")
	if got, err := r.Get(ctx, b.ID); err != nil || got.State != model.StateRunning || !denContainer(f, b.ID).Running {
		t.Fatalf("after two restarts: %+v %v", got, err)
	}
}

func TestDeleteOnStopRestartInErrorKeeps(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := failedDen(t, r, f, "temp", true)
	block := make(chan struct{})
	f.set(func() { f.startBlock = block })
	type answer struct {
		den model.Den
		err error
	}
	done := make(chan answer, 1)
	go func() {
		got, err := r.Restart(ctx, b.ID)
		done <- answer{got, err}
	}()
	waitFor(t, "the stop of the restart", func() bool {
		c := denContainer(f, b.ID)
		f.mu.Lock()
		defer f.mu.Unlock()
		return !c.Running
	})
	// The container does not run now: a sweep and a list must leave the den alone.
	r.sweepDeleteOnStop(ctx)
	if list, err := r.List(ctx); err != nil || len(list) != 1 || list[0].ID != b.ID {
		t.Fatalf("list during the restart: %+v %v", list, err)
	}
	close(block)
	a := <-done
	if a.err != nil || a.den.State != model.StateRunning || !a.den.DeleteOnStop || a.den.Deleted {
		t.Fatalf("restart: %+v %v", a.den, a.err)
	}
	wantCalls(t, f, "stop", "start")
	r.sweepDeleteOnStop(ctx)
	if got, err := r.Get(ctx, b.ID); err != nil || got.State != model.StateRunning {
		t.Fatalf("after the restart: %+v %v", got, err)
	}
}

func TestDeleteOnStopRestartInErrorDeletesWhenTheStartFails(t *testing.T) {
	shortReady(t)
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b := failedDen(t, r, f, "temp", true)
	neverReady(t, f)
	if _, err := r.Restart(context.Background(), b.ID); Code(err) != model.ErrNotFound || !strings.Contains(err.Error(), "it did not start again") {
		t.Fatalf("restart: %v, want not found with the reason", err)
	}
	wantCalls(t, f, "stop", "start")
	wantGone(t, r, f, b.ID, "it did not start again")
}

func TestDeleteOnStopStartInError(t *testing.T) {
	ctx := context.Background()

	t.Run("the container runs and the den becomes ready", func(t *testing.T) {
		f := seedImages(newFake())
		r := newTestRunner(t, tempHome(t), f, Config{})
		b := failedDen(t, r, f, "temp", true)
		at := denContainer(f, b.ID).StartedAt
		got, err := r.Start(ctx, b.ID)
		if err != nil || got.State != model.StateRunning || got.Error != "" || !got.DeleteOnStop {
			t.Fatalf("start: %+v %v", got, err)
		}
		if c := denContainer(f, b.ID); c == nil || !c.Running || !c.StartedAt.Equal(at) {
			t.Fatal("the programs must continue to run")
		}
		if calls := f.takeCalls(); slices.Contains(calls, "stop") {
			t.Fatalf("engine calls %v, want no stop", calls)
		}
	})

	t.Run("the container runs and the den does not become ready", func(t *testing.T) {
		shortReady(t)
		f := seedImages(newFake())
		r := newTestRunner(t, tempHome(t), f, Config{})
		b := failedDen(t, r, f, "temp", true)
		neverReady(t, f)
		if _, err := r.Start(ctx, b.ID); Code(err) != model.ErrUnavailable || !strings.Contains(err.Error(), "did not become ready") {
			t.Fatalf("start: %v", err)
		}
		r.sweepDeleteOnStop(ctx)
		if got, err := r.Get(ctx, b.ID); err != nil || got.State != model.StateError || !denContainer(f, b.ID).Running {
			t.Fatalf("the den did not stop, so it stays in error: %+v %v", got, err)
		}
	})

	t.Run("the container does not run", func(t *testing.T) {
		f := seedImages(newFake())
		r := newTestRunner(t, tempHome(t), f, Config{})
		b := failedDen(t, r, f, "temp", true)
		f.exit(b.ID)
		if _, err := r.Start(ctx, b.ID); Code(err) != model.ErrNotFound {
			t.Fatalf("start: %v, want not found", err)
		}
		wantCalls(t, f)
		wantGone(t, r, f, b.ID, msgTestNotReady)
	})
}

// A start that cannot inject the secrets stops a normal den. A temporary den
// would be deleted by that stop, so its container continues to run.
func TestDeleteOnStopStartInErrorKeepsWhenTheInjectionFails(t *testing.T) {
	f := seedImages(newFake())
	fs := newSecretsFS()
	f.execHook = fs.exec
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: &fakeResolver{}})
	ctx := linkedCtx()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "temp", Secrets: secretRefs(), DeleteOnStop: true})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	if err := r.store.SetState(ctx, b.ID, model.StateError, msgTestNotReady); err != nil {
		t.Fatal(err)
	}
	at := denContainer(f, b.ID).StartedAt
	fs.mu.Lock()
	fs.failAll = true
	fs.mu.Unlock()
	if _, err := r.Start(ctx, b.ID); err == nil || !strings.Contains(err.Error(), msgNotInjected) {
		t.Fatalf("start with a failing injection: %v", err)
	}
	r.sweepDeleteOnStop(ctx)
	wantUntouched(t, r, f, b.ID, at)
}

// The stop of a den in the state error cleans up as the stop of a running den.
func TestSecretFileDeleteAtStopInError(t *testing.T) {
	for name, call := range map[string]func(*Runner, string) (model.Den, error){
		"restart": func(r *Runner, id string) (model.Den, error) { return r.Restart(context.Background(), id) },
		"stop":    func(r *Runner, id string) (model.Den, error) { return r.Stop(context.Background(), id) },
	} {
		t.Run(name, func(t *testing.T) {
			r, _, u, id := useRunner(t, model.KindShell)
			if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, DeleteAfterSec: 600}); err != nil {
				t.Fatal(err)
			}
			if err := r.store.SetState(context.Background(), id, model.StateError, msgTestNotReady); err != nil {
				t.Fatal(err)
			}
			if _, err := call(r, id); err != nil {
				t.Fatal(err)
			}
			if got := u.sweeps(); len(got) != 1 || got[0] != "/tmp/knoll-secret-db 4242 0" {
				t.Fatalf("sweeps %v", got)
			}
			if got := pendingFiles(t, r, id); len(got) != 0 {
				t.Fatalf("pending files %v", got)
			}
		})
	}
}
