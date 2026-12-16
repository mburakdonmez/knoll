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
	if err := os.Rename(tmp.Name(), RunPath(home, f.Run.ID)); err != nil {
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

// ErrUpdaterRuns is a second updater while one runs.
var ErrUpdaterRuns = errors.New("an update of Knoll runs already")

func lockPath(home string) string { return filepath.Join(RunDir(home), "updater.lock") }

// LockUpdater takes the updater lock of home for pid: one updater at a time. A lock
// whose process no longer runs is stale and taken over. It returns the release func.
func LockUpdater(home string, pid int) (func(), error) {
	if err := os.MkdirAll(RunDir(home), 0o700); err != nil {
		return nil, err
	}
	p := lockPath(home)
	for range 3 {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := f.WriteString(strconv.Itoa(pid))
			cerr := f.Close()
			if werr != nil || cerr != nil {
				os.Remove(p)
				return nil, errors.Join(werr, cerr)
			}
			return func() {
				if holder, _ := LockHolder(home); holder == pid {
					os.Remove(p)
				}
			}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		holder, err := LockHolder(home)
		if err == nil && holder > 0 && ProcessAlive(holder) {
			return nil, fmt.Errorf("%w (process %d)", ErrUpdaterRuns, holder)
		}
		os.Remove(p) // stale: its process is gone, or the file is empty or bad
	}
	return nil, ErrUpdaterRuns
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
