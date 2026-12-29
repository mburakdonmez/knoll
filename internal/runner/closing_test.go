package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// closingRunner starts a runner on f whose Close waits for a job, as for an image load that the engine finishes. The
// job queue outlives the runner, as in knoll serve.
type closingRunner struct {
	*Runner
	free, closed chan struct{}
}

func newClosingRunner(t *testing.T, f *fakeBackend) *closingRunner {
	t.Helper()
	q := jobs.New("node")
	t.Cleanup(q.Close)
	r, err := newRunner(context.Background(), Config{Home: tempHome(t), MetricsOff: true, Jobs: q}, fakeDeps(f, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	c := &closingRunner{Runner: r, free: make(chan struct{}), closed: make(chan struct{})}
	in := make(chan struct{})
	if _, err := r.enqueue(jobs.Spec{Kind: model.JobImageLoad, Title: "load", Engine: model.EngineDocker, Run: func(ctx context.Context, _ func(*model.Progress)) error {
		close(in)
		<-c.free
		return ctx.Err()
	}}); err != nil {
		t.Fatal(err)
	}
	within(t, "the job", in)
	return c
}

// closes starts Close. It waits for the job then, and the info of the engine is too old.
func (c *closingRunner) closes(t *testing.T) {
	t.Helper()
	go func() { c.Close(); close(c.closed) }()
	waitFor(t, "the close", c.Closed)
	expireInfo(c.Runner)
}

func (c *closingRunner) end(t *testing.T) {
	t.Helper()
	close(c.free)
	within(t, "the end of Close", c.closed)
}

// The settings change while a delete waits for a stop of its den. The engine is healthy: the delete ends there.
func TestDeleteWhileTheRunnerCloses(t *testing.T) {
	ctx := context.Background()
	f := seedImages(newFake())
	r := newClosingRunner(t, f)
	b := denIn(t, r.Runner, "dev", "")
	block := make(chan struct{})
	f.mu.Lock()
	f.stopBlock = block
	f.mu.Unlock()
	stopped, deleted := make(chan error, 1), make(chan error, 1)
	go func() { _, err := r.Stop(ctx, b.ID); stopped <- err }()
	waitFor(t, "the stop", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return slices.Contains(f.calls, "stop") })
	go func() { deleted <- r.Delete(ctx, b.ID) }()
	r.closes(t)
	close(block)
	if err := within(t, "the stop", stopped); err != nil {
		t.Errorf("stop = %v", err)
	}
	if err := within(t, "the delete", deleted); err != nil || !isGone(r.Runner, b.ID) || f.count() != 0 {
		t.Errorf("delete = %v, record gone %v, containers %d", err, isGone(r.Runner, b.ID), f.count())
	}
	r.end(t)
}

// The clean-up of a clone that Close cancels needs the engine too.
func TestCloneCleanupWhileTheRunnerCloses(t *testing.T) {
	ctx := context.Background()
	r := newClosingRunner(t, cloneFake())
	b := denIn(t, r.Runner, "dev", "")
	r.closes(t)
	id := newID()
	d := cloneData{SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker}
	if err := r.store.PutClone(ctx, store.Clone{ID: id, SourceID: b.ID, Direction: store.CloneLocal, Phase: phaseStarted, Data: mustJSON(t, d)}); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverCloneID(ctx, id); err != nil {
		t.Errorf("the clean-up = %v", err)
	}
	r.end(t)
}

// Only a proof that the engine is away forgets a den.
func TestOnlyAProofForgets(t *testing.T) {
	ctx := context.Background()
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(seedImages(newFake()), nil, nil), Config{})
	b := denIn(t, r, "dev", "")
	for _, err := range []error{errClosing, ErrClosed, context.Canceled, errNoAnswer, errReplaced, errors.New("unknown"), engineNotReady(model.EngineDocker, "no proof")} {
		for _, forced := range []bool{false, true} {
			if got := r.forgetUnreachable(ctx, stored(t, r, b.ID), err, forced, false); got == nil || isGone(r, b.ID) {
				t.Fatalf("%v (forced %v): the den is gone, %v", err, forced, got)
			}
		}
	}
}

// The settings change while a gVisor job waits for Docker. The old config comes back, and Close waits for Docker only.
func TestCloseDuringARestartOfDocker(t *testing.T) {
	x := newOrbFixture(t, userDockerJSON)
	x.r.Close()
	q := jobs.New("node")
	t.Cleanup(q.Close)
	r, err := newRunner(context.Background(), Config{Home: tempHome(t), MetricsOff: true, Jobs: q}, x.r.deps)
	if err != nil {
		t.Fatal(err)
	}
	x.r = r
	x.docker(t)
	x.mu.Lock()
	x.down = 500 * time.Millisecond
	x.mu.Unlock()
	if _, err := r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionAddGVisor}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the restart", func() bool { return x.restartCount() == 1 })
	mustInTime(t, "Close", func(context.Context) error { return r.Close() })
	if got, err := os.ReadFile(x.cfg); err != nil || string(got) != userDockerJSON || x.restartCount() != 2 {
		t.Errorf("restarts %d, config %s, %v", x.restartCount(), got, err)
	}
}

// knoll serve ends the job queue before the runner. A load in an engine that does not answer ends soon also then.
func TestStopDuringALoadInASilentEngine(t *testing.T) {
	shortLimits(t, time.Minute)
	h := newHang()
	t.Cleanup(h.answer)
	h.imageBlock, h.imageWaiting = make(chan struct{}), make(chan string, 1)
	q := jobs.New("node")
	r, err := newRunner(context.Background(), Config{Home: tempHome(t), MetricsOff: true, Jobs: q}, hangDeps(h, secondEngine()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	im := releaseImage{File: "x.tar"}
	p := r.img.tarballPath(im)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(images.Tag(string(model.KindShell))+"\ndata"), 0o600)); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.images = map[string]bool{}
	h.mu.Unlock()
	waitEngine(t, r, model.EngineDocker)
	if _, err := r.enqueue(jobs.Spec{Kind: model.JobImageLoad, Title: "load", Engine: model.EngineDocker, Run: r.jobRun(func(ctx context.Context, rep func(*model.Progress)) error {
		return r.img.runLoad(ctx, model.EngineDocker, model.KindShell, im, rep)
	})}); err != nil {
		t.Fatal(err)
	}
	within(t, "the load", h.imageWaiting)
	h.hang()
	mustInTime(t, "the stop of Knoll", func(context.Context) error {
		r.CloseSoon()
		q.Close()
		return r.Close()
	})
}

// A container does not answer, and a creation saved its record a moment ago. No later look compares all dens again:
// it would read this creation as interrupted.
func TestNoSecondCompareForOneContainer(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	ctx := context.Background()
	h := newHang()
	t.Cleanup(h.answer)
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
	good := denIn(t, r, "good", model.EngineDocker)
	missContainer(t, r, h, good.ID)
	id := newID()
	if err := r.store.Insert(ctx, store.Record{Den: model.Den{ID: id, Name: "fresh", Kind: model.KindShell, Engine: model.EngineDocker,
		State: model.StateCreating, Image: "x"}, HomeEngine: homeNone}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		expireInfo(r)
		listed(t, r, good.ID)
		if rec := stored(t, r, id); rec.State != model.StateCreating {
			t.Fatalf("look %d: %s %q", i+1, rec.State, rec.Error)
		}
	}
}

// missContainer makes a container that Knoll does not know and that does not answer its inspect. The other calls work.
func missContainer(t *testing.T, r *Runner, h *hangBackend, good string) (id string) {
	t.Helper()
	bad := denIn(t, r, "bad", model.EngineDocker)
	h.hang()
	expireInfo(r)
	waitSilent(t, r, good)
	if err := r.Forget(context.Background(), bad.ID); err != nil {
		t.Fatal(err)
	}
	h.hmu.Lock()
	h.hangs["inspect"] = make(chan struct{})
	close(h.hangs[""])
	delete(h.hangs, "")
	h.hmu.Unlock()
	waitFor(t, "the den that works", func() bool { return listed(t, r, good).State == model.StateRunning })
	return bad.ID
}

// An action of the manager ended. The first delete after it goes by the state of now, not by the last look.
func TestDeleteAfterTheEndOfAStop(t *testing.T) {
	ctx := context.Background()
	m, _, r, b := actRunner(t, tempHome(t))
	m.set(model.EngineStopping, model.EngineStopped, true)
	expireInfo(r)
	if got := listed(t, r, b.ID); got.Error != "The Built-in (gVisor) runtime is not running." {
		t.Fatalf("the den shows %q", got.Error)
	}
	m.finish()
	if err := r.Delete(ctx, b.ID); err != nil || !isGone(r, b.ID) {
		t.Errorf("delete = %v", err)
	}
}

// endlessLoad is an engine that answers each call, but never ends an image load. The load takes the whole upload, and
// it ends only when the client goes away.
type endlessLoad struct {
	*fakeBackend
	loading, free chan struct{}
}

func (e *endlessLoad) LoadImage(ctx context.Context, archive io.Reader, _ func(backend.ImageProgress)) error {
	if _, err := io.Copy(io.Discard, archive); err != nil {
		return err
	}
	e.mu.Lock()
	e.images[images.Tag(string(model.KindShell))] = true
	e.mu.Unlock()
	close(e.loading)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-e.free:
		return nil
	}
}

// closeWays are the two ways to close a runner: knoll serve ends the job queue first when it stops.
var closeWays = map[string]func(q *jobs.Queue, r *Runner) error{
	"change of the settings": func(_ *jobs.Queue, r *Runner) error { return r.Close() },
	"stop of Knoll":          func(q *jobs.Queue, r *Runner) error { r.CloseSoon(); q.Close(); return r.Close() },
}

// Close waits a limited time for a load that the engine never ends. Then it leaves the load to the engine (#121).
func TestCloseLeavesAnEndlessLoad(t *testing.T) {
	for name, closes := range closeWays {
		t.Run(name, func(t *testing.T) {
			shortLimits(t, time.Minute)
			setFor(t, &cleanupTimeout, 500*time.Millisecond)
			logs := captureLog(t)
			fx := newReleaseFixture(t)
			e := &endlessLoad{fakeBackend: newFake(), loading: make(chan struct{}), free: make(chan struct{})}
			d := hangDeps(e, secondEngine())
			d.release = fx.source
			q := jobs.New("node")
			t.Cleanup(q.Close)
			r := newEngineTestRunner(t, tempHome(t), d, Config{Version: testRelease, Jobs: q})
			t.Cleanup(func() { close(e.free) }) // before the clean-ups above, for a Close that waits
			waitEngine(t, r, model.EngineDocker)
			prepareOn(t, r, model.EngineDocker, model.KindShell, "")
			load := imageJob(t, r, model.EngineDocker, model.JobImageLoad).ID
			within(t, "the load", e.loading)
			start := time.Now()
			mustInTime(t, name, func(context.Context) error { return closes(q, r) })
			if took := time.Since(start); took < cleanupTimeout {
				t.Errorf("Close left the load after %s", took)
			}
			if j, _ := q.Get(load); j.State != model.JobCanceled {
				t.Errorf("the load is %s: %s", j.State, j.Error)
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			if !e.images[images.Tag(string(model.KindShell))] {
				t.Error("Close undid a load that the engine still works on")
			}
			if n := strings.Count(logs.String(), "leaves an image load to the engine"); n != 1 {
				t.Errorf("%d lines in the log about the load", n)
			}
			if ref := images.Tag(string(model.KindShell)); !strings.Contains(logs.String(), "image="+ref) {
				t.Errorf("the log does not name the image %s: %s", ref, logs)
			}
			if s := logs.String(); strings.Contains(s, "cancel job at close") {
				t.Errorf("a second line about the load: %s", s)
			}
		})
	}
}

// A load that ends inside the limit is undone, as after a cancel by the user.
func TestCloseUndoesALoadThatEnds(t *testing.T) {
	for name, closes := range closeWays {
		t.Run(name, func(t *testing.T) {
			fx := newReleaseFixture(t)
			q := jobs.New("node")
			t.Cleanup(q.Close)
			f := newFake()
			f.loadDelay, f.imageWaiting = 200*time.Millisecond, make(chan string, 1)
			d := fakeDeps(f, nil, nil)
			d.release = fx.source
			r := newEngineTestRunner(t, tempHome(t), d, Config{Version: testRelease, Jobs: q})
			prepareOn(t, r, model.EngineDocker, model.KindShell, "")
			within(t, "the load", f.imageWaiting)
			mustInTime(t, name, func(context.Context) error { return closes(q, r) })
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.images[images.Tag(string(model.KindShell))] || len(f.untagged) != 0 {
				t.Errorf("the load left %v %v", f.images, f.untagged)
			}
		})
	}
}

// hangRemoval is an engine that answers, but does not end the removal of an image.
type hangRemoval struct{ *fakeBackend }

func (h hangRemoval) RemoveImage(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func (h hangRemoval) RemoveImageID(ctx context.Context, _ string) error {
	return h.RemoveImage(ctx, "")
}

// The undo of a load that ends during a close has the rest of the limit of the close, not a limit of its own.
func TestCloseHasOneLimitForALoadAndItsUndo(t *testing.T) {
	loads := map[string]func(t *testing.T, r *Runner){
		"image": func(t *testing.T, r *Runner) { prepareOn(t, r, model.EngineDocker, model.KindShell, "") },
		"clone": func(t *testing.T, r *Runner) {
			src := denIn(t, r, "dev", model.EngineBuiltin)
			waitState(t, r, src.ID, model.StateRunning)
			if _, err := r.Clone(context.Background(), src.ID, model.CloneRequest{Engine: model.EngineDocker, Isolation: model.RuntimeRunc}); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, closes := range closeWays {
		for what, load := range loads {
			t.Run(what+", "+name, func(t *testing.T) {
				shortLimits(t, time.Minute)
				setFor(t, &cleanupTimeout, 2*time.Second)
				f, loading := newFake(), make(chan struct{}, 1)
				f.loadGate = func() func() {
					return func() { loading <- struct{}{}; time.Sleep(1500 * time.Millisecond) } // the engine ends the load late
				}
				d := hangDeps(hangRemoval{f}, cloneFake())
				d.release = newReleaseFixture(t).source
				q := jobs.New("node")
				t.Cleanup(q.Close)
				r := newEngineTestRunner(t, tempHome(t), d, Config{Version: testRelease, Jobs: q})
				waitEngine(t, r, model.EngineDocker)
				load(t, r)
				within(t, "the load", loading)
				start := time.Now()
				mustInTime(t, name, func(context.Context) error { return closes(q, r) })
				if took := time.Since(start); took > 3*time.Second {
					t.Errorf("Close took %s with a limit of %s", took, cleanupTimeout)
				}
			})
		}
	}
}

// obeysContext is an engine whose calls fail when their context ended, as those of the client of a real engine.
type obeysContext struct{ *fakeBackend }

func (o obeysContext) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return o.fakeBackend.List(ctx, labels)
}

func (o obeysContext) AllImages(ctx context.Context) ([]backend.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return o.fakeBackend.AllImages(ctx)
}

func (o obeysContext) RemoveImageID(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return o.fakeBackend.RemoveImageID(ctx, id)
}

// A load that does not end does not take the time of the undo of a build on the other engine.
func TestCloseUndoesABuildNextToAnEndlessLoad(t *testing.T) {
	for name, closes := range closeWays {
		t.Run(name, func(t *testing.T) {
			shortLimits(t, time.Minute)
			setFor(t, &cleanupTimeout, 500*time.Millisecond)
			e := &endlessLoad{fakeBackend: newFake(), loading: make(chan struct{}), free: make(chan struct{})}
			f := newFake()
			f.buildMakes = []string{layer1}
			d := hangDeps(e, f)
			dial := d.dial
			d.dial = func(host string) (backend.Backend, error) {
				if host == fakeBuiltinHost {
					return obeysContext{f}, nil
				}
				return dial(host)
			}
			d.release = newReleaseFixture(t).source
			q := jobs.New("node")
			t.Cleanup(q.Close)
			r := newEngineTestRunner(t, tempHome(t), d, Config{Version: testRelease, Jobs: q})
			t.Cleanup(func() { close(e.free) }) // before the clean-ups above, for a Close that waits
			waitEngine(t, r, model.EngineDocker)
			waitEngine(t, r, model.EngineBuiltin)
			prepareOn(t, r, model.EngineDocker, model.KindShell, "")
			within(t, "the load", e.loading)
			blockHeavy(t, r, f, model.EngineBuiltin) // the build of the desktop image, after the load
			mustInTime(t, name, func(context.Context) error { return closes(q, r) })
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.untagged) != 0 {
				t.Errorf("the build left %v", f.untagged)
			}
		})
	}
}
