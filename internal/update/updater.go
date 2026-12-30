package update

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// UpdaterSys is what the updater does on the host. Tests replace it; the zero values are the real ones.
type UpdaterSys struct {
	Run     Runner   // brew, codesign, ditto, xattr, open, systemctl, launchctl, dpkg
	Environ []string // nil: os.Environ()
	Start   func(Launch) (pid int, err error)
	WaitPID func(pid int, timeout time.Duration) bool
	Alive   func(pid int) bool
	Stop    func(pid int) error
	Kill    func(pid int) error
	// Health is what the local API of the Knoll that runs answers (GET /api/v1/me): its version, and after 0.3.2 its process id.
	Health func(ctx context.Context) (model.Me, error)
	Now    func() time.Time
	Poll   time.Duration // health poll interval (default 500ms)
	// DebSystem finds the root helper and the legacy ways to install a .deb (default: through Root).
	DebSystem func() DebSystem
	Root      *Root         // the root helper (nil: the helper of this machine)
	QuitWait  time.Duration // how long the app has to quit (default 2 minutes)
	// RelayVersion is the version that a relay answers at url (default RelayVersion): the health check of a relay service.
	RelayVersion func(ctx context.Context, url string) (string, error)
}

func (s *UpdaterSys) defaults() {
	if s.Run == nil {
		s.Run = ExecRunner
	}
	if s.Environ == nil {
		s.Environ = os.Environ()
	}
	if s.Start == nil {
		s.Start = StartDetached
	}
	if s.WaitPID == nil {
		s.WaitPID = WaitPID
	}
	if s.Alive == nil {
		s.Alive = ProcessAlive
	}
	if s.Stop == nil {
		s.Stop = StopProcess
	}
	if s.Kill == nil {
		s.Kill = KillProcess
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Poll <= 0 {
		s.Poll = 500 * time.Millisecond
	}
	if s.QuitWait <= 0 {
		s.QuitWait = 2 * time.Minute
	}
	if s.DebSystem == nil {
		s.DebSystem = func() DebSystem { return HostDebSystem(s.Root, false) }
	}
	if s.RelayVersion == nil {
		s.RelayVersion = RelayVersion
	}
}

// DefaultHealthTimeout is how long a new version has to answer with its version.
const DefaultHealthTimeout = 2 * time.Minute

// logLines is how many output lines a run file keeps.
const logLines = 200

// Updater is the updater process (`knoll update run`): it installs one staged update,
// starts the new version, waits until it answers, and rolls back when it does not.
type Updater struct {
	Home  string
	Req   RunRequest
	Token string // GitHub token for a private tap (brew)
	Sys   UpdaterSys
	Log   *slog.Logger
	// Window shows the progress window of the run file; the func it returns closes it. Nil: no window.
	Window func(runFile string) (closeWindow func())
	Print  func(string) // the `knoll update` command prints the steps and the output; nil: none
	// Exe is the path of this updater binary: a run file that names another Updater is left alone. "": no check.
	Exe     string
	Version string // the version of this updater (buildinfo.Version), written into the run file

	mu      sync.Mutex
	f       RunFile
	written time.Time
	from    Version
	to      Version
	disk    Version // the version of the files on the disk before the run
	backup  string  // their copy; "" when none
	// back is the version that takes over when the new one does not start, and backFile its file ("": backup). It is to
	// when no other version is there.
	back     Version
	backFile string
	alone    bool   // the new version did not answer, and no other version is there
	changed  bool   // the install touched the old version
	app      string // cask: where brew put the new app
	started  bool   // the new app was started
	rate     rate   // the speed of the download step
	// unitsRestarted: the system services of a system install restarted on the new version.
	unitsRestarted bool
	// restartAsked: the server was asked to restart into the new version (StartServer).
	restartAsked bool
	// left: the updater started no server, because the user stopped the server or the old version already answered.
	left bool
	// background is the process of the old server that runs in the background after a way back; 0 when none.
	background int
	// serverGone: Req.PID is not the server that asked (StartServer), so no step looks at this process or stops it.
	serverGone bool
	// stuck is a server that did not end; 0 when none.
	stuck int
}

// NewRunFile is the first state of a run: every step pending.
func NewRunFile(r RunRequest, now time.Time) *RunFile {
	f := &RunFile{Protocol: RunProtocol, Request: r, Run: model.UpdateRun{
		ID: r.ID, From: r.From, To: r.To, State: model.UpdateRunRunning, StartedAt: now.UTC(),
	}}
	f.Run.Progress.Steps = runSteps(r)
	f.Run.Progress.Step = f.Run.Progress.Steps[0].Label
	return f
}

// runSteps are the steps of r, with weights that add up to 100.
func runSteps(r RunRequest) []model.ProgressStep {
	var steps []model.ProgressStep
	add := func(id, label string, w float64) {
		steps = append(steps, model.ProgressStep{ID: id, Label: label, State: model.StepPending, Weight: w})
	}
	if r.Prepared {
		switch r.Method {
		case model.UpdateMethodHomebrew:
			add(StepFetch, "Check the release v"+r.To, 10)
		case model.UpdateMethodDeb:
			add(StepFetch, "Download v"+r.To, 30)
		default:
			add(StepFetch, "Download v"+r.To, 30)
			add(StepStage, "Unpack and check v"+r.To, 5)
		}
	}
	if r.Start == StartApp && r.PID > 0 {
		add(StepWait, "Wait for Knoll to quit", 5)
	}
	if hasBackup(r) {
		add(StepBackup, "Save a copy of v"+r.From, 10)
	}
	switch {
	case r.Method == model.UpdateMethodHomebrew:
		add(StepBrewUpdate, "Update Homebrew", 10)
		add(StepDownload, "Download v"+r.To, 30)
		add(StepInstall, "Install v"+r.To+" with Homebrew", 15)
	case r.Method == model.UpdateMethodDeb:
		add(StepInstall, "Install the package of v"+r.To, 40)
	case r.Method == model.UpdateMethodSystem && r.Root != nil:
		add(StepInstall, "Install v"+r.To+" as root ("+rootWayLabel(r.Root.Way)+")", 20)
	case r.Kind == KindWindowsSetup:
		add(StepInstall, "Run the setup of v"+r.To, 40)
	default:
		add(StepInstall, "Install v"+r.To, 20)
	}
	if r.Installed {
		steps = slices.DeleteFunc(steps, func(s model.ProgressStep) bool { return s.ID != StepBackup })
	}
	add(StepVerify, "Check v"+r.To, 10)
	if r.Kind == KindBrewCask {
		add(StepQuarantine, "Remove the quarantine", 5)
	}
	if r.Root != nil && len(r.Root.Units) > 0 {
		add(StepServices, "Restart "+unitNames(r.Root.Units), 15)
	}
	if starts(r) {
		add(StepStart, "Start v"+r.To, 20)
	}
	for i, s := range steps {
		if s.ID == StepFetch || s.ID == StepStage {
			steps[i].State = model.StepDone // the manager did them before the updater started
		}
	}
	var sum float64
	for _, s := range steps {
		sum += s.Weight
	}
	for i := range steps {
		steps[i].Weight = steps[i].Weight * 100 / sum
	}
	return steps
}

// hasBackup: the old version can be kept and put back. A package manager (dpkg, the
// Windows setup) cannot go back.
func hasBackup(r RunRequest) bool {
	switch r.Kind {
	case KindBrewCask, KindBrewFormula, KindCLI, KindMacApp, KindAppImage, KindWindowsPortable:
		return true
	}
	return false
}

// starts: the run starts the new version and waits until it answers.
func starts(r RunRequest) bool {
	return (r.Start == StartApp && r.Relaunch && r.Launch != nil) || r.Start == StartServer
}

// RunFile is a copy of the current state.
func (u *Updater) RunFile() RunFile {
	u.mu.Lock()
	defer u.mu.Unlock()
	f := u.f
	f.Run.Progress = *copyProgress(&u.f.Run.Progress)
	f.Run.Log = append([]string(nil), u.f.Run.Log...)
	return f
}

func copyProgress(p *model.Progress) *model.Progress {
	c := *p
	c.Steps = append([]model.ProgressStep(nil), p.Steps...)
	return &c
}

// write saves the run file; without force at most every 200ms.
func (u *Updater) write(force bool) {
	u.mu.Lock()
	now := u.Sys.Now()
	if !force && now.Sub(u.written) < 200*time.Millisecond {
		u.mu.Unlock()
		return
	}
	u.written = now
	f := u.f
	f.Run.Progress = *copyProgress(&u.f.Run.Progress)
	f.Run.Log = append([]string(nil), u.f.Run.Log...)
	u.mu.Unlock()
	if err := WriteRun(u.Home, &f); err != nil {
		u.Log.Error("write the run file", "err", err)
	}
}

func (u *Updater) stepIndex(id string) int {
	for i, s := range u.f.Run.Progress.Steps {
		if s.ID == id {
			return i
		}
	}
	return -1
}

// begin makes step id active (and the steps before it that still run done).
// percent is the part of the step that is done, -1 when unknown.
func (u *Updater) begin(id string, percent float64) {
	u.mu.Lock()
	steps := u.f.Run.Progress.Steps
	i := u.stepIndex(id)
	if i < 0 {
		u.mu.Unlock()
		return
	}
	changed := steps[i].State != model.StepActive
	for j := range i {
		if steps[j].State == model.StepActive {
			steps[j].State = model.StepDone
		}
	}
	steps[i].State = model.StepActive
	u.f.Run.Progress.Step = steps[i].Label
	if changed {
		u.f.Run.Progress.BytesPerSec, u.f.Run.Progress.EtaSec = 0, 0
	}
	u.progressLocked(i, percent)
	u.mu.Unlock()
	if changed {
		u.Log.Info("step", "id", id, "label", steps[i].Label)
		if u.Print != nil {
			u.Print("==> " + steps[i].Label)
		}
	}
	u.write(changed)
}

// progressLocked sets the percent of the run: the done steps plus a part of step i.
func (u *Updater) progressLocked(i int, percent float64) {
	var p float64
	for j, s := range u.f.Run.Progress.Steps {
		if s.State == model.StepDone || (j < i && s.State != model.StepPending) {
			p += s.Weight
		}
	}
	if i >= 0 && percent > 0 {
		s := u.f.Run.Progress.Steps[i]
		p += s.Weight * min(percent, 100) / 100
		if s.BytesTotal == 0 { // a download shows its sizes in place of the percent
			u.f.Run.Progress.Step = fmt.Sprintf("%s %.0f%%", s.Label, percent)
		}
	}
	u.f.Run.Progress.Percent = min(p, 100)
}

// bytes sets the download of step id: its sizes, the percent, the speed and the time left.
func (u *Updater) bytes(id string, done, total int64) {
	u.mu.Lock()
	i := u.stepIndex(id)
	if i < 0 {
		u.mu.Unlock()
		return
	}
	pr := &u.f.Run.Progress
	pr.Steps[i].BytesDone, pr.Steps[i].BytesTotal = done, total
	pr.BytesDone, pr.BytesTotal = done, total
	pr.BytesPerSec = u.rate.add(u.Sys.Now(), done)
	pr.EtaSec = etaSec(done, total, pr.BytesPerSec)
	if total > 0 && done >= total {
		pr.BytesPerSec = 0
	}
	percent := -1.0
	if total > 0 {
		percent = float64(done) * 100 / float64(total)
	}
	pr.Step = pr.Steps[i].Label
	u.progressLocked(i, percent)
	u.mu.Unlock()
	u.write(total > 0 && done >= total)
}

// rate is a download speed, measured over at least one second.
type rate struct {
	t     time.Time
	b     int64
	speed int64
}

// add records done bytes at now and returns the speed in bytes per second; 0 in the first second.
func (r *rate) add(now time.Time, done int64) int64 {
	switch {
	case r.t.IsZero() || done < r.b: // the first bytes, or a new try from the start
		r.t, r.b, r.speed = now, done, 0
	case now.Sub(r.t) >= time.Second:
		r.speed = int64(float64(done-r.b) / now.Sub(r.t).Seconds())
		r.t, r.b = now, done
	}
	return r.speed
}

// etaSec is the time left in seconds at speed, rounded up; 0 when unknown or done.
func etaSec(done, total, speed int64) int64 {
	if total <= 0 || speed <= 0 || done >= total {
		return 0
	}
	return (total - done + speed - 1) / speed
}

// end sets step id to state (done or failed).
func (u *Updater) end(id, state string) {
	u.mu.Lock()
	if i := u.stepIndex(id); i >= 0 {
		u.f.Run.Progress.Steps[i].State = state
		u.progressLocked(-1, -1)
	}
	u.mu.Unlock()
	u.write(true)
}

// dropStep removes step id: it has nothing to do.
func (u *Updater) dropStep(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.f.Run.Progress.Steps = slices.DeleteFunc(u.f.Run.Progress.Steps, func(s model.ProgressStep) bool { return s.ID == id })
}

// addSteps appends the rollback steps.
func (u *Updater) addSteps(steps ...model.ProgressStep) {
	u.mu.Lock()
	u.f.Run.Progress.Steps = append(u.f.Run.Progress.Steps, steps...)
	u.mu.Unlock()
}

func (u *Updater) line(s string) {
	s = strings.TrimRight(s, " \t")
	if strings.TrimSpace(s) == "" {
		return
	}
	u.Log.Info("output", "line", s)
	if u.Print != nil {
		u.Print(s)
	}
	u.mu.Lock()
	u.f.Run.Log = append(u.f.Run.Log, s)
	if n := len(u.f.Run.Log); n > logLines {
		u.f.Run.Log = u.f.Run.Log[n-logLines:]
	}
	u.mu.Unlock()
	u.write(false)
}

func (u *Updater) note(format string, args ...any) { u.line(fmt.Sprintf(format, args...)) }

// Run does the update and writes the run file at each step. The error is the
// reason of a failed or rolled back run; the run file has the details.
func (u *Updater) Run(ctx context.Context) error {
	u.Sys.defaults()
	if u.Log == nil {
		u.Log = slog.New(slog.DiscardHandler)
	}
	r := u.Req
	var ok1, ok2 bool
	u.from, ok1 = ParseVersion(r.From)
	u.to, ok2 = ParseVersion(r.To)
	if !ok1 || !ok2 {
		return fmt.Errorf("bad versions in the request: %q, %q", r.From, r.To)
	}
	release, err := lockUpdater(u.Home, os.Getpid())
	if err != nil {
		return err
	}
	defer release()
	var requested time.Time // zero without the run file of a manager
	if prev, err := ReadRun(u.Home, r.ID); err == nil {
		switch {
		case prev.Run.State != model.UpdateRunRunning:
			return fmt.Errorf("update run %s ended already (%s)", r.ID, prev.Run.State)
		case prev.Protocol > RunProtocol:
			return fmt.Errorf("%w (%d; this updater reads %d and older)", ErrProtocol, prev.Protocol, RunProtocol)
		case prev.Request.Updater != "" && u.Exe != "" && !samePath(prev.Request.Updater, u.Exe):
			return fmt.Errorf("%w: %s", ErrNotOwner, prev.Request.Updater)
		}
		r.Updater, r.Fallback = prev.Request.Updater, prev.Request.Fallback // the manager changes them on a fallback
		requested = prev.Run.StartedAt
	}
	releasePID, same := holdPID(r.PID, requested)
	defer releasePID()
	if u.serverGone = !same; u.serverGone && r.Start == StartServer {
		u.Log.Info("the process with the id of the server is not the one that asked for the update: the server counts as ended", "pid", r.PID)
	}
	r.fill()
	u.Req = r
	u.findWayBack()
	r = u.Req
	u.f = *NewRunFile(r, u.Sys.Now())
	u.f.UpdaterPID, u.f.UpdaterVersion = os.Getpid(), u.Version
	if testMark != nil && testMark() {
		for i := range u.f.Run.Progress.Steps {
			u.f.Run.Progress.Steps[i].Label += " · updater " + u.Version
		}
		u.f.Run.Progress.Step = u.f.Run.Progress.Steps[0].Label
	}
	u.Log.Info("update run", "id", r.ID, "from", r.From, "to", r.To, "kind", r.Kind, "start", r.Start, "updater", u.Version)
	u.write(true)
	if r.Fallback != "" {
		u.note("The updater of v%s does not run (%s): the updater of this installation (%s) runs", r.To, r.Fallback, u.Version)
	}
	if u.Window != nil {
		if closeWindow := u.Window(RunPath(u.Home, r.ID)); closeWindow != nil {
			defer closeWindow()
		}
	}
	err = u.run(ctx)
	if err == nil {
		u.updateHelper(ctx)
	}
	u.finish(err)
	return err
}

// updateHelper puts the knoll of the new version into the root helper, when the helper is older.
func (u *Updater) updateHelper(ctx context.Context) {
	if u.Req.HelperArchive == "" {
		return
	}
	c := *u.Sys.Root.client()
	c.Wait = 0
	p, err := c.Ping(ctx)
	if err != nil {
		return // no helper, or not for this user
	}
	if v, ok := ParseVersion(p.Version); ok && v.Compare(u.to) >= 0 {
		return
	}
	c.Wait = 10 * time.Second
	args := roothelper.BinaryArgs{Archive: u.Req.HelperArchive, Version: u.to.String()}
	if err := c.Call(ctx, roothelper.OpHelperUpdate, args, nil, u.line); err != nil {
		u.Log.Warn("update the root helper", "err", err)
		u.note("The root helper stays on %s: %v", p.Version, err)
	}
}

func (u *Updater) run(ctx context.Context) error {
	r := u.Req
	if r.Start == StartApp && r.PID > 0 {
		u.begin(StepWait, -1)
		if !u.Sys.WaitPID(r.PID, u.Sys.QuitWait) {
			u.end(StepWait, model.StepFailed)
			return fmt.Errorf("Knoll (process %d) did not quit", r.PID)
		}
		u.end(StepWait, model.StepDone)
	}
	if hasBackup(r) {
		saved := u.disk
		if r.Installed {
			saved = u.back
		}
		u.mu.Lock()
		u.f.Run.Progress.Steps[u.stepIndex(StepBackup)].Label = "Save a copy of v" + saved.String()
		u.mu.Unlock()
		u.begin(StepBackup, -1)
		if err := u.saveBackup(ctx); err != nil {
			u.end(StepBackup, model.StepFailed)
			return fmt.Errorf("save a copy of v%s: %w", saved, err)
		}
		u.end(StepBackup, model.StepDone)
		if r.Installed && u.backFile == "" {
			u.dropStep(StepBackup)
		}
		if starts(r) && u.back == u.to {
			u.note("There is no way back: v%s is on the disk already, and Knoll has no copy of another version to go back to", u.to)
		}
	}
	if r.Installed {
		u.begin(StepVerify, -1)
		if err := u.verifyFiles(ctx); err != nil {
			u.failStep()
			return err
		}
		u.end(StepVerify, model.StepDone)
		u.changed = true // the way back replaces it
	} else if err := u.install(ctx); err != nil {
		return err
	}
	if r.Root != nil && len(r.Root.Units) > 0 {
		u.begin(StepServices, -1)
		u.unitsRestarted = true
		if err := u.restartUnits(ctx, u.to); err != nil {
			u.end(StepServices, model.StepFailed)
			return err
		}
		u.end(StepServices, model.StepDone)
	}
	if !starts(r) {
		return nil
	}
	u.begin(StepStart, -1)
	if err := u.startNew(ctx); err != nil {
		u.end(StepStart, model.StepFailed)
		if u.back == u.to {
			return u.startAgain(ctx, err)
		}
		return err
	}
	u.end(StepStart, model.StepDone)
	return nil
}

// startAgain starts the new version a second time after err: Knoll has no copy of another version to go back to. It
// returns err when the new version does not answer again, or when the server did not restart and still runs the old version.
func (u *Updater) startAgain(ctx context.Context, err error) error {
	u.alone = true
	if me, herr := u.health(ctx); u.Req.Start == StartServer && herr == nil {
		if v, ok := ParseVersion(me.Version); ok && v == u.from {
			u.left = true
			return err
		}
	}
	u.addSteps(model.ProgressStep{ID: StepStartOld, Label: "Start v" + u.to.String() + " again", State: model.StepPending})
	u.begin(StepStartOld, -1)
	if u.Req.Start == StartApp {
		u.stopApp(ctx)
	}
	if again := u.startOld(ctx, u.to); again != nil {
		u.note("The second start failed too: %v", again)
		u.end(StepStartOld, model.StepFailed)
		return err
	}
	u.left = false // startOld sets it when the new version answers after all
	u.left = u.userStopped()
	return nil
}

// failStep marks the active step failed.
func (u *Updater) failStep() {
	u.mu.Lock()
	for i, s := range u.f.Run.Progress.Steps {
		if s.State == model.StepActive {
			u.f.Run.Progress.Steps[i].State = model.StepFailed
		}
	}
	u.mu.Unlock()
}

func (u *Updater) plan() Plan {
	r := u.Req
	return Plan{Method: r.Method, Kind: r.Kind, Target: r.Target, GOOS: r.GOOS, GOARCH: r.GOARCH, Brew: r.Brew}
}

func (u *Updater) pkgRun() PkgRun {
	return PkgRun{
		Run: u.Sys.Run, Environ: u.Sys.Environ, Token: u.Token, Sum: u.Req.BrewSum, Line: u.line, File: u.Req.File, Root: u.Sys.Root,
		Step:  func(id string, pct float64) { u.begin(id, pct) },
		Bytes: u.bytes,
	}
}

// install puts the new version in place and checks it; u.changed tells whether it touched the old one.
func (u *Updater) install(ctx context.Context) error {
	r := u.Req
	p := u.plan()
	var err error
	switch {
	case r.Method == model.UpdateMethodHomebrew:
		u.changed = true // brew may have replaced files before it failed
		u.app, err = u.pkgRun().Brew(ctx, p, u.to)
	case r.Method == model.UpdateMethodDeb:
		u.begin(StepInstall, -1)
		a := ChooseDebAccess(ctx, u.Sys.Run, u.Sys.DebSystem(), r.DebAsk)
		if a.Way == DebSetup { // a request of Knoll 0.2.24 or older: set up the root helper once
			u.note("Setting up the root access of Knoll (once)")
			if err = u.Sys.Root.Run(ctx, nil, a.Prompt, false); err != nil {
				break
			}
			a = DebAccess{Way: DebRootHelper}
		}
		if a.Way == DebManual {
			err = ErrManual
			break
		}
		u.note("Installing the package with %s", a.Way)
		u.changed = true // dpkg cannot go back, but the old version may still start
		err = u.pkgRun().Deb(ctx, p, a, r.File, u.to)
	case isSystem(r):
		u.begin(StepInstall, -1)
		err = u.systemInstall(ctx)
		if err == nil {
			u.begin(StepVerify, -1)
			err = u.verifyFiles(ctx)
		}
	default:
		u.begin(StepInstall, -1)
		st := &Staged{Plan: p, Version: u.to, File: r.File, item: r.StagedItem, dir: r.StagedDir}
		if r.Kind == KindWindowsSetup {
			err = u.runSetup(ctx, st)
		} else {
			u.changed = true
			err = st.Install()
		}
		if err == nil {
			u.begin(StepVerify, -1)
			err = u.verifyFiles(ctx)
		}
	}
	if err != nil {
		u.failStep()
		return err
	}
	u.mu.Lock()
	for i, s := range u.f.Run.Progress.Steps {
		if s.ID != StepStart && s.ID != StepStartOld && s.ID != StepServices && s.State != model.StepFailed {
			u.f.Run.Progress.Steps[i].State = model.StepDone
		}
	}
	u.mu.Unlock()
	u.write(true)
	return nil
}

// runSetup runs the Windows setup silently and waits for it.
func (u *Updater) runSetup(ctx context.Context, st *Staged) error {
	l, _ := st.Launch(0, nil, false, "")
	return runTail(ctx, u.Sys.Run, Command{Path: l.Path, Args: l.Args}, u.line)
}

// verifyFiles checks the installed version without starting anything in an app bundle.
func (u *Updater) verifyFiles(ctx context.Context) error {
	r := u.Req
	switch r.Kind {
	case KindMacApp:
		return verifyApp(ctx, u.Sys.Run, r.Target, u.to)
	case KindCLI, KindAppImage:
		return checkVersionRun(ctx, u.Sys.Run, r.Target, u.to)
	case KindBrewFormula:
		return checkVersionRun(ctx, u.Sys.Run, r.Brew.FormulaBin(), u.to)
	case KindWindowsPortable, KindWindowsSetup:
		return checkVersionRun(ctx, u.Sys.Run, filepath.Join(r.Target, "knoll.exe"), u.to)
	}
	return nil
}

// verifyApp checks an app bundle by reading files: the signature verifies and Info.plist names v.
func verifyApp(ctx context.Context, run Runner, app string, v Version) error {
	if err := runTail(ctx, run, Command{Path: "/usr/bin/codesign", Args: []string{"--verify", "--strict", app}}, nil); err != nil {
		return fmt.Errorf("the signature of the new app does not verify: %w", err)
	}
	plist := filepath.Join(app, "Contents", "Info.plist")
	read := func(key string) string {
		s, _ := output(ctx, run, Command{Path: "/usr/bin/plutil", Args: []string{"-extract", key, "raw", "-o", "-", plist}})
		return strings.TrimSpace(s)
	}
	short := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if got, full := read("CFBundleShortVersionString"), read("NSHumanReadableCopyright"); got != short || full != "Knoll v"+v.String() {
		return fmt.Errorf("%s names version %q (%q), want v%s", plist, got, full, v)
	}
	return nil
}

// startNew starts the new version and waits until it answers with its version.
func (u *Updater) startNew(ctx context.Context) error {
	r := u.Req
	switch r.Start {
	case StartApp:
		u.started = true
		if err := u.startApp(ctx); err != nil {
			return fmt.Errorf("start v%s: %w", r.To, err)
		}
	case StartServer:
		if u.userStopped() {
			return nil
		}
		now := u.Sys.Now().UTC()
		u.mu.Lock()
		u.f.RestartAt = &now
		u.f.Run.From = u.back.String() // a `knoll serve` that does not start names it in the terminal
		u.restartAsked = true
		u.mu.Unlock()
		u.note("Asking the server (process %d) to restart into v%s", r.PID, r.To)
		u.write(true)
	}
	_, err := u.waitHealthy(ctx, u.to)
	return err
}

// userStopped reports whether the user stopped the `knoll serve` that this run updates. Then the user wants no Knoll now,
// and the updater starts none.
func (u *Updater) userStopped() bool {
	if _, err := os.Stat(stopMark(u.Home, u.Req.ID)); err != nil {
		return false
	}
	if !u.left {
		u.left = true
		u.note("The user stopped knoll serve: the updater does not start Knoll")
	}
	return true
}

// serverAlive reports whether the server that asked for the update still runs.
func (u *Updater) serverAlive() bool { return !u.serverGone && u.Sys.Alive(u.Req.PID) }

// serverStop is how long a server has to end.
const serverStop = 15 * time.Second

// answering is the version of the Knoll that answers after the server of this run ended; the zero value when none does.
// The user can start a new one at once, so it looks some times.
func (u *Updater) answering(ctx context.Context) (v Version, ok bool) {
	if !u.serverGone && !u.Sys.WaitPID(u.Req.PID, serverStop) {
		u.stuck = u.Req.PID
	}
	for i := range 6 {
		if i > 0 {
			time.Sleep(u.Sys.Poll)
		}
		if me, err := u.health(ctx); err == nil {
			return ParseVersion(me.Version)
		}
	}
	return Version{}, false
}

// serverLeft says what runs after a failed update whose updater left the server alone: it did not ask for a restart, or
// the user stopped the server.
func (u *Updater) serverLeft(ctx context.Context) string {
	r := u.Req
	if !u.userStopped() && u.serverAlive() {
		if !u.changed {
			return ""
		}
		u.note("The server (process %d) did not restart: it still runs v%s", r.PID, r.From)
		return ". Knoll still runs v" + r.From
	}
	switch v, ok := u.answering(ctx); {
	case !ok:
		return ". No Knoll answers: start it again"
	case v == u.from:
		return ". Knoll still runs v" + r.From
	default:
		return ". Knoll still runs v" + v.String() + ": restart it"
	}
}

func (u *Updater) startApp(ctx context.Context) error {
	l := *u.Req.Launch
	u.note("Starting %s", l.Path)
	if u.Req.GOOS == "darwin" {
		// open returns when Launch Services started the app.
		return runTail(ctx, u.Sys.Run, Command{Path: l.Path, Args: l.Args, Env: l.Env}, u.line)
	}
	_, err := u.Sys.Start(l)
	return err
}

// health is one look at the local API.
func (u *Updater) health(ctx context.Context) (model.Me, error) {
	if u.Sys.Health == nil {
		return model.Me{}, errors.New("no health check")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return u.Sys.Health(ctx)
}

// waitHealthy waits until the local API answers with version v, or until the user stops the server.
func (u *Updater) waitHealthy(ctx context.Context, v Version) (model.Me, error) {
	if u.Sys.Health == nil {
		return u.health(ctx)
	}
	timeout := u.Req.HealthTimeout
	if timeout <= 0 {
		timeout = DefaultHealthTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for v != u.to || !u.userStopped() { // on the way back, only startOld looks at the mark
		me, err := u.health(ctx)
		if err == nil {
			if gv, ok := ParseVersion(me.Version); ok && gv == v {
				u.note("v%s answers", v)
				return me, nil
			}
			last = fmt.Sprintf("it reports %s", me.Version)
		} else {
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			return model.Me{}, fmt.Errorf("v%s did not answer within %s (%s)", v, timeout.Round(time.Second), last)
		case <-time.After(u.Sys.Poll):
		}
	}
	return model.Me{}, nil
}

// finish writes the result: success, a rollback, or a failure.
func (u *Updater) finish(err error) {
	ctx := context.Background()
	r := u.Req
	from := r.From
	state, result, errText := model.UpdateRunSucceeded, "Updated to v"+r.To, ""
	command, note, listed := "", "", ""
	switch {
	case err == nil && !starts(r) && r.Start == StartApp:
		result = "Installed v" + r.To + ": it starts the next time you open Knoll"
	case err == nil && r.Start == StartNone && r.PID > 0:
		result = "Installed v" + r.To + ": restart Knoll to use it"
	case err == nil && u.left:
		if v, ok := u.answering(ctx); ok && v == u.to {
			break // the user started it again
		} else if ok {
			result = "Installed v" + r.To + ": restart Knoll to use it"
		} else {
			result = "Installed v" + r.To + ": it starts the next time you run knoll serve"
		}
		u.dropStep(StepStart)
	case err != nil:
		u.failStep()
		errText = err.Error()
		reason := firstLine(errText)
		state, result = model.UpdateRunFailed, "Update failed, still on v"+r.From+": "+reason
		switch {
		case u.alone:
			result = "Update failed: " + reason + ". Knoll has no copy of another version to go back to"
		case u.changed && hasBackup(r):
			if rerr := u.rollback(ctx); rerr != nil {
				result = "Update failed: " + reason + ". The rollback failed too: " + firstLine(rerr.Error())
				errText += "\nrollback: " + rerr.Error()
			} else {
				from = u.wentBack().String()
				state, result = model.UpdateRunRolledBack, "Update failed, back on v"+from+": "+reason
			}
			if r.Method == model.UpdateMethodHomebrew {
				command = u.plan().Command("")
				listed = u.brewListed(ctx)
				note = brewNote(listed, from, r.To, state == model.UpdateRunRolledBack) + ", run this command"
			}
		case u.changed:
			result = "Update failed: " + reason // the package manager cannot go back
			fallthrough
		default:
			if r.Start == StartApp && r.Relaunch && r.Launch != nil && r.PID > 0 && !u.Sys.Alive(r.PID) {
				if serr := u.startApp(ctx); serr != nil { // open the app that is in place again
					u.Log.Error("start the app again", "err", serr)
				}
			}
		}
		switch {
		case r.Start == StartServer && (!u.restartAsked || u.left):
			result += u.serverLeft(ctx)
		case r.Start == StartNone && from != r.From:
			result += ". Knoll still runs v" + r.From
		}
	}
	if u.background > 0 {
		v := from
		if state == model.UpdateRunSucceeded { // after its second start
			v = r.To
		}
		result += fmt.Sprintf(". v%s now runs in the background (process %d)", v, u.background)
	}
	if u.stuck > 0 {
		result += fmt.Sprintf(". The server (process %d) did not end", u.stuck)
	}
	if state == model.UpdateRunSucceeded {
		u.keepPrevious(ctx)
	}
	if state == model.UpdateRunSucceeded || state == model.UpdateRunRolledBack || !u.changed || u.alone {
		u.removeBackup()
	}
	now := u.Sys.Now().UTC()
	u.mu.Lock()
	u.f.Run.State, u.f.Run.Result, u.f.Run.Error, u.f.Run.Command, u.f.Run.PkgVersion, u.f.Run.FinishedAt = state, result, errText, command, listed, &now
	u.f.Run.From = from
	if note != "" {
		u.f.Run.Log = append(u.f.Run.Log, note+": "+command)
	}
	if state == model.UpdateRunSucceeded {
		u.f.Run.Progress.Percent = 100
		for i := range u.f.Run.Progress.Steps {
			u.f.Run.Progress.Steps[i].State = model.StepDone
		}
	}
	u.f.Run.Progress.Step = result
	u.mu.Unlock()
	u.write(true)
	u.Log.Info("update run done", "id", r.ID, "state", state, "result", result)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

// brewListedTimeout bounds the `brew info` after a rollback.
const brewListedTimeout = 20 * time.Second

// brewListed is the version that Homebrew lists as installed, "" when brew does not tell.
// It only informs the result: an error does not change the run.
func (u *Updater) brewListed(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, brewListedTimeout)
	defer cancel()
	environ := u.Sys.Environ
	if environ == nil {
		environ = os.Environ()
	}
	v, err := brewListed(ctx, u.Sys.Run, u.plan(), brewEnv(environ, u.Token))
	if err != nil {
		u.Log.Warn("read the version that Homebrew lists", "err", err)
		return ""
	}
	return v
}

// brewNote says what Homebrew lists after a failed update, up to the command that follows it.
// listed is the version that Homebrew lists ("" when unknown); back is true after a rollback.
func brewNote(listed, from, to string, back bool) string {
	switch {
	case listed == to && back:
		return "Homebrew lists v" + to + ", but Knoll is back on v" + from + ". When a newer version is out"
	case listed == to:
		return "Homebrew lists v" + to + ". When a newer version is out"
	case listed == "" || listed == from:
		return "Homebrew still lists v" + from + ". To try again"
	}
	return "Homebrew lists v" + listed + ". To try again"
}

// wentBack is the version that rollback restores: before the restart request the one that was on the disk, then u.back.
func (u *Updater) wentBack() Version {
	if u.restartAsked {
		return u.back
	}
	return u.disk
}

// rollback puts the copy of version wentBack back and starts it. A server that was not asked to restart stays as it is.
func (u *Updater) rollback(ctx context.Context) error {
	r, old := u.Req, u.wentBack()
	if u.restartAsked && u.backFile != "" {
		u.backup = u.backFile
	}
	start := starts(r) && (r.Start != StartServer || u.restartAsked)
	steps := []model.ProgressStep{{ID: StepRestore, Label: "Restore v" + old.String(), State: model.StepPending}}
	if u.unitsRestarted {
		steps = append(steps, model.ProgressStep{ID: StepServicesOld, Label: "Restart " + unitNames(r.Root.Units) + " on v" + old.String(), State: model.StepPending})
	}
	if start {
		steps = append(steps, model.ProgressStep{ID: StepStartOld, Label: "Start v" + old.String(), State: model.StepPending})
	}
	u.addSteps(steps...)
	u.begin(StepRestore, -1)
	if u.started && r.Start == StartApp {
		u.stopApp(ctx)
	}
	if u.backup == "" {
		u.end(StepRestore, model.StepFailed)
		return fmt.Errorf("no copy of v%s to restore", old)
	}
	if err := u.restore(ctx); err != nil {
		u.end(StepRestore, model.StepFailed)
		return fmt.Errorf("restore v%s: %w", old, err)
	}
	u.end(StepRestore, model.StepDone)
	if u.unitsRestarted {
		u.begin(StepServicesOld, -1)
		if err := u.restartUnits(ctx, old); err != nil {
			u.end(StepServicesOld, model.StepFailed)
			return err
		}
		u.end(StepServicesOld, model.StepDone)
	}
	if !start {
		return nil
	}
	u.begin(StepStartOld, -1)
	if err := u.startOld(ctx, old); err != nil {
		u.end(StepStartOld, model.StepFailed)
		return err
	}
	u.end(StepStartOld, model.StepDone)
	return nil
}

// startOld starts the restored version old and waits until it answers.
func (u *Updater) startOld(ctx context.Context, old Version) error {
	r := u.Req
	switch r.Start {
	case StartApp:
		if err := u.startApp(ctx); err != nil {
			return fmt.Errorf("start v%s: %w", old, err)
		}
	case StartServer:
		if len(r.Service) > 0 {
			u.note("Restarting the service: %s", strings.Join(r.Service, " "))
			if err := runTail(ctx, u.Sys.Run, Command{Path: r.Service[0], Args: r.Service[1:]}, u.line); err != nil {
				return fmt.Errorf("restart the service: %w", err)
			}
			break
		}
		// Look before the stop: when the updater cannot write the run file, a server that the updater stops leaves the
		// mark of the user too.
		if u.userStopped() {
			u.dropStep(StepStartOld)
			return nil
		}
		me, err := u.health(ctx)
		v, ok := ParseVersion(me.Version)
		answers := err == nil && ok && (v == u.from || v == old)
		// The server ran in a terminal and became the new version in place (exec): stop it, start the old one. When the old
		// version answers, the server never restarted, or the user started another one next to a new version that hangs.
		serves := func(pid int) bool { return answers && (me.PID == 0 || me.PID == pid) }
		if r.PID > 0 && u.serverAlive() && !serves(r.PID) {
			u.note("Stopping the new server (process %d)", r.PID)
			u.Sys.Stop(r.PID)
			if !u.Sys.WaitPID(r.PID, serverStop) { // it can hold the port, and then no Knoll answers
				u.note("The new server did not end in %s: killing it", serverStop)
				u.Sys.Kill(r.PID)
				if !u.Sys.WaitPID(r.PID, serverStop) {
					u.stuck = r.PID
				}
			}
		}
		u.endRestarted(serves)
		if answers {
			u.left = true
			u.dropStep(StepStartOld)
			return nil
		}
		// A formula starts from its opt link: brew removed the keg of the old version, and the
		// restore put the old binary into the keg of the new one.
		path := r.Target
		if r.Kind == KindBrewFormula {
			path = r.Brew.FormulaBin()
		}
		u.note("Starting v%s in the background: %s", old, path)
		pid, err := u.Sys.Start(Launch{Path: path, Args: r.Args})
		if err != nil {
			return fmt.Errorf("start v%s: %w", old, err)
		}
		if pid > 0 {
			u.note("Started v%s as process %d", old, pid)
		}
		me, err = u.waitHealthy(ctx, old)
		if err != nil {
			return err
		}
		// Another Knoll can have the port: then this process ends. Knoll 0.3.2 and older do not tell their process id.
		if pid > 0 && (me.PID == pid || me.PID == 0 && !u.Sys.WaitPID(pid, 3*time.Second)) {
			u.background = pid
			u.note("v%s runs in the background with the process id %d. To stop it, run: %s", old, pid, StopCommand(pid))
		}
		return nil
	}
	_, err := u.waitHealthy(ctx, old)
	return err
}
