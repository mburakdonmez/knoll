package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const (
	msgTestNotReady = "not ready after 1m0s"
	msgTestClosing  = "The node changes its settings or stops. The den continues as it is."
)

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

// secretDen creates a shell den with secrets in state, and forgets the engine calls of the creation. The secrets
// folder is empty after it, as after a stop.
func secretDen(t *testing.T, state model.DenState, temporary bool) (*Runner, *fakeBackend, *secretsFS, model.Den) {
	t.Helper()
	f := seedImages(newFake())
	fs := newSecretsFS()
	f.execHook = fs.exec
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: &fakeResolver{}})
	ctx := linkedCtx()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev", Secrets: secretRefs(), DeleteOnStop: temporary})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	if state == model.StateError {
		if err := r.store.SetState(ctx, b.ID, state, msgTestNotReady); err != nil {
			t.Fatal(err)
		}
	}
	fs.wipe()
	f.takeCalls()
	return r, f, fs, b
}

func (s *secretsFS) fail() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failAll = true
}

// Start did not start this container, so it must not stop it: its programs run.
func TestStartInErrorKeepsTheContainerWhenTheInjectionFails(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		t.Run(fmt.Sprintf("temporary %v", temporary), func(t *testing.T) {
			r, f, fs, b := secretDen(t, model.StateError, temporary)
			at := denContainer(f, b.ID).StartedAt
			fs.fail()
			if _, err := r.Start(linkedCtx(), b.ID); err == nil || !strings.Contains(err.Error(), msgNotInjected) {
				t.Fatalf("start with a failing injection: %v", err)
			}
			wantCalls(t, f, "start")
			r.sweepDeleteOnStop(context.Background())
			wantUntouched(t, r, f, b.ID, at)
		})
	}
}

func TestRestartStopsTheContainerWhenTheInjectionFails(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		for _, temporary := range []bool{false, true} {
			t.Run(fmt.Sprintf("temporary %v canceled %v", temporary, canceled), func(t *testing.T) {
				r, f, fs, b := secretDen(t, model.StateError, temporary)
				fs.fail()
				ctx, cancel := context.WithCancel(linkedCtx())
				defer cancel()
				f.set(func() {
					f.execHook = func(ectx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
						if canceled {
							cancel()
						}
						return fs.exec(ectx, opts)
					}
				})
				_, err := r.Restart(ctx, b.ID)
				if err == nil || !strings.Contains(err.Error(), msgNotInjected) {
					t.Fatalf("restart with a failing injection: %v", err)
				}
				wantCalls(t, f, "stop", "start", "stop")
				if temporary {
					if Code(err) != model.ErrNotFound {
						t.Fatalf("restart: %v, want not found", err)
					}
					wantGone(t, r, f, b.ID, "it did not start again")
					return
				}
				if got, err := r.Get(context.Background(), b.ID); err != nil || got.State != model.StateStopped || denContainer(f, b.ID).Running {
					t.Fatalf("after the restart: %+v %v", got, err)
				}
			})
		}
	}
}

// A canceled call ends only the wait for the den: the den stops, starts and gets its secrets.
func TestRestartWhenTheCallIsCanceled(t *testing.T) {
	for _, state := range []model.DenState{model.StateError, model.StateRunning} {
		for _, temporary := range []bool{false, true} {
			for _, during := range []string{"stop", "start", "injection", "wait"} {
				t.Run(fmt.Sprintf("%s temporary %v during the %s", state, temporary, during), func(t *testing.T) {
					r, f, fs, b := secretDen(t, state, temporary)
					ctx, cancel := context.WithCancel(linkedCtx())
					defer cancel()
					block, in := make(chan struct{}), make(chan struct{}, 1)
					f.set(func() {
						switch during {
						case "stop":
							f.stopBlock = block
						case "start":
							f.startBlock = block
						}
						f.execHook = func(ectx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
							probe := opts.Cmd[0] == "true"
							if during == "wait" && probe || during == "injection" && !probe && opts.Cmd[2] == secretsSetup {
								select {
								case in <- struct{}{}:
								default:
								}
								if err := waitCall(ectx, block); err != nil {
									return backend.ExecResult{}, err
								}
							}
							if ectx.Err() != nil {
								return backend.ExecResult{}, ectx.Err()
							}
							return fs.exec(ectx, opts)
						}
					})
					done := make(chan error, 1)
					go func() {
						_, err := r.Restart(ctx, b.ID)
						done <- err
					}()
					switch during {
					case "stop":
						waitFor(t, "the stop", func() bool {
							f.mu.Lock()
							defer f.mu.Unlock()
							return len(f.calls) == 1
						})
					case "start":
						c := denContainer(f, b.ID)
						waitFor(t, "the end of the stop", func() bool {
							f.mu.Lock()
							defer f.mu.Unlock()
							return !c.Running
						})
					default:
						<-in
					}
					cancel()
					if during != "wait" {
						time.Sleep(20 * time.Millisecond) // a call that ends with the cancel ends now
						close(block)
					}
					if err := <-done; err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
						t.Fatalf("restart: %v, want canceled", err)
					}
					wantCalls(t, f, "stop", "start")
					if _, injected := fs.snapshot(); !injected {
						t.Fatal("the den runs without its secrets")
					}
					wantSame(t, r, b.ID, state)
					if !denContainer(f, b.ID).Running {
						t.Fatal("the container does not run")
					}
				})
			}
		}
	}
}

// An engine that hangs must not hold the lock of the den.
func TestRestartWhenTheEngineHangs(t *testing.T) {
	for during, want := range map[string]model.DenState{"stop": model.StateError, "start": model.StateStopped} {
		t.Run(during, func(t *testing.T) {
			limit := &restartStopLimit
			if during == "start" {
				limit = &restartStartLimit
			}
			old := *limit
			*limit = 50 * time.Millisecond
			t.Cleanup(func() { *limit = old })
			f := seedImages(newFake())
			r := newTestRunner(t, tempHome(t), f, Config{})
			b := failedDen(t, r, f, "dev", false)
			block := make(chan struct{})
			defer close(block)
			f.set(func() {
				if during == "stop" {
					f.stopBlock = block
				} else {
					f.startBlock = block
				}
			})
			done := make(chan error, 1)
			go func() {
				_, err := r.Restart(context.Background(), b.ID)
				done <- err
			}()
			select {
			case err := <-done:
				if Code(err) != model.ErrUnavailable {
					t.Fatalf("restart: %v, want unavailable", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the restart holds the lock of the den")
			}
			wantCalls(t, f, "stop")
			if got, err := r.Get(context.Background(), b.ID); err != nil || got.State != want {
				t.Fatalf("after the restart: %+v %v, want %s", got, err, want)
			}
		})
	}
}

// A node that closes cancels the calls. It must not leave a den between its stop and its start.
func TestCloseWaitsForTheStartOfARestart(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b := failedDen(t, r, f, "temp", true)
	c := denContainer(f, b.ID)
	block := make(chan struct{})
	f.set(func() { f.startBlock = block })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Restart(ctx, b.ID)
	running := func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return c.Running
	}
	waitFor(t, "the end of the stop", func() bool { return !running() })
	cancel()
	closed := make(chan struct{})
	go func() {
		r.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("the runner closed between the stop and the start")
	case <-time.After(100 * time.Millisecond):
	}
	close(block)
	<-closed
	if !running() {
		t.Fatal("the den did not start again")
	}
}

// slowResolver is a relay that answers after block closes, or not at all when the call is canceled.
type slowResolver struct {
	fakeResolver
	in, block chan struct{}
}

func (s *slowResolver) ResolveSecrets(ctx context.Context, linkID string, req model.SecretResolveRequest) (model.SecretResolveResponse, error) {
	close(s.in)
	if err := waitCall(ctx, s.block); err != nil {
		return model.SecretResolveResponse{}, err
	}
	return s.fakeResolver.ResolveSecrets(ctx, linkID, req)
}

func (f *fakeResolver) refuse(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// wantSame checks that the state and the error text of den id are those that secretDen gave it, and that a
// sweep leaves it alone.
func wantSame(t *testing.T, r *Runner, id string, state model.DenState) {
	t.Helper()
	r.sweepDeleteOnStop(context.Background())
	want := ""
	if state == model.StateError {
		want = msgTestNotReady
	}
	if got, err := r.Get(context.Background(), id); err != nil || got.State != state || got.Error != want {
		t.Fatalf("den: %+v %v, want %s %q", got, err, state, want)
	}
}

// A den whose secrets are not available could not start again, so the restart does not stop it.
func TestRestartWithoutItsSecretsChangesNothing(t *testing.T) {
	for _, state := range []model.DenState{model.StateError, model.StateRunning} {
		for _, temporary := range []bool{false, true} {
			for _, canceled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s temporary %v canceled %v", state, temporary, canceled), func(t *testing.T) {
					r, f, _, b := secretDen(t, state, temporary)
					at := denContainer(f, b.ID).StartedAt
					ctx, cancel := context.WithCancel(linkedCtx())
					defer cancel()
					want := "the relay does not answer"
					if canceled {
						slow := &slowResolver{in: make(chan struct{}), block: make(chan struct{})}
						r.cfg.Secrets = slow
						want = context.Canceled.Error()
						go func() {
							<-slow.in
							cancel()
							time.Sleep(100 * time.Millisecond)
							close(slow.block) // a restart that does not end with the cancel goes on
						}()
					} else {
						r.cfg.Secrets.(*fakeResolver).refuse(errors.New(want))
					}
					if _, err := r.Restart(ctx, b.ID); err == nil || Code(err) == model.ErrNotFound || !strings.Contains(err.Error(), want) {
						t.Fatalf("restart: %v, want %q", err, want)
					}
					wantCalls(t, f)
					wantSame(t, r, b.ID, state)
					if c := denContainer(f, b.ID); !c.Running || !c.StartedAt.Equal(at) {
						t.Fatal("the container changed")
					}
				})
			}
		}
	}
}

// A container that does not run has nothing to lose: the restart fails as a start that fails.
func TestRestartOfAStoppedContainerWithoutItsSecrets(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		t.Run(fmt.Sprintf("temporary %v", temporary), func(t *testing.T) {
			r, f, _, b := secretDen(t, model.StateError, temporary)
			c := denContainer(f, b.ID)
			f.set(func() { c.Running = false })
			r.cfg.Secrets.(*fakeResolver).refuse(errors.New("the relay does not answer"))
			_, err := r.Restart(linkedCtx(), b.ID)
			if err == nil || !strings.Contains(err.Error(), "the relay does not answer") {
				t.Fatalf("restart: %v, want the error of the relay", err)
			}
			wantCalls(t, f)
			if temporary {
				wantGone(t, r, f, b.ID, "the relay does not answer")
				return
			}
			wantSame(t, r, b.ID, model.StateError)
		})
	}
}

// The values are there before the stop, so a relay that closes during the stop does not matter.
func TestRestartWhenTheRelayClosesDuringTheStop(t *testing.T) {
	for _, state := range []model.DenState{model.StateError, model.StateRunning} {
		for _, temporary := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s temporary %v", state, temporary), func(t *testing.T) {
				r, f, fs, b := secretDen(t, state, temporary)
				relay := r.cfg.Secrets.(*fakeResolver)
				before := relay.count()
				block := make(chan struct{})
				var kept atomic.Bool
				f.set(func() {
					f.stopBlock = block
					f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
						if opts.Cmd[0] == "true" && !relay.wiped() {
							kept.Store(true)
						}
						return fs.exec(ctx, opts)
					}
				})
				done := make(chan error, 1)
				go func() {
					_, err := r.Restart(linkedCtx(), b.ID)
					done <- err
				}()
				waitFor(t, "the stop", func() bool {
					f.mu.Lock()
					defer f.mu.Unlock()
					return len(f.calls) == 1
				})
				relay.refuse(errors.New("this process hosts no relay now"))
				close(block)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				wantCalls(t, f, "stop", "start")
				if files, injected := fs.snapshot(); !injected || string(files["/run/knoll/secrets/tls.key"].data) != testFileVal {
					t.Fatal("the den runs without its secrets")
				}
				if n := relay.count() - before; n != 1 {
					t.Fatalf("the relay got %d calls, want 1", n)
				}
				if kept.Load() || !relay.wiped() {
					t.Fatal("the node keeps the values after the injection")
				}
				wantSame(t, r, b.ID, model.StateRunning)
			})
		}
	}
}

// wiped tells whether every value that the relay gave is zero.
func (f *fakeResolver) wiped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.issued {
		if slices.ContainsFunc(v, func(c byte) bool { return c != 0 }) {
			return false
		}
	}
	return true
}

// The end of a recording can take most of the limit of the stop. The start and the injection have their own.
func TestRestartLimitOfTheStartBeginsAfterTheStop(t *testing.T) {
	r, f, fs, b := secretDen(t, model.StateRunning, true)
	block := make(chan struct{})
	deadline := make(chan time.Time, 1)
	f.set(func() {
		f.stopBlock = block
		f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
			if len(opts.Cmd) > 2 && opts.Cmd[2] == secretsSetup {
				at, _ := ctx.Deadline()
				deadline <- at
			}
			return fs.exec(ctx, opts)
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := r.Restart(linkedCtx(), b.ID)
		done <- err
	}()
	waitFor(t, "the stop", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.calls) == 1
	})
	stopped := time.Now()
	close(block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if at := <-deadline; at.Before(stopped.Add(restartStartLimit)) {
		t.Fatalf("the stop took %s from the start", stopped.Add(restartStartLimit).Sub(at))
	}
}

// A settings change closes the runner and does not cancel the calls. Only a den between its stop and the end
// of the injection makes Close wait (TestCloseWaitsForTheStartOfARestart).
func TestCloseDoesNotWaitForARestartThatWaits(t *testing.T) {
	for _, state := range []model.DenState{model.StateError, model.StateRunning} {
		for _, temporary := range []bool{false, true} {
			for _, during := range []string{"lock", "secrets", "ready"} {
				t.Run(fmt.Sprintf("%s temporary %v waits for %s", state, temporary, during), func(t *testing.T) {
					r, f, fs, b := secretDen(t, state, temporary)
					ctx, cancel := context.WithCancel(linkedCtx())
					defer cancel() // only for a test that fails: the call is not canceled
					release := func() {}
					in := make(chan struct{})
					var calls []string
					switch during {
					case "lock":
						release = sync.OnceFunc(r.lock(b.ID))
						time.AfterFunc(100*time.Millisecond, func() { close(in) }) // the restart waits by then
					case "secrets":
						slow := &slowResolver{in: in, block: make(chan struct{})}
						r.cfg.Secrets = slow
						release = sync.OnceFunc(func() { close(slow.block) })
					case "ready":
						calls = []string{"stop", "start"}
						tell := sync.OnceFunc(func() { close(in) })
						f.set(func() {
							f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
								if opts.Cmd[0] == "true" {
									tell()
									return backend.ExecResult{ExitCode: 1}, nil
								}
								return fs.exec(ctx, opts)
							}
						})
					}
					defer release()
					done := make(chan error, 1)
					go func() {
						_, err := r.Restart(ctx, b.ID)
						done <- err
					}()
					<-in
					closed := make(chan struct{})
					go func() {
						r.Close()
						close(closed)
					}()
					select {
					case <-closed:
					case <-time.After(5 * time.Second):
						t.Fatal("Close waits for the restart")
					}
					release()
					select {
					case err := <-done:
						if Code(err) != model.ErrUnavailable || err.Error() != msgTestClosing {
							t.Fatalf("restart: %v (%s), want %q", err, Code(err), msgTestClosing)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("the restart goes on after Close")
					}
					wantCalls(t, f, calls...)
					if c := denContainer(f, b.ID); c == nil || !c.Running {
						t.Fatal("the container does not run")
					}
					f.set(func() { f.execHook = fs.exec })
					wantSame(t, newTestRunner(t, r.cfg.Home, f, Config{Secrets: &fakeResolver{}}), b.ID, state)
				})
			}
		}
	}
}

// The deletes of the secret files before a stop share one limit, and the stop comes after it.
func TestStopWhenTheSecretFileDeletesHang(t *testing.T) {
	old := secretSweepLimit
	secretSweepLimit = 50 * time.Millisecond
	t.Cleanup(func() { secretSweepLimit = old })
	for _, state := range []model.DenState{model.StateError, model.StateRunning} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s restart %v", state, restart), func(t *testing.T) {
				f := seedImages(newFake())
				r := newTestRunner(t, tempHome(t), f, Config{})
				b := failedDen(t, r, f, "dev", false)
				// The caller gives up after 2 s: a stop without the limit then fails.
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if state == model.StateRunning {
					if err := r.store.SetState(ctx, b.ID, state, ""); err != nil {
						t.Fatal(err)
					}
				}
				for _, p := range []string{"/tmp/a", "/tmp/b"} {
					if err := r.store.PutSecretFile(ctx, store.SecretFile{DenID: b.ID, Path: p, Inode: "11", DeleteAt: time.Now().Add(time.Hour)}); err != nil {
						t.Fatal(err)
					}
				}
				var hung atomic.Int32
				f.set(func() {
					f.execHook = func(ectx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
						if len(opts.Cmd) > 2 && opts.Cmd[2] == secretUseSweep && opts.Cmd[len(opts.Cmd)-1] == "0" {
							hung.Add(1)
							<-ectx.Done()
							return backend.ExecResult{}, ectx.Err()
						}
						return backend.ExecResult{}, nil
					}
				})
				call, want := r.Stop, []string{"stop"}
				if restart {
					call, want = r.Restart, []string{"stop", "start"}
				}
				if _, err := call(ctx, b.ID); err != nil {
					t.Fatal(err)
				}
				wantCalls(t, f, want...)
				if n := hung.Load(); n != 1 {
					t.Fatalf("%d deletes waited, want one limit for all", n)
				}
				if got := pendingFiles(t, r, b.ID); len(got) != 2 {
					t.Fatalf("pending files %v, want both for the next start", got)
				}
			})
		}
	}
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

// A canceled restart or start can leave the state stopped while the container runs. Stop must stop it, also
// when it waited for the lock during that call.
func TestStopAfterACanceledCall(t *testing.T) {
	type call = func(*Runner, context.Context, string) (model.Den, error)
	for _, tc := range []struct {
		name, during string
		state        model.DenState
		call         call
		want         []string
	}{
		{"restart", "stop", model.StateRunning, (*Runner).Restart, []string{"stop", "start", "stop"}},
		{"restart", "start", model.StateRunning, (*Runner).Restart, []string{"stop", "start", "stop"}},
		{"restart", "wait", model.StateRunning, (*Runner).Restart, []string{"stop", "start", "stop"}},
		{"restart", "wait", model.StateError, (*Runner).Restart, []string{"stop", "start", "stop"}},
		{"start", "wait", model.StateStopped, (*Runner).Start, []string{"start", "stop"}},
	} {
		for _, temporary := range []bool{false, true} {
			if temporary && tc.state == model.StateStopped {
				continue // a temporary den that stopped is deleted
			}
			for _, waits := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s from %s canceled during the %s, temporary %v, stop waits %v", tc.name, tc.state, tc.during, temporary, waits), func(t *testing.T) {
					f := seedImages(newFake())
					r := newTestRunner(t, tempHome(t), f, Config{})
					bg := context.Background()
					b := failedDen(t, r, f, "dev", temporary)
					c := denContainer(f, b.ID)
					if tc.state != model.StateError {
						f.set(func() { c.Running = tc.state == model.StateRunning })
						if err := r.store.SetState(bg, b.ID, tc.state, ""); err != nil {
							t.Fatal(err)
						}
					}
					block, probed := make(chan struct{}), make(chan struct{})
					tell := sync.OnceFunc(func() { close(probed) })
					f.set(func() {
						switch tc.during {
						case "stop":
							f.stopBlock = block
						case "start":
							f.startBlock = block
						}
						f.execHook = func(context.Context, backend.ExecOptions) (backend.ExecResult, error) {
							tell()
							return backend.ExecResult{ExitCode: 1}, nil // not ready
						}
					})
					ctx, cancel := context.WithCancel(bg)
					defer cancel()
					called := make(chan error, 1)
					go func() {
						_, err := tc.call(r, ctx, b.ID)
						called <- err
					}()
					switch tc.during {
					case "stop":
						waitFor(t, "the stop", func() bool {
							f.mu.Lock()
							defer f.mu.Unlock()
							return len(f.calls) == 1
						})
					case "start":
						waitFor(t, "the end of the stop", func() bool {
							f.mu.Lock()
							defer f.mu.Unlock()
							return !c.Running
						})
					default:
						<-probed
					}
					var got model.Den
					stopped := make(chan error, 1)
					stop := func() {
						den, err := r.Stop(bg, b.ID)
						got = den
						stopped <- err
					}
					if waits {
						go stop()
						time.Sleep(50 * time.Millisecond) // it waits for the lock by then
					}
					cancel()
					close(block)
					if err := <-called; err == nil {
						t.Fatal("the canceled call has no error")
					}
					if !waits {
						stop() // before a list corrects the state
					}
					if err := <-stopped; err != nil || got.State != model.StateStopped || got.Deleted != temporary {
						t.Fatalf("stop: %+v %v", got, err)
					}
					want := tc.want
					if waits && tc.during == "stop" {
						want = []string{"stop"} // the stop that waits ends the restart before its start
					}
					wantCalls(t, f, want...)
					if temporary {
						wantGone(t, r, f, b.ID, "")
						return
					}
					if den, err := r.Get(bg, b.ID); err != nil || den.State != model.StateStopped || denContainer(f, b.ID).Running {
						t.Fatalf("after the stop: %+v %v", den, err)
					}
				})
			}
		}
	}
}

// Nothing says "stopped" while the engine does not answer.
func TestStopOfAStoppedDenAsksTheEngine(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := failedDen(t, r, f, "dev", false)
	if _, err := r.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	f.takeCalls()
	if got, err := r.Stop(ctx, b.ID); err != nil || got.State != model.StateStopped {
		t.Fatalf("second stop: %+v %v", got, err)
	}
	wantCalls(t, f)
	f.set(func() { f.inspectErr = fmt.Errorf("%w: no answer", backend.ErrUnavailable) })
	if _, err := r.Stop(ctx, b.ID); Code(err) != model.ErrUnavailable {
		t.Fatalf("stop without an engine: %v", err)
	}
}

// The restart does not delete the den itself after its limit: an engine that hangs would hold the lock, and it can still
// start the container. The sweep that deletes it after the end of the start call must know the reason.
func TestRestartLimitKeepsTheReasonOfTheDelete(t *testing.T) {
	for during, want := range map[string][]string{"start": {"stop"}, "injection": {"stop", "start", "stop"}} {
		for _, state := range []model.DenState{model.StateError, model.StateRunning} {
			t.Run(fmt.Sprintf("%s from %s", during, state), func(t *testing.T) {
				old := restartStartLimit
				restartStartLimit = 100 * time.Millisecond
				t.Cleanup(func() { restartStartLimit = old })
				r, f, fs, b := secretDen(t, state, true)
				reason := "it did not start again: "
				f.set(func() {
					if during == "start" {
						f.startBlock = make(chan struct{})
						return
					}
					f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
						if len(opts.Cmd) > 2 && opts.Cmd[2] == secretsSetup {
							<-ctx.Done()
							return backend.ExecResult{}, ctx.Err()
						}
						return fs.exec(ctx, opts)
					}
				})
				if during == "injection" {
					reason += "den dev: " + msgNotInjected
				}
				if _, err := r.Restart(linkedCtx(), b.ID); err == nil {
					t.Fatal("the restart has no error")
				}
				wantCalls(t, f, want...)
				r.sweepDeleteOnStop(context.Background())
				if during == "start" {
					getDen(t, r, b.ID)
					close(f.startBlock)
					waitFor(t, "the end of the start call", func() bool { return !r.denLock(b.ID).startOpen() })
					f.exit(b.ID)
					waitFor(t, "the delete", func() bool { r.sweepDeleteOnStop(context.Background()); return isGone(r, b.ID) })
				}
				wantGone(t, r, f, b.ID, reason)
				r.act.Flush()
				page, err := r.act.Query(context.Background(), b.ID, activity.Query{Groups: []string{model.ActivityGroupLifecycle}})
				if err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(page.Events, func(e model.ActivityEvent) bool {
					return e.Action == "den.delete" && strings.Contains(e.Text, reason)
				}) {
					t.Fatalf("no delete with %q in the activity log: %+v", reason, page.Events)
				}
			})
		}
	}
}

// Close waits for the work that waits for the lock of the den. So a call that holds the lock and waits for a
// relay ends when the runner closes, and it says why.
func TestCloseEndsTheWaitForTheRelay(t *testing.T) {
	for name, call := range map[string]func(*Runner, context.Context, string) (model.Den, error){"restart": (*Runner).Restart, "start": (*Runner).Start} {
		for _, work := range []string{"reinject", "secret sweep"} {
			t.Run(name+" and "+work, func(t *testing.T) {
				r, f, _, b := secretDen(t, model.StateError, true)
				slow := &slowResolver{in: make(chan struct{}), block: make(chan struct{})}
				release := sync.OnceFunc(func() { close(slow.block) })
				defer release() // only for a test that fails: the relay does not answer
				r.cfg.Secrets = slow
				rec, err := r.store.Get(context.Background(), b.ID)
				if err != nil {
					t.Fatal(err)
				}
				rec.State = model.StateRunning // as the work saw the den before
				if err := r.store.PutSecretFile(context.Background(), store.SecretFile{DenID: b.ID, Path: "/tmp/x", DeleteAt: time.Now()}); err != nil {
					t.Fatal(err) // a sweep without files does not wait for the lock
				}
				done := make(chan error, 1)
				go func() {
					_, err := call(r, linkedCtx(), b.ID)
					done <- err
				}()
				<-slow.in
				if work == "reinject" {
					r.scheduleReinject(f, []store.Record{rec})
				} else {
					r.scheduleSecretSweep(f, []store.Record{rec})
				}
				time.Sleep(50 * time.Millisecond) // it waits for the lock by then
				closed := make(chan struct{})
				go func() {
					r.Close()
					close(closed)
				}()
				select {
				case <-closed:
				case <-time.After(5 * time.Second):
					t.Fatal("Close waits for the relay")
				}
				if err := <-done; Code(err) != model.ErrUnavailable || err.Error() != msgTestClosing {
					t.Fatalf("%s: %v (%s), want %q", name, err, Code(err), msgTestClosing)
				}
				wantCalls(t, f)
				if c := denContainer(f, b.ID); c == nil || !c.Running {
					t.Fatal("the container does not run")
				}
			})
		}
	}
}

func TestStartThatWaitsForReadyWhenTheRunnerCloses(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b := failedDen(t, r, f, "dev", false)
	in := make(chan struct{})
	tell := sync.OnceFunc(func() { close(in) })
	f.set(func() {
		f.execHook = func(context.Context, backend.ExecOptions) (backend.ExecResult, error) {
			tell()
			return backend.ExecResult{ExitCode: 1}, nil
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := r.Start(context.Background(), b.ID)
		done <- err
	}()
	<-in
	r.Close()
	if err := <-done; Code(err) != model.ErrUnavailable || err.Error() != msgTestClosing {
		t.Fatalf("start: %v (%s), want %q", err, Code(err), msgTestClosing)
	}
}

// The den runs again. That the store cannot keep its state is no reason to delete its files.
func TestRestartKeepsAReadyDenThatTheStoreRefuses(t *testing.T) {
	for _, state := range []model.DenState{model.StateError, model.StateRunning} {
		t.Run(string(state), func(t *testing.T) {
			r, f, _, b := secretDen(t, state, true)
			db, err := sql.Open("sqlite", "file:"+filepath.Join(r.cfg.Home, "knoll.db")+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TRIGGER refuse BEFORE UPDATE OF state ON dens WHEN NEW.state='running' BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Restart(linkedCtx(), b.ID); err == nil || Code(err) == model.ErrNotFound || !strings.Contains(err.Error(), "the disk is full") {
				t.Fatalf("restart: %v, want the error of the store", err)
			}
			wantCalls(t, f, "stop", "start")
			if _, err := db.Exec(`DROP TRIGGER refuse`); err != nil {
				t.Fatal(err)
			}
			wantSame(t, r, b.ID, state)
			if c := denContainer(f, b.ID); c == nil || !c.Running {
				t.Fatal("the container does not run")
			}
		})
	}
}
