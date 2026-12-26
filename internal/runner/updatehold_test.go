package runner

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

func hold(t *testing.T, q *jobs.Queue) (release func()) {
	t.Helper()
	release, by, ok := q.Hold(false)
	if !ok {
		t.Fatalf("job %+v blocks", by)
	}
	return release
}

func refusedByUpdate(t *testing.T, what string, err error) {
	t.Helper()
	var e *jobs.Error
	if !errors.As(err, &e) || e.Status != http.StatusConflict || !strings.Contains(e.Msg, "Knoll installs an update") {
		t.Fatalf("%s while an update restarts Knoll: %v", what, err)
	}
}

// While an update restarts Knoll, a prepare and a clone fail with the reason and leave nothing.
func TestRequestsDuringAnUpdate(t *testing.T) {
	var logged atomic.Bool
	oldLog := slog.Default()
	slog.SetDefault(slog.New(hookHandler{fn: func(rec slog.Record) {
		if rec.Message == "image prepare queued" {
			logged.Store(true)
		}
	}}))
	t.Cleanup(func() { slog.SetDefault(oldLog) })
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	f.mu.Lock()
	for ref := range f.images {
		if strings.HasPrefix(ref, "knoll/desktop") {
			delete(f.images, ref)
		}
	}
	f.mu.Unlock()
	release := hold(t, r.Jobs())

	_, err := r.Prepare(ctx, model.PrepareRequest{Images: []model.DenKind{model.KindDesktop}, Source: model.ImageSourceBuild})
	refusedByUpdate(t, "a prepare", err)
	_, err = r.ImageAction(ctx, model.KindDesktop, model.ImageActionRequest{Action: model.ImageActionPrepare, Source: model.ImageSourceBuild})
	refusedByUpdate(t, "an image prepare", err)
	_, err = r.Clone(ctx, src.ID, model.CloneRequest{Name: "dev-copy"})
	refusedByUpdate(t, "a clone", err)
	journalEmpty(t, r)
	if dens, err := r.List(ctx); err != nil || len(dens) != 1 {
		t.Fatalf("the refused clone left a den: %+v %v", dens, err)
	}
	if js := r.Jobs().List(); len(js) != 0 {
		t.Fatalf("jobs %+v", js)
	}
	if logged.Load() {
		t.Error("the log says that the refused prepare is in the queue")
	}

	release()
	if _, j := runClone(t, r, src.ID, model.CloneRequest{Name: "dev-copy"}); j.State != model.JobDone {
		t.Fatalf("the clone after the update failed: %+v", j)
	}
}

// An auto image update that meets the restart is not recorded as done: the next connect queues it.
func TestAutoImageUpdateDuringAnUpdate(t *testing.T) {
	fx := newReleaseFixture(t)
	q := jobs.New("node")
	t.Cleanup(q.Close)
	release := hold(t, q)
	r, _ := outdatedRunnerCfg(t, fx, imageUpdateAuto, Config{Version: testRelease, Jobs: q})
	_, err := r.checkImageUpdates(context.Background(), model.EngineDocker)
	refusedByUpdate(t, "an auto image update", err)
	if len(q.List()) != 0 || len(recorded(t, r)) != 0 {
		t.Fatalf("jobs %+v, recorded %v", q.List(), recorded(t, r))
	}
	release()
	// The check that the first look at the engine starts in the background can be the one that queues the images.
	if _, err := r.checkImageUpdates(context.Background(), model.EngineDocker); err != nil || len(q.List()) == 0 {
		t.Fatalf("after the update: %+v %v", q.List(), err)
	}
	waitAll(t, r, q.List())
}
