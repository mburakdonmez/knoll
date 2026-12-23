package jobs

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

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

// slept is t after a sleep of the machine for d: the wall clock moves, and the monotonic clock of t does not.
func slept(t time.Time, d time.Duration) time.Time {
	wall := (*uint64)(unsafe.Pointer(&t)) // the first field of time.Time: the seconds start at bit 30
	*wall += uint64(d/time.Second) << 30
	return t
}

// The time that the machine sleeps counts for the limit of a job, as for a client that reads the times from JSON.
func TestBlocksRestartAfterASleep(t *testing.T) {
	start := time.Now()
	now := slept(start, RestartLimit)
	if wall, mono := now.Round(0).Sub(start.Round(0)), now.Sub(start); wall != RestartLimit || mono != 0 {
		t.Fatalf("the test clock is wrong: wall %s, monotonic %s", wall, mono)
	}
	j := model.Job{Kind: model.JobImageBuild, State: model.JobRunning, CreatedAt: start, StartedAt: &start}
	if BlocksRestart(j, now) {
		t.Error("the job still blocks after the limit")
	}
	if !BlocksRestart(j, slept(start, RestartLimit-time.Second)) {
		t.Error("the job does not block before the limit")
	}
}

// A job without a retry says so: its state alone does not tell why a retry is not possible.
func TestRetryOfAJobWithoutARetry(t *testing.T) {
	for kind, want := range map[string]string{
		model.JobAppUpdate: " has no retry. Start the update again.",
		model.JobDenClone:  " has no retry.",
	} {
		q := New("n1")
		defer q.Close()
		j, err := q.Enqueue(Spec{Kind: kind, Title: "Clone dev to dev-copy", NoRetry: true, Run: func(context.Context, func(*model.Progress)) error { return errors.New("no space") }})
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); j.State != model.JobFailed; j, _ = q.Get(j.ID) {
			if time.Now().After(deadline) {
				t.Fatalf("job %+v", j)
			}
			time.Sleep(time.Millisecond)
		}
		_, err = q.Retry(j.ID)
		var e *Error
		if !errors.As(err, &e) || e.Status != http.StatusConflict || e.Code != model.ErrConflict || e.Msg != "The job "+j.ID+want {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestWaitReason(t *testing.T) {
	for _, tt := range []struct {
		job  model.Job
		want string
	}{
		{model.Job{Kind: model.JobImageBuild, Title: "Build Desktop image", State: model.JobRunning}, `The job "Build Desktop image" runs`},
		{model.Job{Kind: model.JobImageBuild, Title: "Build Desktop image", State: model.JobQueued}, `The job "Build Desktop image" waits in the queue`},
		// The name of a den is not for every team of the node.
		{model.Job{Kind: model.JobDenClone, Title: "Clone dev to dev-copy", DenID: "b1", State: model.JobRunning}, "A den clone runs"},
		{model.Job{Kind: "den_backup", Title: "Back up dev", DenID: "b1", State: model.JobQueued}, "A job of a den waits in the queue"},
	} {
		if got := Waiting(tt.job); got != tt.want {
			t.Errorf("%+v: %q, want %q", tt.job, got, tt.want)
		}
	}
	for left, want := range map[time.Duration]string{
		RestartLimit:                 "at most 6 hours. ",
		RestartLimit - time.Second:   "at most 6 hours. ",
		5*time.Hour + 61*time.Second: "at most 5 hours 2 minutes. ",
		time.Hour + time.Minute:      "at most 1 hour 1 minute. ",
		time.Second:                  "at most 1 minute. ",
	} {
		got := WaitReason("A den clone runs", left)
		if !strings.HasPrefix(got, "A den clone runs, ") || !strings.Contains(got, want) || !strings.Contains(got, "the restart cancels each job that still runs") {
			t.Errorf("%s left: %q", left, got)
		}
	}
}

// The first refusal starts the wait of an update. More refusals and gaps between them do not start it again. The wait ends
// with the version, and 7 days after the last refusal.
func TestUpdateWait(t *testing.T) {
	start := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	at := func(h float64) time.Time { return start.Add(time.Duration(h * float64(time.Hour))) }
	var w UpdateWait
	if _, ok := w.End("0.3.1", start); ok || w.Over("0.3.1", start) {
		t.Fatal("a new wait is not empty")
	}
	for _, h := range []float64{0, 1, 5.9} {
		if end := w.Refuse("0.3.1", at(h)); !end.Equal(at(6)) || w.Over("0.3.1", at(h)) {
			t.Fatalf("after %v hours: end %v, over %v", h, end, w.Over("0.3.1", at(h)))
		}
	}
	for _, tt := range []struct {
		name string
		from string
		hour float64
		over bool
	}{
		{"below the limit", "0.3.1", 5.99, false},
		{"at the limit", "0.3.1", 6, true},
		{"7 days after the last refusal", "0.3.1", 173.9, true},
		{"later", "0.3.1", 174, false},
		{"after the update", "0.3.2", 7, false},
		{"a clock that went back", "0.3.1", -1, false},
	} {
		if got := w.Over(tt.from, at(tt.hour)); got != tt.over {
			t.Errorf("%s: over %v", tt.name, got)
		}
	}
	if end := w.Refuse("0.3.1", at(175)); !end.Equal(at(181)) {
		t.Errorf("a refusal after 7 days starts the wait again: %v", end)
	}
	if end := w.Refuse("0.3.2", at(176)); !end.Equal(at(182)) {
		t.Errorf("a refusal of another version starts the wait again: %v", end)
	}
}

// An update that waited long enough holds the queue although a job runs.
func TestHoldOver(t *testing.T) {
	q := New("n1")
	defer q.Close()
	g := newGate()
	q.mustEnqueue(Spec{Kind: model.JobImageBuild, Title: "Build Desktop image", Run: g.run})
	release, _, ok := q.Hold(true)
	if !ok {
		t.Fatal("the job blocks an update whose wait is over")
	}
	if _, err := q.Enqueue(Spec{Kind: model.JobImageBuild, Title: "Build Shell image"}); err == nil {
		t.Fatal("the queue takes a job during the hold")
	}
	release()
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
	if _, by, ok := q.Hold(false); ok || by.ID != j.ID {
		t.Fatalf("before the limit: %+v %v", by, ok)
	}
	add(time.Second)
	release, _, ok := q.Hold(false)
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
	if _, by, ok := q.Hold(false); ok || by.ID != j.ID {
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

	release, _, ok := q.Hold(false)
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
		wg.Go(func() { _, _, held = q.Hold(false) })
		wg.Wait()
		if held == (err == nil) {
			t.Fatalf("held %v, enqueue error %v", held, err)
		}
		q.Close()
	}
}
