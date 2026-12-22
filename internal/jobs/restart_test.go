package jobs

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestBlocksRestart(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	job := func(kind, state string) model.Job { return model.Job{Kind: kind, State: state, CreatedAt: now} }
	for _, tt := range []struct {
		name string
		job  model.Job
		want bool
	}{
		{"runtime", job(model.JobRuntime, model.JobRunning), true},
		{"queued download", job(model.JobImageDownload, model.JobQueued), true},
		{"load", job(model.JobImageLoad, model.JobRunning), true},
		{"build", job(model.JobImageBuild, model.JobRunning), true},
		{"clone", job(model.JobDenClone, model.JobRunning), true},
		{"a kind of the future", job("volume_backup", model.JobRunning), true},
		{"the update itself", job(model.JobAppUpdate, model.JobRunning), false},
		{"recording", job(model.JobRecording, model.JobRunning), false},
		{"done", job(model.JobImageBuild, model.JobDone), false},
		{"failed", job(model.JobImageBuild, model.JobFailed), false},
		{"queued just below the limit", model.Job{Kind: model.JobImageLoad, State: model.JobQueued, CreatedAt: *ago(RestartLimit - time.Second)}, true},
		{"queued at the limit", model.Job{Kind: model.JobImageLoad, State: model.JobQueued, CreatedAt: *ago(RestartLimit)}, false},
		{"queued again by a retry", model.Job{Kind: model.JobImageLoad, State: model.JobQueued, CreatedAt: *ago(2 * RestartLimit), QueuedAt: ago(time.Minute)}, true},
		{"started after a long wait", model.Job{Kind: model.JobImageLoad, State: model.JobRunning, CreatedAt: *ago(2 * RestartLimit), StartedAt: ago(time.Minute)}, true},
		{"runs since the limit", model.Job{Kind: model.JobImageLoad, State: model.JobRunning, CreatedAt: *ago(2 * RestartLimit), StartedAt: ago(RestartLimit)}, false},
	} {
		if got := BlocksRestart(tt.job, now); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestWaitReason(t *testing.T) {
	for state, want := range map[string]string{model.JobRunning: `The job "Build Desktop image" runs, `, model.JobQueued: `The job "Build Desktop image" waits in the queue, `} {
		got := WaitReason(model.Job{Title: "Build Desktop image", State: state})
		if !strings.HasPrefix(got, want) || !strings.Contains(got, "or cancel it") || !strings.Contains(got, "at most 6 hours") {
			t.Errorf("%s: %q", state, got)
		}
	}
}

// A job blocks the hold until the limit; a retry starts the time again.
func TestHoldLimit(t *testing.T) {
	var mu sync.Mutex
	now := time.Now()
	add := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	q := New("n1", WithClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now }))
	defer q.Close()
	g := newGate()
	j := q.mustEnqueue(Spec{Kind: model.JobImageBuild, Title: "Build Desktop image", Run: g.run})
	g.waitStarted(t)
	add(RestartLimit - time.Second)
	if _, by, ok := q.Hold(); ok || by.ID != j.ID {
		t.Fatalf("before the limit: %+v %v", by, ok)
	}
	add(time.Second)
	release, _, ok := q.Hold()
	if !ok {
		t.Fatal("a job at the limit still blocks")
	}
	release()

	g.release <- errors.New("stuck")
	waitState(t, q, j.ID, model.JobFailed)
	if _, err := q.Retry(j.ID); err != nil {
		t.Fatal(err)
	}
	g.waitStarted(t)
	if _, by, ok := q.Hold(); ok || by.ID != j.ID {
		t.Fatalf("after the retry: %+v %v", by, ok)
	}
}

// While an update holds the queue, a job that the restart loses is refused, not queued: new, and by a retry.
func TestHoldRefusesNewJobs(t *testing.T) {
	q := New("n1")
	defer q.Close()
	fails := func(context.Context, func(*model.Progress)) error { return errors.New("no") }
	failed := q.mustEnqueue(Spec{Kind: model.JobImageBuild, Title: "Build Shell image", Run: fails})
	waitState(t, q, failed.ID, model.JobFailed)

	release, _, ok := q.Hold()
	if !ok {
		t.Fatal("no job, and no hold")
	}
	refused := func(what string, err error) {
		t.Helper()
		var e *Error
		if !errors.As(err, &e) || e.Status != http.StatusConflict || e.Code != model.ErrConflict || !strings.Contains(e.Msg, "Knoll installs an update") {
			t.Fatalf("%s during the hold: %v", what, err)
		}
	}
	_, err := q.Enqueue(Spec{Kind: model.JobImageBuild, Title: "Build Desktop image", Run: fails})
	refused("a build", err)
	_, err = q.Retry(failed.ID)
	refused("a retry", err)
	if n := len(q.List()); n != 1 {
		t.Fatalf("%d jobs, want only the failed one", n)
	}
	for _, kind := range []string{model.JobAppUpdate, model.JobRecording} {
		if _, err := q.Enqueue(Spec{Kind: kind}); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}

	release()
	release() // a second call changes nothing
	if _, err := q.Enqueue(Spec{Kind: model.JobImageBuild, Title: "Build Desktop image"}); err != nil {
		t.Fatalf("after the release: %v", err)
	}
	if _, err := q.Retry(failed.ID); err != nil {
		t.Fatalf("a retry after the release: %v", err)
	}
}

// The check and the hold are one step: a request and an update at the same time never both win.
func TestHoldIsAtomic(t *testing.T) {
	for range 200 {
		q := New("n1")
		g := newGate()
		var wg sync.WaitGroup
		var err error
		var held bool
		wg.Go(func() {
			_, err = q.Enqueue(Spec{Kind: model.JobImageBuild, Run: g.run})
		})
		wg.Go(func() { _, _, held = q.Hold() })
		wg.Wait()
		if held == (err == nil) {
			t.Fatalf("held %v, enqueue error %v", held, err)
		}
		q.Close()
	}
}
