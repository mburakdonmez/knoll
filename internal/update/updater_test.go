package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// fakeSys is an UpdaterSys that waits for, starts and stops no process.
func fakeSys(run Runner, health func(context.Context) (string, error)) UpdaterSys {
	sys := UpdaterSys{
		Run: run, Environ: []string{"PATH=/usr/bin"},
		Start:   func(Launch) (int, error) { return 0, nil },
		WaitPID: func(int, time.Duration) bool { return true },
		Alive:   func(int) bool { return false },
		Stop:    func(int) error { return nil },
		Poll:    5 * time.Millisecond, QuitWait: time.Second,
		DebSystem: func() DebSystem { return DebSystem{} },
	}
	if health != nil {
		sys.Health = func(ctx context.Context) (model.Me, error) { // as Knoll 0.3.2: no process id
			v, err := health(ctx)
			return model.Me{Version: v}, err
		}
	}
	return sys
}

// inProcess is a Config.StartUpdater that runs the updater of each run in this process, with sys.
func inProcess(home string, sys func() UpdaterSys) func(exe, id string) error {
	return func(exe, id string) error {
		f, err := ReadRun(home, id)
		if err != nil {
			return err
		}
		u := &Updater{Home: home, Req: f.Request, Sys: sys(), Log: slog.New(slog.DiscardHandler), Exe: exe}
		go u.Run(context.Background())
		return nil
	}
}

// versionOf is the version that the knoll script at path prints ("v0.2.91").
func versionOf(path string) (string, error) {
	out, err := exec.Command(path, "--version").Output()
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "knoll version "), err
}

// cliRun is a request to update the knoll script of a cliSetup that the manager staged.
func cliRun(t *testing.T, s *cliSetup, start string) RunRequest {
	t.Helper()
	asset := s.plan.Asset(Version{Minor: 2, Patch: 91})
	dst := filepath.Join(s.home, "updates", "0.2.91", asset)
	os.MkdirAll(filepath.Dir(dst), 0o700)
	if err := os.WriteFile(dst, s.repo.find("v0.2.91").files[asset], 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := s.plan.Stage(context.Background(), dst, Version{Minor: 2, Patch: 91})
	if err != nil {
		t.Fatal(err)
	}
	r := NewRequest(s.plan, s.home, NewRunID(), Version{Minor: 2, Patch: 90}, Version{Minor: 2, Patch: 91})
	r.UseStaged(st)
	r.Start, r.PID, r.Args = start, 4242, []string{"serve"}
	r.HealthTimeout = 300 * time.Millisecond
	return r
}

func stepStates(f RunFile) map[string]string {
	out := map[string]string{}
	for _, s := range f.Run.Progress.Steps {
		out[s.ID] = s.State
	}
	return out
}

// A server update: the updater installs while the old server runs, asks it to restart,
// waits until the new version answers, and ends with every step done.
func TestUpdaterServerSuccess(t *testing.T) {
	s := newCLISetup(t)
	r := cliRun(t, s, StartServer)
	var restartSeen atomic.Bool
	health := func(context.Context) (string, error) {
		if f, err := ReadRun(s.home, r.ID); err == nil && f.RestartAt != nil {
			restartSeen.Store(true)
			return versionOf(s.target)
		}
		return "v0.2.90", nil
	}
	u := &Updater{Home: s.home, Req: r, Sys: fakeSys(ExecRunner, health)}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f, err := ReadRun(s.home, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if f.Run.State != model.UpdateRunSucceeded || f.Run.Result != "Updated to v0.2.91" || f.Run.Progress.Percent != 100 || f.Run.FinishedAt == nil || !restartSeen.Load() {
		t.Fatalf("run %+v", f.Run)
	}
	want := []string{StepBackup, StepInstall, StepVerify, StepStart}
	var ids []string
	for _, st := range f.Run.Progress.Steps {
		ids = append(ids, st.ID)
		if st.State != model.StepDone {
			t.Fatalf("step %+v", st)
		}
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("steps %v", ids)
	}
	if v, _ := versionOf(s.target); v != "v0.2.91" {
		t.Fatalf("installed %s", v)
	}
	if exists(BackupDir(s.home)) || UpdaterRunning(s.home) {
		t.Fatal("the backup or the lock stayed")
	}
}

// The new version does not answer: the updater restores the copy and starts the old version.
func TestUpdaterRollsBackAnUnhealthyServer(t *testing.T) {
	s := newCLISetup(t)
	r := cliRun(t, s, StartServer)
	var mu sync.Mutex
	var started []Launch
	sys := fakeSys(ExecRunner, func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(started) > 0 {
			return versionOf(s.target) // the old version, started by the rollback
		}
		return "", errors.New("connection refused")
	})
	sys.Start = func(l Launch) (int, error) {
		mu.Lock()
		started = append(started, l)
		mu.Unlock()
		return 5151, nil
	}
	sys.Alive = func(pid int) bool { return pid == 4242 }
	sys.WaitPID = func(pid int, _ time.Duration) bool { return pid != 5151 } // the old version runs on
	stopped := 0
	sys.Stop = func(pid int) error { stopped = pid; return nil }
	u := &Updater{Home: s.home, Req: r, Sys: sys}
	err := u.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("run: %v", err)
	}
	f, _ := ReadRun(s.home, r.ID)
	if f.Run.State != model.UpdateRunRolledBack || !strings.HasPrefix(f.Run.Result, "Update failed, back on v0.2.90: v0.2.91 did not answer") {
		t.Fatalf("run %+v", f.Run)
	}
	if st := stepStates(*f); st[StepStart] != model.StepFailed || st[StepRestore] != model.StepDone || st[StepStartOld] != model.StepDone {
		t.Fatalf("steps %v", st)
	}
	if v, _ := versionOf(s.target); v != "v0.2.90" {
		t.Fatalf("after the rollback: %s", v)
	}
	if stopped != 4242 || len(started) != 1 || started[0].Path != s.target || !slices.Equal(started[0].Args, []string{"serve"}) {
		t.Fatalf("stopped %d, started %+v", stopped, started)
	}
	// The user learns that the old version runs in the background, and how to stop it.
	if !strings.HasSuffix(f.Run.Result, "). v0.2.90 now runs in the background (process 5151)") ||
		!slices.ContainsFunc(f.Run.Log, func(l string) bool { return strings.HasSuffix(l, "To stop it, run: "+StopCommand(5151)) }) {
		t.Fatalf("result %q, log %q", f.Run.Result, f.Run.Log)
	}

	// Under a service manager the rollback restarts the service.
	s = newCLISetup(t)
	r = cliRun(t, s, StartServer)
	r.Service = []string{"systemctl", "--user", "restart", "knoll.service"}
	fr := &fakeRunner{}
	restarted := false
	sys = fakeSys(func(ctx context.Context, c Command, line func(string)) error {
		if c.Path == "systemctl" {
			restarted = true
			return fr.run(ctx, c, line)
		}
		return ExecRunner(ctx, c, line)
	}, func(context.Context) (string, error) {
		if restarted {
			return versionOf(s.target)
		}
		return "", errors.New("connection refused")
	})
	u = &Updater{Home: s.home, Req: r, Sys: sys}
	u.Run(context.Background())
	if f, _ := ReadRun(s.home, r.ID); f.Run.State != model.UpdateRunRolledBack || !slices.Equal(fr.commands(), []string{"systemctl --user restart knoll.service"}) {
		t.Fatalf("service rollback %+v, %q", f.Run, fr.commands())
	} else if strings.Contains(f.Run.Result, "background") {
		t.Fatalf("a service runs in the background: %q", f.Run.Result)
	}
}

// A failure before the install changes nothing and needs no rollback.
func TestUpdaterFailsBeforeAnyChange(t *testing.T) {
	s := newCLISetup(t)
	r := cliRun(t, s, StartApp)
	r.Relaunch, r.Launch = true, &Launch{Path: "/A/Knoll"}
	sys := fakeSys(ExecRunner, nil)
	sys.WaitPID = func(int, time.Duration) bool { return false } // the app does not quit
	sys.Alive = func(int) bool { return true }
	u := &Updater{Home: s.home, Req: r, Sys: sys}
	if err := u.Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	f, _ := ReadRun(s.home, r.ID)
	if f.Run.State != model.UpdateRunFailed || f.Run.Result != "Update failed, still on v0.2.90: Knoll (process 4242) did not quit" || stepStates(*f)[StepWait] != model.StepFailed {
		t.Fatalf("run %+v", f.Run)
	}
	if v, _ := versionOf(s.target); v != "v0.2.90" {
		t.Fatalf("installed %s", v)
	}
}

// One updater at a time; a lock whose process is gone is taken over.
func TestUpdaterLock(t *testing.T) {
	home := t.TempDir()
	release, err := LockUpdater(home, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockUpdater(home, os.Getpid()); !errors.Is(err, ErrUpdaterRuns) {
		t.Fatalf("second lock: %v", err)
	}
	if !UpdaterRunning(home) {
		t.Fatal("not running")
	}
	release()
	if UpdaterRunning(home) {
		t.Fatal("running after release")
	}
	// A lock of a process that exited.
	cmd := exec.Command("true")
	if runtime.GOOS == "windows" {
		t.Skip("no true")
	}
	cmd.Run()
	os.WriteFile(lockPath(home), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	if UpdaterRunning(home) {
		t.Fatal("a stale lock counts as running")
	}
	release, err = LockUpdater(home, os.Getpid())
	if err != nil {
		t.Fatalf("stale lock: %v", err)
	}
	release()

	// A second updater for a run that ended does nothing.
	s := newCLISetup(t)
	r := cliRun(t, s, StartNone)
	u := &Updater{Home: s.home, Req: r, Sys: fakeSys(ExecRunner, nil)}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	u = &Updater{Home: s.home, Req: r, Sys: fakeSys(ExecRunner, nil)}
	if err := u.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "ended already") {
		t.Fatalf("second run: %v", err)
	}
}

func newQueue(t *testing.T) *jobs.Queue {
	q := jobs.New("n1")
	t.Cleanup(q.Close)
	return q
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// The updater stopped in the middle (killed): the next start of Knoll finds the run file,
// ends it with the version that runs now, and shows it as a finished job.
func TestNextStartReportsAStoppedUpdater(t *testing.T) {
	for _, c := range []struct {
		version, state, result string
	}{
		{"v0.2.91", model.UpdateRunSucceeded, "Updated to v0.2.91"},
		{"v0.2.90", model.UpdateRunFailed, "Update failed, still on v0.2.90: the updater stopped at “Install v0.2.91”"},
	} {
		s := newCLISetup(t)
		r := cliRun(t, s, StartApp)
		f := NewRunFile(r, time.Now())
		f.Run.Progress.Steps[0].State, f.Run.Progress.Steps[1].State = model.StepDone, model.StepActive
		f.Run.Progress.Step = "Install v0.2.91"
		cmd := exec.Command("true")
		cmd.Run()
		f.UpdaterPID = cmd.Process.Pid // gone
		if err := WriteRun(s.home, f); err != nil {
			t.Fatal(err)
		}
		cfg := s.config()
		cfg.Version, cfg.FirstCheck = c.version, time.Hour
		q := newQueue(t)
		cfg.Jobs = q
		m := New(cfg)
		var job model.Job
		waitFor(t, "the job", func() bool {
			j, ok := q.Get(r.ID)
			job = j
			return ok && (j.State == model.JobDone || j.State == model.JobFailed)
		})
		st := m.Status()
		if st.Run == nil || st.Run.State != c.state || st.Run.Result != c.result || job.Kind != model.JobAppUpdate {
			t.Fatalf("%s: run %+v, job %+v", c.version, st.Run, job)
		}
		if (c.state == model.UpdateRunSucceeded) != (job.State == model.JobDone) || (job.State == model.JobFailed && job.Error != c.result) {
			t.Fatalf("%s: job %+v", c.version, job)
		}
		waitFor(t, "reported", func() bool { g, _ := ReadRun(s.home, r.ID); return g.Reported })
		m.Close()
		// The next start does not report it again.
		q2 := newQueue(t)
		cfg.Jobs = q2
		m2 := New(cfg)
		if _, ok := q2.Get(r.ID); ok {
			t.Fatal("reported twice")
		}
		if st := m2.Status(); st.Run == nil || st.Run.ID != r.ID {
			t.Fatalf("the last run is not in the status: %+v", st.Run)
		}
		m2.Close()
	}
}

// The new process removes the updater copy of a run once the updater has exited, not at the next start.
func TestUpdaterCopyRemovedAfterExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is a unix program")
	}
	s := newCLISetup(t)
	r := cliRun(t, s, StartServer)
	dir := filepath.Join(RunDir(s.home), r.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "knoll"), []byte("copy"), 0o755)
	updater := exec.Command("sleep", "60")
	if err := updater.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { updater.Process.Kill(); updater.Wait() })
	f := NewRunFile(r, time.Now())
	f.UpdaterPID = updater.Process.Pid
	if err := WriteRun(s.home, f); err != nil {
		t.Fatal(err)
	}
	cfg := s.config()
	cfg.Version, cfg.FirstCheck = "v0.2.91", time.Hour
	m := New(cfg)
	defer m.Close()
	// The updater writes the end, then exits a moment later.
	now := time.Now().UTC()
	f.Run.State, f.Run.Result, f.Run.FinishedAt = model.UpdateRunSucceeded, "Updated to v0.2.91", &now
	if err := WriteRun(s.home, f); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "reported", func() bool { g, _ := ReadRun(s.home, r.ID); return g != nil && g.Reported })
	time.Sleep(600 * time.Millisecond)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the copy of a running updater is gone: %v", err)
	}
	updater.Process.Kill()
	updater.Wait()
	waitFor(t, "the copy removed", func() bool { _, err := os.Stat(dir); return os.IsNotExist(err) })
	if _, err := ReadRun(s.home, r.ID); err != nil {
		t.Fatalf("the run file is gone: %v", err)
	}
}

// The new process shows the job of a run with the start of the job in the old process (the download
// is part of its time); a run of an older Knoll without it shows the start of the run.
func TestAdoptedJobKeepsItsStart(t *testing.T) {
	s := newCLISetup(t)
	jobStart := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	runStart := jobStart.Add(4 * time.Second)
	end := runStart.Add(5 * time.Second)
	write := func(jobStarted time.Time) string {
		r := cliRun(t, s, StartServer)
		r.JobStarted = jobStarted
		f := NewRunFile(r, runStart)
		f.Run.State, f.Run.Result, f.Run.FinishedAt = model.UpdateRunSucceeded, "Updated to v0.2.91", &end
		if err := WriteRun(s.home, f); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	withJob, older := write(jobStart), write(time.Time{})
	q := jobs.New("n1")
	defer q.Close()
	cfg := s.config()
	cfg.Version, cfg.FirstCheck, cfg.Jobs = "v0.2.91", time.Hour, q
	m := New(cfg)
	defer m.Close()
	for id, want := range map[string]time.Time{withJob: jobStart, older: runStart} {
		var j model.Job
		waitFor(t, "the job of "+id, func() bool { j, _ = q.Get(id); return j.State == model.JobDone })
		if !j.CreatedAt.Equal(want) || j.StartedAt == nil || !j.StartedAt.Equal(want) {
			t.Fatalf("job %s: created %v, started %v, want %v", id, j.CreatedAt, j.StartedAt, want)
		}
	}
}

// The cask flow by commands: a copy of the old app, brew, checks by reading files, the
// quarantine, the start, and on no answer the copy back in place and the old app started.
func TestUpdaterCask(t *testing.T) {
	home := t.TempDir()
	app := filepath.Join(t.TempDir(), "Knoll.app")
	os.MkdirAll(filepath.Join(app, "Contents"), 0o755)
	dmg := filepath.Join(t.TempDir(), "Knoll-0.2.91-macos-universal.dmg")
	os.WriteFile(dmg, []byte("dmg"), 0o644)
	sum := sha256Hex([]byte("dmg"))
	plan := Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewCask, Target: app, GOOS: "darwin", GOARCH: "arm64",
		Brew: BrewInstall{Prefix: "/p", Brew: "/p/bin/brew", Tap: "knoll-test/knoll"}}
	request := func() RunRequest {
		r := NewRequest(plan, home, NewRunID(), Version{Minor: 2, Patch: 90}, Version{Minor: 2, Patch: 91})
		r.BrewSum, r.PID, r.Start, r.Relaunch = sum, 4242, StartApp, true
		r.Launch = &Launch{Path: "/usr/bin/open", Args: []string{"-n", "-g", "-j", app}}
		r.HealthTimeout = 200 * time.Millisecond
		return r
	}
	answer := func(c Command) ([]string, error) {
		switch {
		case slices.Contains(c.Args, "--help"):
			return []string{"Usage: brew upgrade"}, nil
		case slices.Contains(c.Args, "upgrade"):
			return []string{"==> Downloading https://x/Knoll-0.2.91.dmg", "##########  50.0%", "==> Upgrading knoll-test/knoll/knoll", "==> Moving App 'Knoll.app' to '" + app + "'"}, nil
		case slices.Contains(c.Args, "--cache"):
			return []string{dmg}, nil
		case c.Path == "/usr/bin/plutil" && c.Args[1] == "CFBundleShortVersionString":
			return []string{"0.2.91"}, nil
		case c.Path == "/usr/bin/plutil":
			return []string{"Knoll v0.2.91"}, nil
		case c.Path == "/usr/bin/pgrep":
			return nil, exitErr(1)
		}
		return nil, nil
	}
	fr := &fakeRunner{answer: answer}
	u := &Updater{Home: home, Req: request(), Sys: fakeSys(fr.run, func(context.Context) (string, error) { return "v0.2.91", nil })}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(home, "updates", "backup", "Knoll.app")
	want := []string{
		"/usr/bin/ditto " + app + " " + backup,
		"/p/bin/brew upgrade --help",
		"/p/bin/brew update --quiet",
		"/p/bin/brew info --json=v2 --cask knoll-test/knoll/knoll",
		"/p/bin/brew upgrade --cask knoll-test/knoll/knoll",
		"/p/bin/brew --cache --cask knoll-test/knoll/knoll",
		"/usr/bin/codesign --verify --strict " + app,
		"/usr/bin/plutil -extract CFBundleShortVersionString raw -o - " + app + "/Contents/Info.plist",
		"/usr/bin/plutil -extract NSHumanReadableCopyright raw -o - " + app + "/Contents/Info.plist",
		"/usr/bin/xattr -dr com.apple.quarantine " + app,
		"/usr/bin/open -n -g -j " + app,
	}
	if got := fr.commands(); !slices.Equal(got, want) {
		t.Fatalf("commands\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	f := u.RunFile()
	if f.Run.State != model.UpdateRunSucceeded || len(f.Run.Progress.Steps) != 8 {
		t.Fatalf("run %+v", f.Run)
	}
	for _, c := range fr.commands() {
		if strings.Contains(c, "/Contents/MacOS/") || strings.Contains(c, "/Contents/Resources/bin/") {
			t.Fatalf("ran a program of the new app: %s", c)
		}
	}

	// The new app does not answer: stop it, put the copy back, start the old app. Then the
	// result tells what Homebrew lists: brew can fail before or after it installs v0.2.91.
	info := "/p/bin/brew info --json=v2 --cask knoll-test/knoll/knoll"
	for _, c := range []struct {
		name, info string
		infoErr    error
		listed     string
		note       string
	}{
		{"brew installed the new version", `{"casks":[{"token":"knoll","installed":"0.2.91"}]}`, nil, "0.2.91",
			"Homebrew lists v0.2.91, but Knoll is back on v0.2.90. When a newer version is out, run this command: brew upgrade --cask knoll-test/knoll/knoll"},
		{"brew failed before the install", `Warning: x` + "\n" + `{"casks":[{"token":"knoll","installed":"0.2.90"}]}`, nil, "0.2.90",
			"Homebrew still lists v0.2.90. To try again, run this command: brew upgrade --cask knoll-test/knoll/knoll"},
		{"brew info fails", "", exitErr(1), "",
			"Homebrew still lists v0.2.90. To try again, run this command: brew upgrade --cask knoll-test/knoll/knoll"},
	} {
		fr := &fakeRunner{answer: func(cmd Command) ([]string, error) {
			if slices.Contains(cmd.Args, "info") {
				return strings.Split(c.info, "\n"), c.infoErr
			}
			return answer(cmd)
		}}
		u := &Updater{Home: home, Req: request(), Sys: fakeSys(fr.run, func(context.Context) (string, error) {
			if slices.Contains(fr.commands(), "/usr/bin/ditto "+backup+" "+app) {
				return "v0.2.90", nil
			}
			return "v0.2.91-broken", errors.New("no answer")
		})}
		if err := u.Run(context.Background()); err == nil {
			t.Fatalf("%s: no error", c.name)
		}
		got := fr.commands()
		tail := []string{
			"/usr/bin/open -n -g -j " + app,
			"/usr/bin/pkill -TERM -f " + regexp.QuoteMeta(app+"/Contents/MacOS/"),
			"/usr/bin/pgrep -f " + regexp.QuoteMeta(app+"/Contents/MacOS/"),
			"/usr/bin/ditto " + backup + " " + app,
			"/usr/bin/open -n -g -j " + app,
			info,
		}
		if len(got) < len(tail) || !slices.Equal(got[len(got)-len(tail):], tail) {
			t.Fatalf("%s: rollback commands\n%s", c.name, strings.Join(got, "\n"))
		}
		f = u.RunFile()
		if f.Run.State != model.UpdateRunRolledBack || f.Run.Command != "brew upgrade --cask knoll-test/knoll/knoll" ||
			f.Run.PkgVersion != c.listed || !slices.Contains(f.Run.Log, c.note) || strings.Contains(f.Run.Result, "background") {
			t.Fatalf("%s: run %+v", c.name, f.Run)
		}
		if exists(backup) {
			t.Fatalf("%s: the backup stayed after the rollback", c.name)
		}
	}
}

// How the app or the server starts the updater on each system.
func TestUpdaterLaunch(t *testing.T) {
	env := []string{"PATH=/usr/bin", "HOME=/home/u", "KNOLL_HOME=/h", "HOMEBREW_PREFIX=/p", "SECRET=x", "XDG_RUNTIME_DIR=/run/user/1000"}
	args := []string{"update", "run", "--job", "job_1", "--home", "/h"}
	for _, c := range []struct {
		name    string
		host    UpdaterHost
		systemd bool
		want    string
	}{
		{"macOS app", UpdaterHost{GOOS: "darwin"}, false, "/r/knoll " + strings.Join(args, " ")},
		{"windows", UpdaterHost{GOOS: "windows"}, false, "/r/knoll " + strings.Join(args, " ")},
		{"linux terminal", UpdaterHost{GOOS: "linux", SystemdRun: "/usr/bin/systemd-run"}, false, "/r/knoll " + strings.Join(args, " ")},
		{"linux user service", UpdaterHost{GOOS: "linux", SystemdUnit: "knoll.service", SystemdUser: true, SystemdRun: "/usr/bin/systemd-run"}, true,
			"/usr/bin/systemd-run --user --collect --quiet --unit=knoll-updater-job-1 --description=Knoll updater --property=KillMode=process " +
				"--setenv=PATH=/usr/bin --setenv=HOME=/home/u --setenv=KNOLL_HOME=/h --setenv=HOMEBREW_PREFIX=/p --setenv=XDG_RUNTIME_DIR=/run/user/1000 -- /r/knoll " + strings.Join(args, " ")},
		{"linux system service as root", UpdaterHost{GOOS: "linux", SystemdUnit: "knoll.service", Root: true, SystemdRun: "/usr/bin/systemd-run"}, true,
			"/usr/bin/systemd-run --collect --quiet --unit=knoll-updater-job-1 --description=Knoll updater --property=KillMode=process " +
				"--setenv=PATH=/usr/bin --setenv=HOME=/home/u --setenv=KNOLL_HOME=/h --setenv=HOMEBREW_PREFIX=/p --setenv=XDG_RUNTIME_DIR=/run/user/1000 -- /r/knoll " + strings.Join(args, " ")},
		{"linux system service as a user", UpdaterHost{GOOS: "linux", SystemdUnit: "knoll.service", SystemdRun: "/usr/bin/systemd-run"}, false, "/r/knoll " + strings.Join(args, " ")},
	} {
		l, systemd := UpdaterLaunch(c.host, "/r/knoll", "/h", "job_1", UpdaterUnit("job_1", false), env)
		if got := (Command{Path: l.Path, Args: l.Args}).String(); got != c.want || systemd != c.systemd {
			t.Errorf("%s:\n got %s (%v)\nwant %s", c.name, got, systemd, c.want)
		}
	}
}

// The steps of each kind of installation.
func TestRunSteps(t *testing.T) {
	ids := func(r RunRequest) []string {
		var out []string
		var sum float64
		for _, s := range runSteps(r) {
			out = append(out, s.ID)
			sum += s.Weight
		}
		if sum < 99.99 || sum > 100.01 {
			t.Fatalf("weights add up to %v", sum)
		}
		return out
	}
	app := &Launch{Path: "/usr/bin/open"}
	for _, c := range []struct {
		r    RunRequest
		want []string
	}{
		{RunRequest{Kind: KindBrewCask, Method: model.UpdateMethodHomebrew, Start: StartApp, PID: 1, Relaunch: true, Launch: app},
			[]string{StepWait, StepBackup, StepBrewUpdate, StepDownload, StepInstall, StepVerify, StepQuarantine, StepStart}},
		{RunRequest{Kind: KindBrewCask, Method: model.UpdateMethodHomebrew, Start: StartApp, PID: 1},
			[]string{StepWait, StepBackup, StepBrewUpdate, StepDownload, StepInstall, StepVerify, StepQuarantine}},
		{RunRequest{Kind: KindBrewFormula, Method: model.UpdateMethodHomebrew, Start: StartServer, PID: 1},
			[]string{StepBackup, StepBrewUpdate, StepDownload, StepInstall, StepVerify, StepStart}},
		{RunRequest{Kind: KindDeb, Method: model.UpdateMethodDeb, Start: StartApp, PID: 1, Relaunch: true, Launch: app},
			[]string{StepWait, StepInstall, StepVerify, StepStart}},
		{RunRequest{Kind: KindWindowsSetup, Method: model.UpdateMethodSelf, Start: StartApp, PID: 1, Relaunch: true, Launch: app},
			[]string{StepWait, StepInstall, StepVerify, StepStart}},
		{RunRequest{Kind: KindCLI, Method: model.UpdateMethodSelf, Start: StartNone},
			[]string{StepBackup, StepInstall, StepVerify}},
	} {
		if got := ids(c.r); !slices.Equal(got, c.want) {
			t.Errorf("%s %s: %v, want %v", c.r.Kind, c.r.Start, got, c.want)
		}
	}
}
