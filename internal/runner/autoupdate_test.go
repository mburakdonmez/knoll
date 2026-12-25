package runner

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// outdatedRunner is a runner whose docker engine has only old knoll images.
func outdatedRunner(t *testing.T, fx *releaseFixture, version, mode string) (*Runner, *fakeBackend) {
	return outdatedRunnerCfg(t, fx, mode, Config{Version: version})
}

func outdatedRunnerCfg(t *testing.T, fx *releaseFixture, mode string, cfg Config) (*Runner, *fakeBackend) {
	t.Helper()
	home := tempHome(t)
	if mode != "" {
		if err := configfile.Set(home, configImageUpdateMode, mode); err != nil {
			t.Fatal(err)
		}
	}
	f := newFake()
	f.images["knoll/desktop:0.0.1"] = true
	f.images["knoll/shell:0.0.1"] = true
	d := fakeDeps(f, nil, nil)
	if fx != nil {
		d.release = fx.source
	}
	return newEngineTestRunner(t, home, d, cfg), f
}
func recorded(t *testing.T, r *Runner) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := readJSONFile(filepath.Join(r.cfg.Home, imageUpdatesFile), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestImageUpdateOffAndAskNeverQueue(t *testing.T) {
	fx := newReleaseFixture(t)
	for _, mode := range []string{"", imageUpdateAsk, imageUpdateOff} {
		r, _ := outdatedRunner(t, fx, testRelease, mode)
		js, err := r.checkImageUpdates(context.Background(), model.EngineDocker)
		if err != nil || len(js) != 0 || len(r.Jobs().List()) != 0 || len(recorded(t, r)) != 0 {
			t.Fatalf("mode %q queued %+v (%v)", mode, r.Jobs().List(), err)
		}
		want := mode
		if want == "" {
			want = imageUpdateAsk
		}
		if info, _ := r.Info(context.Background()); info.ImageUpdateMode != want || !info.Ready {
			t.Fatalf("mode %q: info %+v", mode, info)
		}
	}
}

func TestAutoImageUpdate(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := outdatedRunner(t, fx, testRelease, imageUpdateAuto)
	// The engine connected at start: the update is queued in the background.
	deadline := time.Now().Add(10 * time.Second)
	for len(r.Jobs().List()) < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("jobs %+v", r.Jobs().List())
		}
		time.Sleep(10 * time.Millisecond)
	}
	js := r.Jobs().List()
	for _, j := range js {
		if j.Kind != model.JobImageDownload && j.Kind != model.JobImageLoad {
			t.Fatalf("job %+v", j)
		}
	}
	waitAll(t, r, js)
	for _, k := range []model.DenKind{model.KindDesktop, model.KindShell} {
		if row := imageRow(t, r, k); row.Status != model.ImageReady {
			t.Fatalf("row %+v", row)
		}
	}
	if got := recorded(t, r)[model.EngineDocker]; got != testRelease {
		t.Fatalf("recorded %q", got)
	}
	if f.loads != 2 {
		t.Fatalf("loads %d", f.loads)
	}

	// The same app version never queues again, even with outdated images.
	f.mu.Lock()
	delete(f.images, images.Tag("shell"))
	f.images["knoll/shell:0.0.0"] = true
	f.mu.Unlock()
	if row := imageRow(t, r, model.KindShell); row.Status != model.ImageOutdated {
		t.Fatalf("row %+v", row)
	}
	if js, err := r.checkImageUpdates(context.Background(), model.EngineDocker); err != nil || len(js) != 0 {
		t.Fatalf("second check queued %+v %v", js, err)
	}
	if n := len(r.Jobs().List()); n != 4 {
		t.Fatalf("jobs %d, want the 4 of the first update", n)
	}
}

func TestAutoImageUpdateWithoutRelease(t *testing.T) {
	r, f := outdatedRunner(t, nil, "dev", imageUpdateAuto)
	js, err := r.checkImageUpdates(context.Background(), model.EngineDocker)
	if err != nil || len(js) != 0 || len(r.Jobs().List()) != 0 {
		t.Fatalf("no release: nothing may be queued: %+v %v", r.Jobs().List(), err)
	}
	if len(recorded(t, r)) != 0 || f.builds != 0 {
		t.Fatal("no release: nothing recorded, never a silent build")
	}
}

// Close cancels the jobs of the runner on a shared queue and forgets an
// unfinished auto update, so the next runner queues it again.
func TestCloseCancelsRunnerJobs(t *testing.T) {
	fx := newReleaseFixture(t)
	fx.gate = make(chan struct{})
	q := jobs.New("node")
	t.Cleanup(q.Close)
	r, _ := outdatedRunnerCfg(t, fx, imageUpdateAuto, Config{Version: testRelease, Jobs: q})
	deadline := time.Now().Add(10 * time.Second)
	for len(q.List()) < 4 || recorded(t, r)[model.EngineDocker] == "" {
		if time.Now().After(deadline) {
			t.Fatalf("jobs %+v", q.List())
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.Close()
	for _, j := range q.List() {
		if j.State != model.JobCanceled {
			t.Fatalf("job after Close %+v", j)
		}
	}
	if got := recorded(t, r); got[model.EngineDocker] != "" {
		t.Fatalf("an unfinished auto update must be queued again: %v", got)
	}
}

// Close cancels a job that the queue started, but that did not reach the runner yet. It does not fail. A retry after
// Close ends at once and does no work: the queue can outlive the runner.
func TestCloseCancelsAJobThatStarts(t *testing.T) {
	q := jobs.New("node")
	t.Cleanup(q.Close)
	r := newTestRunner(t, tempHome(t), seedImages(newFake()), Config{Jobs: q})
	var worked atomic.Bool
	run := r.jobRun(func(context.Context, func(*model.Progress)) error { worked.Store(true); return nil })
	started, reach := make(chan struct{}, 2), make(chan struct{})
	var cleaned atomic.Bool
	j, err := r.enqueue(jobs.Spec{Kind: model.JobImageDownload, Title: "Download", OnCancel: func() { cleaned.Store(true) },
		Run: func(ctx context.Context, report func(*model.Progress)) error {
			started <- struct{}{}
			<-reach
			return run(ctx, report)
		}})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	closed := make(chan struct{})
	go func() { r.Close(); close(closed) }()
	for !r.shuttingDown() {
		time.Sleep(time.Millisecond)
	}
	close(reach)
	<-closed
	if got, _ := q.Get(j.ID); got.State != model.JobCanceled || !cleaned.Load() {
		t.Fatalf("job after Close %+v, cleaned %v", got, cleaned.Load())
	}

	if _, err := q.Retry(j.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, _ := q.Get(j.ID)
		if got.State == model.JobFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a retry after Close %+v", got)
		}
		time.Sleep(time.Millisecond)
	}
	if worked.Load() {
		t.Fatal("the job worked after Close")
	}
}
