package update

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// followed is an update of a server whose updater is the test: the test writes the run file. The job is canceled.
type followed struct {
	*cliSetup
	t       *testing.T
	q       *waitQueue
	m       *Manager
	id      string
	started chan string
}

// cancelWhileItRuns starts an update, waits until the updater took the run, and cancels the job.
func cancelWhileItRuns(t *testing.T, change func(*Config)) *followed {
	t.Helper()
	f := &followed{cliSetup: newCLISetup(t), t: t, q: newWaitQueue(t), started: make(chan string, 4)}
	cfg := f.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart, cfg.StartUpdater = time.Hour, f.q.Queue, f.restart, f.runs(f.started)
	if change != nil {
		change(&cfg)
	}
	f.m = New(cfg)
	t.Cleanup(f.m.Close)
	if _, err := f.m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.id = <-f.started
	if j, err := f.q.Cancel(context.Background(), f.id); err != nil || j.State != model.JobCanceled {
		t.Fatalf("cancel: %+v %v", j, err)
	}
	return f
}

// write changes the run file, as the updater does.
func (f *followed) write(change func(*RunFile)) {
	f.t.Helper()
	r, err := ReadRun(f.home, f.id)
	if err != nil {
		f.t.Fatal(err)
	}
	change(r)
	if err := WriteRun(f.home, r); err != nil {
		f.t.Fatal(err)
	}
}

func (f *followed) end(state, result string) {
	f.t.Helper()
	f.write(func(r *RunFile) { r.Run.State, r.Run.Result = state, result })
}

// step writes a progress step and waits until the manager shows it: it read the run file before that.
func (f *followed) step(name string) {
	f.t.Helper()
	f.write(func(r *RunFile) { r.Run.Progress.Step = name })
	waitFor(f.t, "the step "+name, func() bool { p := f.m.Status().Progress; return p != nil && p.Step == name })
}

// refused checks that no second update starts while the updater runs.
func (f *followed) refused() {
	f.t.Helper()
	if _, err := f.m.Apply(context.Background()); err == nil || err.Error() != "An update of Knoll runs already" {
		f.t.Fatalf("Update now while the updater runs: %v", err)
	}
	f.m.auto(context.Background())
	if st := f.m.Status(); st.State != model.UpdateInstalling || len(f.started) != 0 || f.q.enqueues() {
		f.t.Fatalf("status %+v, %d more updaters", st, len(f.started))
	}
}

// A cancel of the job does not stop an updater that runs: the state, the progress and the hold of the queue follow it
// to its end, and the job stays canceled. After a failure, the state has the reason and Update now works again.
func TestCanceledUpdateFollowsTheUpdater(t *testing.T) {
	const failed, back = "Update failed, still on v0.2.90: no space left on device", "Update failed, back on v0.2.90: v0.2.91 did not answer"
	for _, c := range []struct {
		name  string
		end   func(f *followed)
		state string
		err   string
	}{
		{"failure", func(f *followed) { f.end(model.UpdateRunFailed, failed) }, model.UpdateError, failed},
		{"way back", func(f *followed) { f.end(model.UpdateRunRolledBack, back) }, model.UpdateError, back},
		{"dead updater", func(f *followed) {
			pid := deadPID(f.t)
			f.write(func(r *RunFile) { r.UpdaterPID = pid })
		}, model.UpdateError, "Update failed, still on v0.2.90: the updater stopped at “Install v0.2.91”"},
		{"the run file is gone", func(f *followed) { os.Remove(RunPath(f.home, f.id)) }, model.UpdateError,
			"Update failed, still on v0.2.90: the updater stopped at “Install v0.2.91”"},
		{"success", func(f *followed) {
			f.write(func(r *RunFile) { now := time.Now(); r.RestartAt = &now })
			waitFor(f.t, "the restart that the updater asks for", func() bool { return f.launched() != nil })
			f.end(model.UpdateRunSucceeded, "Updated to v0.2.91")
		}, model.UpdateIdle, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := cancelWhileItRuns(t, nil)
			f.refused()
			f.step("Install v0.2.91")
			c.end(f)
			waitFor(t, "the end of the update", func() bool { return f.m.Status().State == c.state })
			if st := f.m.Status(); st.Error != c.err || st.Progress != nil || st.Run.State == model.UpdateRunRunning {
				t.Fatalf("status %+v, run %+v", st, st.Run)
			}
			waitFor(t, "the open queue", f.q.enqueues)
			if j, _ := f.q.Get(f.id); j.State != model.JobCanceled {
				t.Fatalf("job %+v", j)
			}
			if c.state != model.UpdateError {
				return
			}
			f.q.waitIdle()
			if _, err := f.m.Apply(context.Background()); err != nil {
				t.Fatalf("Update now after the failure: %v", err)
			}
			if id := <-f.started; id == f.id {
				t.Fatal("no new run")
			}
		})
	}
}

// A run file that cannot be read for a moment is not gone: the updater still gets its restart.
func TestFollowReadsTheRunFileAgain(t *testing.T) {
	f := cancelWhileItRuns(t, nil) // no updater.lock, so only the run file tells of the updater
	good, err := os.ReadFile(RunPath(f.home, f.id))
	if err != nil {
		t.Fatal(err)
	}
	if err := configfile.WriteAtomic(RunPath(f.home, f.id), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * followPoll) // the manager reads it
	if err := configfile.WriteAtomic(RunPath(f.home, f.id), good, 0o600); err != nil {
		t.Fatal(err)
	}
	f.refused()
	f.write(func(r *RunFile) { now := time.Now(); r.RestartAt = &now })
	waitFor(t, "the restart", func() bool { return f.launched() != nil })
	f.end(model.UpdateRunSucceeded, "Updated to v0.2.91")
	waitFor(t, "the end of the update", func() bool { return f.m.Status().State == model.UpdateIdle })
}

// A run file that nobody can read any more, and no updater: the run ends with its last good state. While the updater
// runs, nothing ends.
func TestFollowEndsARunThatNobodyCanRead(t *testing.T) {
	old := updaterStartWait
	t.Cleanup(func() { updaterStartWait = old }) // after the Close of the manager
	updaterStartWait = 2 * followPoll
	updater := exec.Command("/bin/sleep", "60")
	if err := updater.Start(); err != nil {
		t.Fatal(err)
	}
	ends := sync.OnceFunc(func() { updater.Process.Kill(); updater.Wait() })
	defer ends()
	f := cancelWhileItRuns(t, nil)
	f.write(func(r *RunFile) { r.UpdaterPID = updater.Process.Pid })
	f.step("Install v0.2.91")
	if err := configfile.WriteAtomic(RunPath(f.home, f.id), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2*updaterStartWait + followPoll)
	f.refused()
	ends()
	waitFor(t, "the end of the update", func() bool { return f.m.Status().State == model.UpdateError })
	if st := f.m.Status(); st.Error != "Update failed, still on v0.2.90: the updater stopped at “Install v0.2.91”" || st.Run.State != model.UpdateRunFailed {
		t.Fatalf("status %+v, run %+v", st, st.Run)
	}
	waitFor(t, "the open queue", f.q.enqueues)
	if r, err := ReadRun(f.home, f.id); err != nil || !r.Reported {
		t.Fatalf("the run file: %+v %v", r, err)
	}
}

// An updater that ends before it takes the run has its reason only in updater.log.
func TestUpdaterDidNotStartNamesItsLog(t *testing.T) {
	defer func(d time.Duration) { updaterStartWait = d }(updaterStartWait)
	updaterStartWait = 0
	s := newCLISetup(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Restart, cfg.StartUpdater = time.Hour, s.restart, func(string, string) error { return nil }
	m := New(cfg)
	defer m.Close()
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end of the update", func() bool { return m.Status().State == model.UpdateError })
	if st := m.Status(); !strings.HasSuffix(st.Error, "the updater did not start, see updater.log") || !strings.Contains(st.Run.Error, UpdaterLog(s.home)) {
		t.Fatalf("error %q, run %+v", st.Error, st.Run)
	}
}

// The app that a canceled update must replace quits: the updater waits for it.
func TestCanceledUpdateQuitsTheApp(t *testing.T) {
	quit := make(chan struct{})
	launch, canceled := make(chan string, 1), make(chan struct{})
	s := newCLISetup(t)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Desktop, cfg.Quit = time.Hour, q.Queue, true, func() { close(quit) }
	run := s.runs(make(chan string, 1))
	cfg.StartUpdater = func(exe, id string) error {
		launch <- id
		<-canceled
		return run(exe, id)
	}
	m := New(cfg)
	defer m.Close()
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	q.cancelNow(<-launch)
	close(canceled)
	select {
	case <-quit:
	case <-time.After(10 * time.Second):
		t.Fatal("the app does not quit")
	}
}

// waitIdle waits until no job runs: Update now waits for them.
func (q *waitQueue) waitIdle() {
	q.t.Helper()
	waitFor(q.t, "the end of the jobs", func() bool { _, busy := q.RestartBlocker(); return !busy })
}

// cancelNow cancels the running job id and does not wait for its end.
func (q *waitQueue) cancelNow(id string) {
	q.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := q.Cancel(ctx, id); err != nil && !errors.Is(err, context.Canceled) {
		q.t.Fatal(err)
	}
}

// A cancel while the updater starts: either it runs, and the manager follows it, or it does not start, and nothing runs.
func TestCancelWhileTheUpdaterStarts(t *testing.T) {
	for _, starts := range []bool{true, false} {
		s := newCLISetup(t)
		q := newWaitQueue(t)
		cfg := s.config()
		cfg.FirstCheck, cfg.Jobs, cfg.Restart = time.Hour, q.Queue, s.restart
		launch, canceled := make(chan string, 1), make(chan struct{})
		run := s.runs(make(chan string, 1))
		cfg.StartUpdater = func(exe, id string) error {
			launch <- id
			<-canceled
			if !starts {
				return errors.New("no space left on device")
			}
			return run(exe, id)
		}
		m := New(cfg)
		defer m.Close()
		if _, err := m.Apply(context.Background()); err != nil {
			t.Fatal(err)
		}
		id := <-launch
		q.cancelNow(id)
		close(canceled)
		j := q.end(id)
		if starts {
			f := &followed{cliSetup: s, t: t, q: q, m: m, id: id}
			f.refused()
			f.end(model.UpdateRunFailed, "Update failed, still on v0.2.90: x")
			if waitFor(t, "the end of the update", func() bool { return m.Status().State == model.UpdateError }); j.State != model.JobCanceled {
				t.Fatalf("job %+v", j)
			}
		} else if st := m.Status(); st.State != model.UpdateError || !strings.Contains(st.Error, "no space left") || st.Run.State != model.UpdateRunFailed || j.State != model.JobFailed {
			t.Fatalf("status %+v, run %+v, job %+v", st, st.Run, j)
		}
		waitFor(t, "the open queue", q.enqueues)
	}
}

// A cancel while the manager checks the updater of the new version: no updater starts, and the update stays ready.
func TestCancelBeforeTheUpdaterStarts(t *testing.T) {
	checks := filepath.Join(t.TempDir(), "checks")
	cli := CLIAsset(runtime.GOOS, runtime.GOARCH, v0291)
	s := newUpdaterSetup(t, map[string][]byte{cli: tarGzOf(t, readFile(t, fakeUpdater(t, "v0.2.91", "-X", "main.hangs="+checks)))}, nil)
	q := newWaitQueue(t)
	cfg := s.config()
	cfg.Jobs, cfg.Restart = q.Queue, s.restart
	m := New(cfg)
	defer m.Close()
	res, err := m.Upgrade(context.Background(), Request{By: ByLocal})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the check of the updater", func() bool { return exists(checks) })
	j, err := q.Cancel(context.Background(), res.Job.ID)
	if err != nil || j.State != model.JobCanceled {
		t.Fatalf("cancel: %+v %v", j, err)
	}
	if st := m.Status(); st.State != model.UpdateReady || st.Error != "" || st.Run != nil || len(s.started()) != 0 || exists(UpdaterDir(s.home, res.Job.ID)) || !q.enqueues() {
		t.Fatalf("status %+v, started %v", st, s.started())
	}
	if v, _ := versionOf(s.target); v != "v0.2.90" {
		t.Fatalf("installed %s", v)
	}
}

// The new process follows the run in its own job: a cancel there does not stop the state either.
func TestCanceledAdoptedRunFollowsTheUpdater(t *testing.T) {
	s := newCLISetup(t)
	q := newWaitQueue(t)
	r := NewRunFile(NewRequest(s.plan, s.home, NewRunID(), Version{Minor: 2, Patch: 90}, v0291), time.Now())
	r.UpdaterPID = os.Getpid()
	if err := WriteRun(s.home, r); err != nil {
		t.Fatal(err)
	}
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Version = time.Hour, q.Queue, "v0.2.91"
	m := New(cfg)
	defer m.Close()
	if j, err := q.Cancel(context.Background(), r.Run.ID); err != nil || j.State != model.JobCanceled {
		t.Fatalf("cancel: %+v %v", j, err)
	}
	f := &followed{cliSetup: s, t: t, q: q, m: m, id: r.Run.ID}
	f.end(model.UpdateRunSucceeded, "Updated to v0.2.91")
	waitFor(t, "the end of the update", func() bool { return m.Status().State == model.UpdateIdle })
	if st := m.Status(); st.Run.Result != "Updated to v0.2.91" {
		t.Fatalf("run %+v", st.Run)
	}
}

// The stop of Knoll closes the queue first and then the manager. From then on the updater gets no restart and no quit,
// so that Knoll does not start again, and nothing follows the run after Close.
func TestStopDuringAFollowedRun(t *testing.T) {
	for _, desktop := range []bool{false, true} {
		s := newCLISetup(t)
		q := newWaitQueue(t)
		cfg := s.config()
		cfg.FirstCheck, cfg.Jobs = time.Hour, q.Queue
		cfg.Restart = func(Launch) { t.Error("restart after the stop") }
		if desktop {
			cfg.Desktop, cfg.Quit = true, func() { t.Error("quit after the stop") }
		}
		launch, closing := make(chan string, 1), make(chan struct{})
		run := s.runs(make(chan string, 1))
		cfg.StartUpdater = func(exe, id string) error {
			launch <- id
			<-closing
			return run(exe, id)
		}
		m := New(cfg)
		if _, err := m.Apply(context.Background()); err != nil {
			t.Fatal(err)
		}
		f := &followed{cliSetup: s, t: t, q: q, m: m, id: <-launch}
		closed := make(chan struct{})
		go func() { q.Close(); close(closed) }()
		waitFor(t, "the stop of the queue", q.Closed)
		close(closing)
		<-closed
		f.write(func(r *RunFile) { now := time.Now(); r.RestartAt = &now })
		f.step("Start v0.2.91")
		f.step("Start v0.2.91 50%") // the manager looked at the restart request before it read this
		m.Close()
		stacks := make([]byte, 1<<20)
		if stacks = stacks[:runtime.Stack(stacks, true)]; strings.Contains(string(stacks), "(*Manager).follow") {
			t.Fatalf("a run is followed after Close:\n%s", stacks)
		}
	}
}
