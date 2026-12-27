package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// gatedUpdate is a runner whose auto image update runs: the downloads wait for the gate of fx.
func gatedUpdate(t *testing.T) (fx *releaseFixture, q *jobs.Queue, r *Runner, f *fakeBackend) {
	t.Helper()
	fx = newReleaseFixture(t)
	fx.gate = make(chan struct{})
	q = jobs.New("node")
	t.Cleanup(q.Close)
	r, f = outdatedRunnerCfg(t, fx, imageUpdateAuto, Config{Version: testRelease, Jobs: q})
	waitJobs(t, q, 4)
	return fx, q, r, f
}

func waitJobs(t *testing.T, q *jobs.Queue, n int) []model.Job {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if js := q.List(); len(js) >= n {
			return js
		}
		if time.Now().After(deadline) {
			t.Fatalf("jobs %+v, want %d", q.List(), n)
		}
	}
}

// waitRecorded waits until the auto image update of engine is recorded for the test release.
func waitRecorded(t *testing.T, r *Runner, engine string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); recorded(t, r)[engine] != testRelease; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("recorded %v, jobs %+v", recorded(t, r), r.Jobs().List())
		}
	}
}

func (fx *releaseFixture) openGate() {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if fx.gate != nil {
		close(fx.gate)
		fx.gate = nil
	}
}

// restarted is the next runner of the same version, on home and with the engine f.
func restarted(t *testing.T, fx *releaseFixture, home string, f *fakeBackend) *Runner {
	t.Helper()
	d := fakeDeps(f, nil, nil)
	d.release = fx.source
	return newEngineTestRunner(t, home, d, Config{Version: testRelease})
}

// An auto image update that a stop, a settings change or a crash interrupts starts again at the next start, only for the
// images that are still outdated.
func TestAutoImageUpdateInterrupted(t *testing.T) {
	for name, tc := range map[string]struct {
		stop func(t *testing.T, q *jobs.Queue, r *Runner) (home string)
		want int
	}{
		"stop of Knoll":   {func(t *testing.T, q *jobs.Queue, r *Runner) string { q.Close(); r.Close(); return r.cfg.Home }, 4},
		"settings change": {func(t *testing.T, q *jobs.Queue, r *Runner) string { r.Close(); return r.cfg.Home }, 4},
		"crash": {func(t *testing.T, q *jobs.Queue, r *Runner) string { // the files at a moment when the jobs run
			home := tempHome(t)
			for _, name := range []string{"config.json", imageUpdatesFile} {
				b, err := os.ReadFile(filepath.Join(r.cfg.Home, name))
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, name), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return home
		}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			fx, q, r, f := gatedUpdate(t)
			time.Sleep(20 * time.Millisecond) // a record at the start of the jobs has the time to come
			home := tc.stop(t, q, r)
			next := f
			if tc.want == 2 { // the crash came after the desktop image
				next = newFake()
				next.images[images.Tag("desktop")] = true
				next.images["knoll/shell:0.0.1"] = true
			}
			fx.openGate()
			r2 := restarted(t, fx, home, next)
			js := waitJobs(t, r2.Jobs(), tc.want)
			if len(js) != tc.want {
				t.Fatalf("jobs %+v, want %d", js, tc.want)
			}
			for _, j := range waitAll(t, r2, js) {
				if j.State != model.JobDone {
					t.Fatalf("job %+v", j)
				}
			}
			waitRecorded(t, r2, model.EngineDocker)
			for _, k := range []model.DenKind{model.KindDesktop, model.KindShell} {
				if row := imageRow(t, r2, k); row.Status != model.ImageReady {
					t.Fatalf("row %+v", row)
				}
			}
		})
	}
}

// A new connect of the engine does not queue the update again while it runs, also when one image ended without success.
// A job that the user canceled has ended: no start of this version tries it again.
func TestAutoImageUpdateCanceledByTheUser(t *testing.T) {
	ctx := context.Background()
	fx, q, r, f := gatedUpdate(t)
	again := func(when string) {
		t.Helper()
		if js, err := r.checkImageUpdates(ctx, model.EngineDocker); err != nil || len(js) != 0 || len(q.List()) != 4 {
			t.Fatalf("%s, a connect queues %+v %v", when, js, err)
		}
	}
	again("while the jobs run")
	if err := r.img.cancel(ctx, model.EngineDocker, model.KindDesktop); err != nil {
		t.Fatal(err)
	}
	again("after a cancel of one image")
	if got := recorded(t, r); len(got) != 0 {
		t.Fatalf("recorded while a job runs: %v", got)
	}
	fx.openGate()
	waitRecorded(t, r, model.EngineDocker)
	again("after the end")
	r.Close()
	r2 := restarted(t, fx, r.cfg.Home, f)
	if js, err := r2.checkImageUpdates(ctx, model.EngineDocker); err != nil || len(js) != 0 || len(r2.Jobs().List()) != 0 {
		t.Fatalf("the next start queues %+v %v", r2.Jobs().List(), err)
	}
	if row := imageRow(t, r2, model.KindDesktop); row.Status != model.ImageOutdated {
		t.Fatalf("row %+v", row)
	}
}

// The record is for the update, not for one image: when Knoll stops before all jobs ended, the next start also queues the
// image that the user canceled.
func TestAutoImageUpdateCanceledInPart(t *testing.T) {
	fx, q, r, f := gatedUpdate(t)
	if err := r.img.cancel(context.Background(), model.EngineDocker, model.KindDesktop); err != nil {
		t.Fatal(err)
	}
	q.Close()
	r.Close()
	fx.openGate()
	r2 := restarted(t, fx, r.cfg.Home, f)
	if js := waitAll(t, r2, waitJobs(t, r2.Jobs(), 4)); len(js) != 4 {
		t.Fatalf("jobs %+v", js)
	}
	waitRecorded(t, r2, model.EngineDocker)
	if row := imageRow(t, r2, model.KindDesktop); row.Status != model.ImageReady {
		t.Fatalf("row %+v", row)
	}
}

// The jobs can fail when Knoll already stops and the queue is still open. This is no end of the update.
func TestAutoImageUpdateFailsDuringAStop(t *testing.T) {
	fx, q, r, _ := gatedUpdate(t)
	r.CloseSoon()
	fx.mu.Lock()
	fx.broken = true
	fx.mu.Unlock()
	fx.openGate()
	waitAll(t, r, q.List())
	time.Sleep(50 * time.Millisecond) // a record has the time to come
	if got := recorded(t, r); len(got) != 0 {
		t.Fatalf("recorded %v", got)
	}
}

// A failed update has ended too. The user can retry its jobs.
func TestAutoImageUpdateFails(t *testing.T) {
	fx := newReleaseFixture(t)
	fx.broken = true
	r, f := outdatedRunner(t, fx, testRelease, imageUpdateAuto)
	var failed string
	for _, j := range waitAll(t, r, waitJobs(t, r.Jobs(), 4)) {
		if j.State != model.JobFailed {
			t.Fatalf("job %+v", j)
		}
		if j.Kind == model.JobImageDownload && j.Target == string(model.KindShell) {
			failed = j.ID
		}
	}
	waitRecorded(t, r, model.EngineDocker)
	fx.mu.Lock()
	fx.broken = false
	fx.mu.Unlock()
	if _, err := r.Jobs().Retry(failed); err != nil {
		t.Fatal(err)
	}
	waitAll(t, r, r.Jobs().List()) // the retry of the download runs the load again too
	if row := imageRow(t, r, model.KindShell); row.Status != model.ImageReady {
		t.Fatalf("after the retry: row %+v, jobs %+v", row, r.Jobs().List())
	}
	r.Close()
	r2 := restarted(t, fx, r.cfg.Home, f)
	if js, err := r2.checkImageUpdates(context.Background(), model.EngineDocker); err != nil || len(js) != 0 || len(r2.Jobs().List()) != 0 {
		t.Fatalf("the next start queues %+v %v", r2.Jobs().List(), err)
	}
}

// Each engine has its own update: the end of one says nothing about the other.
func TestAutoImageUpdateOfTwoEngines(t *testing.T) {
	ctx := context.Background()
	fx := newReleaseFixture(t)
	fx.gate = make(chan struct{})
	home := tempHome(t)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"image_update_mode":"auto"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := func() *fakeBackend {
		f := newFake()
		f.images["knoll/desktop:0.0.1"], f.images["knoll/shell:0.0.1"] = true, true
		return f
	}
	d := fakeDeps(old(), old(), &fakeEngine{status: model.EngineRunning})
	d.release = fx.source
	r := newEngineTestRunner(t, home, d, Config{Version: testRelease})
	waitJobs(t, r.Jobs(), 8)
	for _, k := range []model.DenKind{model.KindDesktop, model.KindShell} {
		if err := r.img.cancel(ctx, model.EngineDocker, k); err != nil {
			t.Fatal(err)
		}
	}
	waitRecorded(t, r, model.EngineDocker)
	r.Close()
	if got := recorded(t, r); len(got) != 1 {
		t.Fatalf("recorded %v, want only docker", got)
	}
}
