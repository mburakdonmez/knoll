package runner

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// The jobs of one image on two engines, and an old and a new job, share the file of the image (#112).

// imageJob is the active job of kind for the shell image on engine, or its newest one.
func imageJob(t *testing.T, r *Runner, engine, kind string) model.Job {
	t.Helper()
	var out model.Job
	for _, j := range r.Jobs().List() { // running, queued, then the finished ones, newest first
		if j.Engine == engine && j.Kind == kind && j.Target == string(model.KindShell) {
			out = j
			break
		}
	}
	if out.ID == "" {
		t.Fatalf("no %s job on %s in %+v", kind, engine, r.Jobs().List())
	}
	return out
}

func prepareOn(t *testing.T, r *Runner, engine string, kind model.DenKind, source string) {
	t.Helper()
	if _, err := r.ImageAction(context.Background(), kind, model.ImageActionRequest{Engine: engine, Action: model.ImageActionPrepare, Source: source}); err != nil {
		t.Fatal(err)
	}
}

// blockHeavy starts a build of the desktop image that holds up the loads of engine until free.
func blockHeavy(t *testing.T, r *Runner, f *fakeBackend, engine string) (free func()) {
	t.Helper()
	block, waiting := make(chan struct{}), make(chan string, 1)
	f.mu.Lock()
	f.imageBlock, f.imageWaiting = block, waiting
	f.mu.Unlock()
	prepareOn(t, r, engine, model.KindDesktop, model.ImageSourceBuild)
	within(t, "the build", waiting)
	return func() {
		f.mu.Lock()
		f.imageBlock, f.imageWaiting = nil, nil
		f.mu.Unlock()
		close(block)
	}
}

func shellFile(r *Runner) string { return filepath.Join(r.cfg.Home, "images", tarballName("shell")) }

func wantFile(t *testing.T, when, path string, want bool) {
	t.Helper()
	if fileExists(path) != want {
		t.Errorf("%s: the file %s is there: %v, want %v", when, filepath.Base(path), !want, want)
	}
}

func wantDone(t *testing.T, r *Runner, id string) {
	t.Helper()
	if j := waitJob(t, r, id); j.State != model.JobDone {
		t.Errorf("job %s of %s is %s: %s", j.Kind, j.Engine, j.State, j.Error)
	}
}

// retryRefused is a retry of an old job while a newer one does its work. The old code took it: then the user cancels it.
func retryRefused(t *testing.T, r *Runner, id string) {
	t.Helper()
	_, err := r.Jobs().Retry(id)
	var e *jobs.Error
	if !errors.As(err, &e) || e.HTTPStatus() != http.StatusConflict {
		t.Errorf("retry of the old job = %v, want a conflict", err)
	}
	if err == nil {
		if _, err := r.Jobs().Cancel(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOldLoadKeepsTheFileOfANewOne(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "same runner"
		if restart {
			name = "after a change of the settings"
		}
		t.Run(name, func(t *testing.T) {
			fx := newReleaseFixture(t)
			q := jobs.New("node")
			t.Cleanup(q.Close)
			f := newFake()
			d := fakeDeps(f, nil, nil)
			d.release = fx.source
			home := tempHome(t)
			r := newEngineTestRunner(t, home, d, Config{Version: testRelease, Jobs: q})
			free := blockHeavy(t, r, f, model.EngineDocker)
			prepareOn(t, r, model.EngineDocker, model.KindShell, "")
			wantDone(t, r, imageJob(t, r, model.EngineDocker, model.JobImageDownload).ID)
			old := imageJob(t, r, model.EngineDocker, model.JobImageLoad).ID
			if _, err := q.Cancel(context.Background(), old); err != nil {
				t.Fatal(err)
			}
			wantFile(t, "after the cancel", shellFile(r), false)
			if restart {
				free()
				r.Close()
				r = newEngineTestRunner(t, home, d, Config{Version: testRelease, Jobs: q})
				f.mu.Lock()
				f.images = map[string]bool{}
				f.mu.Unlock()
				free = blockHeavy(t, r, f, model.EngineDocker)
			}
			prepareOn(t, r, model.EngineDocker, model.KindShell, "")
			wantDone(t, r, imageJob(t, r, model.EngineDocker, model.JobImageDownload).ID)
			load := imageJob(t, r, model.EngineDocker, model.JobImageLoad).ID
			retryRefused(t, r, old)
			wantFile(t, "after the retry of the old job", shellFile(r), true)
			free()
			wantDone(t, r, load)
			wantFile(t, "after the load", shellFile(r), false)
		})
	}
}

// releaseEngines is a runner with Docker and the built-in engine, which both need the shell image of the release.
func releaseEngines(t *testing.T, fx *releaseFixture) (r *Runner, dockerBE, builtinBE *fakeBackend) {
	t.Helper()
	dockerBE, builtinBE = newFake(), newFake()
	d := fakeDeps(dockerBE, builtinBE, &fakeEngine{status: model.EngineRunning})
	d.release = fx.source
	r = newEngineTestRunner(t, tempHome(t), d, Config{Version: testRelease})
	waitEngine(t, r, model.EngineDocker)
	waitEngine(t, r, model.EngineBuiltin)
	return r, dockerBE, builtinBE
}

func TestTwoEnginesLoadOneFile(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		name := "one load ends"
		if cancel {
			name = "one load is canceled"
		}
		t.Run(name, func(t *testing.T) {
			r, f, _ := releaseEngines(t, newReleaseFixture(t))
			free := blockHeavy(t, r, f, model.EngineDocker)
			prepareOn(t, r, model.EngineDocker, model.KindShell, "")
			wantDone(t, r, imageJob(t, r, model.EngineDocker, model.JobImageDownload).ID)
			waits := imageJob(t, r, model.EngineDocker, model.JobImageLoad).ID
			if cancel {
				release := holdBuiltin(t, r)
				prepareOn(t, r, model.EngineBuiltin, model.KindShell, "")
				wantDone(t, r, imageJob(t, r, model.EngineBuiltin, model.JobImageDownload).ID)
				other := imageJob(t, r, model.EngineBuiltin, model.JobImageLoad).ID
				if _, err := r.Jobs().Cancel(context.Background(), other); err != nil {
					t.Fatal(err)
				}
				close(release)
			} else {
				prepareOn(t, r, model.EngineBuiltin, model.KindShell, "")
				wantDone(t, r, imageJob(t, r, model.EngineBuiltin, model.JobImageLoad).ID)
			}
			wantFile(t, "while the other load waits", shellFile(r), true)
			free()
			wantDone(t, r, waits)
			wantFile(t, "after the last load", shellFile(r), false)
		})
	}
}

// holdBuiltin holds up the heavy jobs of the built-in engine with a job until the channel closes.
func holdBuiltin(t *testing.T, r *Runner) chan struct{} {
	t.Helper()
	in, free := make(chan struct{}), make(chan struct{})
	if _, err := r.enqueue(jobs.Spec{Kind: model.JobImageBuild, Title: "build", Engine: model.EngineBuiltin, Heavy: true,
		Run: func(context.Context, func(*model.Progress)) error { close(in); <-free; return nil }}); err != nil {
		t.Fatal(err)
	}
	within(t, "the job", in)
	return free
}

// Two downloads never write one file at the same time. The second one goes on where a canceled one stopped.
func TestTwoEnginesDownloadOneFile(t *testing.T) {
	fx := newReleaseFixture(t)
	fx.gate = make(chan struct{})
	r, _, _ := releaseEngines(t, fx)
	prepareOn(t, r, model.EngineDocker, model.KindShell, "")
	first := imageJob(t, r, model.EngineDocker, model.JobImageDownload).ID
	part := shellFile(r) + ".part"
	waitFor(t, "a part of the file", func() bool {
		j, _ := r.Jobs().Get(first)
		return j.Progress != nil && j.Progress.BytesDone > 0
	})
	prepareOn(t, r, model.EngineBuiltin, model.KindShell, "")
	second := imageJob(t, r, model.EngineBuiltin, model.JobImageDownload)
	if second.State != model.JobQueued {
		t.Errorf("the second download is %s while the first one writes the file", second.State)
	}
	if err := r.img.cancel(context.Background(), model.EngineDocker, model.KindShell); err != nil {
		t.Fatal(err)
	}
	fx.openGate()
	wantDone(t, r, second.ID)
	wantDone(t, r, imageJob(t, r, model.EngineBuiltin, model.JobImageLoad).ID)
	if !slices.ContainsFunc(fx.rangeRequests(), func(s string) bool { return s != "bytes=0-" }) {
		t.Errorf("the second download started again from zero: %v", fx.rangeRequests())
	}
	wantFile(t, "after the load", part, false)
	wantFile(t, "after the load", shellFile(r), false)
}

// failingLoad is an engine whose first image load fails.
type failingLoad struct {
	*fakeBackend
	failed atomic.Bool
}

func (f *failingLoad) LoadImage(ctx context.Context, archive io.Reader, progress func(backend.ImageProgress)) error {
	if f.failed.CompareAndSwap(false, true) {
		return errors.New("the disk is full")
	}
	return f.fakeBackend.LoadImage(ctx, archive, progress)
}

// The file of a load that ended can be gone: a cancel deletes it, and the good load of another engine too. A retry of the
// load downloads it again.
func TestRetryOfALoadWithoutItsFile(t *testing.T) {
	retry := func(t *testing.T, r *Runner, load string) {
		t.Helper()
		wantFile(t, "before the retry", shellFile(r), false)
		if _, err := r.Jobs().Retry(load); err != nil {
			t.Fatal(err)
		}
		wantDone(t, r, load)
		wantFile(t, "after the retry", shellFile(r), false)
	}
	t.Run("canceled", func(t *testing.T) {
		r, f, _ := releaseEngines(t, newReleaseFixture(t))
		free := blockHeavy(t, r, f, model.EngineDocker)
		prepareOn(t, r, model.EngineDocker, model.KindShell, "")
		wantDone(t, r, imageJob(t, r, model.EngineDocker, model.JobImageDownload).ID)
		load := imageJob(t, r, model.EngineDocker, model.JobImageLoad).ID
		if _, err := r.Jobs().Cancel(context.Background(), load); err != nil {
			t.Fatal(err)
		}
		free()
		retry(t, r, load)
	})
	t.Run("failed, and another engine loaded the file", func(t *testing.T) {
		d := hangDeps(&failingLoad{fakeBackend: newFake()}, newFake())
		d.release = newReleaseFixture(t).source
		r := newEngineTestRunner(t, tempHome(t), d, Config{Version: testRelease})
		waitEngine(t, r, model.EngineDocker)
		waitEngine(t, r, model.EngineBuiltin)
		prepareOn(t, r, model.EngineDocker, model.KindShell, "")
		load := imageJob(t, r, model.EngineDocker, model.JobImageLoad).ID
		if j := waitJob(t, r, load); j.State != model.JobFailed {
			t.Fatalf("the first load is %s", j.State)
		}
		prepareOn(t, r, model.EngineBuiltin, model.KindShell, "")
		wantDone(t, r, imageJob(t, r, model.EngineBuiltin, model.JobImageLoad).ID)
		retry(t, r, load)
	})
}
