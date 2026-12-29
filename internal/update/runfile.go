package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// How the updater starts the new version (RunRequest.Start).
const (
	// StartApp: the desktop app quits first. The updater waits for it, installs,
	// and starts the app again (Relaunch) or leaves it closed (an install at quit).
	StartApp = "app"
	// StartServer: `knoll serve` keeps running while the updater installs. Then
	// the server restarts itself (exec, exit for its service manager, launchctl
	// kickstart) when the run reaches the restart step.
	StartServer = "server"
	// StartNone: nothing runs the new version (the `knoll update` command).
	StartNone = "none"
)

// RunRequest is what the app or the server asks the updater (`knoll update run`)
// to do. The manager writes it after it downloaded and checked the release.
type RunRequest struct {
	ID     string `json:"id"` // the app_update job
	Home   string `json:"home"`
	From   string `json:"from"`
	To     string `json:"to"`
	Method string `json:"method"`
	Kind   Kind   `json:"kind"`
	Target string `json:"target"`
	GOOS   string `json:"goos"`
	GOARCH string `json:"goarch"`

	Brew    BrewInstall `json:"brew,omitzero"`
	BrewSum string      `json:"brew_sum,omitempty"` // SHA-256 of the cask .dmg or formula archive in the signed SHA256SUMS

	File       string `json:"file,omitempty"`        // the verified download (.deb, setup .exe, archive)
	StagedItem string `json:"staged_item,omitempty"` // the checked new binary, bundle or folder next to Target
	StagedDir  string `json:"staged_dir,omitempty"`  // scratch folder of the staged item
	DebAsk     bool   `json:"deb_ask,omitempty"`     // the .deb install, or the setup of the root helper of a system install, may open a password dialog
	// Root is the root part of a system install (method system).
	Root *RootStep `json:"root,omitempty"`
	// HelperArchive is a checked release archive with the knoll of To: the updater updates the root helper with it.
	HelperArchive string `json:"helper_archive,omitempty"`
	// Prepared: the manager downloaded and checked the release in the same job; the run shows those steps as done.
	Prepared bool `json:"prepared,omitempty"`
	// Installed: To is on the disk already, and the run only starts it (StartServer) and goes back when it does not answer.
	Installed bool `json:"installed,omitempty"`

	PID      int      `json:"pid,omitempty"`      // the process that asked; StartApp waits until it exits
	Start    string   `json:"start"`              // StartApp, StartServer or StartNone
	Relaunch bool     `json:"relaunch,omitempty"` // StartApp: start the app after the install
	Launch   *Launch  `json:"launch,omitempty"`   // StartApp: the command that starts the app (old and new)
	Args     []string `json:"args,omitempty"`     // StartServer: the arguments of `knoll serve`
	// Service is the command that restarts the service of `knoll serve` (systemctl,
	// launchctl). The updater runs it to start the old version after a rollback.
	Service []string `json:"service,omitempty"`
	Window  bool     `json:"window,omitempty"` // show the progress window while the app is closed (macOS)
	Hidden  bool     `json:"hidden,omitempty"` // a hidden test run: no window, the app starts in the background
	// HealthTimeout is how long the new version has to answer with its version (default 2 minutes).
	HealthTimeout time.Duration `json:"health_timeout,omitempty"`
	// Updater is the binary that may run this request; another updater leaves it. "": any updater.
	Updater string `json:"updater,omitempty"`
	// Fallback is why the updater of the installed version runs, not the one of the new version.
	Fallback string `json:"fallback,omitempty"`
	// JobStarted is the start of the app_update job: the new process shows the job with it, so its
	// time includes the download. Zero (an older Knoll asked): the start of the run.
	JobStarted time.Time `json:"job_started,omitzero"`
}

// NewRequest is the request to update the installation of p from version from to version to.
func NewRequest(p Plan, home, id string, from, to Version) RunRequest {
	return RunRequest{
		ID: id, Home: home, From: from.String(), To: to.String(), Method: p.Method, Kind: p.Kind,
		Target: p.Target, GOOS: p.GOOS, GOARCH: p.GOARCH, Brew: p.Brew, Start: StartNone,
	}
}

// UseStaged makes the run install st.
func (r *RunRequest) UseStaged(st *Staged) {
	r.File, r.StagedItem, r.StagedDir = st.File, st.item, st.dir
}

// RunFile is $KNOLL_HOME/updates/run/<id>.json: the request and the progress of one run.
// The updater is its only writer while it runs; then the new process marks it Reported.
type RunFile struct {
	// Protocol is the format of the run file (RunProtocol); 0 is a run file of a manager older than protocol 1.
	Protocol   int             `json:"protocol,omitempty"`
	Request    RunRequest      `json:"request"`
	Run        model.UpdateRun `json:"run"`
	UpdaterPID int             `json:"updater_pid,omitempty"`
	// UpdaterVersion is the version of the updater that runs the request ("v0.2.91").
	UpdaterVersion string `json:"updater_version,omitempty"`
	// RestartAt is set when the server must restart into the new version (StartServer).
	RestartAt *time.Time `json:"restart_at,omitempty"`
	Reported  bool       `json:"reported,omitempty"` // the new process showed the result (job, toast)
}

var runID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// RunDir is the folder of the run files and the updater lock.
func RunDir(home string) string { return filepath.Join(home, "updates", "run") }

// RunPath is the run file of id.
func RunPath(home, id string) string { return filepath.Join(RunDir(home), id+".json") }

// BackupDir is where the updater keeps the old version until the new one is healthy.
func BackupDir(home string) string { return filepath.Join(home, "updates", "backup") }

// UpdaterLog is the log file of the updater.
func UpdaterLog(home string) string { return filepath.Join(home, "logs", "updater.log") }

// ReadRun reads the run file of id.
func ReadRun(home, id string) (*RunFile, error) {
	if !runID.MatchString(id) {
		return nil, fmt.Errorf("bad update run id %q", id)
	}
	b, err := os.ReadFile(RunPath(home, id))
	if err != nil {
		return nil, err
	}
	var f RunFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("read %s: %w", RunPath(home, id), err)
	}
	return &f, nil
}

// WriteRun writes the run file in one step (a temporary file, then a rename).
func WriteRun(home string, f *RunFile) error {
	if !runID.MatchString(f.Run.ID) {
		return fmt.Errorf("bad update run id %q", f.Run.ID)
	}
	dir := RunDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+f.Run.ID+".*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := whenNotRead(func() error { return os.Rename(tmp.Name(), RunPath(home, f.Run.ID)) }); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// ListRuns reads all run files, newest first. Unreadable files are skipped.
func ListRuns(home string) []*RunFile {
	entries, _ := os.ReadDir(RunDir(home))
	var out []*RunFile
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if f, err := ReadRun(home, id); err == nil {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Run.StartedAt.After(out[j].Run.StartedAt) })
	return out
}

// keepRuns is how many finished run files stay (the job history after restarts).
const keepRuns = 10

// PruneRuns removes the run files after the newest keepRuns, and their folders.
func PruneRuns(home string) {
	runs := ListRuns(home)
	for i, f := range runs {
		if i < keepRuns || f.Run.State == model.UpdateRunRunning {
			continue
		}
		os.Remove(RunPath(home, f.Run.ID))
		os.RemoveAll(filepath.Join(RunDir(home), f.Run.ID))
	}
}

// StopCommand is the command that stops the background process pid on this system.
func StopCommand(pid int) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("taskkill /F /PID %d", pid) // a process without a window or a console ends only with /F
	}
	return fmt.Sprintf("kill %d", pid)
}

// terminalRun is the run that updates the `knoll serve` of process pid now; else nil. A service has no such run: its
// service manager stops it and starts it again.
func terminalRun(home string, pid int) *RunFile {
	for _, f := range ListRuns(home) { // a `knoll update` next to it has a newer run file
		r := f.Request
		if f.Run.State == model.UpdateRunRunning && r.Start == StartServer && r.PID == pid && len(r.Service) == 0 {
			return f
		}
	}
	return nil
}

// stopMark is the file that a `knoll serve` leaves for the updater of run id when the user stops it.
func stopMark(home, id string) string { return filepath.Join(UpdaterDir(home, id), "stopped") }

// UserStops tells the updater of the `knoll serve` of process pid that the user stops this server: the updater then
// starts no Knoll. It returns the run, or nil when no update of this server runs. Call GoesBack before it: an updater
// that goes back stops the server too.
func UserStops(home string, pid int) (*RunFile, error) {
	f := terminalRun(home, pid)
	if f == nil {
		return nil, nil
	}
	p := stopMark(home, f.Run.ID)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return f, err
	}
	return f, os.WriteFile(p, nil, 0o600)
}

// GoesBack is the run whose updater puts the old version back in place of the `knoll serve` of process pid, and starts
// it in the background; else nil. failed: this server is the new version and did not start. Else something stops it.
func GoesBack(home string, pid int, failed bool) *RunFile {
	f := terminalRun(home, pid)
	if f == nil {
		return nil
	}
	if failed && f.RestartAt != nil && hasBackup(f.Request) {
		return f
	}
	for _, s := range f.Run.Progress.Steps {
		if s.ID == StepStartOld && s.State == model.StepActive {
			return f
		}
	}
	return nil
}

// ErrUpdaterRuns is a second updater while one runs.
var ErrUpdaterRuns = errors.New("an update of Knoll runs already")

// lockPath is the pid file of the updater that holds the lock. The managers read it, and it is the only lock that Knoll
// 0.3.2 and older know.
func lockPath(home string) string { return filepath.Join(RunDir(home), "updater.lock") }

// osLockPath is the file whose lock of the operating system decides which updater runs. Nothing removes it.
func osLockPath(home string) string { return filepath.Join(RunDir(home), "updater.flock") }

// LockUpdater takes the updater lock of home for pid: one updater at a time. The lock is the one of the operating
// system on osLockPath, so it ends with its process. The holder writes pid to lockPath. It returns the release func.
func LockUpdater(home string, pid int) (func(), error) {
	if err := os.MkdirAll(RunDir(home), 0o700); err != nil {
		return nil, err
	}
	unlock, err := configfile.TryLock(osLockPath(home))
	if errors.Is(err, configfile.ErrLocked) {
		if holder, err := LockHolder(home); err == nil && holder > 0 {
			return nil, updaterRuns(holder)
		}
		return nil, ErrUpdaterRuns
	}
	if err != nil {
		return nil, fmt.Errorf("the update does not run, because Knoll cannot lock %s: %w", osLockPath(home), err)
	}
	if err := writeHolder(home, pid); err != nil {
		unlock()
		return nil, err
	}
	return func() {
		if holder, _ := LockHolder(home); holder == pid {
			whenNotRead(func() error { return os.Remove(lockPath(home)) })
		}
		unlock()
	}, nil
}

func updaterRuns(pid int) error { return fmt.Errorf("%w (process %d)", ErrUpdaterRuns, pid) }

// writeHolder writes pid to lockPath, in one step, or returns ErrUpdaterRuns when an updater of Knoll 0.3.2 or older
// runs. The caller holds the lock of the operating system.
func writeHolder(home string, pid int) error {
	tmp, err := os.CreateTemp(RunDir(home), ".updater.lock.*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after an error
	tmp.Chmod(0o644)            // the file of an updater that ran as root stays readable for the user
	_, err = tmp.WriteString(strconv.Itoa(pid))
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := olderUpdater(home, pid); err != nil { // directly before the rename
		return err
	}
	return whenNotRead(func() error { return os.Rename(tmp.Name(), lockPath(home)) })
}

// newLockFile is how long an empty lockPath can be the one of an older updater, which writes its pid after it makes the
// file. It is shorter than lockWait.
const newLockFile = 2 * time.Second

// olderUpdater is ErrUpdaterRuns when lockPath is the one of an updater of Knoll 0.3.2 or older that runs. The caller
// holds the lock of the operating system, so no newer updater runs.
func olderUpdater(home string, pid int) error {
	holder, err := LockHolder(home)
	if _, bad := errors.AsType[*strconv.NumError](err); bad {
		fi, err := os.Stat(lockPath(home))
		if err == nil && time.Since(fi.ModTime()).Abs() < newLockFile {
			return ErrUpdaterRuns
		}
		return nil
	}
	if err != nil {
		return err
	}
	if holder != pid && ProcessAlive(holder) {
		return updaterRuns(holder)
	}
	return nil
}

// whenNotRead runs op, which replaces or removes a file in RunDir. On Windows, op fails while another process reads the
// file: then it tries again.
func whenNotRead(op func() error) error {
	err := op()
	for i := 0; err != nil && runtime.GOOS == "windows" && i < 10; i++ {
		time.Sleep(20 * time.Millisecond)
		err = op()
	}
	return err
}

// LockHolder is the pid in the updater lock of home; 0 without a lock.
func LockHolder(home string) (int, error) {
	b, err := os.ReadFile(lockPath(home))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, fmt.Errorf("bad updater lock: %w", err)
	}
	return pid, nil
}

// UpdaterRunning reports whether an updater of home runs now.
func UpdaterRunning(home string) bool {
	pid, err := LockHolder(home)
	return err == nil && pid > 0 && ProcessAlive(pid)
}

// lockWait is how long an updater waits for the lock: after a fallback, the late updater of the new version holds it for a moment.
const lockWait = 5 * time.Second

// lockUpdater is LockUpdater that waits up to lockWait while another updater holds the lock.
func lockUpdater(home string, pid int) (func(), error) {
	deadline := time.Now().Add(lockWait)
	for {
		release, err := LockUpdater(home, pid)
		if !errors.Is(err, ErrUpdaterRuns) || time.Now().After(deadline) {
			return release, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// fill sets the defaults of a request that an older manager wrote (protocol 0).
func (r *RunRequest) fill() {
	if r.GOOS == "" {
		r.GOOS, r.GOARCH = runtime.GOOS, runtime.GOARCH
	}
	if r.Start == "" {
		r.Start = StartNone
	}
}
