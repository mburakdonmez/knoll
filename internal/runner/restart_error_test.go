package runner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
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
					r.sweepDeleteOnStop(context.Background())
					want := ""
					if state == model.StateError {
						want = msgTestNotReady
					}
					got, err := r.Get(context.Background(), b.ID)
					if err != nil || got.State != state || got.Error != want || !denContainer(f, b.ID).Running {
						t.Fatalf("after the cancel: %+v %v, want %s %q", got, err, state, want)
					}
				})
			}
		}
	}
}

// An engine that hangs must not hold the lock of the den.
func TestRestartWhenTheEngineHangs(t *testing.T) {
	old := restartLimit
	restartLimit = 50 * time.Millisecond
	t.Cleanup(func() { restartLimit = old })
	for during, want := range map[string]model.DenState{"stop": model.StateError, "start": model.StateStopped} {
		t.Run(during, func(t *testing.T) {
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
