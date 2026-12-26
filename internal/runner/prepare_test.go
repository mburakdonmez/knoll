package runner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
)

func jobKinds(js []model.Job) []string {
	var out []string
	for _, j := range js {
		out = append(out, j.Kind+":"+j.Target)
	}
	return out
}

// waitAll waits until every job ends and returns them.
func waitAll(t *testing.T, r *Runner, js []model.Job) []model.Job {
	t.Helper()
	out := make([]model.Job, len(js))
	for i, j := range js {
		out[i] = waitJob(t, r, j.ID)
	}
	return out
}

func TestPrepareStartsBuiltinAndBuildsImages(t *testing.T) {
	be := newFake()
	eng := &fakeEngine{status: model.EngineStopped}
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, be, eng), Config{Version: "dev"})
	res, err := r.Prepare(context.Background(), model.PrepareRequest{
		Engine: &model.PrepareEngine{ID: model.EngineBuiltin},
		Images: []model.DenKind{model.KindDesktop, model.KindShell, model.KindShell},
		Source: model.ImageSourceBuild,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"runtime:start", "image_build:desktop", "image_build:shell"}
	if got := jobKinds(res.Jobs); !slices.Equal(got, want) {
		t.Fatalf("jobs %v, want %v", got, want)
	}
	if res.Jobs[0].Title != "Start Built-in runtime" || res.Jobs[1].Title != "Build Desktop image" {
		t.Fatalf("titles %+v", res.Jobs)
	}
	for _, j := range waitAll(t, r, res.Jobs) {
		if j.State != model.JobDone {
			t.Fatalf("job %+v", j)
		}
	}
	eng.mu.Lock()
	actions := slices.Clone(eng.actions)
	eng.mu.Unlock()
	if !slices.Contains(actions, model.EngineActionStart) || slices.Contains(actions, model.EngineActionSetDefault) {
		t.Fatalf("engine actions %v: want start and no set_default", actions)
	}
	if be.builds != 2 || !be.images[images.Tag("desktop")] || !be.images[images.Tag("shell")] {
		t.Fatalf("builds %d images %v", be.builds, be.images)
	}
}

func TestPrepareInstallsThenStarts(t *testing.T) {
	eng := &fakeEngine{status: model.EngineNotInstalled}
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, newFake(), eng), Config{Version: "dev"})
	res, err := r.Prepare(context.Background(), model.PrepareRequest{Engine: &model.PrepareEngine{ID: model.EngineBuiltin},
		Images: []model.DenKind{model.KindShell}, Source: model.ImageSourceBuild})
	if err != nil {
		t.Fatal(err)
	}
	if got := jobKinds(res.Jobs); !slices.Equal(got, []string{"runtime:install", "runtime:start", "image_build:shell"}) {
		t.Fatalf("jobs %v", got)
	}
	for _, j := range waitAll(t, r, res.Jobs) {
		if j.State != model.JobDone {
			t.Fatalf("job %+v", j)
		}
	}
}

func TestPrepareMakeDefaultSkipsReadyImages(t *testing.T) {
	be := seedImages(newFake())
	eng := &fakeEngine{status: model.EngineStopped}
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, be, eng), Config{Version: "dev"})
	res, err := r.Prepare(context.Background(), model.PrepareRequest{
		Engine: &model.PrepareEngine{ID: model.EngineBuiltin, MakeDefault: true},
		Images: []model.DenKind{model.KindShell},
		Source: model.ImageSourceBuild,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The engine does not answer yet, so the image job is queued; it finds the image ready.
	if got := jobKinds(res.Jobs); !slices.Equal(got, []string{"runtime:set_default", "image_build:shell"}) || res.Jobs[0].Title != "Set up Built-in runtime" {
		t.Fatalf("jobs %+v", res.Jobs)
	}
	waitAll(t, r, res.Jobs)
	if def, err := r.defaultEngine(context.Background()); be.builds != 0 || def != model.EngineBuiltin {
		t.Fatalf("builds %d default %q, %v", be.builds, def, err)
	}
	// Now the engine answers and the image is ready: nothing to queue.
	res, err = r.Prepare(context.Background(), model.PrepareRequest{Images: []model.DenKind{model.KindShell}, Source: model.ImageSourceBuild})
	if err != nil || len(res.Jobs) != 0 {
		t.Fatalf("a ready node queues nothing: %+v %v", res, err)
	}
}

func TestPrepareReadyRuntimeHasNoRuntimeJob(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	res, err := r.Prepare(context.Background(), model.PrepareRequest{Images: []model.DenKind{model.KindShell}, Source: model.ImageSourceBuild})
	if err != nil {
		t.Fatal(err)
	}
	if got := jobKinds(res.Jobs); !slices.Equal(got, []string{"image_build:shell"}) || res.Jobs[0].Engine != model.EngineDocker {
		t.Fatalf("jobs %+v", res.Jobs)
	}
	if j := waitAll(t, r, res.Jobs)[0]; j.State != model.JobDone || f.builds != 1 {
		t.Fatalf("job %+v builds %d", j, f.builds)
	}
}

func TestPrepareReleaseQueuesDownloadThenLoad(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := releaseRunner(t, fx, testRelease)
	res, err := r.Prepare(context.Background(), model.PrepareRequest{Images: []model.DenKind{model.KindDesktop}})
	if err != nil {
		t.Fatal(err)
	}
	if got := jobKinds(res.Jobs); !slices.Equal(got, []string{"image_download:desktop", "image_load:desktop"}) {
		t.Fatalf("jobs %v", got)
	}
	for _, j := range waitAll(t, r, res.Jobs) {
		if j.State != model.JobDone {
			t.Fatalf("job %+v", j)
		}
	}
	if f.loads != 1 || !f.images[images.Tag("desktop")] {
		t.Fatalf("loads %d", f.loads)
	}
}

func TestPrepareRefusesWithoutRelease(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	_, err := r.Prepare(context.Background(), model.PrepareRequest{Images: []model.DenKind{model.KindDesktop}})
	if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "Development build") || !strings.Contains(err.Error(), "source build") {
		t.Fatalf("want 400 naming the reason and offering build, got %v", err)
	}
	if len(r.Jobs().List()) != 0 || f.builds != 0 {
		t.Fatal("nothing may be queued")
	}
}

func TestPrepareValidates(t *testing.T) {
	r, _ := releaseRunner(t, nil, "dev")
	ctx := context.Background()
	for name, req := range map[string]model.PrepareRequest{
		"kind":   {Images: []model.DenKind{"gpu"}},
		"source": {Images: []model.DenKind{model.KindShell}, Source: "ftp"},
	} {
		if _, err := r.Prepare(ctx, req); Code(err) != model.ErrBadRequest {
			t.Errorf("%s: want bad_request, got %v", name, err)
		}
	}
	if _, err := r.Prepare(ctx, model.PrepareRequest{Engine: &model.PrepareEngine{ID: "nope"}}); Code(err) != model.ErrNotFound {
		t.Errorf("unknown engine: %v", err)
	}
	none := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, nil, nil), Config{Version: "dev"})
	if _, err := none.Prepare(ctx, model.PrepareRequest{}); Code(err) != model.ErrBadRequest {
		t.Errorf("no default engine: %v", err)
	}
	if _, err := none.Prepare(ctx, model.PrepareRequest{Engine: &model.PrepareEngine{ID: model.EngineBuiltin}}); Code(err) != model.ErrConflict {
		t.Errorf("unsupported engine: %v", err)
	}
}

// Canceling the runtime job cancels the image jobs that wait for it.
func TestPrepareCancelRuntime(t *testing.T) {
	eng := &fakeEngine{status: model.EngineStopped, hold: true}
	be := newFake()
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, be, eng), Config{Version: "dev"})
	res, err := r.Prepare(context.Background(), model.PrepareRequest{Engine: &model.PrepareEngine{ID: model.EngineBuiltin},
		Images: []model.DenKind{model.KindShell}, Source: model.ImageSourceBuild})
	if err != nil {
		t.Fatal(err)
	}
	waitJobState(t, r, res.Jobs[0].ID, model.JobRunning)
	if b := engineByID(t, mustEngines(t, r), model.EngineBuiltin); b.JobID != res.Jobs[0].ID {
		t.Fatalf("the engine shows its job: %+v", b)
	}
	if _, err := r.EngineAction(context.Background(), model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionCancel}); err != nil {
		t.Fatal(err)
	}
	for _, j := range waitAll(t, r, res.Jobs) {
		if j.State != model.JobCanceled {
			t.Fatalf("job %+v", j)
		}
	}
	if b := engineByID(t, mustEngines(t, r), model.EngineBuiltin); b.Status != model.EngineStopped || be.builds != 0 {
		t.Fatalf("engine %+v builds %d", b, be.builds)
	}
}
