package runner

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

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
