package apiclient_test

import (
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func imageHub(t *testing.T) (*apiclienttest.Hub, *apiclient.Client) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Local: true, Online: true, DefaultEngine: model.EngineDocker})
	hub.SetImages("n1", model.EngineDocker, []model.ImageStatus{
		{Kind: model.KindDesktop, Status: model.ImageMissing, DownloadBytes: 200 << 20, AvailableSources: []string{model.ImageSourceRelease, model.ImageSourceBuild}},
		{Kind: model.KindShell, Status: model.ImageMissing, AvailableSources: []string{model.ImageSourceBuild}, ReleaseDetail: "offline"},
	})
	return hub, apiclient.New(hub.URL(), "tok")
}

func jobIDs(jobs []model.Job) []string {
	ids := make([]string, len(jobs))
	for i, j := range jobs {
		ids[i] = j.ID
	}
	return ids
}

func TestImages(t *testing.T) {
	hub, c := imageHub(t)

	_, err := c.CreateDen(ctx(t), "n1", model.CreateDenRequest{Kind: model.KindDesktop})
	kind, engine, ok := apiclient.IsImageMissing(err)
	if !ok || kind != model.KindDesktop || engine != model.EngineDocker || !apiclient.IsConflict(err) {
		t.Fatalf("create without image: %v %v %v %v", kind, engine, ok, err)
	}
	if _, _, ok := apiclient.IsImageMissing(&apiclient.Error{Status: 409, Code: model.ErrConflict}); ok {
		t.Fatal("other errors are not image_missing")
	}

	imgs, err := c.ListImages(ctx(t), "n1", "")
	if err != nil || len(imgs) != 2 || imgs[0].Engine != model.EngineDocker {
		t.Fatalf("list: %+v %v", imgs, err)
	}
	if _, err := c.ImageAction(ctx(t), "n1", model.KindShell, model.ImageActionRequest{Action: model.ImageActionPrepare}); !apiclient.IsBadRequest(err) {
		t.Fatalf("release not available must be refused: %v", err)
	}
	img, err := c.ImageAction(ctx(t), "n1", model.KindDesktop, model.ImageActionRequest{Action: model.ImageActionPrepare})
	if err != nil || img.Status != model.ImageDownloading || img.JobID == "" || !apiclient.ImageBusy(img.Status) || img.Source != model.ImageSourceRelease {
		t.Fatalf("prepare: %+v %v", img, err)
	}
	jobs, err := c.WaitJobs(ctx(t), "n1", []string{img.JobID}, 5*time.Millisecond, nil)
	if err != nil || jobs[0].State != model.JobDone {
		t.Fatalf("download job: %+v %v", jobs, err)
	}
	all, _ := c.Jobs(ctx(t), "n1")
	if _, err := c.WaitJobs(ctx(t), "n1", jobIDs(all), 5*time.Millisecond, nil); err != nil {
		t.Fatal(err)
	}
	if imgs, _ = c.ListImages(ctx(t), "n1", ""); imgs[0].Status != model.ImageReady || imgs[0].JobID != "" {
		t.Fatalf("image after the jobs: %+v", imgs[0])
	}
	if _, err := c.CreateDen(ctx(t), "n1", model.CreateDenRequest{Kind: model.KindDesktop}); err != nil {
		t.Fatalf("create once the image is ready: %v", err)
	}
	if got := hub.ImageActions(); len(got) != 2 || got[1].Action != model.ImageActionPrepare {
		t.Fatalf("requests %+v", got)
	}

	hub.SetImages("n1", model.EngineDocker, []model.ImageStatus{{Kind: model.KindShell, Status: model.ImageOutdated, AvailableSources: []string{model.ImageSourceBuild}}})
	if _, err := c.CreateDen(ctx(t), "n1", model.CreateDenRequest{Kind: model.KindShell}); err != nil {
		t.Fatalf("an outdated image creates dens: %v", err)
	}
}

func TestPrepareJobs(t *testing.T) {
	hub, c := imageHub(t)
	hub.SetEngines("n1", []model.Engine{{ID: model.EngineDocker, Status: model.EngineRunning}, {ID: model.EngineBuiltin, Status: model.EngineNotInstalled}})

	if _, err := c.Prepare(ctx(t), "n1", model.PrepareRequest{Images: []model.DenKind{model.KindShell}}); !apiclient.IsBadRequest(err) {
		t.Fatalf("release not available: %v", err)
	}
	req := model.PrepareRequest{Engine: &model.PrepareEngine{ID: model.EngineBuiltin, MakeDefault: true}, Images: []model.DenKind{model.KindDesktop}}
	res, err := c.Prepare(ctx(t), "n1", req)
	if err != nil || len(res.Jobs) != 3 {
		t.Fatalf("prepare: %+v %v", res, err)
	}
	rt, dl, ld := res.Jobs[0], res.Jobs[1], res.Jobs[2]
	if rt.Kind != model.JobRuntime || rt.Title != "Set up Built-in runtime" || rt.State != model.JobRunning ||
		dl.Kind != model.JobImageDownload || dl.State != model.JobQueued || ld.Kind != model.JobImageLoad || ld.Title != "Load Desktop image" {
		t.Fatalf("jobs %+v", res.Jobs)
	}
	again, err := c.Prepare(ctx(t), "n1", req)
	if err != nil || len(again.Jobs) != 3 || again.Jobs[1].ID != dl.ID {
		t.Fatalf("a second prepare returns the queued jobs: %+v %v", again, err)
	}
	var polls int
	jobs, err := c.WaitJobs(ctx(t), "n1", jobIDs(res.Jobs), 5*time.Millisecond, func([]model.Job) { polls++ })
	if err != nil || polls < 2 {
		t.Fatalf("wait: %+v %v %d", jobs, err, polls)
	}
	for _, j := range jobs {
		if j.State != model.JobDone || len(j.Actions) != 0 {
			t.Fatalf("job %+v", j)
		}
	}
	if imgs := hub.Images("n1", model.EngineBuiltin); len(imgs) != 1 || imgs[0].Status != model.ImageReady {
		t.Fatalf("images after prepare: %+v", imgs)
	}
	if _, err := c.WaitJobs(ctx(t), "n1", []string{"nope"}, time.Millisecond, nil); !apiclient.IsNotFound(err) {
		t.Fatalf("unknown job: %v", err)
	}
}

func TestJobCancelRetry(t *testing.T) {
	hub, c := imageHub(t)

	res, err := c.Prepare(ctx(t), "n1", model.PrepareRequest{Images: []model.DenKind{model.KindDesktop, model.KindShell}, Source: model.ImageSourceBuild})
	if err != nil || len(res.Jobs) != 2 || res.Jobs[0].Kind != model.JobImageBuild {
		t.Fatalf("prepare: %+v %v", res, err)
	}
	desk := res.Jobs[0]
	j, err := c.CancelJob(ctx(t), "n1", desk.ID)
	if err != nil || j.State != model.JobCanceled || j.Actions[0] != model.JobActionRetry {
		t.Fatalf("cancel: %+v %v", j, err)
	}
	if imgs := hub.Images("n1", model.EngineDocker); imgs[0].Status != model.ImageMissing {
		t.Fatalf("a canceled job leaves the image as before: %+v", imgs[0])
	}
	if _, err := c.CancelJob(ctx(t), "n1", desk.ID); !apiclient.IsConflict(err) {
		t.Fatalf("cancel twice: %v", err)
	}
	if _, err := c.RetryJob(ctx(t), "n1", "nope"); !apiclient.IsNotFound(err) {
		t.Fatalf("retry unknown: %v", err)
	}
	hub.FailNextJob(model.JobImageBuild, "disk full")
	jobs, err := c.WaitJobs(ctx(t), "n1", []string{res.Jobs[1].ID}, 5*time.Millisecond, nil)
	if err != nil || jobs[0].State != model.JobFailed || jobs[0].Error != "disk full" {
		t.Fatalf("failed job: %+v %v", jobs, err)
	}
	if imgs := hub.Images("n1", model.EngineDocker); imgs[1].Status != model.ImageError || imgs[1].Error != "disk full" {
		t.Fatalf("image of a failed job: %+v", imgs[1])
	}
	if j, err = c.RetryJob(ctx(t), "n1", desk.ID); err != nil || j.State != model.JobRunning || j.Error != "" {
		t.Fatalf("retry: %+v %v", j, err)
	}
	all, err := c.Jobs(ctx(t), "n1")
	if err != nil || len(all) != 2 || all[0].ID != desk.ID || all[0].State != model.JobDone || all[1].State != model.JobFailed {
		t.Fatalf("list after retry: %+v %v", all, err)
	}
}
