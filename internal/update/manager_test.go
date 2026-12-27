package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// cliSetup is a home, a standalone knoll v0.2.90 and a repo with v0.2.91.
type cliSetup struct {
	home, target string
	repo         *fakeRepo
	plan         Plan

	mu       sync.Mutex
	launches []Launch // the restarts of the server (restart)
}

func newCLISetup(t *testing.T) *cliSetup {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake knoll is a shell script")
	}
	s := &cliSetup{home: t.TempDir(), repo: newFakeRepo(t)}
	s.target = filepath.Join(t.TempDir(), "knoll")
	if err := os.WriteFile(s.target, []byte("#!/bin/sh\necho 'knoll version v0.2.90'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.plan = Plan{Method: model.UpdateMethodSelf, Kind: KindCLI, Target: s.target, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	s.repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{s.plan.Asset(Version{Minor: 2, Patch: 91}): cliArchive(t, "0.2.91")}})
	return s
}

func (s *cliSetup) config() Config {
	return Config{
		Home: s.home, Version: "v0.2.90", Plan: s.plan, Args: []string{"serve"},
		FirstCheck: 5 * time.Millisecond, Interval: 5 * time.Millisecond,
		NewSource: func(st Settings) *Source {
			src := s.repo.source()
			src.Token = st.Token
			return src
		},
		StartUpdater: inProcess(s.home, func() UpdaterSys { return fakeSys(ExecRunner, s.health) }),
	}
}

// restart is a Config.Restart that records the launch.
func (s *cliSetup) restart(l Launch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.launches = append(s.launches, l)
}

func (s *cliSetup) launched() *Launch {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.launches) == 0 {
		return nil
	}
	l := s.launches[len(s.launches)-1]
	return &l
}

// health is the version the server answers: the installed one after the restart.
func (s *cliSetup) health(context.Context) (string, error) {
	if s.launched() == nil {
		return "v0.2.90", nil
	}
	return versionOf(s.target)
}

func (s *cliSetup) installedVersion(t *testing.T) string {
	t.Helper()
	out, err := exec.Command(s.target, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestOffModeMakesNoNetworkCalls(t *testing.T) {
	s := newCLISetup(t)
	if err := SaveSettings(s.home, model.UpdateModeOff, "", nil); err != nil {
		t.Fatal(err)
	}
	m := New(s.config())
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan struct{})
	go func() { m.Run(ctx); close(stopped) }()
	time.Sleep(300 * time.Millisecond) // about 60 scheduled ticks
	if n := s.repo.requests.Load(); n != 0 {
		t.Fatalf("off mode made %d requests", n)
	}
	st := m.Status()
	if st.State != model.UpdateIdle || st.Mode != model.UpdateModeOff || st.LastCheckAt != nil {
		t.Fatalf("status in off mode: %+v", st)
	}

	// A manual check still works in off mode.
	st, err := m.Check(ctx)
	if err != nil || st.State != model.UpdateAvailable || st.Latest != "0.2.91" {
		t.Fatalf("manual check: %+v, %v", st, err)
	}
	if s.repo.requests.Load() == 0 {
		t.Fatal("the manual check made no request")
	}

	// Ask mode checks on its own and downloads nothing.
	if err := SaveSettings(s.home, model.UpdateModeAsk, "", nil); err != nil {
		t.Fatal(err)
	}
	before := s.repo.requests.Load()
	m.SettingsChanged()
	waitFor(t, "a scheduled check", func() bool { return s.repo.requests.Load() > before+2 })
	cancel()
	<-stopped // a tick that raced with cancel can still start one last check
	if st := m.Status(); st.State != model.UpdateAvailable {
		t.Fatalf("ask mode: %+v", st)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("ask mode installed %s", v)
	}
	if entries, _ := os.ReadDir(filepath.Join(s.home, "updates")); len(entries) != 0 {
		t.Fatalf("ask mode downloaded %d files", len(entries))
	}
}

// A check that runs while an install runs (auto mode installs outside opMu)
// must not overwrite the state the install sets, or the status stays
// "installing" for ever.
func TestCheckKeepsRunningUpdateState(t *testing.T) {
	s := newCLISetup(t)
	var m *Manager
	var during atomic.Pointer[string] // the state the "install" sets while the check waits for the API
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st := during.Swap(nil); st != nil {
			m.setState(*st)
		}
		s.repo.srv.Config.Handler.ServeHTTP(w, r)
	}))
	defer api.Close()
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	cfg.NewSource = func(Settings) *Source {
		src := s.repo.source()
		src.API = api.URL + "/repos/o/w"
		return src
	}
	m = New(cfg)
	defer m.Close()
	ctx := context.Background()
	if st, _ := m.Check(ctx); st.State != model.UpdateAvailable {
		t.Fatalf("check: %+v", st)
	}
	for _, c := range []struct{ before, after string }{
		{model.UpdateInstalling, model.UpdateReady},      // the .deb waits for its command
		{model.UpdateDownloading, model.UpdateReady},     // the download finished
		{model.UpdateReady, model.UpdateInstalling},      // the install started
		{model.UpdateInstalling, model.UpdateInstalling}, // still running
	} {
		m.setState(c.before)
		during.Store(&c.after)
		if st, _ := m.Check(ctx); st.State != c.after || st.Latest != "0.2.91" {
			t.Fatalf("check from %s while it became %s: %+v", c.before, c.after, st)
		}
	}
}

func TestApplyTransitionsAndRestart(t *testing.T) {
	s := newCLISetup(t)
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	cfg.Restart = s.restart
	m := New(cfg)
	defer m.Close()
	ctx := context.Background()

	if st := m.Status(); st.State != model.UpdateIdle || st.Current != "0.2.90" || st.Method != model.UpdateMethodSelf || st.Latest != "" {
		t.Fatalf("initial status %+v", st)
	}
	st, _ := m.Check(ctx)
	if st.State != model.UpdateAvailable || st.Latest != "0.2.91" || st.NotesMD != "notes of v0.2.91" || st.PublishedAt == nil || st.LastCheckAt == nil {
		t.Fatalf("after check %+v", st)
	}
	st, err := m.Apply(ctx)
	if err != nil || (st.State != model.UpdateDownloading && st.State != model.UpdateInstalling) {
		t.Fatalf("apply: %+v, %v", st, err)
	}
	var seen []string
	waitFor(t, "the end of the run", func() bool {
		st := m.Status()
		seen = append(seen, st.State)
		return st.Run != nil && st.Run.State != model.UpdateRunRunning
	})
	st = m.Status()
	if st.Run.State != model.UpdateRunSucceeded || st.Run.Result != "Updated to v0.2.91" || st.State != model.UpdateIdle {
		t.Fatalf("after the run: %+v %+v", st, st.Run)
	}
	launched := s.launched()
	if launched == nil || launched.Path != s.target || !slices.Equal(launched.Args, []string{"serve"}) {
		t.Fatalf("launch %+v", launched)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.91" {
		t.Fatalf("installed %s", v)
	}
	for _, state := range seen {
		if !slices.Contains([]string{model.UpdateDownloading, model.UpdateReady, model.UpdateInstalling, model.UpdateIdle}, state) {
			t.Fatalf("unexpected state %q during apply (%v)", state, seen)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(s.target), ".knoll*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// An upgrade checks for the newest release first: a release published after the last check is the one it installs.
func TestUpgradeChecksForTheNewestRelease(t *testing.T) {
	s := newCLISetup(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Restart = time.Hour, s.restart
	m := New(cfg)
	defer m.Close()
	ctx := context.Background()
	if st, _ := m.Check(ctx); st.Latest != "0.2.91" {
		t.Fatalf("check %+v", st)
	}
	s.repo.add(&fakeRelease{tag: "v0.2.92", files: map[string][]byte{s.plan.Asset(Version{Minor: 2, Patch: 92}): cliArchive(t, "0.2.92")}})
	res, err := m.Upgrade(ctx, Request{By: ByNode})
	if err != nil || res.Status.Latest != "0.2.92" {
		t.Fatalf("upgrade %+v %v", res.Status, err)
	}
	waitFor(t, "the end of the run", func() bool { st := m.Status(); return st.Run != nil && st.Run.State != model.UpdateRunRunning })
	if v := s.installedVersion(t); v != "knoll version v0.2.92" {
		t.Fatalf("installed %s", v)
	}
}

// With a job queue the download is an app_update job: its progress is the
// download progress, a cancel stops it without an error, and a new request finishes it.
func TestDownloadRunsAsJob(t *testing.T) {
	s := newCLISetup(t)
	asset := s.plan.Asset(Version{Minor: 2, Patch: 91})
	s.repo.stall = asset
	q := jobs.New("n1")
	defer q.Close()
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs = time.Hour, q
	cfg.Restart = s.restart
	m := New(cfg)
	defer m.Close()
	ctx := context.Background()
	if st, _ := m.Check(ctx); st.State != model.UpdateAvailable {
		t.Fatalf("check %+v", st)
	}
	if st, err := m.Apply(ctx); err != nil || st.State != model.UpdateDownloading {
		t.Fatalf("apply: %+v, %v", st, err)
	}

	var job model.Job
	waitFor(t, "download progress in the job", func() bool {
		list := q.List()
		if len(list) == 1 && list[0].Progress != nil && list[0].Progress.BytesDone > 0 {
			job = list[0]
			return true
		}
		return false
	})
	if job.Kind != model.JobAppUpdate || job.Title != "Update Knoll to 0.2.91" || job.Target != "0.2.91" || job.State != model.JobRunning {
		t.Fatalf("job %+v", job)
	}
	size := int64(len(s.repo.find("v0.2.91").files[asset]))
	if p := job.Progress; p.BytesTotal != size || p.BytesDone > size/2 || p.Percent <= 0 {
		t.Fatalf("job progress %+v, size %d", p, size)
	}
	if p := m.Status().Progress; p == nil || p.BytesTotal != size {
		t.Fatalf("status progress %+v", p)
	}

	got, err := q.Cancel(ctx, job.ID)
	if err != nil || got.State != model.JobCanceled {
		t.Fatalf("cancel: %+v, %v", got, err)
	}
	if st := m.Status(); st.State != model.UpdateAvailable || st.Error != "" || st.Progress != nil {
		t.Fatalf("after cancel %+v", st)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("cancel installed %s", v)
	}

	// The new request resumes the partial file with a Range request and installs.
	res, err := m.Upgrade(ctx, Request{By: ByLocal})
	if err != nil || res.Job == nil || res.Job.ID == job.ID {
		t.Fatalf("a new request after the cancel: %+v, %v", res, err)
	}
	job = *res.Job
	waitFor(t, "the end of the job", func() bool {
		j, _ := q.Get(job.ID)
		return j.State == model.JobDone && s.launched() != nil
	})
	// The steps of the job: the download and the check of the manager, then the steps of the updater.
	if j, _ := q.Get(job.ID); j.Progress == nil || len(j.Progress.Steps) != 6 || j.Progress.Steps[0].ID != StepFetch ||
		j.Progress.Steps[1].ID != StepStage || j.Progress.Steps[5].ID != StepStart {
		t.Fatalf("job of the new request %+v", j)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.91" {
		t.Fatalf("installed %s", v)
	}
	// The run file has the start of the job, for the job of the new process.
	j, _ := q.Get(job.ID)
	if f, err := ReadRun(s.home, job.ID); err != nil || j.StartedAt == nil || !f.Request.JobStarted.Equal(*j.StartedAt) {
		t.Fatalf("run request %+v, job %+v, %v", f, j, err)
	}
}

// Closing the queue stops a running download job without an error.
func TestDownloadJobCanceledByClose(t *testing.T) {
	s := newCLISetup(t)
	s.repo.stall = s.plan.Asset(Version{Minor: 2, Patch: 91})
	q := jobs.New("n1")
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs = time.Hour, q
	m := New(cfg)
	defer m.Close()
	ctx := context.Background()
	m.Check(ctx)
	if _, err := m.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the download", func() bool { p := m.Status().Progress; return p != nil && p.BytesDone > 0 })
	q.Close()
	if st := m.Status(); st.State != model.UpdateAvailable || st.Error != "" {
		t.Fatalf("after close %+v", st)
	}
	if list := q.List(); len(list) != 1 || list[0].State != model.JobCanceled {
		t.Fatalf("jobs %+v", list)
	}
}

func TestServiceInstallsWithoutRestart(t *testing.T) {
	s := newCLISetup(t)
	s.plan.Method, s.plan.restart = model.UpdateMethodService, "systemctl --user restart knoll.service"
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	m := New(cfg)
	defer m.Close()
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the install", func() bool {
		return m.Status().State == model.UpdateReady && strings.Contains(m.Status().Detail, "Installed")
	})
	st := m.Status()
	if st.Command != "systemctl --user restart knoll.service" || !strings.Contains(st.Detail, "restart the service") {
		t.Fatalf("service status %+v", st)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.91" {
		t.Fatalf("installed %s", v)
	}
}

func TestBadReleaseIsNotInstalled(t *testing.T) {
	s := newCLISetup(t)
	rel := s.repo.find("v0.2.91")
	rel.sums = append([]byte(nil), rel.sums...)
	rel.sums[3] ^= 1
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	cfg.Restart = func(Launch) { t.Error("restart after a bad signature") }
	m := New(cfg)
	defer m.Close()
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the error", func() bool { return m.Status().State == model.UpdateError })
	if st := m.Status(); !strings.Contains(st.Error, "signature") {
		t.Fatalf("error %q", st.Error)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("installed %s", v)
	}
}

func TestAutoModeOnDesktopInstallsAtQuit(t *testing.T) {
	s := newCLISetup(t)
	SaveSettings(s.home, model.UpdateModeAuto, "", nil)
	cfg := s.config()
	cfg.Desktop = true
	cfg.Quit = func() { t.Error("auto mode quit the app") }
	m := New(cfg)
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)
	waitFor(t, "the download", func() bool { return m.Status().State == model.UpdateReady })
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("auto mode installed before quit: %s", v)
	}
	cancel()
	m.AtQuit()()
	f := ListRuns(s.home)[0]
	if f.Request.Start != StartApp || f.Request.Relaunch || f.Request.PID != os.Getpid() {
		t.Fatalf("request %+v", f.Request)
	}
	waitFor(t, "the install", func() bool { return s.installedVersion(t) == "knoll version v0.2.91" })
	waitFor(t, "the end", func() bool { g, _ := ReadRun(s.home, f.Run.ID); return g.Run.State != model.UpdateRunRunning })
	if g, _ := ReadRun(s.home, f.Run.ID); g.Run.Result != "Installed v0.2.91: it starts the next time you open Knoll" {
		t.Fatalf("run %+v", g.Run)
	}
}

// Auto mode downloaded an update, then the user turned the relay on: the quit of the app installs nothing.
func TestAtQuitOfARelayHost(t *testing.T) {
	s := newCLISetup(t)
	SaveSettings(s.home, model.UpdateModeAuto, "", nil)
	var relay atomic.Bool
	cfg := s.config()
	cfg.Desktop, cfg.Quit, cfg.RelayHost = true, func() {}, relay.Load
	m := New(cfg)
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)
	waitFor(t, "the download", func() bool { return m.Status().State == model.UpdateReady })
	cancel()
	relay.Store(true)
	m.AtQuit()()
	if runs := ListRuns(s.home); len(runs) != 0 {
		t.Fatalf("the quit of a relay host started an update: %+v", runs[0].Run)
	}
	relay.Store(false)
	m.AtQuit()()
	runs := ListRuns(s.home)
	if len(runs) != 1 {
		t.Fatal("without a relay, the quit does not install")
	}
	waitFor(t, "the end", func() bool { g, _ := ReadRun(s.home, runs[0].Run.ID); return g.Run.State != model.UpdateRunRunning })
}

func TestBusyEngineBlocksApply(t *testing.T) {
	s := newCLISetup(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Restart = time.Hour, s.restart // an install that restarts nothing does not wait
	cfg.Busy = func(context.Context) string { return "The runtime Built-in (gVisor) is being set up" }
	m := New(cfg)
	defer m.Close()
	_, err := m.Apply(context.Background())
	var ce *ConflictError
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "being set up") {
		t.Fatalf("apply while busy: %v", err)
	}
}

func TestTokenAndAuthRequired(t *testing.T) {
	s := newCLISetup(t)
	s.repo.token = "ghp_secret_token_value"
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	m := New(cfg)
	defer m.Close()
	st, _ := m.Check(context.Background())
	if st.State != model.UpdateError || !st.AuthRequired {
		t.Fatalf("without token: %+v", st)
	}
	tok := "ghp_secret_token_value"
	if err := SaveSettings(s.home, "", "", &tok); err != nil {
		t.Fatal(err)
	}
	st, _ = m.Check(context.Background())
	if st.State != model.UpdateAvailable || st.AuthRequired || st.Error != "" {
		t.Fatalf("with token: %+v", st)
	}
	b, _ := json.Marshal(st)
	if strings.Contains(string(b), tok) {
		t.Fatalf("status shows the token: %s", b)
	}
	fi, err := os.Stat(filepath.Join(s.home, "config.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config.json mode %v, %v", fi.Mode(), err)
	}
	empty := ""
	SaveSettings(s.home, "", "", &empty)
	if got, _ := LoadSettings(s.home); got.Token != "" || got.Mode != model.UpdateModeAsk || got.Channel != model.UpdateChannelStable {
		t.Fatalf("after removing the token: %+v", got)
	}
}

func TestUnsupportedBuilds(t *testing.T) {
	s := newCLISetup(t)
	cfg := s.config()
	cfg.Version = "v0.2.90-4-gabcdef0"
	m := New(cfg)
	defer m.Close()
	st, _ := m.Check(context.Background())
	if st.State != model.UpdateUnsupported || s.repo.requests.Load() != 0 {
		t.Fatalf("dev build: %+v, %d requests", st, s.repo.requests.Load())
	}
	cfg = s.config()
	cfg.RelayHost = func() bool { return true }
	m2 := New(cfg)
	defer m2.Close()
	var ce *ConflictError
	if _, err := m2.Apply(context.Background()); !errors.As(err, &ce) || m2.Status().Detail != RelayHostDetail {
		t.Fatalf("relay host: %v %+v", err, m2.Status())
	}
}

func TestCleanupTouchesOnlyKnollFiles(t *testing.T) {
	dir := t.TempDir()
	keep := []string{"other.old", "Foo.app", "notes.txt", ".hidden"}
	for _, n := range keep {
		touch(t, filepath.Join(dir, n))
	}
	gone := []string{"knoll.old", ".knoll.new", ".Knoll-update-0.2.91/x"}
	for _, n := range gone {
		touch(t, filepath.Join(dir, n))
	}
	Cleanup(Plan{Kind: KindCLI, Target: filepath.Join(dir, "knoll")}, t.TempDir())
	Cleanup(Plan{Kind: KindMacApp, Target: filepath.Join(dir, "Knoll.app")}, t.TempDir())
	for _, n := range keep {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("removed %s", n)
		}
	}
	for _, n := range gone {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			t.Errorf("kept %s", n)
		}
	}
	pid, rest := TakeWaitFlag([]string{"--wait-pid=42", "--x"})
	if pid != 42 || !slices.Equal(rest, []string{"--x"}) {
		t.Errorf("TakeWaitFlag: %d %v", pid, rest)
	}
}

// A Knoll that starts while an updater runs keeps the unpacked copy: the updater installs it.
func TestStartKeepsTheStagedFileOfARunningUpdater(t *testing.T) {
	s := newCLISetup(t)
	staged, old := filepath.Join(filepath.Dir(s.target), ".knoll.new"), s.target+".old"
	start := func() {
		touch(t, staged)
		touch(t, old)
		cfg := s.config()
		cfg.FirstCheck = time.Hour
		New(cfg).Close()
	}
	release, err := LockUpdater(s.home, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if start(); !exists(staged) || exists(old) {
		t.Errorf("while the updater runs: the staged file %v, the file moved aside %v", exists(staged), exists(old))
	}
	release()
	if start(); exists(staged) || exists(old) {
		t.Errorf("after the updater: the staged file %v, the file moved aside %v", exists(staged), exists(old))
	}
}

func TestRemoveInstalledDownloads(t *testing.T) {
	home := t.TempDir()
	for _, v := range []string{"0.2.89", "0.2.90", "0.2.91"} {
		dir := filepath.Join(home, "updates", v)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "knoll_"+v+"_amd64.deb"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	current, _ := ParseVersion("0.2.90")
	RemoveInstalledDownloads(home, current)
	entries, err := os.ReadDir(filepath.Join(home, "updates"))
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if !slices.Equal(left, []string{"0.2.91"}) {
		t.Errorf("left %v, want only the pending 0.2.91", left)
	}
}
