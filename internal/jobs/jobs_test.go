package jobs

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/mburakdonmez/knoll/internal/model"
)

// gate is a Run func the test controls: it reports started and returns the
// value sent on release, or ctx.Err() on cancel.
type gate struct {
	started chan struct{}
	release chan error
}

func newGate() *gate { return &gate{started: make(chan struct{}, 1), release: make(chan error, 1)} }

func (g *gate) run(ctx context.Context, report func(*model.Progress)) error {
	g.started <- struct{}{}
	select {
	case err := <-g.release:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gate) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-g.started:
	case <-time.After(5 * time.Second):
		t.Fatal("job did not start")
	}
}

func (g *gate) notStarted(t *testing.T) {
	t.Helper()
	select {
	case <-g.started:
		t.Fatal("job started too early")
	case <-time.After(50 * time.Millisecond):
	}
}

// mustEnqueue is Enqueue while no update holds the queue.
func (q *Queue) mustEnqueue(s Spec) model.Job {
	j, err := q.Enqueue(s)
	if err != nil {
		panic(err)
	}
	return j
}

func waitState(t *testing.T, q *Queue, id, state string) model.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		j, ok := q.Get(id)
		if ok && j.State == state {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s: state %q, want %q", id, j.State, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func statusOf(err error) int {
	var se interface{ HTTPStatus() int }
	if errors.As(err, &se) {
		return se.HTTPStatus()
	}
	return 0
}

func TestFIFOOrder(t *testing.T) {
	q := New("n1")
	defer q.Close()
	var mu sync.Mutex
	var order []int
	first := newGate()
	a := q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: first.run})
	first.waitStarted(t)
	var ids []string
	for i := range 3 {
		j := q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: func(context.Context, func(*model.Progress)) error {
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
			return nil
		}})
		ids = append(ids, j.ID)
	}
	list := q.List()
	if list[0].ID != a.ID || list[1].ID != ids[0] || list[3].ID != ids[2] {
		t.Fatalf("list order: %+v", list)
	}
	first.release <- nil
	waitState(t, q, ids[2], model.JobDone)
	if !slices.Equal(order, []int{0, 1, 2}) {
		t.Fatalf("run order %v", order)
	}
	list = q.List()
	if list[0].ID != ids[2] || list[3].ID != a.ID {
		t.Fatalf("finished not newest first: %+v", list)
	}
}

func TestHeavyPerEngine(t *testing.T) {
	q := New("n1")
	defer q.Close()
	a, b, c := newGate(), newGate(), newGate()
	q.mustEnqueue(Spec{Kind: model.JobImageBuild, Engine: "e1", Heavy: true, Run: a.run})
	q.mustEnqueue(Spec{Kind: model.JobImageBuild, Engine: "e2", Heavy: true, Run: b.run})
	cj := q.mustEnqueue(Spec{Kind: model.JobImageBuild, Engine: "e1", Heavy: true, Run: c.run})
	a.waitStarted(t)
	b.waitStarted(t) // other engine runs in parallel
	c.notStarted(t)  // same engine waits
	if cj.State != model.JobQueued {
		t.Fatalf("state %s", cj.State)
	}
	a.release <- nil
	c.waitStarted(t)
	b.release <- nil
	c.release <- nil
}

func TestNonHeavyBesideHeavy(t *testing.T) {
	q := New("n1")
	defer q.Close()
	h, d := newGate(), newGate()
	q.mustEnqueue(Spec{Kind: model.JobImageLoad, Engine: "e", Heavy: true, Run: h.run})
	q.mustEnqueue(Spec{Kind: model.JobImageDownload, Engine: "e", Run: d.run})
	h.waitStarted(t)
	d.waitStarted(t)
	h.release <- nil
	d.release <- nil
}

func TestCancelQueued(t *testing.T) {
	q := New("n1")
	defer q.Close()
	h := newGate()
	q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: h.run})
	h.waitStarted(t)
	var cleaned atomic.Bool
	ran := newGate()
	j := q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: ran.run, OnCancel: func() { cleaned.Store(true) }})
	got, err := q.Cancel(context.Background(), j.ID)
	if err != nil || got.State != model.JobCanceled || got.FinishedAt == nil {
		t.Fatalf("cancel: %+v %v", got, err)
	}
	if !cleaned.Load() {
		t.Fatal("OnCancel not called")
	}
	h.release <- nil
	ran.notStarted(t)
}

func TestCancelRunning(t *testing.T) {
	q := New("n1")
	defer q.Close()
	ctxErr := make(chan error, 1)
	var cleaned atomic.Bool
	g := newGate()
	j := q.mustEnqueue(Spec{Kind: "k", Run: func(ctx context.Context, report func(*model.Progress)) error {
		report(&model.Progress{Step: "half", Percent: 50})
		err := g.run(ctx, report)
		ctxErr <- ctx.Err()
		return err
	}, OnCancel: func() { cleaned.Store(true) }})
	g.waitStarted(t)
	if p := waitState(t, q, j.ID, model.JobRunning).Progress; p == nil || p.Percent != 50 {
		t.Fatalf("progress %+v", p)
	}
	got, err := q.Cancel(context.Background(), j.ID)
	if err != nil || got.State != model.JobCanceled {
		t.Fatalf("cancel: %+v %v", got, err)
	}
	if e := <-ctxErr; !errors.Is(e, context.Canceled) {
		t.Fatalf("ctx err %v", e)
	}
	if !cleaned.Load() {
		t.Fatal("OnCancel not called")
	}
	if _, err := q.Cancel(context.Background(), j.ID); statusOf(err) != http.StatusConflict {
		t.Fatalf("cancel finished: %v", err)
	}
	if _, err := q.Cancel(context.Background(), "nope"); statusOf(err) != http.StatusNotFound {
		t.Fatalf("cancel unknown: %v", err)
	}
}

func TestDepPropagation(t *testing.T) {
	q := New("n1")
	defer q.Close()

	dl := newGate()
	d := q.mustEnqueue(Spec{Kind: model.JobImageDownload, Title: "Download Desktop image", Run: dl.run})
	l := q.mustEnqueue(Spec{Kind: model.JobImageLoad, Heavy: true, After: []string{d.ID}, Run: newGate().run})
	l2 := q.mustEnqueue(Spec{Kind: "k", After: []string{l.ID}, Run: newGate().run})
	dl.waitStarted(t)
	if j, _ := q.Get(l.ID); j.State != model.JobQueued {
		t.Fatalf("load state %s", j.State)
	}
	dl.release <- errors.New("checksum mismatch")
	j := waitState(t, q, l.ID, model.JobFailed)
	if j.Error != "Download Desktop image failed" {
		t.Fatalf("error %q", j.Error)
	}
	waitState(t, q, l2.ID, model.JobFailed)

	dl2 := newGate()
	d2 := q.mustEnqueue(Spec{Kind: model.JobImageDownload, Run: dl2.run})
	var cleaned atomic.Bool
	c := q.mustEnqueue(Spec{Kind: model.JobImageLoad, After: []string{d2.ID}, Run: newGate().run, OnCancel: func() { cleaned.Store(true) }})
	dl2.waitStarted(t)
	if _, err := q.Cancel(context.Background(), d2.ID); err != nil {
		t.Fatal(err)
	}
	if j := waitState(t, q, c.ID, model.JobCanceled); j.Error != "" {
		t.Fatalf("error %q", j.Error)
	}
	if !cleaned.Load() {
		t.Fatal("OnCancel of dependent not called")
	}
}

func TestDepDoneStarts(t *testing.T) {
	q := New("n1")
	defer q.Close()
	a, b := newGate(), newGate()
	ja := q.mustEnqueue(Spec{Kind: "k", Run: a.run})
	q.mustEnqueue(Spec{Kind: "k", After: []string{ja.ID}, Run: b.run})
	a.waitStarted(t)
	b.notStarted(t)
	a.release <- nil
	b.waitStarted(t)
	b.release <- nil
}

func TestRetry(t *testing.T) {
	q := New("n1")
	defer q.Close()
	var dlRuns atomic.Int32
	dlFail := atomic.Bool{}
	dlFail.Store(true)
	d := q.mustEnqueue(Spec{Kind: model.JobImageDownload, Title: "Download", Run: func(context.Context, func(*model.Progress)) error {
		dlRuns.Add(1)
		if dlFail.Load() {
			return errors.New("offline")
		}
		return nil
	}})
	var loads atomic.Int32
	l := q.mustEnqueue(Spec{Kind: model.JobImageLoad, Heavy: true, After: []string{d.ID}, Run: func(context.Context, func(*model.Progress)) error {
		loads.Add(1)
		return nil
	}})
	waitState(t, q, d.ID, model.JobFailed)
	waitState(t, q, l.ID, model.JobFailed)

	if _, err := q.Retry("nope"); statusOf(err) != http.StatusNotFound {
		t.Fatalf("retry unknown: %v", err)
	}
	dlFail.Store(false)
	got, err := q.Retry(d.ID)
	if err != nil || got.ID != d.ID {
		t.Fatalf("retry: %+v %v", got, err)
	}
	j := waitState(t, q, l.ID, model.JobDone)
	if j.Error != "" || loads.Load() != 1 || dlRuns.Load() != 2 {
		t.Fatalf("after retry: %+v loads=%d downloads=%d", j, loads.Load(), dlRuns.Load())
	}
	if dj, _ := q.Get(d.ID); dj.State != model.JobDone || dj.Error != "" {
		t.Fatalf("download %+v", dj)
	}
	if _, err := q.Retry(d.ID); statusOf(err) != http.StatusConflict {
		t.Fatalf("retry done: %v", err)
	}
}

func TestRetryQueuedAtEnd(t *testing.T) {
	q := New("n1")
	defer q.Close()
	h := newGate()
	q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: h.run})
	h.waitStarted(t)
	a := q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: newGate().run})
	b := q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: newGate().run})
	if _, err := q.Cancel(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	got, err := q.Retry(a.ID)
	if err != nil || got.State != model.JobQueued || got.FinishedAt != nil || got.StartedAt != nil {
		t.Fatalf("retry: %+v %v", got, err)
	}
	list := q.List()
	if list[1].ID != b.ID || list[2].ID != a.ID {
		t.Fatalf("retried job not at the end: %+v", list)
	}
	h.release <- nil
}

func TestRetention(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	q := New("n1", WithClock(clock))
	defer q.Close()
	j := q.mustEnqueue(Spec{Kind: "k", Run: func(context.Context, func(*model.Progress)) error { return nil }})
	waitState(t, q, j.ID, model.JobDone)
	mu.Lock()
	now = now.Add(59 * time.Minute)
	mu.Unlock()
	if _, ok := q.Get(j.ID); !ok {
		t.Fatal("dropped too early")
	}
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	if len(q.List()) != 0 {
		t.Fatal("finished job not dropped after 1h")
	}
	if _, ok := q.Get(j.ID); ok {
		t.Fatal("Get finds dropped job")
	}
}

func TestFind(t *testing.T) {
	q := New("n1")
	defer q.Close()
	g := newGate()
	j := q.mustEnqueue(Spec{Kind: model.JobRuntime, Engine: "builtin", Target: "install", Heavy: true, Run: g.run})
	if f, ok := q.Find(model.JobRuntime, "builtin", "install"); !ok || f.ID != j.ID {
		t.Fatalf("Find: %+v %v", f, ok)
	}
	if _, ok := q.Find(model.JobRuntime, "builtin", "start"); ok {
		t.Fatal("Find other target")
	}
	g.waitStarted(t)
	g.release <- nil
	waitState(t, q, j.ID, model.JobDone)
	if _, ok := q.Find(model.JobRuntime, "builtin", "install"); ok {
		t.Fatal("Find finds done job")
	}
}

func TestKeyDedupe(t *testing.T) {
	q := New("n1")
	defer q.Close()
	g := newGate()
	a := q.mustEnqueue(Spec{Kind: "k", Key: "x", Run: g.run})
	b := q.mustEnqueue(Spec{Kind: "k", Key: "x", Run: g.run})
	if a.ID != b.ID {
		t.Fatal("Key not deduped")
	}
	g.waitStarted(t)
	g.release <- nil
	waitState(t, q, a.ID, model.JobDone)
	c := q.mustEnqueue(Spec{Kind: "k", Key: "x", Run: func(context.Context, func(*model.Progress)) error { return nil }})
	if c.ID == a.ID {
		t.Fatal("Key dedupes a finished job")
	}
}

// A job that a new process takes over keeps the start of the first process: its time includes the work before the restart.
func TestStartedKept(t *testing.T) {
	q := New("n1")
	defer q.Close()
	g := newGate()
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	j := q.mustEnqueue(Spec{ID: "job_1", Kind: "k", Started: started, Run: g.run})
	g.waitStarted(t)
	j = waitState(t, q, j.ID, model.JobRunning)
	if !j.CreatedAt.Equal(started) || j.StartedAt == nil || !j.StartedAt.Equal(started) {
		t.Fatalf("created %v, started %v, want %v", j.CreatedAt, j.StartedAt, started)
	}
	g.release <- nil
	j = waitState(t, q, j.ID, model.JobDone)
	if j.FinishedAt == nil || !j.FinishedAt.After(started) {
		t.Fatalf("finished %v", j.FinishedAt)
	}
	other := q.mustEnqueue(Spec{Kind: "k", Run: func(context.Context, func(*model.Progress)) error { return nil }})
	if !other.CreatedAt.After(started) {
		t.Fatalf("a new job got the start of another one: %v", other.CreatedAt)
	}
}

func TestActions(t *testing.T) {
	q := New("n1")
	defer q.Close()
	g := newGate()
	j := q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: g.run})
	queued := q.mustEnqueue(Spec{Kind: "k", Engine: "e", Heavy: true, Run: newGate().run})
	g.waitStarted(t)
	check := func(id string, want []string) {
		t.Helper()
		got, _ := q.Get(id)
		if !slices.Equal(got.Actions, want) || got.Actions == nil {
			t.Fatalf("%s actions %v, want %v", got.State, got.Actions, want)
		}
	}
	check(j.ID, []string{model.JobActionCancel})
	check(queued.ID, []string{model.JobActionCancel})
	g.release <- nil
	waitState(t, q, j.ID, model.JobDone)
	check(j.ID, []string{})
	if _, err := q.Cancel(context.Background(), queued.ID); err != nil {
		t.Fatal(err)
	}
	check(queued.ID, []string{model.JobActionRetry})
	f := q.mustEnqueue(Spec{Kind: "k", Run: func(context.Context, func(*model.Progress)) error { return errors.New("boom") }})
	waitState(t, q, f.ID, model.JobFailed)
	check(f.ID, []string{model.JobActionRetry})
}

func TestDismiss(t *testing.T) {
	q := New("n1")
	defer q.Close()
	boom := func(context.Context, func(*model.Progress)) error { return errors.New("boom") }
	failed := q.mustEnqueue(Spec{Kind: "image_download", Engine: "e", Target: "desktop", Run: boom})
	waitState(t, q, failed.ID, model.JobFailed)
	done := q.mustEnqueue(Spec{Kind: "image_load", Engine: "e", Target: "desktop", Run: func(context.Context, func(*model.Progress)) error { return nil }})
	waitState(t, q, done.ID, model.JobDone)
	other := q.mustEnqueue(Spec{Kind: "image_download", Engine: "e", Target: "shell", Run: boom})
	waitState(t, q, other.ID, model.JobFailed)
	g := newGate()
	running := q.mustEnqueue(Spec{Kind: "image_build", Engine: "e", Target: "desktop", Heavy: true, Run: g.run})
	g.waitStarted(t)
	queued := q.mustEnqueue(Spec{Kind: "image_build", Engine: "e", Target: "desktop", Heavy: true, Run: newGate().run})
	canceled := q.mustEnqueue(Spec{Kind: "image_build", Engine: "e", Target: "desktop", Heavy: true, Run: newGate().run})
	if _, err := q.Cancel(context.Background(), canceled.ID); err != nil {
		t.Fatal(err)
	}

	got := q.Dismiss(func(j model.Job) bool { return j.Target == "desktop" })
	want := []string{failed.ID, canceled.ID}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("dismissed %v, want the failed and the canceled job %v", got, want)
	}
	for _, id := range want {
		if _, ok := q.Get(id); ok {
			t.Errorf("job %s is still in the list", id)
		}
	}
	for id, state := range map[string]string{done.ID: model.JobDone, other.ID: model.JobFailed, running.ID: model.JobRunning, queued.ID: model.JobQueued} {
		if j, ok := q.Get(id); !ok || j.State != state {
			t.Errorf("job %s: %q %v, want %q: only failed and canceled jobs that match go", id, j.State, ok, state)
		}
	}
	if got := q.Dismiss(func(model.Job) bool { return true }); !slices.Equal(got, []string{other.ID}) {
		t.Fatalf("second dismiss %v, want only %s", got, other.ID)
	}
	g.release <- nil
}

func TestClose(t *testing.T) {
	q := New("n1")
	g := newGate()
	j := q.mustEnqueue(Spec{Kind: "k", Run: g.run})
	g.waitStarted(t)
	q.Close()
	if got, _ := q.Get(j.ID); got.State != model.JobCanceled {
		t.Fatalf("state after Close %s", got.State)
	}
}

func TestEndProgress(t *testing.T) {
	p := &model.Progress{Percent: 40, BytesPerSec: 9, EtaSec: 30, Steps: []model.ProgressStep{
		{ID: "1", State: model.StepDone}, {ID: "2", State: model.StepActive}, {ID: "3", State: model.StepPending}}}
	states := func(p *model.Progress) []string {
		var s []string
		for _, st := range p.Steps {
			s = append(s, st.State)
		}
		return s
	}
	done := endProgress(p, model.JobDone)
	if done.Percent != 100 || done.BytesPerSec != 0 || done.EtaSec != 0 ||
		!slices.Equal(states(done), []string{model.StepDone, model.StepDone, model.StepDone}) {
		t.Fatalf("done %+v", done)
	}
	if got := states(endProgress(p, model.JobFailed)); !slices.Equal(got, []string{model.StepDone, model.StepFailed, model.StepPending}) {
		t.Fatalf("failed %v", got)
	}
	if got := states(endProgress(p, model.JobCanceled)); !slices.Equal(got, []string{model.StepDone, model.StepPending, model.StepPending}) {
		t.Fatalf("canceled %v", got)
	}
	if p.Percent != 40 || p.Steps[1].State != model.StepActive {
		t.Fatal("endProgress changed its input")
	}
}

// Wait sees each end of a job, also of one that never ran, and a retry starts a new wait.
func TestWait(t *testing.T) {
	q := New("n1")
	defer q.Close()
	ctx := context.Background()
	soon := func(id string) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return q.Wait(ctx, id)
	}
	first := newGate()
	a := q.mustEnqueue(Spec{Kind: "k", Run: first.run})
	b := q.mustEnqueue(Spec{Kind: "k", After: []string{a.ID}, Run: newGate().run})
	first.waitStarted(t)
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := q.Wait(short, b.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a job that waits: %v", err)
	}
	first.release <- errors.New("no space")
	for _, id := range []string{a.ID, b.ID, "job_unknown"} {
		if err := soon(id); err != nil {
			t.Fatalf("job %s: %v", id, err)
		}
	}
	if _, err := q.Retry(a.ID); err != nil {
		t.Fatal(err)
	}
	first.waitStarted(t)
	waited := make(chan error, 1)
	go func() { waited <- soon(b.ID) }()
	select {
	case err := <-waited:
		t.Fatalf("a wait for the retry ends before the retry: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if _, err := q.Cancel(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-waited; err != nil {
		t.Fatal(err)
	}
}

// A job without a retry does not run again. While it stays in the list, it keeps nothing of its functions.
func TestEndedJobWithoutRetryKeepsNoData(t *testing.T) {
	q := New("n1")
	defer q.Close()
	for state, cancel := range map[string]bool{model.JobDone: false, model.JobFailed: false, model.JobCanceled: true} {
		cleaned := make(chan struct{}, 1)
		id, data := func() (string, weak.Pointer[[4096]byte]) {
			data := new([4096]byte)
			j := q.mustEnqueue(Spec{Kind: "k", NoRetry: true, Run: func(ctx context.Context, _ func(*model.Progress)) error {
				data[0]++
				if cancel {
					<-ctx.Done()
					return ctx.Err()
				}
				if state == model.JobFailed {
					return errors.New("no way")
				}
				return nil
			}, OnCancel: func() { data[1]++; cleaned <- struct{}{} }})
			return j.ID, weak.Make(data)
		}()
		if cancel {
			if _, err := q.Cancel(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			<-cleaned
		}
		for j, _ := q.Get(id); j.State != state; j, _ = q.Get(id) {
			if ended(j.State) || j.State == model.JobDone || j.ID == "" {
				t.Fatalf("job %+v, want %s", j, state)
			}
			time.Sleep(time.Millisecond)
		}
		for end := time.Now().Add(5 * time.Second); data.Value() != nil; time.Sleep(time.Millisecond) {
			runtime.GC()
			if time.Now().After(end) {
				t.Fatalf("a job that is %s keeps its data", state)
			}
		}
	}
}

// A retry can take a job with it that was queued before a job that it needs. The retried jobs run in the order of their
// dependencies, so a job that waits never blocks the job that it waits for (#102).
func TestRetryInTheOrderOfTheDependencies(t *testing.T) {
	q := New("n1")
	defer q.Close()
	var fails atomic.Bool
	fails.Store(true)
	run := func(context.Context, func(*model.Progress)) error {
		if fails.Load() {
			return errors.New("no network")
		}
		return nil
	}
	hold := newGate()
	spec := func(title string, run func(context.Context, func(*model.Progress)) error, after ...string) model.Job {
		return q.mustEnqueue(Spec{Kind: "k", Title: title, Engine: "e", Heavy: true, After: after, Run: run})
	}
	first := spec("other", hold.run)
	hold.waitStarted(t)
	install := spec("install", run)
	start := spec("start", run, install.ID)
	image := spec("image", run, start.ID)
	if _, err := q.Cancel(context.Background(), image.ID); err != nil {
		t.Fatal(err)
	}
	hold.release <- nil
	waitState(t, q, first.ID, model.JobDone)
	waitState(t, q, start.ID, model.JobFailed)
	if _, err := q.Retry(install.ID); err != nil {
		t.Fatal(err)
	}
	waitState(t, q, start.ID, model.JobFailed)
	fails.Store(false)
	if _, err := q.Retry(image.ID); err != nil {
		t.Fatal(err)
	}
	for _, j := range []model.Job{install, start, image} {
		waitState(t, q, j.ID, model.JobDone)
	}
}

// Two jobs with one Key are never active at the same time: a retry is refused, also when it would take the second one
// with it.
func TestRetryRefusesASecondJobWithTheKey(t *testing.T) {
	ctx := context.Background()
	boom := func(context.Context, func(*model.Progress)) error { return errors.New("boom") }
	refused := func(t *testing.T, q *Queue, id, other string, want map[string]string) {
		t.Helper()
		if _, err := q.Retry(id); statusOf(err) != http.StatusConflict || !strings.Contains(err.Error(), "because the job "+other+" does the same work") {
			t.Errorf("retry of %s = %v, want a conflict with %s", id, err, other)
		}
		for id, state := range want {
			if j, _ := q.Get(id); j.State != state {
				t.Errorf("job %s is %s, want %s", id, j.State, state)
			}
		}
	}
	t.Run("the job itself", func(t *testing.T) {
		q := New("n1")
		defer q.Close()
		old := q.mustEnqueue(Spec{Kind: "k", Key: "x", Run: boom})
		waitState(t, q, old.ID, model.JobFailed)
		g := newGate()
		now := q.mustEnqueue(Spec{Kind: "k", Key: "x", Run: g.run})
		g.waitStarted(t)
		refused(t, q, old.ID, now.ID, map[string]string{old.ID: model.JobFailed, now.ID: model.JobRunning})
		g.release <- nil
		waitState(t, q, now.ID, model.JobDone)
		if _, err := q.Retry(old.ID); err != nil {
			t.Errorf("a retry after the end of the other job = %v", err)
		}
	})
	t.Run("a job that it needs", func(t *testing.T) {
		q := New("n1")
		defer q.Close()
		dl := q.mustEnqueue(Spec{Kind: "k", Key: "dl", Run: boom})
		ld := q.mustEnqueue(Spec{Kind: "k", After: []string{dl.ID}, Run: boom})
		waitState(t, q, ld.ID, model.JobFailed)
		g := newGate()
		now := q.mustEnqueue(Spec{Kind: "k", Key: "dl", Run: g.run})
		g.waitStarted(t)
		refused(t, q, ld.ID, now.ID, map[string]string{dl.ID: model.JobFailed, ld.ID: model.JobFailed, now.ID: model.JobRunning})
		g.release <- nil
	})
	t.Run("the finished job that wrote its file", func(t *testing.T) {
		q := New("n1")
		defer q.Close()
		ok := func(context.Context, func(*model.Progress)) error { return nil }
		dl := q.mustEnqueue(Spec{Kind: "k", Key: "dl", File: "f", Write: true, Run: ok})
		ld := q.mustEnqueue(Spec{Kind: "k", After: []string{dl.ID}, File: "f", Run: boom})
		waitState(t, q, ld.ID, model.JobFailed)
		g := newGate()
		now := q.mustEnqueue(Spec{Kind: "k", Key: "dl", File: "f", Write: true, Run: g.run})
		g.waitStarted(t)
		refused(t, q, ld.ID, now.ID, map[string]string{dl.ID: model.JobDone, ld.ID: model.JobFailed, now.ID: model.JobRunning})
		g.release <- nil
	})
	t.Run("a job that comes back with it", func(t *testing.T) {
		q := New("n1")
		defer q.Close()
		g := newGate()
		install := q.mustEnqueue(Spec{Kind: "k", Run: g.run})
		g.waitStarted(t)
		old := q.mustEnqueue(Spec{Kind: "k", Key: "x", After: []string{install.ID}, Run: boom})
		if _, err := q.Cancel(ctx, old.ID); err != nil {
			t.Fatal(err)
		}
		now := q.mustEnqueue(Spec{Kind: "k", Key: "x", After: []string{install.ID}, Run: boom})
		g.release <- errors.New("boom")
		waitState(t, q, now.ID, model.JobFailed)
		refused(t, q, old.ID, now.ID, map[string]string{install.ID: model.JobFailed, old.ID: model.JobCanceled, now.ID: model.JobFailed})
	})
}

// A job that runs again needs its file again, so the finished job that wrote it runs before it. Other finished jobs that
// it needs do not run again.
func TestRetryWritesTheFileAgain(t *testing.T) {
	q := New("n1")
	defer q.Close()
	var installs, writes atomic.Int32
	count := func(n *atomic.Int32) func(context.Context, func(*model.Progress)) error {
		return func(context.Context, func(*model.Progress)) error { n.Add(1); return nil }
	}
	install := q.mustEnqueue(Spec{Kind: "k", Run: count(&installs)})
	dl := q.mustEnqueue(Spec{Kind: "k", After: []string{install.ID}, File: "f", Write: true, Run: count(&writes)})
	g := newGate()
	ld := q.mustEnqueue(Spec{Kind: "k", After: []string{install.ID, dl.ID}, File: "f", Run: g.run})
	g.waitStarted(t)
	if _, err := q.Cancel(context.Background(), ld.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Retry(ld.ID); err != nil {
		t.Fatal(err)
	}
	g.waitStarted(t)
	if installs.Load() != 1 || writes.Load() != 2 {
		t.Errorf("%d installs and %d writes, want 1 and 2", installs.Load(), writes.Load())
	}
	g.release <- nil
	waitState(t, q, ld.ID, model.JobDone)
}
