package update

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// Default schedule of the checks in auto and ask mode.
const (
	DefaultFirstCheck = time.Minute
	DefaultInterval   = 6 * time.Hour
)

// Config of a Manager.
type Config struct {
	Home    string
	Version string // buildinfo.Version
	Plan    Plan
	Desktop bool // auto mode installs when the app quits, not at once

	// RelayHost reports whether this process is a relay host. A relay host
	// checks for updates but installs one only when its operator asks
	// (Upgrade with relay set).
	RelayHost func() bool
	Busy      func(ctx context.Context) string // why an install must wait now, apart from the jobs ("" when it may run)
	// Jobs runs the update as an app_update job (cancel and progress through the job queue), and an install
	// waits for its jobs that a restart loses (jobs.BlocksRestart). Nil: no job.
	Jobs *jobs.Queue
	// Restart (server) ends this process so that l (the new version) takes over: exec, or an exit for
	// the service manager. Nil: the new version runs from the next start.
	Restart func(l Launch)
	// Quit (desktop app) quits the app once the updater runs; the updater starts the app again.
	Quit    func()
	Args    []string // arguments of this process, for the restart
	Service []string // the command that restarts the service of this server; the updater runs it after a rollback

	Now        func() time.Time // the clock of the wait for jobs (default time.Now)
	FirstCheck time.Duration    // default DefaultFirstCheck
	Interval   time.Duration    // default DefaultInterval
	NewSource  func(Settings) *Source
	Logger     *slog.Logger

	// Tests replace these; nil is the real one.
	Run        Runner           // pkexec and sudo checks of the .deb
	DebSystem  func() DebSystem // HostDebSystem through Root
	Environ    []string         // os.Environ()
	UpdaterExe string           // the knoll binary of this installation (the fallback updater); "" is this executable
	// StartUpdater starts the updater binary exe for run id (tests and embedders). Nil: LaunchUpdater, detached.
	StartUpdater func(exe, id string) error
	// RootSystem finds the root helper, its setup and the programs of the root step of a system install (default HostRootSystem).
	RootSystem func() RootSystem
	// Root reaches the root helper and runs its one-time setup (nil: the helper of this machine, set up with UpdaterExe).
	Root *Root
	// Units finds the system services that run target (default DiscoverUnits on Linux).
	Units func(ctx context.Context, target string, pid int) ([]SystemUnit, error)
	// Machine and Unit find the machine id and the system service of this process for Status (default
	// HostMachine and HostUnit).
	Machine func() string
	Unit    func() string
	// GUILogin reports whether the user of this process is logged in to the desktop (default
	// HostGUILogin): a cask app starts again after a remote upgrade only then.
	GUILogin func() bool
}

// Manager checks for, downloads and installs updates of this process. It
// serves the /api/v1/updates endpoints of the local hub.
type Manager struct {
	cfg     Config
	log     *slog.Logger
	current Version
	release bool // current is a release version (not a development build)
	ctx     context.Context
	cancel  context.CancelFunc
	wake    chan struct{}
	opMu    sync.Mutex // one check or download at a time

	mu        sync.Mutex
	state     string
	err       string
	auth      bool
	rel       *Release
	sums      map[string]string
	file      string // the verified download of rel
	staged    *Staged
	owner     string   // the update job that owns the state (claim)
	waiting   *waiting // the install waits for a job or a runtime: the state is error with the reason, and the download is ready
	installed bool     // the new version is in place; a restart runs it
	verified  bool     // homebrew: the signed SHA256SUMS of rel lists the formula or cask file
	run       *RunFile // the running or the last run of the updater
	debAccess *DebAccess
	helper    *model.RootHelperStatus // the root helper, after a check
	root      *RootStep               // system install: the root step with its way (RootManual when none works without a question)
	planned   []model.ProgressStep    // the steps of the run that the job prepares (fetch and stage first)
	progress  *model.Progress
	lastCheck *time.Time
	hubSrc    *Source     // the source of the next download: the hub's files (UpgradeFrom)
	updater   updaterFile // the CLI archive of rel with its updater (prepare)
	machine   string      // the machine id in Status
	unit      string      // the system service of this process, in the Status of a relay host
}

// ConflictError is an update request that cannot run now (HTTP 409).
type ConflictError struct{ Msg string }

func (e *ConflictError) Error() string { return e.Msg }

// HTTPStatus is 409.
func (e *ConflictError) HTTPStatus() int { return http.StatusConflict }

// ErrorCode is model.ErrConflict.
func (e *ConflictError) ErrorCode() string { return model.ErrConflict }

func conflict(format string, args ...any) error {
	return &ConflictError{Msg: fmt.Sprintf(format, args...)}
}

// ForbiddenError is an upgrade that the caller may not ask for (HTTP 403).
type ForbiddenError struct{ Msg string }

func (e *ForbiddenError) Error() string { return e.Msg }

// HTTPStatus is 403.
func (e *ForbiddenError) HTTPStatus() int { return http.StatusForbidden }

// ErrorCode is model.ErrForbidden.
func (e *ForbiddenError) ErrorCode() string { return model.ErrForbidden }

// RelayHostForbidden is why a caller without the relay operator role may not upgrade a node that also runs the relay.
const RelayHostForbidden = "This node also runs the relay: upgrading it restarts the relay, so it needs the relay operator role"

// ManualError is an upgrade that Knoll cannot do on this installation now
// (HTTP 409, detail manual_update). Msg is the short reason. NeedsToken: a GitHub
// token on this process removes the reason; RootSetup: root access set up once
// on that machine does. Command is what to run on that machine, for the CLI only.
type ManualError struct {
	Msg        string
	Command    string
	NeedsToken bool
	RootSetup  bool // the node upgrades from here once its root helper is set up
}

func (e *ManualError) Error() string { return e.Msg }

// HTTPStatus is 409.
func (e *ManualError) HTTPStatus() int { return http.StatusConflict }

// ErrorCode is model.ErrConflict.
func (e *ManualError) ErrorCode() string { return model.ErrConflict }

// ErrorDetail is the JSON error body.
func (e *ManualError) ErrorDetail() model.ErrorDetail {
	return model.ErrorDetail{Code: model.ErrConflict, Message: e.Msg, Detail: model.DetailManualUpdate, Command: e.Command,
		NeedsToken: e.NeedsToken, RootSetup: e.RootSetup}
}

// RelayHostDetail is why a relay host does not update on its own.
const RelayHostDetail = "A relay host updates only when its operator asks: Relays page, or knoll relay upgrade"

// New returns a Manager. Call Run for the scheduled checks and Close at the end.
func New(cfg Config) *Manager {
	if cfg.FirstCheck <= 0 {
		cfg.FirstCheck = DefaultFirstCheck
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.NewSource == nil {
		cfg.NewSource = NewSource
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Machine == nil {
		cfg.Machine = HostMachine
	}
	if cfg.Unit == nil {
		cfg.Unit = HostUnit
	}
	m := &Manager{cfg: cfg, log: cfg.Logger.With("component", "update"), state: model.UpdateIdle, wake: make(chan struct{}, 1)}
	m.machine, m.unit = cfg.Machine(), cfg.Unit()
	m.current, m.release = CurrentVersion(cfg.Version)
	m.ctx, m.cancel = context.WithCancel(context.Background())
	if m.release {
		Cleanup(cfg.Plan)
		RemoveInstalledDownloads(cfg.Home, m.current)
	}
	m.adopt()
	if m.release && cfg.Plan.Method == model.UpdateMethodSystem {
		go m.systemRoot(m.ctx, true) // Status shows whether an upgrade can get root
	}
	return m
}

// Close stops downloads and the schedule.
func (m *Manager) Close() { m.cancel() }

// SettingsChanged wakes the schedule after update_mode or update_channel changed.
func (m *Manager) SettingsChanged() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) settings() Settings {
	s, err := LoadSettings(m.cfg.Home)
	if err != nil {
		m.log.Warn("read update settings", "err", err)
	}
	return s
}

// unsupported is why this process does not update, or "".
func (m *Manager) unsupported() string {
	if !m.release {
		return fmt.Sprintf("A development build (%s) does not update", m.cfg.Version)
	}
	return ""
}

func (m *Manager) relayHost() bool { return m.cfg.RelayHost != nil && m.cfg.RelayHost() }

func (m *Manager) rootUnknown() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.root == nil
}

// Status is GET /api/v1/updates.
func (m *Manager) Status() model.UpdateStatus {
	s := m.settings()
	end, waited := ReadWait(m.cfg.Home).End(m.current.String(), m.cfg.Now())
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.cfg.Plan
	st := model.UpdateStatus{
		Current: m.current.String(), Channel: s.Channel, Mode: s.Mode, State: m.state,
		Method: p.Method, MethodLabel: p.MethodLabel(), Detail: p.Detail, Error: m.err, AuthRequired: m.auth, LastCheckAt: m.lastCheck,
	}
	if !m.release {
		st.Current = m.cfg.Version
	}
	// The .deb can restart knoll.service: Status does not ask systemd.
	st.NoRestart = m.mode(true, false).start == StartNone && p.Method != model.UpdateMethodDeb
	if waited {
		st.WaitsUntil = &end
	}
	if m.waiting != nil {
		st.State, st.Error = m.waitStatus(end)
	}
	if (m.state == model.UpdateDownloading || m.state == model.UpdateInstalling) && m.progress != nil {
		st.Progress = copyProgress(m.progress)
	}
	if m.run != nil {
		r := m.run.Run
		r.Progress = *copyProgress(&m.run.Run.Progress)
		r.Log = append([]string(nil), m.run.Run.Log...)
		st.Run = &r
	}
	if r := m.rel; r != nil {
		st.Latest = r.Version.String()
		st.NotesMD = r.Notes
		st.ReleaseURL = r.URL
		if !r.PublishedAt.IsZero() {
			t := r.PublishedAt
			st.PublishedAt = &t
		}
	} else if m.lastCheck != nil && m.err == "" {
		st.Latest = st.Current
	}
	st.Command = p.Command(m.file)
	if p.Kind == KindDeb && m.file == "" && m.rel != nil {
		st.Command = p.Command(m.downloadPath(p.Asset(m.rel.Version), m.rel.Version))
	}
	if p.Method == model.UpdateMethodDeb && m.debAccess != nil && !m.installed {
		st.RootSetup = m.debAccess.RootSetup()
	}
	st.RootHelper = m.helper
	if m.installed {
		st.Installed = true
		st.Detail = fmt.Sprintf("Installed v%s: restart Knoll to use it", m.rel.Version)
		if p.restart != "" {
			st.Command = p.restart
		}
		if p.Method == model.UpdateMethodService || p.restart != "" {
			st.Detail = fmt.Sprintf("Installed v%s: restart the service to use it", m.rel.Version)
		}
	} else if p.Method == model.UpdateMethodService && m.cfg.Restart != nil {
		st.Detail = "Runs as a service: Knoll restarts it after the update"
	} else if p.Method == model.UpdateMethodSystem {
		m.systemStatus(&st)
	}
	st.RelayHost = m.relayHost()
	st.Machine = m.machine
	if st.RelayHost {
		st.Unit = m.unit
	}
	if st.RelayHost && !m.installed && (st.Method == model.UpdateMethodSelf || st.Method == model.UpdateMethodService || st.Method == model.UpdateMethodSystem) {
		st.Detail = RelayHostDetail
	}
	if why := m.unsupported(); why != "" {
		st.State, st.Detail, st.Method, st.MethodLabel, st.Command, st.RootSetup = model.UpdateUnsupported, why, model.UpdateMethodNone, "Manual", "", false
	}
	return st
}

func (m *Manager) setState(state string) {
	m.mu.Lock()
	m.state = state
	m.mu.Unlock()
}

func (m *Manager) fail(err error) error {
	m.mu.Lock()
	m.state, m.err = model.UpdateError, err.Error()
	m.auth = errors.As(err, new(*AuthError))
	m.progress = nil
	m.mu.Unlock()
	m.log.Warn("update failed", "err", err)
	return err
}

// Check is POST /api/v1/updates/check: it reads the newest version of the
// channel. A failed check is state error in the answer, not an error.
func (m *Manager) Check(ctx context.Context) (model.UpdateStatus, error) {
	if why := m.unsupported(); why == "" {
		m.opMu.Lock()
		m.check(ctx)
		m.opMu.Unlock()
	}
	return m.Status(), nil
}

func (m *Manager) check(ctx context.Context) error {
	s := m.settings()
	m.mu.Lock()
	prev := m.state
	// A staged or running update keeps its state: a download or an install
	// (outside opMu) owns it and moves it on while this check runs.
	quiet := m.downloaded() || prev == model.UpdateDownloading || prev == model.UpdateInstalling
	if !quiet {
		m.state = model.UpdateChecking
	}
	m.mu.Unlock()
	rel, err := m.cfg.NewSource(s).Latest(ctx, s.Channel)
	if err != nil && ctx.Err() != nil {
		if !quiet {
			m.setState(prev) // stopped, not failed
		}
		return err
	}
	now := time.Now().UTC()
	m.mu.Lock()
	m.lastCheck = &now
	m.mu.Unlock()
	if err != nil {
		if quiet {
			m.log.Warn("update check failed", "err", err)
			return err
		}
		return m.fail(err)
	}
	var access *DebAccess
	if m.cfg.Plan.Method == model.UpdateMethodDeb && rel != nil && rel.Version.Compare(m.current) > 0 {
		a := ChooseDebAccess(ctx, m.runner(), m.debSystem(), s.Mode != model.UpdateModeAuto)
		access = &a
	}
	if m.cfg.Plan.Method == model.UpdateMethodSystem && (rel != nil && rel.Version.Compare(m.current) > 0 || m.rootUnknown()) {
		m.systemRoot(ctx, true) // also when current: Status names the services that an upgrade from the hub restarts
	}
	if m.cfg.Plan.Method == model.UpdateMethodDeb || m.cfg.Plan.Method == model.UpdateMethodSystem {
		h := m.rootHelper().Status(ctx, m.setupBinaries())
		m.mu.Lock()
		m.helper = h
		m.mu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if access != nil {
		m.debAccess = access
	}
	if busy := m.state == model.UpdateDownloading || m.state == model.UpdateInstalling; busy {
		if m.rel != nil && rel != nil && m.rel.Version == rel.Version {
			m.rel.Notes, m.rel.URL, m.rel.PublishedAt = rel.Notes, rel.URL, rel.PublishedAt
		}
		return nil // the next check sees the result of the running update
	}
	same := m.rel != nil && rel != nil && m.rel.Version == rel.Version && m.downloaded()
	if same && m.waiting != nil && m.waiting.job {
		m.rel.Notes, m.rel.URL, m.rel.PublishedAt = rel.Notes, rel.URL, rel.PublishedAt
		return nil // the reason stays until the job ends (waitStatus)
	}
	m.err, m.auth, m.waiting = "", false, nil
	if rel == nil || rel.Version.Compare(m.current) <= 0 {
		m.state, m.rel, m.sums, m.file, m.staged, m.updater = model.UpdateIdle, nil, nil, "", nil, updaterFile{}
		return nil
	}
	if same {
		m.state = model.UpdateReady
		m.rel.Notes, m.rel.URL, m.rel.PublishedAt = rel.Notes, rel.URL, rel.PublishedAt
		return nil
	}
	if m.staged != nil {
		m.staged.Discard()
	}
	m.state, m.rel, m.sums, m.file, m.staged, m.installed, m.verified = model.UpdateAvailable, rel, nil, "", nil, false, false
	m.updater = updaterFile{}
	m.log.Info("update available", "current", m.current, "latest", rel.Version)
	return nil
}

// Caller is who asks for an upgrade. Every caller runs the same steps (Upgrade): only who may ask differs.
type Caller int

const (
	ByLocal Caller = iota // this machine: Update now in Settings (POST /api/v1/updates/apply)
	ByNode                // a hub through the Node API (POST /api/v1/upgrade, action upgrade)
	ByRelay               // the relay operator, for the relay host process (POST /api/v1/admin/upgrade)
)

// Request is one upgrade.
type Request struct {
	By Caller
	// Version is the release that the caller knows (zero: none). Every upgrade checks for the newest
	// release first; a failed check keeps the release that this process knows.
	Version Version
	// Files opens the caller's release files of Version (the hub). When this process cannot read the
	// releases, the job reads them through Files and checks them with the keys of this build. Nil: none.
	Files FilesFunc
}

// Apply is POST /api/v1/updates/apply: Upgrade for this machine. It returns while the download runs; poll Status.
func (m *Manager) Apply(ctx context.Context) (model.UpdateStatus, error) {
	res, err := m.Upgrade(ctx, Request{By: ByLocal})
	return res.Status, err
}

// Upgrade is the one upgrade of this process, for every caller: download when needed, then install and
// restart, as one app_update job. A ManualError says why it cannot, and NeedsToken or RootSetup names
// what removes the reason. HubFiles of the answer names the files that the job reads through req.Files.
func (m *Manager) Upgrade(ctx context.Context, req Request) (model.UpgradeResponse, error) {
	if why := m.unsupported(); why != "" {
		return model.UpgradeResponse{Status: m.Status()}, conflict("%s", why)
	}
	if err := m.allowed(req.By); err != nil {
		return model.UpgradeResponse{Status: m.Status()}, err
	}
	undo := m.useHub(ctx, req.Version, req.Files)
	if undo == nil {
		m.recheck(ctx)
	}
	res, err := m.upgrade(ctx, req.By)
	switch {
	case undo == nil:
	case err != nil:
		undo()
		res.Status = m.Status()
	default:
		res.HubFiles = m.cfg.Plan.HubFiles(req.Version)
	}
	return res, err
}

// allowed is why caller by may not upgrade this process, or nil. A relay host upgrades only for its operator:
// the relay answers its operator's node upgrade itself (ByRelay), so a Node API caller here never has the role.
func (m *Manager) allowed(by Caller) error {
	relayHost := m.relayHost()
	switch {
	case by == ByRelay && !relayHost:
		return conflict("This process is not a relay host")
	case by == ByNode && relayHost:
		return &ForbiddenError{Msg: RelayHostForbidden}
	case by == ByLocal && relayHost:
		return conflict("%s", RelayHostDetail)
	}
	return nil
}

// recheck checks for the newest release once per upgrade (the scheduled check can be hours old); it skips a
// running or installed update, and a failed check keeps the known release.
func (m *Manager) recheck(ctx context.Context) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	prev := m.state
	known := m.rel != nil && !m.installed && (prev == model.UpdateAvailable || prev == model.UpdateReady || prev == model.UpdateError)
	m.mu.Unlock()
	if !known || m.check(ctx) == nil {
		return
	}
	m.mu.Lock()
	if m.state == model.UpdateError && m.rel != nil && prev != model.UpdateError {
		m.state, m.err, m.auth = prev, "", false
	}
	m.mu.Unlock()
}

// errUpdating is the answer to a second update: one update owns the state from its request until the end of its install.
var errUpdating = conflict("An update of Knoll runs already")

// updating reports whether an update or a check owns the state. Caller holds m.mu.
func (m *Manager) updating() bool {
	return m.state == model.UpdateDownloading || m.state == model.UpdateInstalling || m.state == model.UpdateChecking
}

// claim makes the update job id the owner of the state, or returns errUpdating when another update or a check owns it.
func (m *Manager) claim(id, state string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.claimLocked(id, state)
}

func (m *Manager) claimLocked(id, state string) error {
	// The owner itself claims again: its first run, and a retry after a cancel, when its updater ended.
	again := m.owner == id && (m.state == model.UpdateDownloading || m.state == model.UpdateInstalling && m.updaterEnded(id, time.Now()))
	if m.updating() && !again {
		return errUpdating
	}
	m.owner, m.state, m.err, m.waiting = id, state, "", nil
	return nil
}

// claimRun is the claim of each run of the job id, which installs version v. The request claimed the first run. A retry
// must not touch an update that runs, and must not install another version than the job says.
func (m *Manager) claimRun(id, v string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.installed || m.rel == nil || m.rel.Version.String() != v {
		return conflict("The update to v%s is not the current one: check for updates, then update again", v)
	}
	return m.claimLocked(id, model.UpdateDownloading)
}

// downloaded reports whether the update is downloaded and only waits for its install. Caller holds m.mu.
func (m *Manager) downloaded() bool { return m.state == model.UpdateReady || m.waiting != nil }

func (m *Manager) upgrade(ctx context.Context, by Caller) (model.UpgradeResponse, error) {
	fail := func(err error) (model.UpgradeResponse, error) { return model.UpgradeResponse{Status: m.Status()}, err }
	// Only this machine may open a password dialog: nobody sits at the machine of a remote caller.
	ask := by == ByLocal && m.settings().Mode != model.UpdateModeAuto
	if err := m.manual(ctx, by, ask); err != nil {
		return fail(err)
	}
	m.mu.Lock()
	busy, hasRel, installed := m.updating(), m.rel != nil, m.installed
	m.mu.Unlock()
	switch {
	case busy:
		return fail(errUpdating)
	case installed:
		return fail(m.restart(ctx))
	}
	if !hasRel {
		m.opMu.Lock()
		err := m.check(ctx)
		m.opMu.Unlock()
		if err != nil {
			return fail(checkRefusal(err))
		}
		m.mu.Lock()
		hasRel = m.rel != nil
		m.mu.Unlock()
		if !hasRel {
			return fail(conflict("Knoll v%s is the newest version", m.current))
		}
	}
	mode := m.mode(true, ask)
	if m.restarts(ctx, mode) {
		if err := m.waits(ctx); err != nil {
			return fail(err)
		}
	}
	id := NewRunID()
	if err := m.claim(id, model.UpdateDownloading); err != nil {
		return fail(err)
	}
	m.setPlanned(mode)
	j := m.download(m.ctx, id, "Update Knoll to ", m.installWith(mode))
	res := model.UpgradeResponse{Status: m.Status()}
	if j.ID != "" {
		res.Job = &j
	}
	return res, nil
}

// checkRefusal is the answer to an upgrade whose check failed. A release source that needs a GitHub token
// is a refusal that the caller can remove: it gives a token (NeedsToken).
func checkRefusal(err error) error {
	var ae *AuthError
	switch {
	case !errors.As(err, &ae):
		return conflict("Knoll cannot check for updates: %v", err)
	case ae.HasToken:
		return &ManualError{Msg: fmt.Sprintf("GitHub refuses the token of this Knoll (HTTP %d): it needs a token that can read the Knoll releases", ae.Status), NeedsToken: true}
	}
	return &ManualError{Msg: "Knoll cannot read the releases without a GitHub token (GitHub limits requests without a token, or the release source is private), and this Knoll has no token", NeedsToken: true}
}

// manual is a ManualError when this installation cannot update itself for caller by now. ask: the install
// may open a password dialog on this machine. A .deb or a system install needs root without a question,
// and a cask an app that can start again (caskManual).
func (m *Manager) manual(ctx context.Context, by Caller, ask bool) error {
	p := m.cfg.Plan
	switch p.Method {
	case model.UpdateMethodHomebrew:
		if p.Kind == KindBrewCask {
			return m.caskManual(by)
		}
		return nil
	case model.UpdateMethodDeb:
		if ChooseDebAccess(ctx, m.runner(), m.debSystem(), ask).Way == DebManual {
			return &ManualError{Msg: "Installed with the knoll package, and the root access of Knoll is not set up on that machine yet: set it up once", Command: ManualCommand, RootSetup: true}
		}
		return nil
	case model.UpdateMethodImage:
		return &ManualError{Msg: "Runs in a container: pull the new image and start it again", Command: p.Command("")}
	case model.UpdateMethodSystem:
		return m.systemManual(ctx, ask)
	case model.UpdateMethodNone:
		return &ManualError{Msg: p.Detail, Command: p.Command("")}
	}
	return nil
}

// caskManual is why this Homebrew cask cannot upgrade now, or nil. The upgrade is the one of Update now
// in Settings: the app quits, the updater runs brew and starts the app again.
func (m *Manager) caskManual(by Caller) error {
	p := m.cfg.Plan
	cmd := p.Command("")
	switch {
	case !m.cfg.Desktop:
		return &ManualError{Msg: "This knoll is part of the Knoll app that Homebrew installed: the app upgrades it (Settings, Updates on that Mac)", Command: cmd}
	case p.Brew.Brew == "":
		return &ManualError{Msg: "Installed with Homebrew, but Knoll does not find the brew program on that Mac: repair Homebrew there, then try again", Command: cmd}
	case by != ByLocal && !m.guiLogin():
		return &ManualError{Msg: "Nobody is logged in to the desktop of that Mac as the user of Knoll, so the app cannot start again after the upgrade: log in there, then try again", Command: cmd}
	case p.Brew.CaskNeedsToken() && !m.hasToken():
		return &ManualError{
			Msg:     fmt.Sprintf("The Homebrew tap %s downloads Knoll only with a GitHub token, and this Knoll has no GitHub token", p.Brew.tap()),
			Command: cmd, NeedsToken: true,
		}
	}
	return nil
}

// hasToken reports whether the updater has a GitHub token for brew: update_token,
// KNOLL_RELEASE_TOKEN or HOMEBREW_GITHUB_API_TOKEN.
func (m *Manager) hasToken() bool {
	environ := m.environ()
	return m.settings().Token != "" || getenv(environ, TokenEnv) != "" || getenv(environ, BrewTokenEnv) != ""
}

func (m *Manager) guiLogin() bool {
	if m.cfg.GUILogin != nil {
		return m.cfg.GUILogin()
	}
	return HostGUILogin()
}

// isPackage reports whether brew or dpkg installs the update.
func isPackage(p Plan) bool {
	return p.Method == model.UpdateMethodHomebrew || p.Method == model.UpdateMethodDeb
}

// installFunc installs a prepared update in the job id and reports its progress.
type installFunc func(ctx context.Context, id string, report func(*model.Progress)) error

// download runs prepare, then install when not nil, as the app_update job id when Config.Jobs is set. The caller
// claimed the state for id.
func (m *Manager) download(ctx context.Context, id, title string, install installFunc) model.Job {
	m.mu.Lock()
	v := ""
	if m.rel != nil {
		v = m.rel.Version.String()
	}
	m.mu.Unlock()
	run := func(jctx context.Context, report func(*model.Progress)) error {
		if err := m.claimRun(id, v); err != nil {
			return err
		}
		err := m.prepare(jctx, report, install != nil)
		if err == nil && install != nil {
			err = install(jctx, id, report)
		}
		if jctx.Err() != nil {
			m.stopped(id)
		}
		return err
	}
	if m.cfg.Jobs == nil {
		go run(ctx, nil)
		return model.Job{}
	}
	j, _ := m.cfg.Jobs.Enqueue(jobs.Spec{ // a hold of the queue does not refuse an app_update job
		ID: id, Kind: model.JobAppUpdate, Title: title + v, Target: v,
		Run: func(jctx context.Context, report func(*model.Progress)) error {
			jctx, stop := context.WithCancel(jctx)
			defer stop()
			defer context.AfterFunc(ctx, stop)()
			return run(jctx, report)
		},
	})
	return j
}

// stopped puts the update of job id that was stopped before its install back to available, or to ready after its download.
func (m *Manager) stopped(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.owner == id && m.state == model.UpdateDownloading {
		m.state, m.err, m.progress = model.UpdateAvailable, "", nil
		if m.prepared() {
			m.state = model.UpdateReady
		}
	}
}

// prepared reports whether prepare has nothing to do: the files of the update are here and checked. Caller holds m.mu.
func (m *Manager) prepared() bool {
	switch m.cfg.Plan.Method {
	case model.UpdateMethodDeb:
		return m.file != ""
	case model.UpdateMethodHomebrew:
		return m.verified
	}
	return m.staged != nil
}

// prepare downloads, verifies and stages the update. On success the state is ready. With install, the state stays
// downloading, so that no second update starts before the install. When ctx ends, it returns ctx.Err().
func (m *Manager) prepare(ctx context.Context, report func(*model.Progress), install bool) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	rel, prepared := m.rel, m.prepared()
	m.state, m.err, m.progress = model.UpdateDownloading, "", &model.Progress{Step: "Downloading"}
	m.stepAt(StepFetch)
	m.mu.Unlock()
	if rel == nil {
		return m.fail(errors.New("no update to download"))
	}
	// ready ends the download. Caller holds m.mu.
	ready := func() {
		if !install {
			m.state, m.progress = model.UpdateReady, nil
		}
	}
	if prepared {
		m.mu.Lock()
		ready()
		m.mu.Unlock()
		return nil
	}
	failed := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err() // download calls stopped
		}
		return m.fail(err)
	}
	m.report(report)
	src := m.source()
	ss, err := src.SignedSums(ctx, rel)
	if err != nil {
		return failed(err)
	}
	sums := ss.Files
	p := m.cfg.Plan
	// The root helper checks the .deb, a system binary and its own update with these files.
	if err := WriteSums(filepath.Join(m.cfg.Home, "updates", rel.Version.String()), ss); err != nil {
		return failed(err)
	}
	asset := p.Asset(rel.Version)
	sum, ok := sums[asset]
	if !ok {
		return m.fail(fmt.Errorf("v%s has no %s in SHA256SUMS", rel.Version, asset))
	}
	if p.Method == model.UpdateMethodHomebrew {
		// Homebrew downloads and checks the file itself; Knoll only upgrades to a signed release.
		m.removeOtherDownloads(rel.Version)
		upd, err := m.fetchUpdater(ctx, src, rel, sums, "", report)
		if err != nil {
			return failed(err)
		}
		m.mu.Lock()
		m.verified, m.sums, m.updater = true, sums, upd
		ready()
		m.mu.Unlock()
		m.log.Info("update ready", "version", rel.Version, "method", p.Method)
		return nil
	}
	dst := m.downloadPath(asset, rel.Version)
	m.removeOtherDownloads(rel.Version)
	m.mu.Lock()
	m.progress.Step = "Downloading " + asset
	m.mu.Unlock()
	m.report(report)
	if err := src.Download(ctx, rel, asset, sum, dst, m.trackProgress(report)); err != nil {
		return failed(err)
	}
	upd, err := m.fetchUpdater(ctx, src, rel, sums, dst, report)
	if err != nil {
		return failed(err)
	}
	m.mu.Lock()
	m.file, m.sums, m.updater = dst, sums, upd
	m.mu.Unlock()
	if p.Method == model.UpdateMethodDeb {
		m.mu.Lock()
		ready()
		m.mu.Unlock()
		m.log.Info("update ready", "version", rel.Version, "file", dst)
		return nil
	}
	m.mu.Lock()
	m.stepAt(StepStage)
	m.mu.Unlock()
	m.report(report)
	var st *Staged
	if p.Method == model.UpdateMethodSystem {
		st, err = p.StageSystem(ctx, dst, rel.Version, SystemStagePath(m.cfg.Home))
	} else {
		st, err = p.Stage(ctx, dst, rel.Version)
	}
	if err != nil {
		return failed(err)
	}
	m.mu.Lock()
	m.staged = st
	ready()
	m.mu.Unlock()
	m.log.Info("update ready", "version", rel.Version, "file", dst)
	return nil
}

// updaterFile is the verified CLI archive with the updater of the new version, or why there is none.
type updaterFile struct {
	path string
	why  string
}

// fetchUpdater downloads the CLI archive with the updater of the new version; file is the download of the update.
func (m *Manager) fetchUpdater(ctx context.Context, src *Source, rel *Release, sums map[string]string, file string, report func(*model.Progress)) (updaterFile, error) {
	dir := filepath.Join(m.cfg.Home, "updates", rel.Version.String())
	path, why, err := src.FetchUpdater(ctx, m.cfg.Plan, rel, sums, file, dir, func(name string) ProgressFunc {
		m.mu.Lock()
		m.progress = &model.Progress{Step: "Downloading " + name}
		m.stepAt(StepFetch)
		m.mu.Unlock()
		m.report(report)
		return m.trackProgress(report)
	})
	if why != "" {
		m.log.Warn("no updater of the new version", "version", rel.Version, "why", why)
	}
	return updaterFile{path: path, why: why}, err
}

func (m *Manager) downloadPath(asset string, v Version) string {
	return filepath.Join(m.cfg.Home, "updates", v.String(), asset)
}

// RemoveInstalledDownloads removes the download folders in home/updates of
// current or older versions: they are installed. A newer download stays.
func RemoveInstalledDownloads(home string, current Version) {
	dir := filepath.Join(home, "updates")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if v, ok := ParseVersion(e.Name()); ok && v.Compare(current) <= 0 {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// removeOtherDownloads keeps only the download folder of v (and the folders of the updater).
func (m *Manager) removeOtherDownloads(v Version) {
	dir := filepath.Join(m.cfg.Home, "updates")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if _, ok := ParseVersion(e.Name()); ok && e.Name() != v.String() {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// trackProgress turns download callbacks into model.Progress with speed and ETA.
func (m *Manager) trackProgress(report func(*model.Progress)) ProgressFunc {
	var r rate
	return func(done, total int64) {
		speed := r.add(time.Now(), done)
		m.mu.Lock()
		if m.progress == nil {
			m.mu.Unlock()
			return
		}
		m.progress.BytesDone, m.progress.BytesTotal, m.progress.BytesPerSec = done, total, speed
		m.progress.EtaSec = etaSec(done, total, speed)
		if total > 0 {
			m.progress.Percent = float64(done) * 100 / float64(total)
		}
		m.stepBytes(done, total)
		m.mu.Unlock()
		m.report(report)
	}
}

// report gives a copy of the download progress to the job, if any.
func (m *Manager) report(report func(*model.Progress)) {
	if report == nil {
		return
	}
	m.mu.Lock()
	var p *model.Progress
	if m.progress != nil {
		cp := *m.progress
		p = &cp
	}
	m.mu.Unlock()
	if p != nil {
		report(p)
	}
}

// restart restarts into a version that is installed already.
func (m *Manager) restart(ctx context.Context) error {
	p := m.cfg.Plan
	if m.cfg.Restart == nil {
		if p.Method == model.UpdateMethodService || p.restart != "" {
			cmd := p.restart
			if cmd == "" {
				cmd = p.Command("")
			}
			return &ManualError{Msg: "The new version is installed: restart the service", Command: cmd}
		}
		return conflict("Restart Knoll to use the new version")
	}
	if m.cfg.Desktop {
		return conflict("The app restarts into the new version at its next start")
	}
	release, w := m.hold(ctx)
	if w != nil {
		return m.refuse(w.what)
	}
	if err := m.claim(NewRunID(), model.UpdateInstalling); err != nil {
		release()
		return err
	}
	m.cfg.Restart(m.serverLaunch())
	return nil
}

// AtQuit prepares the install of an update that auto mode downloaded, when the desktop app quits. Call it while the
// jobs of this process still run: a job that the quit would hide makes the update wait for the next quit. Then stop
// the server and call install: the updater waits until the app has quit, and does not start it.
func (m *Manager) AtQuit() (install func()) {
	none := func() {}
	if m.settings().Mode != model.UpdateModeAuto || m.unsupported() != "" || !m.readyAtQuit() {
		return none
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // a runtime that does not answer must not delay the quit
	defer cancel()
	if _, w := m.hold(ctx); w != nil { // the app quits: no release
		m.log.Info("update waits for the next quit", "reason", m.refuse(w.what))
		return none
	}
	return func() {
		if !m.readyAtQuit() {
			return // a check that ran during the quit found another version
		}
		if err := m.startRun(NewRunID(), runMode{start: StartApp}, nil); err != nil {
			m.log.Warn("install at quit", "err", err)
		}
	}
}

func (m *Manager) readyAtQuit() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.downloaded() && !m.installed && (m.staged != nil || m.verified || m.file != "")
}

// Run checks at FirstCheck and then every Interval, in auto and ask mode,
// until ctx ends. Off mode makes no network call.
func (m *Manager) Run(ctx context.Context) {
	next := time.Now().Add(m.cfg.FirstCheck)
	for {
		t := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-m.ctx.Done():
			t.Stop()
			return
		case <-m.wake:
			t.Stop()
			if time.Until(next) > m.cfg.FirstCheck {
				next = time.Now().Add(m.cfg.FirstCheck)
			}
			continue
		case <-t.C:
		}
		next = time.Now().Add(m.cfg.Interval)
		s := m.settings()
		if s.Mode == model.UpdateModeOff || m.unsupported() != "" {
			continue
		}
		m.opMu.Lock()
		err := m.check(ctx)
		m.opMu.Unlock()
		if err != nil || s.Mode != model.UpdateModeAuto || m.relayHost() {
			continue
		}
		m.auto(ctx)
	}
}

// auto downloads an available update. The desktop app installs it at quit; a server
// installs it at once and runs the new version from its next start.
func (m *Manager) auto(ctx context.Context) {
	if p := m.cfg.Plan.Method; p == model.UpdateMethodNone || p == model.UpdateMethodImage {
		return
	}
	m.mu.Lock()
	// Auto mode never prompts: a system install needs the root helper, its silent setup, or a sudo rule.
	noRoot := m.cfg.Plan.Method == model.UpdateMethodSystem && (m.root == nil || m.root.Way == RootManual || m.root.Way == RootSetup && m.root.Prompt)
	// A desktop update that is ready waits for the quit: preparing it again would hide it from AtQuit.
	atQuit := m.cfg.Desktop && m.downloaded()
	if (m.state != model.UpdateAvailable && !m.downloaded()) || atQuit || m.installed || m.failedBefore(m.rel) || noRoot {
		m.mu.Unlock()
		return
	}
	id := NewRunID()
	err := m.claimLocked(id, model.UpdateDownloading)
	m.mu.Unlock()
	if err != nil {
		return
	}
	if m.cfg.Desktop {
		m.download(ctx, id, "Download Knoll ", nil)
		return
	}
	mode := m.mode(false, false)
	m.setPlanned(mode)
	m.download(ctx, id, "Update Knoll to ", m.installWith(mode))
}
