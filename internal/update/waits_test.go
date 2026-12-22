package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// waitQueue is a job queue of a test, with a clock that the test moves.
type waitQueue struct {
	*jobs.Queue
	t   *testing.T
	mu  sync.Mutex
	add time.Duration
}

func newWaitQueue(t *testing.T) *waitQueue {
	q := &waitQueue{t: t}
	q.Queue = jobs.New("n1", jobs.WithClock(func() time.Time {
		q.mu.Lock()
		defer q.mu.Unlock()
		return time.Now().Add(q.add)
	}))
	t.Cleanup(q.Close)
	return q
}

func (q *waitQueue) forward(d time.Duration) {
	q.mu.Lock()
	q.add += d
	q.mu.Unlock()
}

// block queues a job of kind that runs until end is called, or until a cancel.
func (q *waitQueue) block(kind, title string) (id string, end func()) {
	q.t.Helper()
	done := make(chan struct{})
	j, err := q.Enqueue(jobs.Spec{Kind: kind, Title: title, Engine: "docker", Target: title, Heavy: kind == model.JobImageBuild || kind == model.JobImageLoad,
		Run: func(ctx context.Context, _ func(*model.Progress)) error {
			select {
			case <-done:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}})
	if err != nil {
		q.t.Fatal(err)
	}
	return j.ID, func() {
		close(done)
		waitFor(q.t, "the end of "+title, func() bool { j, _ := q.Get(j.ID); return j.State == model.JobDone })
	}
}

func (q *waitQueue) end(id string) model.Job {
	q.t.Helper()
	var j model.Job
	waitFor(q.t, "the end of the update job", func() bool {
		j, _ = q.Get(id)
		return j.State != model.JobRunning && j.State != model.JobQueued
	})
	return j
}

// refusal checks that err is the 409 of an update that waits for the job title.
func refusal(t *testing.T, err error, title string) {
	t.Helper()
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.HTTPStatus() != 409 || ce.ErrorCode() != model.ErrConflict || !strings.Contains(ce.Msg, fmt.Sprintf("%q", title)) {
		t.Fatalf("want a refusal that names %q, got %v", title, err)
	}
}

// Update now, the upgrade of a node and the upgrade of a relay host refuse at the click while a job runs or
// waits that the restart loses. A recording continues after the restart, so it does not block.
func TestUpgradeWaitsForJobs(t *testing.T) {
	for _, by := range []Caller{ByLocal, ByNode, ByRelay} {
		s := newCLISetup(t)
		q := newWaitQueue(t)
		cfg := s.config()
		cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
		cfg.RelayHost = func() bool { return by == ByRelay }
		m := New(cfg)
		defer m.Close()
		up := func() (model.UpgradeResponse, error) { return m.Upgrade(context.Background(), Request{By: by}) }

		_, endRec := q.block(model.JobRecording, "Record dev")
		for _, j := range []struct{ kind, title string }{
			{model.JobImageBuild, "Build Desktop image"}, {model.JobImageDownload, "Download Desktop image"}, {model.JobDenClone, "Clone dev to dev-copy"},
		} {
			_, end := q.block(j.kind, j.title)
			_, err := up()
			refusal(t, err, j.title)
			end()
		}
		// The load waits behind a build that is past the limit: the queued job alone blocks.
		stuck, endBuild := q.block(model.JobImageBuild, "Build Shell image")
		q.forward(jobs.RestartLimit)
		queued, endLoad := q.block(model.JobImageLoad, "Load Desktop image")
		if j, _ := q.Get(queued); j.State != model.JobQueued {
			t.Fatalf("the load does not wait: %+v", j)
		}
		_, err := up()
		refusal(t, err, "Load Desktop image")
		if s.launched() != nil || len(ListRuns(s.home)) != 0 {
			t.Fatalf("caller %d: an update started", by)
		}
		if j, _ := q.Get(stuck); j.State != model.JobRunning {
			t.Fatalf("the refusal changed the job: %+v", j)
		}
		endBuild()
		endLoad()

		res, err := up()
		if err != nil || res.Job == nil {
			t.Fatalf("caller %d without a blocking job: %+v %v", by, res, err)
		}
		if j := q.end(res.Job.ID); j.State != model.JobDone || s.launched() == nil {
			t.Fatalf("caller %d: job %+v", by, j)
		}
		endRec()
	}
}

// A job that never ends blocks until the limit, not longer.
func TestUpgradeStopsWaitingForAStuckJob(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
	m := New(cfg)
	defer m.Close()
	q.block(model.JobImageBuild, "Build Desktop image")
	q.forward(jobs.RestartLimit - time.Minute)
	_, err := m.Apply(context.Background())
	refusal(t, err, "Build Desktop image")
	if !strings.Contains(err.Error(), "at most 6 hours") {
		t.Fatalf("the refusal does not tell the limit: %v", err)
	}
	q.forward(time.Minute)
	res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
	if err != nil {
		t.Fatalf("after the limit: %v", err)
	}
	if j := q.end(res.Job.ID); j.State != model.JobDone || s.launched() == nil {
		t.Fatalf("after the limit: job %+v", j)
	}
}

// installedManager is a server with an installed update that waits for the restart.
func installedManager(t *testing.T) (*cliSetup, *waitQueue, *Manager) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
	m := New(cfg)
	t.Cleanup(m.Close)
	if _, err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.installed, m.state = true, model.UpdateReady
	m.mu.Unlock()
	return s, q, m
}

// Update now of an update that is installed already only restarts: it waits for the jobs too.
func TestInstalledUpdateWaitsForJobs(t *testing.T) {
	for _, kind := range []string{model.JobRuntime, model.JobImageBuild} {
		s, q, m := installedManager(t)
		_, end := q.block(kind, "The job")
		_, err := m.Apply(context.Background())
		refusal(t, err, "The job")
		if s.launched() != nil || m.Status().State != model.UpdateReady {
			t.Fatalf("restarted under a %s job: %+v", kind, m.Status())
		}
		end()
		if _, err := m.Apply(context.Background()); err != nil || s.launched() == nil {
			t.Fatalf("no restart without a job: %v", err)
		}
		if _, err := q.Enqueue(jobs.Spec{Kind: kind, Title: "Late"}); err == nil {
			t.Fatal("a job got into the queue while Knoll restarts")
		}
	}
}

// A job starts while the update downloads: the update stays ready, nothing restarts, and the error names the
// job. The next click installs it.
func TestJobStartsDuringTheDownload(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
	hub := &hubFiles{repo: s.repo, rel: s.repo.find("v0.2.91")}
	s.repo.token = "ghp_private" // the job reads the files of the hub, so the test sees the download
	m := New(cfg)
	defer m.Close()
	var end func()
	files := func(ctx context.Context, name string) (io.ReadCloser, int64, error) {
		if name == s.plan.Asset(v0291) {
			_, end = q.block(model.JobImageBuild, "Build Desktop image")
		}
		return hub.open(ctx, name)
	}
	res, err := m.Upgrade(context.Background(), Request{By: ByNode, Version: v0291, Files: files})
	if err != nil {
		t.Fatal(err)
	}
	j := q.end(res.Job.ID)
	st := m.Status()
	for what, text := range map[string]string{"job": j.Error, "status": st.Error} {
		if !strings.Contains(text, `"Build Desktop image"`) || !strings.Contains(text, "ready to install") {
			t.Errorf("the %s does not name the job: %q", what, text)
		}
	}
	if j.State != model.JobFailed || st.State != model.UpdateReady || st.Installed || s.launched() != nil || len(ListRuns(s.home)) != 0 {
		t.Fatalf("job %+v, status %+v", j, st)
	}
	end()
	res, err = m.Upgrade(context.Background(), Request{By: ByNode, Version: v0291, Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if j := q.end(res.Job.ID); j.State != model.JobDone || s.launched() == nil || m.Status().Error != "" {
		t.Fatalf("second upgrade: job %+v, status %+v", j, m.Status())
	}
}

// enqueues reports whether the queue takes a build now.
func (q *waitQueue) enqueues() bool {
	_, err := q.Enqueue(jobs.Spec{Kind: model.JobImageBuild, Title: "Build Shell image"})
	return err == nil
}

// From the last check on, the queue refuses new jobs. Each end without a restart opens it again: a failed run,
// an updater that does not start, and an install that needs no restart.
func TestInstallHoldsTheQueue(t *testing.T) {
	for _, tt := range []struct {
		name    string
		restart bool
		start   func(s *cliSetup) error // the updater, after the test looked at the queue
		state   string
	}{
		{"failed run", true, func(s *cliSetup) error {
			f := ListRuns(s.home)[0]
			f.Run.State, f.Run.Result, f.UpdaterPID = model.UpdateRunFailed, "Update failed", 1
			return WriteRun(s.home, f)
		}, model.JobFailed},
		{"no updater", true, func(*cliSetup) error { return errors.New("no updater") }, model.JobFailed},
		{"no restart", false, func(s *cliSetup) error {
			f := ListRuns(s.home)[0]
			f.Run.State, f.UpdaterPID = model.UpdateRunSucceeded, 1
			return WriteRun(s.home, f)
		}, model.JobDone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newCLISetup(t)
			q := newWaitQueue(t)
			cfg := s.config()
			cfg.FirstCheck, cfg.Jobs = time.Hour, q.Queue
			if tt.restart {
				cfg.Restart = s.restart
			}
			took := false
			cfg.StartUpdater = func(_, id string) error {
				took = took || q.enqueues()
				return tt.start(s)
			}
			m := New(cfg)
			defer m.Close()
			res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
			if err != nil {
				t.Fatal(err)
			}
			if j := q.end(res.Job.ID); j.State != tt.state {
				t.Fatalf("job %+v", j)
			}
			if took {
				t.Error("the queue took a build while the updater ran")
			}
			if !q.enqueues() {
				t.Error("the queue stays closed after the run")
			}
		})
	}
}

// A cancel of the update job does not stop the updater: the queue stays closed until the updater ends.
func TestCanceledInstallHoldsUntilTheUpdaterEnds(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
	started := make(chan string, 1)
	cfg.StartUpdater = func(_, id string) error {
		f, err := ReadRun(s.home, id)
		if err != nil {
			return err
		}
		f.UpdaterPID = os.Getpid()
		defer func() { started <- id }()
		return WriteRun(s.home, f)
	}
	m := New(cfg)
	defer m.Close()
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	id := <-started
	if j, err := q.Cancel(context.Background(), id); err != nil || j.State != model.JobCanceled {
		t.Fatalf("cancel: %+v %v", j, err)
	}
	if q.enqueues() {
		t.Fatal("the queue took a build while the updater still ran")
	}
	f, err := ReadRun(s.home, id)
	if err != nil {
		t.Fatal(err)
	}
	f.Run.State = model.UpdateRunFailed
	if err := WriteRun(s.home, f); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the open queue", q.enqueues)
}

// A new process that takes over a running update does not close its queue: the restart is over.
func TestAdoptedRunDoesNotHoldTheQueue(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	f := NewRunFile(NewRequest(s.plan, s.home, NewRunID(), Version{Minor: 2, Patch: 90}, v0291), time.Now())
	f.UpdaterPID = os.Getpid()
	if err := WriteRun(s.home, f); err != nil {
		t.Fatal(err)
	}
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Version = time.Hour, q.Queue, "v0.2.91"
	m := New(cfg)
	defer m.Close()
	if st := m.Status(); st.State != model.UpdateInstalling {
		t.Fatalf("status %+v", st)
	}
	if !q.enqueues() {
		t.Fatal("the adopted update closed the queue")
	}
}

// Auto mode with the .deb: the root helper restarts knoll.service after the install, so the install waits for an
// image job, and a later check installs the update.
func TestAutoDebWaitsForJobs(t *testing.T) {
	s := newPkgSetup(t, debTestPlan)
	h := &debHelper{sock: rootSocket(t)}
	h.serve(t)
	s.root.Client = &roothelper.Client{Path: h.sock}
	s.setSys(DebSystem{RootHelper: true})
	SaveSettings(s.home, model.UpdateModeAuto, "", nil)
	q := newWaitQueue(t)
	_, end := q.block(model.JobImageBuild, "Build Desktop image")
	cfg := s.config()
	cfg.Jobs, cfg.FirstCheck, cfg.Interval = q.Queue, time.Millisecond, 20*time.Millisecond
	m := New(cfg)
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)
	var j model.Job
	waitFor(t, "an update that ends", func() bool {
		i := slices.IndexFunc(q.List(), func(x model.Job) bool { return x.Kind == model.JobAppUpdate && x.State != model.JobRunning })
		if i >= 0 {
			j = q.List()[i]
		}
		return i >= 0
	})
	if got := h.installed(); len(got) != 0 || j.State == model.JobDone {
		t.Fatalf("installed %q under a build: %+v", got, j)
	}
	if !strings.Contains(j.Error, `"Build Desktop image"`) || !strings.Contains(j.Error, "The next check installs the update") {
		t.Fatalf("job %+v", j)
	}
	end()
	waitFor(t, "the end of the install", func() bool {
		return len(h.installed()) == 1 && slices.ContainsFunc(q.List(), func(x model.Job) bool { return x.Kind == model.JobAppUpdate && x.State == model.JobDone })
	})
}

// The quit of the desktop app in auto mode: a job that runs at the check makes the update wait for the next
// quit, also when the quit then cancels the job.
func TestAtQuitWaitsForJobs(t *testing.T) {
	s := newCLISetup(t)
	SaveSettings(s.home, model.UpdateModeAuto, "", nil)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.Desktop, cfg.Quit, cfg.Jobs = true, func() {}, q.Queue
	starts := make(chan string, 1)
	cfg.StartUpdater = func(_, id string) error {
		f, err := ReadRun(s.home, id)
		if err != nil {
			return err
		}
		f.UpdaterPID = os.Getpid()
		starts <- id
		return WriteRun(s.home, f)
	}
	m := New(cfg)
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	go m.Run(ctx)
	waitFor(t, "the download", func() bool { return m.Status().State == model.UpdateReady })
	cancel()

	id, _ := q.block(model.JobRuntime, "Install Built-in runtime")
	install := m.AtQuit()
	if _, err := q.Cancel(context.Background(), id); err != nil { // the quit closes the server
		t.Fatal(err)
	}
	install()
	if len(starts) != 0 {
		t.Fatal("the update installs after the quit canceled a job")
	}
	m.AtQuit()()
	if len(starts) != 1 {
		t.Fatal("no install at a quit without a job")
	}
}

// Without a job, an update makes the same steps as before: one look at the engines at the click and one before
// the install, and no wait.
func TestUpgradeWithoutJobs(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	var mu sync.Mutex
	looks := 0
	cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
	cfg.Busy = func(context.Context) string { mu.Lock(); defer mu.Unlock(); looks++; return "" }
	m := New(cfg)
	defer m.Close()
	res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
	if err != nil {
		t.Fatal(err)
	}
	if j := q.end(res.Job.ID); j.State != model.JobDone || len(q.List()) != 1 {
		t.Fatalf("jobs %+v", q.List())
	}
	mu.Lock()
	defer mu.Unlock()
	if looks != 2 || len(s.launches) != 1 {
		t.Fatalf("%d looks, launches %+v", looks, s.launches)
	}
}
