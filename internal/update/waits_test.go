package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	q.Queue = jobs.New("n1", jobs.WithClock(q.now))
	t.Cleanup(q.Close)
	return q
}

func (q *waitQueue) now() time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	return time.Now().Add(q.add)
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

// refusal checks that err is the 409 of an update that waits for what (jobs.Waiting), or for the job with that title.
func refusal(t *testing.T, err error, what string) {
	t.Helper()
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.HTTPStatus() != 409 || ce.ErrorCode() != model.ErrConflict ||
		!strings.HasPrefix(ce.Msg, what) && !strings.Contains(ce.Msg, fmt.Sprintf("%q", what)) {
		t.Fatalf("want a refusal that names %q, got %v", what, err)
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
		for _, j := range []struct{ kind, title, what string }{
			{model.JobImageBuild, "Build Desktop image", "Build Desktop image"},
			{model.JobImageDownload, "Download Desktop image", "Download Desktop image"},
			{model.JobDenClone, "Clone dev to dev-copy", "A den clone runs"},
		} {
			_, end := q.block(j.kind, j.title)
			_, err := up()
			refusal(t, err, j.what)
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

// A job starts while the update downloads: nothing restarts, and the error names the job. The state is error, so a
// client that follows the update ends, also an older one. The download stays, also after a check. The reason goes with
// the job, but not in the first 5 seconds, and the next click installs the update.
func TestJobStartsDuringTheDownload(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart, cfg.Now = time.Hour, q.Queue, s.restart, q.now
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
		if !strings.Contains(text, `"Build Desktop image"`) || !strings.HasSuffix(text, ". The update is downloaded") {
			t.Errorf("the %s does not name the job: %q", what, text)
		}
	}
	if j.State != model.JobFailed || st.State != model.UpdateError || st.WaitsUntil == nil || st.Installed || s.launched() != nil || len(ListRuns(s.home)) != 0 {
		t.Fatalf("job %+v, status %+v", j, st)
	}
	s.repo.token = ""
	if st, _ := m.Check(context.Background()); st.State != model.UpdateError || !strings.Contains(st.Error, `"Build Desktop image"`) || !m.readyAtQuit() {
		t.Fatalf("after a check: %+v", st)
	}
	end()
	if st := m.Status(); st.State != model.UpdateError || !strings.Contains(st.Error, `"Build Desktop image"`) {
		t.Fatalf("a client that polls does not see the reason: %+v", st)
	}
	q.forward(time.Hour)
	_, end = q.block(model.JobDenClone, "Clone dev to dev-copy")
	if st := m.Status(); st.State != model.UpdateError || !strings.HasPrefix(st.Error, "A den clone runs") || !strings.Contains(st.Error, "at most 5 hours.") {
		t.Fatalf("the reason is not the job that blocks now: %+v", st)
	}
	end()
	if st := m.Status(); st.State != model.UpdateReady || st.Error != "" {
		t.Fatalf("the reason stays after the job: %+v", st)
	}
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

// From the last check on, the queue refuses new jobs. Each end without a restart opens it again: a failed run, and an
// updater that does not start. An install that restarts nothing does not wait for jobs, and the queue stays open.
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
			if !tt.restart {
				q.block(model.JobImageBuild, "Build Desktop image")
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
			if took == tt.restart {
				t.Errorf("the queue took a build while the updater ran: %v, with a restart: %v", took, tt.restart)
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
// image job, and the first check without a job installs the update.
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
		js := q.List()
		i := slices.IndexFunc(js, func(x model.Job) bool { return x.Kind == model.JobAppUpdate && x.State != model.JobRunning })
		if i >= 0 {
			j = js[i]
		}
		return i >= 0
	})
	if got := h.installed(); len(got) != 0 || j.State == model.JobDone {
		t.Fatalf("installed %q under a build: %+v", got, j)
	}
	if !strings.Contains(j.Error, `"Build Desktop image"`) || !strings.Contains(j.Error, "The update is downloaded") {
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

// Without a job, an update does not wait. It looks at the runtimes two times: at the click and before the install.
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

// Jobs that follow each other, with an overlap or a gap, and a runtime that never ends its start keep an update away for
// 6 hours, not longer. Then the next try installs, and the restart cancels the job that runs.
func TestUpgradeWaitsAtMostTheLimit(t *testing.T) {
	for _, jobless := range []bool{false, true} {
		s := newCLISetup(t)
		q := newWaitQueue(t)
		cfg := s.config()
		cfg.FirstCheck, cfg.Jobs, cfg.Restart, cfg.Now = time.Hour, q.Queue, s.restart, q.now
		if jobless {
			cfg.Busy = func(context.Context) string { return "The runtime Docker is being set up" }
		}
		m := New(cfg)
		defer m.Close()
		var until time.Time
		end := func() {}
		for hour := range 6 {
			if !jobless {
				before := end
				_, end = q.block(model.JobDenClone, fmt.Sprintf("Clone dev to copy-%d", hour))
				before() // the two clones overlap
			}
			_, err := m.Apply(context.Background())
			refusal(t, err, map[bool]string{true: "The runtime Docker is being set up", false: "A den clone runs"}[jobless])
			st := m.Status()
			if st.WaitsUntil == nil || hour > 0 && !st.WaitsUntil.Equal(until) {
				t.Fatalf("after %d hours: the wait ends at %v, before: %v", hour, st.WaitsUntil, until)
			}
			until = *st.WaitsUntil
			if want := fmt.Sprintf("at most %d hour", 6-hour); !strings.Contains(err.Error(), want) {
				t.Fatalf("after %d hours: %v", hour, err)
			}
			if hour%2 == 1 {
				end() // a gap before the next clone
				end = func() {}
			}
			q.forward(time.Hour)
		}
		if !jobless {
			q.block(model.JobDenClone, "Clone dev to last")
		}
		res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
		if err != nil {
			t.Fatalf("after the limit: %v", err)
		}
		if j := q.end(res.Job.ID); j.State != model.JobDone || s.launched() == nil {
			t.Fatalf("after the limit: %+v", j)
		}
	}
}

// The wait is a file: a new process goes on with it (the desktop app quits between two tries). It ends with the version,
// and 7 days after the last refusal, so an old refusal does not cancel a new job.
func TestWaitOutlivesTheProcess(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	_, end := q.block(model.JobImageBuild, "Build Desktop image")
	defer end()
	start := func(version string) *Manager {
		cfg := s.config()
		cfg.FirstCheck, cfg.Jobs, cfg.Restart, cfg.Now, cfg.Version = time.Hour, q.Queue, s.restart, q.now, version
		m := New(cfg)
		t.Cleanup(m.Close)
		return m
	}
	refused := func(m *Manager) time.Time {
		t.Helper()
		if err := m.waits(context.Background()); err == nil {
			t.Fatal("the update does not wait")
		}
		return *m.Status().WaitsUntil
	}
	first := refused(start("v0.2.90"))
	q.forward(5 * time.Hour)
	m := start("v0.2.90")
	if got := refused(m); !got.Equal(first) {
		t.Fatalf("a new process waits until %v, not %v", got, first)
	}
	if st := start("v0.2.91").Status(); st.WaitsUntil != nil {
		t.Fatalf("the new version still waits: %v", st.WaitsUntil)
	}
	q.forward(23 * time.Hour)
	q.block(model.JobImageBuild, "Build Shell image")
	if err := m.waits(context.Background()); err != nil {
		t.Fatalf("after the limit: %v", err)
	}
	q.forward(7 * 24 * time.Hour)
	q.block(model.JobDenClone, "Clone dev to dev-copy")
	if got := refused(m); !got.After(first.Add(7 * 24 * time.Hour)) {
		t.Fatalf("an old refusal still counts: %v", got)
	}
}

// One update owns the state from the click until the end of its install: a second click between the download and the
// start of the updater is refused.
func TestSecondClickBeforeTheInstall(t *testing.T) {
	s := newPkgSetup(t, debTestPlan)
	h := &debHelper{sock: rootSocket(t)}
	h.serve(t)
	s.root.Client = &roothelper.Client{Path: h.sock}
	s.setSys(DebSystem{RootHelper: true})
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs = time.Hour, q.Queue
	entered, goOn := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	cfg.Busy = func(context.Context) string {
		// Stop at the look before the install, not at the one of the click.
		if slices.ContainsFunc(q.List(), func(j model.Job) bool { return j.Kind == model.JobAppUpdate }) && paused.CompareAndSwap(false, true) {
			close(entered)
			<-goOn
		}
		return ""
	}
	m := New(cfg)
	defer m.Close()
	res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	_, err = m.Upgrade(context.Background(), Request{By: ByNode})
	close(goOn)
	if err == nil || !strings.Contains(err.Error(), "An update of Knoll runs already") {
		t.Errorf("second click: %v", err)
	}
	q.end(res.Job.ID)
	if n, runs := len(h.installed()), len(ListRuns(s.home)); n != 1 || runs != 1 {
		t.Fatalf("%d installs, %d runs", n, runs)
	}
}

// startsDuringDownload runs an upgrade of a server or an app during whose download a build starts, and returns the
// manager, the end of the build and the error of the update job.
func startsDuringDownload(t *testing.T, s *cliSetup, q *waitQueue, by Caller, change func(*Config)) (m *Manager, end func(), why string) {
	t.Helper()
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
	change(&cfg)
	hub := &hubFiles{repo: s.repo, rel: s.repo.find("v0.2.91")}
	s.repo.token = "ghp_private"
	SaveSettings(s.home, model.UpdateModeAuto, "", nil)
	m = New(cfg)
	t.Cleanup(m.Close)
	res, err := m.Upgrade(context.Background(), Request{By: by, Version: v0291, Files: func(ctx context.Context, name string) (io.ReadCloser, int64, error) {
		if name == s.plan.Asset(v0291) {
			_, end = q.block(model.JobImageBuild, "Build Desktop image")
		}
		return hub.open(ctx, name)
	}})
	if err != nil {
		t.Fatal(err)
	}
	why = q.end(res.Job.ID).Error
	s.repo.token = ""
	return m, end, why
}

// No later check is sure: a relay host has none, and a check can fail. So the reason does not promise one, also in auto mode.
func TestWaitDoesNotPromiseACheck(t *testing.T) {
	for _, relay := range []bool{true, false} {
		s := newCLISetup(t)
		by := map[bool]Caller{true: ByRelay, false: ByNode}[relay]
		_, _, why := startsDuringDownload(t, s, newWaitQueue(t), by, func(c *Config) { c.RelayHost = func() bool { return relay } })
		if strings.Contains(why, "check") || !strings.Contains(why, `"Build Desktop image"`) || !strings.Contains(why, "then update again") {
			t.Errorf("relay host %v: %q", relay, why)
		}
	}
}

// runs is a Config.StartUpdater whose updater runs until the test ends it: it sends the id of each run.
func (s *cliSetup) runs(started chan<- string) func(string, string) error {
	return func(_, id string) error {
		f, err := ReadRun(s.home, id)
		if err != nil {
			return err
		}
		f.UpdaterPID = os.Getpid()
		defer func() { started <- id }()
		return WriteRun(s.home, f)
	}
}

func updateJob(t *testing.T, q *waitQueue) string {
	t.Helper()
	js := q.List()
	i := slices.IndexFunc(js, func(j model.Job) bool { return j.Kind == model.JobAppUpdate })
	if i < 0 {
		t.Fatalf("no update job: %+v", js)
	}
	return js[i].ID
}

// Retry of the job that waited is an update like each other: it owns the state until its end, so no second one starts.
func TestRetryOfAWaitingUpdate(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	started := make(chan string, 4)
	m, end, _ := startsDuringDownload(t, s, q, ByNode, func(c *Config) { c.Now, c.StartUpdater = q.now, s.runs(started) })
	end()
	id := updateJob(t, q)
	if _, err := q.Retry(id); err != nil {
		t.Fatal(err)
	}
	<-started
	q.forward(time.Minute)
	if st := m.Status(); st.State != model.UpdateInstalling {
		t.Errorf("the updater runs, but the state is %s", st.State)
	}
	if _, err := m.Upgrade(context.Background(), Request{By: ByLocal}); err == nil || !strings.Contains(err.Error(), "An update of Knoll runs already") {
		t.Errorf("a second update during the install: %v", err)
	}
	if n := len(ListRuns(s.home)); n != 1 {
		t.Errorf("%d runs", n)
	}
}

// Retry of an old update job while another update installs does not touch that update.
func TestRetryDuringAnotherUpdate(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	started := make(chan string, 4)
	broken := true // the first updater does not start; no job runs when the test changes it
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
	run := s.runs(started)
	cfg.StartUpdater = func(exe, id string) error {
		if broken {
			return errors.New("no space left on device")
		}
		return run(exe, id)
	}
	m := New(cfg)
	defer m.Close()
	update := func() string {
		t.Helper()
		res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
		if err != nil {
			t.Fatal(err)
		}
		return res.Job.ID
	}
	refused := func(id, why string) {
		t.Helper()
		if _, err := q.Retry(id); err != nil {
			t.Fatal(err)
		}
		if j := q.end(id); j.State != model.JobFailed || !strings.Contains(j.Error, why) {
			t.Fatalf("retry: %+v", j)
		}
	}
	old := update()
	q.end(old)
	broken = false
	second := update()
	<-started
	staged := filepath.Join(filepath.Dir(s.target), ".knoll.new")
	before, err := os.Stat(staged)
	if err != nil {
		t.Fatal(err)
	}
	refused(old, "An update of Knoll runs already")
	if err := (&Manager{owner: old, state: model.UpdateChecking}).claim(old, model.UpdateDownloading); err == nil {
		t.Fatal("a retry takes the state from a check that runs")
	}
	if after, err := os.Stat(staged); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the retry changed the file that the updater installs: %v", err)
	}
	if st := m.Status(); st.State != model.UpdateInstalling || st.Error != "" {
		t.Fatalf("the retry changed the state: %+v", st)
	}

	// A cancel does not stop the updater: a retry of the job must wait for the end of its own run too.
	if _, err := q.Cancel(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	refused(second, "An update of Knoll runs already")
	f, err := ReadRun(s.home, second)
	if err != nil {
		t.Fatal(err)
	}
	f.Run.State = model.UpdateRunFailed
	if err := WriteRun(s.home, f); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Retry(second); err != nil {
		t.Fatal(err)
	}
	if id := <-started; id != second {
		t.Fatalf("run %s", id)
	}
}

// Retry does not install a version that is not the newest one any more.
func TestRetryOfAnOldVersion(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	starts := 0
	cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
	cfg.StartUpdater = func(string, string) error { starts++; return errors.New("no space left on device") }
	m := New(cfg)
	defer m.Close()
	res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
	if err != nil {
		t.Fatal(err)
	}
	q.end(res.Job.ID)
	before := starts
	s.repo.add(&fakeRelease{tag: "v0.2.92", files: map[string][]byte{s.plan.Asset(Version{Minor: 2, Patch: 92}): cliArchive(t, "0.2.92")}})
	if st, _ := m.Check(context.Background()); st.Latest != "0.2.92" {
		t.Fatalf("check: %+v", st)
	}
	if _, err := q.Retry(res.Job.ID); err != nil {
		t.Fatal(err)
	}
	if j := q.end(res.Job.ID); !strings.Contains(j.Error, "v0.2.91 is not the current one") || starts != before {
		t.Fatalf("retry: %+v, %d starts", j, starts-before)
	}
	if st := m.Status(); st.State != model.UpdateAvailable || st.Error != "" {
		t.Fatalf("status %+v", st)
	}
}

// A runtime that starts without a job has no cheap look: its reason stays until the next check.
func TestRuntimeReasonStaysUntilTheCheck(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart, cfg.Now = time.Hour, q.Queue, s.restart, q.now
	var looks atomic.Int32
	cfg.Busy = func(context.Context) string {
		if looks.Add(1) == 2 { // it starts during the download
			return "The runtime Docker is being set up"
		}
		return ""
	}
	m := New(cfg)
	defer m.Close()
	res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
	if err != nil {
		t.Fatal(err)
	}
	q.end(res.Job.ID)
	q.forward(time.Hour)
	if st := m.Status(); st.State != model.UpdateError || !strings.HasPrefix(st.Error, "The runtime Docker is being set up") || !strings.Contains(st.Error, "at most 5 hours.") {
		t.Fatalf("status %+v", st)
	}
	if st, _ := m.Check(context.Background()); st.State != model.UpdateReady || st.Error != "" || looks.Load() != 2 {
		t.Fatalf("after a check: %+v, %d looks", st, looks.Load())
	}
}

// exitStatus is the end of a program with this exit code.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

// Only an install that restarts this process waits for its jobs. Auto mode restarts no `knoll serve`: a system install
// restarts the other services, and the .deb restarts knoll.service when it runs, or when systemd does not tell it.
func TestInstallWaitsForItsOwnRestart(t *testing.T) {
	for _, tt := range []struct {
		name, method string
		auto         bool
		active       error // systemctl is-active
		want         bool
	}{
		{"system, Update now", model.UpdateMethodSystem, false, nil, true},
		{"system with another service, auto", model.UpdateMethodSystem, true, nil, false},
		{"deb, Update now, no service", model.UpdateMethodDeb, false, exitStatus(3), true},
		{"deb, auto, the service runs", model.UpdateMethodDeb, true, nil, true},
		{"deb, auto, the service does not run", model.UpdateMethodDeb, true, exitStatus(3), false},
		{"deb, auto, no service", model.UpdateMethodDeb, true, exitStatus(4), false},
		{"deb, auto, no systemd", model.UpdateMethodDeb, true, os.ErrNotExist, false},
		{"deb, auto, systemd does not answer", model.UpdateMethodDeb, true, exitStatus(1), true},
	} {
		s := newCLISetup(t)
		cfg := s.config()
		cfg.Plan.Method, cfg.Restart = tt.method, s.restart
		cfg.Run = func(context.Context, Command, func(string)) error { return tt.active }
		cfg.Units = func(context.Context, string, int) ([]SystemUnit, error) {
			return []SystemUnit{{Name: "knoll-relay.service"}}, nil
		}
		cfg.RootSystem = func() RootSystem { return RootSystem{RootHelper: true} }
		m := New(cfg)
		if tt.method == model.UpdateMethodSystem {
			m.systemRoot(context.Background(), true)
		}
		if got := m.restarts(context.Background(), m.mode(!tt.auto, false)); got != tt.want {
			t.Errorf("%s: waits %v", tt.name, got)
		}
		m.Close()
	}
}

// A user who quits the app one time a day, each day a little later, gets the update although a clone runs at each quit.
func TestAtQuitOnceADay(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	started := make(chan string, 4)
	m, end, _ := startsDuringDownload(t, s, q, ByNode, func(c *Config) {
		c.Desktop, c.Quit, c.Now, c.StartUpdater = true, func() {}, q.now, s.runs(started)
	})
	end()
	for day := range 2 {
		q.forward(24*time.Hour + 10*time.Minute)
		if day == 0 {
			q.forward(7 * 24 * time.Hour) // the refusal of the download is forgotten: the first quit starts a new wait
		}
		id, _ := q.block(model.JobDenClone, fmt.Sprintf("Clone dev to copy-%d", day))
		m.AtQuit()()
		if len(started) != day {
			t.Fatalf("day %d: %d installs", day, len(started))
		}
		if _, err := q.Cancel(context.Background(), id); err != nil { // the quit
			t.Fatal(err)
		}
	}
}

// An update of the desktop app that waits for a job installs at the quit, when the job ended.
func TestAtQuitInstallsAWaitingUpdate(t *testing.T) {
	s := newCLISetup(t)
	starts := make(chan string, 1)
	m, end, _ := startsDuringDownload(t, s, newWaitQueue(t), ByNode, func(c *Config) {
		c.Desktop, c.Quit = true, func() {}
		c.StartUpdater = func(_, id string) error {
			f, err := ReadRun(s.home, id)
			if err != nil {
				return err
			}
			f.UpdaterPID = os.Getpid()
			starts <- id
			return WriteRun(s.home, f)
		}
	})
	if st := m.Status(); st.State != model.UpdateError {
		t.Fatalf("status %+v", st)
	}
	end()
	m.AtQuit()()
	if len(starts) != 1 {
		t.Fatal("the quit does not install the update")
	}
}

// The status tells whether an update restarts a Knoll: the upgrade dialog warns about the jobs only then. The method
// service does not tell it, because Knoll restarts a service that its service manager starts again.
func TestStatusTellsIfAnUpdateRestarts(t *testing.T) {
	for _, tt := range []struct {
		name, method string
		restart      bool
		want         bool // NoRestart
	}{
		{"service that Knoll restarts", model.UpdateMethodService, true, false},
		{"service that the user restarts", model.UpdateMethodService, false, true},
		{"knoll serve in a terminal", model.UpdateMethodSelf, true, false},
		{"package", model.UpdateMethodDeb, false, false},
		{"system install that the user restarts, with another service", model.UpdateMethodSystem, false, true},
	} {
		s := newCLISetup(t)
		cfg := s.config()
		cfg.Plan.Method = tt.method
		cfg.Units = func(context.Context, string, int) ([]SystemUnit, error) {
			return []SystemUnit{{Name: "knoll-relay.service"}}, nil
		}
		cfg.RootSystem = func() RootSystem { return RootSystem{RootHelper: true} }
		if tt.restart {
			cfg.Restart = s.restart
		}
		m := New(cfg)
		if tt.method == model.UpdateMethodSystem {
			m.systemRoot(context.Background(), true)
		}
		if got := m.Status().NoRestart; got != tt.want {
			t.Errorf("%s: no restart %v", tt.name, got)
		}
		m.Close()
	}
}
