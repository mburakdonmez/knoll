package update

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// HealthTimeoutEnv overrides how long a new version has to answer (a Go duration; tests).
const HealthTimeoutEnv = "KNOLL_UPDATE_HEALTH_TIMEOUT"

// updaterStartWait is how long the updater has to write its pid into the run file. Tests change it.
var updaterStartWait = 20 * time.Second

// followPoll is how often the manager reads the run file of a running updater.
const followPoll = 250 * time.Millisecond

func (m *Manager) runner() Runner {
	if m.cfg.Run != nil {
		return m.cfg.Run
	}
	return ExecRunner
}

func (m *Manager) debSystem() DebSystem {
	if m.cfg.DebSystem != nil {
		return m.cfg.DebSystem()
	}
	return HostDebSystem(m.rootHelper(), false)
}

func (m *Manager) environ() []string {
	if m.cfg.Environ != nil {
		return m.cfg.Environ
	}
	return os.Environ()
}

func getenv(environ []string, key string) string {
	v := ""
	for _, kv := range environ {
		if k, val, ok := strings.Cut(kv, "="); ok && k == key {
			v = val
		}
	}
	return v
}

// NewRunID is a new id of an update run, in the form of a job id.
func NewRunID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "job_" + hex.EncodeToString(b[:])
}

// runMode is how a run starts the new version.
type runMode struct {
	start    string // StartApp, StartServer or StartNone
	relaunch bool   // StartApp: start the app again
	quit     bool   // StartApp: quit this app once the updater runs
	ask      bool   // the .deb install may open a password dialog
}

// mode is the runMode of this process; relaunch: start the new version at once.
func (m *Manager) mode(relaunch, ask bool) runMode {
	switch {
	case m.cfg.Desktop:
		return runMode{start: StartApp, relaunch: relaunch, quit: relaunch && m.cfg.Quit != nil, ask: ask}
	case relaunch && m.cfg.Restart != nil:
		return runMode{start: StartServer, ask: ask}
	}
	return runMode{start: StartNone, ask: ask}
}

// installWith starts the updater for the prepared update and follows it until it ends
// (or this process ends: the new process shows the result then). A cancel of the job before
// the start of the updater stops the update. After it, the updater goes on (followRun).
func (m *Manager) installWith(mode runMode) installFunc {
	return func(ctx context.Context, id string, report func(*model.Progress)) error {
		waitReady := func(err error) error {
			m.mu.Lock()
			m.state, m.progress, m.planned = model.UpdateReady, nil, nil // the download stays; Status shows the reason or Set up root access
			m.mu.Unlock()
			return err
		}
		if m.cfg.Plan.Method == model.UpdateMethodDeb {
			a := ChooseDebAccess(ctx, m.runner(), m.debSystem(), mode.ask)
			if a.Way == DebSetup {
				if err := m.rootHelper().Run(ctx, nil, a.Prompt, false); err != nil {
					return waitReady(m.fail(err))
				}
				a = DebAccess{Way: DebRootHelper}
			}
			m.mu.Lock()
			m.debAccess = &a
			m.mu.Unlock()
			if a.Way == DebManual {
				return waitReady(&ManualError{Msg: ErrManual.Error(), Command: ManualCommand, RootSetup: true})
			}
		}
		var root *RootStep
		if m.cfg.Plan.Method == model.UpdateMethodSystem {
			root = m.systemRoot(ctx, mode.ask)
			if root.Way == RootSetup {
				if err := m.rootHelper().Run(ctx, m.setupBinaries(), root.Prompt, false); err != nil {
					return waitReady(m.fail(err))
				}
				root.Way, root.Prompt = RootHelper, false
			}
			if root.Way == RootManual {
				return waitReady(&ManualError{Msg: systemDetail(root, RootManual), Command: ManualCommand, RootSetup: true})
			}
		}
		release := func() {}
		if m.restarts(ctx, mode) {
			var w *waiting
			if release, w = m.hold(ctx); w != nil {
				return m.wait(w, report)
			}
		}
		if err := ctx.Err(); err != nil { // a cancel during the last check
			release()
			return err
		}
		if err := m.startRun(ctx, id, mode, root); err != nil {
			release()
			m.mu.Lock()
			installed := m.installed
			m.mu.Unlock()
			if installed && ctx.Err() == nil && !errors.Is(err, ErrUpdaterRuns) { // for example, no space for the updater
				m.log.Warn("restarting into the installed version without an updater", "err", err)
				os.Remove(RunPath(m.cfg.Home, id))
				os.RemoveAll(UpdaterDir(m.cfg.Home, id))
				return m.restart(ctx)
			}
			return err
		}
		m.mu.Lock()
		f := m.run
		m.mu.Unlock()
		return m.followRun(ctx, f, mode, report, release)
	}
}

// followRun is follow for the job of ctx: it returns the result of the run f. A cancel of the job does not stop the
// updater, so then it returns at once, and follow goes on to the end of the run or to Close. After follow, it calls release.
func (m *Manager) followRun(ctx context.Context, f *RunFile, mode runMode, report func(*model.Progress), release func()) error {
	ended := make(chan error, 1)
	m.mu.Lock()
	if m.ctx.Err() == nil {
		m.follows.Go(func() {
			err := m.follow(f, mode, report)
			release()
			ended <- err
		})
	}
	m.mu.Unlock()
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-m.ctx.Done():
		return m.ctx.Err()
	}
}

// stopping reports whether this process stops: Server.Close closes the job queue before the manager. A run gets no
// restart and no quit then, so that Knoll does not start again after Ctrl-C.
func (m *Manager) stopping() bool {
	return m.ctx.Err() != nil || m.cfg.Jobs != nil && m.cfg.Jobs.Closed()
}

// startRun writes the run file of the prepared update and starts the updater. root is the root step of a system install.
// When ctx ends before the start of the updater, the update stays ready.
func (m *Manager) startRun(ctx context.Context, id string, mode runMode, root *RootStep) error {
	if UpdaterRunning(m.cfg.Home) {
		return m.fail(ErrUpdaterRuns)
	}
	p := m.cfg.Plan
	environ := m.environ()
	hidden := getenv(environ, "KNOLL_DESKTOP_TEST_HIDDEN") == "1"
	m.mu.Lock()
	rel, st, file, sums, upd, prepared, installed := m.rel, m.staged, m.file, m.sums, m.updater, len(m.planned) > 0, m.installed
	m.planned = nil
	if rel == nil {
		m.mu.Unlock()
		return m.fail(errors.New("no update to install"))
	}
	m.state, m.err, m.progress = model.UpdateInstalling, "", &model.Progress{Step: "Starting the updater"}
	m.mu.Unlock()
	req := NewRequest(p, m.cfg.Home, id, m.current, rel.Version)
	req.File, req.PID, req.Start, req.Relaunch, req.Args = file, os.Getpid(), mode.start, mode.relaunch, m.cfg.Args
	req.Service, req.Hidden, req.DebAsk = m.cfg.Service, hidden, mode.ask
	req.Window = p.GOOS == "darwin" && m.cfg.Desktop && !hidden
	if req.GOOS == "" {
		req.GOOS, req.GOARCH = runtime.GOOS, runtime.GOARCH
	}
	if d, err := time.ParseDuration(getenv(environ, HealthTimeoutEnv)); err == nil && d > 0 {
		req.HealthTimeout = d
	}
	if m.cfg.Jobs != nil {
		if j, ok := m.cfg.Jobs.Get(id); ok && j.StartedAt != nil {
			req.JobStarted = j.StartedAt.UTC()
		}
	}
	if p.Method == model.UpdateMethodHomebrew {
		req.BrewSum = sums[p.Asset(rel.Version)]
	}
	if p.Kind == KindBrewFormula {
		req.File = upd.path // the verified formula archive: the download step copies it into the Homebrew cache
	}
	if st != nil {
		req.UseStaged(st)
	}
	req.Prepared, req.Installed = prepared, installed
	if root != nil && st != nil {
		sum, err := FileSum(st.item)
		if err != nil {
			m.mu.Lock()
			m.staged = nil
			m.mu.Unlock()
			st.Discard()
			return m.fail(fmt.Errorf("read the new knoll: %w", err))
		}
		r := *root
		r.Staged, r.Sum = st.item, sum
		if r.Way == RootHelper {
			r.Archive = file
		}
		req.Root = &r
	}
	if mode.start == StartApp {
		l := m.appLaunch(environ)
		req.Launch = &l
	}
	req.HelperArchive = upd.path
	if req.HelperArchive == "" {
		req.HelperArchive = file
	}
	exe, why := m.newUpdater(ctx, id, rel.Version, req.GOOS, st, upd)
	if err := ctx.Err(); err != nil {
		os.RemoveAll(UpdaterDir(m.cfg.Home, id))
		m.mu.Lock()
		m.state, m.progress = model.UpdateReady, nil
		m.mu.Unlock()
		return err
	}
	req.Updater = exe
	f := NewRunFile(req, time.Now())
	if err := WriteRun(m.cfg.Home, f); err != nil {
		os.RemoveAll(UpdaterDir(m.cfg.Home, id))
		return m.fail(fmt.Errorf("write the update request: %w", err))
	}
	m.mu.Lock()
	m.run, m.staged = f, nil // the updater owns the staged files now
	m.progress = copyProgress(&f.Run.Progress)
	m.mu.Unlock()
	m.log.Info("starting the updater", "id", id, "to", req.To, "start", req.Start, "kind", req.Kind, "updater", exe)
	if err := m.launch(f, exe, why); err != nil {
		m.endRun(f, model.UpdateRunFailed, "Update failed, still on v"+req.From+": the updater did not start", err.Error())
		if st != nil {
			st.Discard()
		}
		return m.fail(fmt.Errorf("start the updater: %w", err))
	}
	return nil
}

// newUpdater prepares the updater of version v for run id. It returns "" and why when the updater of
// this installation must run: the release has no updater for this system, or it does not pass the checks.
func (m *Manager) newUpdater(ctx context.Context, id string, v Version, goos string, st *Staged, upd updaterFile) (exe, why string) {
	src := UpdaterSource{Archive: upd.path}
	if st != nil && st.Updater() != "" {
		src = UpdaterSource{Binary: st.Updater()}
	}
	if src == (UpdaterSource{}) {
		if upd.why != "" {
			return "", upd.why
		}
		return "", "no file of v" + v.String() + " has an updater for this system"
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	exe, err := PrepareUpdater(ctx, m.cfg.Home, id, src, v, goos)
	if err != nil {
		m.log.Warn("the updater of the new version does not pass its checks", "version", v, "err", err)
		return "", err.Error()
	}
	return exe, ""
}

// launch starts the updater of the new version (exe) and waits until it takes the run. When it does not,
// the updater of this installation runs the request, and the run file tells why (Request.Fallback).
func (m *Manager) launch(f *RunFile, exe, why string) error {
	id := f.Run.ID
	start := func(exe string, installed bool) error {
		if m.cfg.StartUpdater != nil {
			return m.cfg.StartUpdater(exe, id)
		}
		return LaunchUpdater(HostUpdaterHost(runtime.GOOS), exe, m.cfg.Home, id, UpdaterUnit(id, installed))
	}
	if exe != "" {
		err := start(exe, false)
		if err == nil {
			if m.waitTaken(id, newUpdaterWait) {
				return nil
			}
			err = fmt.Errorf("no pid in the run file after %s", newUpdaterWait)
		}
		why = fmt.Sprintf("it did not start: %v", err)
	}
	m.log.Warn("the updater of this installation runs", "id", id, "why", why)
	installed := m.cfg.UpdaterExe
	if f.Request.Installed { // the updater of the version on the disk just failed
		installed = m.cfg.Plan.previousFile(m.cfg.Home)
	}
	if installed == "" {
		var err error
		if installed, err = os.Executable(); err != nil {
			return err
		}
		if r, err := filepath.EvalSymlinks(installed); err == nil {
			installed = r
		}
	}
	cp, err := InstalledUpdater(installed, m.cfg.Home, id, f.Request.GOOS)
	if err != nil {
		return err
	}
	if exe != "" && m.taken(id) {
		return nil // the updater of the new version took the run after all
	}
	m.mu.Lock() // Status reads f
	f.Request.Updater, f.Request.Fallback = cp, why
	m.mu.Unlock()
	if err := WriteRun(m.cfg.Home, f); err != nil {
		return err
	}
	return start(cp, true)
}

// taken reports whether an updater took run id: its pid is in the run file, or it holds the updater lock.
func (m *Manager) taken(id string) bool {
	if f, err := ReadRun(m.cfg.Home, id); err == nil && (f.UpdaterPID > 0 || f.Run.State != model.UpdateRunRunning) {
		return true
	}
	return UpdaterRunning(m.cfg.Home)
}

// waitTaken waits until an updater took run id, at most d.
func (m *Manager) waitTaken(id string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for !m.taken(id) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
	return true
}

// appLaunch is the command that starts this app again.
func (m *Manager) appLaunch(environ []string) Launch {
	p := m.cfg.Plan
	switch p.Kind {
	case KindMacApp, KindBrewCask:
		c := RelaunchApp(p.Target, environ)
		return Launch{Path: c.Path, Args: c.Args}
	case KindWindowsPortable, KindWindowsSetup:
		return Launch{Path: filepath.Join(p.Target, "knoll-desktop.exe"), Args: m.cfg.Args}
	}
	return Launch{Path: p.Target, Args: m.cfg.Args} // AppImage, the desktop app of the .deb
}

// serverLaunch starts the installed version of `knoll serve`.
func (m *Manager) serverLaunch() Launch {
	p := m.cfg.Plan
	if p.Method == model.UpdateMethodHomebrew {
		return Launch{Path: p.Brew.FormulaBin(), Args: m.cfg.Args}
	}
	return Launch{Path: p.Target, Args: m.cfg.Args}
}

// follow shows the run f in the status and in the job until the run ends, or until Close. It quits the app
// (StartApp) once the updater runs, and restarts the server (StartServer) when the updater asks for it.
func (m *Manager) follow(f *RunFile, mode runMode, report func(*model.Progress)) error {
	id, begun := f.Run.ID, time.Now()
	read := begun // the last time that the run file was good or its updater ran
	lost := func(err error) bool { return errors.Is(err, fs.ErrNotExist) || time.Since(read) > updaterStartWait }
	quit, restarted := false, false
	t := time.NewTicker(followPoll)
	defer t.Stop()
	for {
		g, err := ReadRun(m.cfg.Home, id)
		if err != nil {
			running := UpdaterRunning(m.cfg.Home)
			if running || f.UpdaterPID > 0 && ProcessAlive(f.UpdaterPID) {
				read = time.Now()
			}
			if !running && lost(err) {
				if g, err = ReadRun(m.cfg.Home, id); err != nil && lost(err) { // no updater writes the file again
					m.finishDead(f)
					return m.runEnded(f)
				}
			}
		}
		if err == nil {
			f, read = g, time.Now()
			m.mu.Lock()
			m.run = f
			m.progress = copyProgress(&f.Run.Progress)
			m.mu.Unlock()
			if report != nil {
				report(copyProgress(&f.Run.Progress))
			}
			switch {
			case f.Run.State != model.UpdateRunRunning:
				return m.runEnded(f)
			case f.UpdaterPID == 0 && time.Since(begun) > updaterStartWait:
				m.endRun(f, model.UpdateRunFailed, "Update failed, still on v"+f.Run.From+": the updater did not start, see updater.log",
					"The updater did not start. See "+UpdaterLog(m.cfg.Home))
				return m.runEnded(f)
			case f.UpdaterPID > 0 && !ProcessAlive(f.UpdaterPID):
				g, err := ReadRun(m.cfg.Home, id)
				if err == nil && g.Run.State != model.UpdateRunRunning {
					return m.runEnded(g) // it ended between the two reads
				}
				if err == nil || errors.Is(err, fs.ErrNotExist) {
					m.finishDead(f)
					return m.runEnded(f)
				}
			case mode.quit && f.UpdaterPID > 0 && !quit && !m.stopping():
				quit = true
				m.log.Info("the updater runs: quitting", "updater_pid", f.UpdaterPID)
				go m.cfg.Quit()
			case mode.start == StartServer && f.RestartAt != nil && !restarted && m.cfg.Restart != nil && !m.stopping():
				restarted = true
				m.log.Info("the updater asks for the restart", "to", f.Run.To)
				m.cfg.Restart(m.serverLaunch())
			}
		}
		select {
		case <-m.ctx.Done():
			return m.ctx.Err()
		case <-t.C:
		}
	}
}

// endRun ends a run that has no updater (it did not start, or it stopped).
func (m *Manager) endRun(f *RunFile, state, result, errText string) {
	now := time.Now().UTC()
	m.mu.Lock() // Status reads f when it is m.run
	f.Run.State, f.Run.Result, f.Run.Error, f.Run.FinishedAt = state, result, errText, &now
	f.Run.Progress.Step = result
	for i, s := range f.Run.Progress.Steps {
		if s.State == model.StepActive {
			f.Run.Progress.Steps[i].State = model.StepFailed
		}
	}
	m.mu.Unlock()
	if err := WriteRun(m.cfg.Home, f); err != nil {
		m.log.Warn("write the run file", "err", err)
	}
}

// finishDead ends a run whose updater stopped before it wrote the end: the version
// that runs now tells whether the update got in place.
func (m *Manager) finishDead(f *RunFile) {
	at := f.Run.Progress.Step
	if v, ok := ParseVersion(f.Run.To); ok && m.release && v == m.current {
		now := time.Now().UTC()
		m.mu.Lock()
		f.Run.State, f.Run.Result, f.Run.FinishedAt = model.UpdateRunSucceeded, "Updated to v"+f.Run.To, &now
		f.Run.Error = "The updater stopped before its end, at: " + at
		f.Run.Progress.Step, f.Run.Progress.Percent = f.Run.Result, 100
		for i := range f.Run.Progress.Steps {
			f.Run.Progress.Steps[i].State = model.StepDone
		}
		m.mu.Unlock()
		if err := WriteRun(m.cfg.Home, f); err != nil {
			m.log.Warn("write the run file", "err", err)
		}
		return
	}
	m.endRun(f, model.UpdateRunFailed, fmt.Sprintf("Update failed, still on v%s: the updater stopped at “%s”", m.current, at),
		"The updater stopped before its end. See "+UpdaterLog(m.cfg.Home))
}

// runEnded takes the result of a run that ended, and marks it reported.
func (m *Manager) runEnded(f *RunFile) error {
	r := f.Run
	m.mu.Lock()
	m.run, m.progress = f, nil
	switch {
	case r.State == model.UpdateRunSucceeded && f.Request.PID == os.Getpid() && f.Request.Start == StartNone && m.rel != nil:
		m.installed, m.state = true, model.UpdateReady // this process still runs the old version
	case f.Request.PID == os.Getpid() && r.State != model.UpdateRunSucceeded:
		m.state, m.err = model.UpdateError, r.Result // the old version still runs: Update now tries again
		if m.installed {
			v, ok := m.cfg.Plan.diskVersion()
			m.installed = ok && v.String() == r.To
		}
	case m.state == model.UpdateInstalling:
		m.state = model.UpdateIdle // a new process: the card shows the run result
	}
	m.mu.Unlock()
	if !f.Reported {
		f.Reported = true
		if err := WriteRun(m.cfg.Home, f); err != nil {
			m.log.Warn("write the run file", "err", err)
		}
	}
	m.removeCopy(f)
	m.log.Info("update run ended", "id", r.ID, "state", r.State, "result", r.Result)
	if r.State != model.UpdateRunSucceeded {
		return errors.New(r.Result)
	}
	return nil
}

// copyWait is how long removeCopy waits for the updater to exit. A copy that stays is removed at the next start.
const copyWait = time.Minute

// removeCopy removes the updater copy of the ended run f once its updater has exited:
// the copy is a full knoll binary (or app), and Windows cannot remove a running program.
func (m *Manager) removeCopy(f *RunFile) {
	dir := filepath.Join(RunDir(m.cfg.Home), f.Run.ID)
	if f.UpdaterPID == os.Getpid() {
		return // an updater in this process (tests and embedders)
	}
	if _, err := os.Stat(dir); err != nil {
		return
	}
	go func() {
		deadline := time.Now().Add(copyWait)
		for f.UpdaterPID > 0 && ProcessAlive(f.UpdaterPID) {
			if time.Now().After(deadline) {
				return
			}
			select {
			case <-m.ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			m.log.Warn("remove the updater copy", "dir", dir, "err", err)
		}
	}()
}

// failedBefore reports whether the last run tried rel and did not succeed: auto mode does not try it again.
func (m *Manager) failedBefore(rel *Release) bool {
	return rel != nil && m.run != nil && m.run.Run.To == rel.Version.String() &&
		m.run.Run.State != model.UpdateRunSucceeded && m.run.Run.State != model.UpdateRunRunning
}

// adopt takes over the runs of the updater after a restart: a run that still runs is followed
// in its job, and each new result becomes a finished app_update job with the same id.
func (m *Manager) adopt() {
	if m.cfg.Home == "" {
		return
	}
	PruneRuns(m.cfg.Home)
	runs := ListRuns(m.cfg.Home)
	if len(runs) == 0 {
		return
	}
	m.run = runs[0]
	if m.run.Run.State == model.UpdateRunRunning {
		m.state, m.progress = model.UpdateInstalling, copyProgress(&m.run.Run.Progress)
	}
	for _, f := range runs {
		if f.Run.State != model.UpdateRunRunning && !(f.UpdaterPID > 0 && ProcessAlive(f.UpdaterPID)) {
			os.RemoveAll(filepath.Join(RunDir(m.cfg.Home), f.Run.ID)) // the updater copy of a run that ended
		}
		if f.Reported {
			continue
		}
		if f.Run.State == model.UpdateRunRunning && !(f.UpdaterPID > 0 && ProcessAlive(f.UpdaterPID)) {
			m.finishDead(f)
		}
		id := f.Run.ID
		if m.cfg.Jobs == nil {
			m.follows.Go(func() { m.follow(f, runMode{}, nil) })
			continue
		}
		follow := func(ctx context.Context, report func(*model.Progress)) error {
			return m.followRun(ctx, f, runMode{}, report, func() {}) // the updater started this process: no quit or restart
		}
		started := f.Run.StartedAt
		if !f.Request.JobStarted.IsZero() {
			started = f.Request.JobStarted
		}
		// No hold of the queue: this process is the result of the restart, and no second one comes.
		m.cfg.Jobs.Enqueue(jobs.Spec{
			ID: id, Kind: model.JobAppUpdate, Title: "Update Knoll to " + f.Run.To, Target: f.Run.To, NoRetry: true,
			Started: started, Run: follow,
		})
	}
}
