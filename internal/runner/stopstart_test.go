package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// stepEngine is an engine, a den and a relay that stop at one step of a creation, a start or a restart, until open. As a
// real engine, it finishes a create, start or stop call also after the client went away.
type stepEngine struct {
	*fakeBackend
	fs   *secretsFS
	late sync.WaitGroup // calls that the engine still finishes

	smu     sync.Mutex
	at      string // the step
	in      chan struct{}
	gate    chan struct{}
	dies    bool                      // the container ends at the next look if the den is ready
	refuses error                     // the answer to a start call
	drops   bool                      // the connection of the call at the step closes, and the engine finishes the call
	silent  chan struct{}             // open while the engine answers no question about itself
	disk    map[string]bool           // secret files outside the memory file system
	away    map[string]*fakeContainer // under fakeBackend.mu: the containers while another engine is in use
}

func newStepEngine() *stepEngine {
	e := &stepEngine{fakeBackend: seedImages(newFake()), fs: newSecretsFS(), disk: map[string]bool{}}
	e.fakeBackend.stopped = e.fs.wipe // the memory file system is empty after a stop
	return e
}

// pause makes the next call of step stop. The returned open lets it go on.
func (e *stepEngine) pause(step string) (in chan struct{}, open func()) {
	e.smu.Lock()
	defer e.smu.Unlock()
	e.at, e.in, e.gate = step, make(chan struct{}, 100), make(chan struct{})
	gate := e.gate
	return e.in, sync.OnceFunc(func() { close(gate) })
}

// reach returns the gate of step, or nil when the engine does not stop there. It runs first before the test knows.
func (e *stepEngine) reach(step string, first ...func()) chan struct{} {
	e.smu.Lock()
	defer e.smu.Unlock()
	if e.at != step {
		return nil
	}
	select {
	case <-e.gate:
		return nil
	default:
	}
	for _, f := range first {
		f()
	}
	select {
	case e.in <- struct{}{}:
	default:
	}
	return e.gate
}

// finishes runs call at the end of step, also when the client goes away before that.
func (e *stepEngine) finishes(ctx context.Context, step string, call func() error) error {
	gate := e.reach(step, func() { e.late.Add(1) })
	if gate == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return call()
	}
	done := make(chan error, 1)
	go func() {
		defer e.late.Done()
		<-gate
		done <- call()
	}()
	if e.dropped() {
		return errDropped
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

var errDropped = fmt.Errorf("%w: unexpected EOF", backend.ErrUnavailable)

func (e *stepEngine) dropped() bool {
	e.smu.Lock()
	defer e.smu.Unlock()
	return e.drops
}

func (e *stepEngine) setSilent(on bool) {
	e.smu.Lock()
	defer e.smu.Unlock()
	if e.silent != nil {
		close(e.silent)
		e.silent = nil
	}
	if on {
		e.silent = make(chan struct{})
	}
}

func (e *stepEngine) Info(ctx context.Context) (backend.EngineInfo, error) {
	e.smu.Lock()
	silent := e.silent
	e.smu.Unlock()
	if err := waitCall(ctx, silent); err != nil {
		return backend.EngineInfo{}, err
	}
	return e.fakeBackend.Info(ctx)
}

func (e *stepEngine) PullImage(ctx context.Context, ref string, p func(backend.ImageProgress)) error {
	if err := waitCall(ctx, e.reach("pull")); err != nil {
		return err
	}
	return e.fakeBackend.PullImage(ctx, ref, p)
}

func (e *stepEngine) Create(ctx context.Context, spec backend.Spec) (id string, err error) {
	var made string
	err = e.finishes(ctx, "create", func() (err error) {
		made, err = e.fakeBackend.Create(context.Background(), spec)
		return err
	})
	if err != nil {
		return "", err
	}
	return made, nil
}

func (e *stepEngine) Start(ctx context.Context, id string) error {
	e.smu.Lock()
	refuses := e.refuses
	e.smu.Unlock()
	if refuses != nil {
		return refuses
	}
	return e.finishes(ctx, "start", func() error { return e.fakeBackend.Start(context.Background(), id) })
}

func (e *stepEngine) Stop(ctx context.Context, id string, grace time.Duration) error {
	return e.finishes(ctx, "stop", func() error { return e.fakeBackend.Stop(context.Background(), id, grace) })
}

func (e *stepEngine) SetRestart(ctx context.Context, id string, on bool) error {
	return e.finishes(ctx, "setting", func() error { return e.fakeBackend.SetRestart(context.Background(), id, on) })
}

func (e *stepEngine) Inspect(ctx context.Context, id string) (backend.Container, error) {
	if err := waitCall(ctx, e.reach("inspect")); err != nil {
		return backend.Container{}, err
	}
	return e.fakeBackend.Inspect(ctx, id)
}

func (e *stepEngine) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return e.fakeBackend.List(ctx, labels)
}

func (e *stepEngine) Exec(ctx context.Context, id string, o backend.ExecOptions) (backend.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return backend.ExecResult{}, err
	}
	if res, err := e.fakeBackend.Exec(ctx, id, o); err != nil {
		return res, err
	}
	switch {
	case o.Cmd[0] == "true":
		if e.reach("ready") != nil {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		e.smu.Lock()
		dies := e.dies
		e.smu.Unlock()
		if dies {
			e.set(func() { e.conts[id].Running = false })
			e.fs.wipe()
			return backend.ExecResult{ExitCode: 1}, nil
		}
	case len(o.Cmd) > 2 && o.Cmd[2] == secretsSetup:
		gate := e.reach("injection")
		if gate != nil && e.dropped() {
			return backend.ExecResult{}, errDropped
		}
		if err := waitCall(ctx, gate); err != nil {
			return backend.ExecResult{}, err
		}
	case len(o.Cmd) > 2 && o.Cmd[2] == secretsWrite:
		if err := waitCall(ctx, e.reach("write")); err != nil {
			return backend.ExecResult{}, err
		}
	case len(o.Cmd) > 2 && o.Cmd[2] == secretUseSweep && o.Cmd[len(o.Cmd)-1] == "0":
		if err := waitCall(ctx, e.reach("sweep")); err != nil {
			return backend.ExecResult{}, err
		}
		e.smu.Lock()
		delete(e.disk, o.Cmd[4])
		e.smu.Unlock()
	}
	return e.fs.exec(ctx, o)
}

func (e *stepEngine) ResolveSecrets(ctx context.Context, link string, req model.SecretResolveRequest) (model.SecretResolveResponse, error) {
	if err := waitCall(ctx, e.reach("relay")); err != nil {
		return model.SecretResolveResponse{}, err
	}
	return (&fakeResolver{}).ResolveSecrets(ctx, link, req)
}

func (e *stepEngine) UseSecret(context.Context, string, model.SecretUseResolveRequest) (model.SecretUseResolveResponse, error) {
	return model.SecretUseResolveResponse{}, errors.New("not here")
}

func (e *stepEngine) runner(t *testing.T, home string) *Runner {
	t.Helper()
	return newEngineTestRunner(t, home, twoEngines(nil, e), Config{Secrets: e})
}

const stepFile = "/tmp/knoll-secret-db"

// stepDen makes a den for op with a secret file that has a deadline. secrets: it also has attached secrets. A start of a
// temporary den needs a container that runs: the den is in the state error then.
func (e *stepEngine) stepDen(t *testing.T, r *Runner, op string, temporary, secrets bool) model.Den {
	t.Helper()
	ctx := linkedCtx()
	req := model.CreateDenRequest{Kind: model.KindShell, Name: "dev", DeleteOnStop: temporary}
	if secrets {
		req.Secrets = secretRefs()
	}
	b, err := r.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	waitFor(t, "the end of the creation", func() bool { return !r.isCreating(b.ID) })
	switch {
	case op == "start" && temporary:
		err = r.store.SetState(ctx, b.ID, model.StateError, msgTestNotReady)
	case op == "start":
		_, err = r.Stop(ctx, b.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	e.smu.Lock()
	e.disk[stepFile] = true
	e.smu.Unlock()
	if err := r.store.PutSecretFile(ctx, store.SecretFile{DenID: b.ID, Path: stepFile, Inode: "1", DeleteAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	e.takeCalls()
	return b
}

func callOp(r *Runner, ctx context.Context, op, id string) error {
	switch op {
	case "start":
		_, err := r.Start(ctx, id)
		return err
	case "restart":
		_, err := r.Restart(ctx, id)
		return err
	case "stop":
		_, err := r.Stop(ctx, id)
		return err
	}
	return r.Delete(ctx, id)
}

func async(call func() error) chan error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	return done
}

// waitsForLock waits until a stop or a delete of den id waits for the lock.
func waitsForLock(t *testing.T, r *Runner, id string) {
	t.Helper()
	waitFor(t, "a stop or a delete that waits", func() bool {
		l := r.denLock(id)
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.waits) > 0
	})
}

// startWaits reports whether a start or a restart of den id can be ended now.
func startWaits(r *Runner, id string) bool {
	l := r.denLock(id)
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ends) == 1
}

// wantEnded checks the 409 of a start or restart that a stop or a delete ended.
func wantEnded(t *testing.T, op, by string, err error) {
	t.Helper()
	if want := fmt.Sprintf("The %s of den dev ended, because a %s came", op, by); Code(err) != model.ErrConflict || err.Error() != want {
		t.Errorf("%s: %v (%s), want %q", op, err, Code(err), want)
	}
}

// wantDen checks everything that Knoll and the engine have of the only den, now and after a restart of Knoll. state "":
// the den is gone.
func (e *stepEngine) wantDen(t *testing.T, r *Runner, id string, state model.DenState) {
	t.Helper()
	ctx := context.Background()
	e.late.Wait()
	for _, when := range []string{"at the end", "after a restart of Knoll"} {
		r.sweepDeleteOnStop(ctx)
		if state == "" {
			waitFor(t, "the end of the late containers", func() bool { return lateRows(t, r) == 0 && e.count() == 0 })
		}
		dens, err := r.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conts, vols, files := 1, 1, pendingFiles(t, r, id)
		if state == "" {
			conts, vols = 0, 0
			if len(dens) != 0 || len(files) != 0 {
				t.Fatalf("%s: dens %+v, secret files %v", when, dens, files)
			}
		} else {
			if len(dens) != 1 || dens[0].ID != id || dens[0].State != state || state != model.StateError && dens[0].Error != "" {
				t.Fatalf("%s: dens %+v, want %s", when, dens, state)
			}
			if rec := stored(t, r, id); rec.State != state {
				t.Fatalf("%s: knoll.db has %s %q, want %s", when, rec.State, rec.Error, state)
			}
			c := denContainer(e.fakeBackend, id)
			if c == nil || c.Running != (state != model.StateStopped) {
				t.Fatalf("%s: container %+v, want the state %s", when, c, state)
			}
			if _, injected := e.fs.snapshot(); c.Running && len(dens[0].Secrets) > 0 && !injected {
				t.Fatalf("%s: the container runs without its secrets", when)
			}
			e.smu.Lock()
			onDisk := e.disk[stepFile]
			e.smu.Unlock()
			if onDisk != (len(files) == 1) {
				t.Fatalf("%s: the secret file is there: %v, and Knoll knows %v", when, onDisk, files)
			}
		}
		if got, want := leftIn(e.fakeBackend), fmt.Sprintf("%d containers, %d volumes", conts, vols); got != want {
			t.Fatalf("%s: %s, want %s", when, got, want)
		}
		r.Close()
		r = e.runner(t, r.cfg.Home)
	}
}

// A stop and a delete at each step of a start and a restart. The start or restart ends, the stop or the delete does its
// work, and nothing is left over.
func TestStopAndDeleteAtEachStepOfAStart(t *testing.T) {
	noSweep(t)
	shortLate(t)
	steps := map[string][]string{"start": {"relay", "start", "injection", "ready"}, "restart": {"relay", "stop", "start", "injection", "ready"}}
	engineStep := map[string]bool{"stop": true, "start": true} // the engine can finish it after a cancel
	for op, at := range steps {
		for _, step := range at {
			for _, by := range []string{"stop", "delete"} {
				for _, temporary := range []bool{false, true} {
					for _, secrets := range []bool{true, false} {
						if !secrets && (step == "relay" || step == "injection") {
							continue
						}
						t.Run(fmt.Sprintf("%s of a den, temporary %v, secrets %v, %s at %s", op, temporary, secrets, by, step), func(t *testing.T) {
							ctx := linkedCtx()
							e := newStepEngine()
							r := e.runner(t, tempHome(t))
							b := e.stepDen(t, r, op, temporary, secrets)
							in, open := e.pause(step)
							defer open()
							opEnd := async(func() error { return callOp(r, ctx, op, b.ID) })
							within(t, "the step "+step, in)
							var got model.Den
							byEnd := async(func() (err error) {
								if by == "stop" {
									got, err = r.Stop(ctx, b.ID)
									return err
								}
								return r.Delete(ctx, b.ID)
							})
							if engineStep[step] {
								waitsForLock(t, r, b.ID)
								select {
								case err := <-byEnd:
									t.Fatalf("the %s did not wait for the engine: %v", by, err)
								default:
								}
								open()
							}
							wantEnded(t, op, by, within(t, "the end of the "+op, opEnd))
							if err := within(t, "the end of the "+by, byEnd); err != nil {
								t.Fatalf("%s: %v", by, err)
							}
							open()
							if by == "stop" && (got.State != model.StateStopped || got.Deleted != temporary) {
								t.Errorf("stop answers %s, deleted %v", got.State, got.Deleted)
							}
							r.act.Flush()
							page, err := r.act.Query(ctx, b.ID, activity.Query{Groups: []string{model.ActivityGroupLifecycle}})
							if err != nil {
								t.Fatal(err)
							}
							if slices.ContainsFunc(page.Events, func(ev model.ActivityEvent) bool { return ev.Action == "den.delete" }) {
								t.Errorf("the den was also deleted by itself: %+v", page.Events) // the API writes the entry of the call
							}
							want := model.StateStopped
							if temporary || by == "delete" {
								want = ""
							}
							e.wantDen(t, r, b.ID, want)
						})
					}
				}
			}
		}
	}
}

// A delete at each step of a creation. The engine finishes each call after that, and nothing is left over.
func TestDeleteAtEachStepOfACreation(t *testing.T) {
	noSweep(t)
	shortLate(t)
	for _, step := range []string{"pull", "create", "relay", "start", "injection", "ready"} {
		for _, temporary := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, temporary %v", step, temporary), func(t *testing.T) {
				ctx := linkedCtx()
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				in, open := e.pause(step)
				defer open()
				req := model.CreateDenRequest{Kind: model.KindShell, Name: "dev", DeleteOnStop: temporary, Secrets: secretRefs()}
				if step == "pull" {
					req.Image = "example/dev:1"
				}
				b, err := r.Create(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				within(t, "the step "+step, in)
				if err := within(t, "the delete", async(func() error { return r.Delete(ctx, b.ID) })); err != nil {
					t.Fatal(err)
				}
				open()
				e.wantDen(t, r, b.ID, "")
			})
		}
	}
}

func shortStopWait(t *testing.T) {
	t.Helper()
	old := stopWait
	stopWait = 50 * time.Millisecond
	t.Cleanup(func() { stopWait = old })
}

// A step that the engine does not end: the stop or the delete answers 409 and changes nothing, and the start goes on.
func TestStopWhenAStepDoesNotEnd(t *testing.T) {
	for op, steps := range map[string][]string{"start": {"start"}, "restart": {"stop", "start"}} {
		for _, step := range steps {
			for _, by := range []string{"stop", "delete"} {
				t.Run(fmt.Sprintf("%s at the %s of a %s", by, step, op), func(t *testing.T) {
					shortStopWait(t)
					ctx := linkedCtx()
					e := newStepEngine()
					r := e.runner(t, tempHome(t))
					b := e.stepDen(t, r, op, false, true)
					in, open := e.pause(step)
					defer open()
					opEnd := async(func() error { return callOp(r, ctx, op, b.ID) })
					within(t, "the step "+step, in)
					err := within(t, by, async(func() error { return callOp(r, ctx, by, b.ID) }))
					if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), step+"s its container") || !strings.Contains(err.Error(), "den dev") {
						t.Fatalf("%s: %v", by, err)
					}
					open()
					if err := within(t, "the end of the "+op, opEnd); err != nil {
						t.Fatalf("the refused %s ended the %s: %v", by, op, err)
					}
					e.wantDen(t, r, b.ID, model.StateRunning)
				})
			}
		}
	}
	// The dens of a removed link have no caller that tries again.
	t.Run("the delete of a removed link waits", func(t *testing.T) {
		shortStopWait(t)
		shortLate(t)
		ctx := linkedCtx()
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", false, true)
		in, open := e.pause("start")
		defer open()
		opEnd := async(func() error { return callOp(r, ctx, "restart", b.ID) })
		within(t, "the start", in)
		del := async(func() error { return r.Delete(WithReachableOnly(ctx), b.ID) })
		waitsForLock(t, r, b.ID)
		time.Sleep(2 * stopWait)
		open()
		wantEnded(t, "restart", "delete", within(t, "the end of the restart", opEnd))
		if err := within(t, "the delete", del); err != nil {
			t.Fatal(err)
		}
		e.wantDen(t, r, b.ID, "")
	})
}

// Knoll gave up a start call, and the engine finishes it later. A stop never says "stopped" before that.
func TestStopWaitsForAStartThatKnollGaveUp(t *testing.T) {
	for _, op := range []string{"start", "restart"} {
		t.Run(op, func(t *testing.T) {
			shortStopWait(t)
			limit := restartStartLimit
			restartStartLimit = 50 * time.Millisecond
			t.Cleanup(func() { restartStartLimit = limit })
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, op, false, false)
			in, open := e.pause("start")
			defer open()
			ctx, cancel := context.WithCancel(linkedCtx())
			defer cancel()
			opEnd := async(func() error { return callOp(r, ctx, op, b.ID) })
			within(t, "the start", in)
			if op == "start" {
				cancel() // the caller goes away. A restart has its own limit
			}
			if err := within(t, "the end of the "+op, opEnd); err == nil {
				t.Fatal("the call has no error")
			}
			if den, err := r.Stop(linkedCtx(), b.ID); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "still starts the container") {
				t.Fatalf("stop: %s, %v", den.State, err)
			}
			stop := async(func() error { return callOp(r, linkedCtx(), "stop", b.ID) })
			open()
			for err := within(t, "the stop", stop); err != nil; err = callOp(r, linkedCtx(), "stop", b.ID) {
				if Code(err) != model.ErrConflict {
					t.Fatal(err)
				}
			}
			e.wantDen(t, r, b.ID, model.StateStopped)
		})
	}
}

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
