package model

import (
	"cmp"
	"time"
)

// Update modes (Settings.update_mode).
const (
	UpdateModeAuto = "auto" // check, download and install when it is safe
	UpdateModeAsk  = "ask"  // check and download nothing until the user confirms (default)
	UpdateModeOff  = "off"  // no checks; a manual check and update still work
)

// Update channels (Settings.update_channel).
const (
	UpdateChannelStable = "stable" // releases; the newest pre-release while no release exists
	UpdateChannelBeta   = "beta"   // releases and pre-releases
)

// Update states (UpdateStatus.state).
const (
	UpdateIdle        = "idle"        // up to date, or not checked yet
	UpdateChecking    = "checking"    // reading the release source
	UpdateAvailable   = "available"   // a newer version exists
	UpdateDownloading = "downloading" // progress is set
	UpdateReady       = "ready"       // downloaded and verified; installs on apply (or at quit in auto mode)
	UpdateInstalling  = "installing"  // the process restarts soon
	UpdateError       = "error"       // error is set; the last good fields stay
	UpdateUnsupported = "unsupported" // this build cannot update (a development build, a relay host)
)

// Update methods (UpdateStatus.method): how this installation updates.
const (
	UpdateMethodSelf     = "self"     // Knoll replaces itself and restarts
	UpdateMethodHomebrew = "homebrew" // Knoll runs brew update and brew upgrade (command: the manual fallback)
	UpdateMethodDeb      = "deb"      // Knoll downloads the .deb and installs it with pkexec or sudo -n (command: the manual fallback)
	UpdateMethodService  = "service"  // Knoll replaces its binary; restart the service yourself
	UpdateMethodSystem   = "system"   // a binary that only root can replace: Knoll swaps it with sudo -n (or pkexec) and restarts its services
	UpdateMethodNone     = "none"     // download it from release_url (for example: the app folder is not writable)
	UpdateMethodImage    = "image"    // a container: pull the new image (command)
)

// UpdateStatus is GET /api/v1/updates and the answer of POST /api/v1/updates/check and /apply.
type UpdateStatus struct {
	Current     string     `json:"current"`                // version of this process, for example "0.2.1"
	Latest      string     `json:"latest,omitempty"`       // newest version of the channel, after a check
	Channel     string     `json:"channel"`                // stable or beta
	Mode        string     `json:"mode"`                   // auto, ask or off
	State       string     `json:"state"`                  // Update* states
	Progress    *Progress  `json:"progress,omitempty"`     // while downloading or installing
	NotesMD     string     `json:"notes_md,omitempty"`     // release notes of latest (Markdown)
	PublishedAt *time.Time `json:"published_at,omitempty"` // of latest
	ReleaseURL  string     `json:"release_url,omitempty"`  // web page of latest, for method none
	Method      string     `json:"method"`                 // UpdateMethod*
	MethodLabel string     `json:"method_label,omitempty"` // badge: Self, Homebrew, Debian package, Service or Manual
	Command     string     `json:"command,omitempty"`      // homebrew and deb: the manual fallback; service: the restart command
	Detail      string     `json:"detail,omitempty"`       // one short line on the method, for example "Installed with Homebrew"
	LastCheckAt *time.Time `json:"last_check_at,omitempty"`
	Error       string     `json:"error,omitempty"`
	// WaitsUntil: a job made the update wait, and the update waits until this time at most. From then on, the next
	// try runs it, and the restart cancels the jobs that still run. Absent: no update waited in the last 7 days.
	WaitsUntil *time.Time `json:"waits_until,omitempty"`
	// NoRestart: an update of this installation restarts no Knoll, so it cancels no job and does not wait for one. The
	// method does not tell it: Knoll restarts some services by itself. Absent from Knoll 0.3.1 and older.
	NoRestart bool `json:"no_restart,omitempty"`
	// AuthRequired: the release source answered 401/403/404 without a token. The UI shows the token field.
	AuthRequired bool `json:"auth_required,omitempty"`
	// RootSetup: the install needs root, and the root helper is not set up yet. Update now sets it up
	// first (one admin prompt); a remote or auto upgrade waits for POST /api/v1/root-helper/setup.
	RootSetup bool `json:"root_setup,omitempty"`
	// RootHelper is the state of the Knoll root helper of this machine (absent: not checked yet).
	RootHelper *RootHelperStatus `json:"root_helper,omitempty"`
	// Installed: the new version is installed and waits for a restart of this process. A "ready"
	// state without it means the update is downloaded and checked, but not installed yet.
	Installed bool `json:"installed,omitempty"`
	// Restarts (method system): the system services that run the same binary. The update restarts them too.
	Restarts []string `json:"restarts,omitempty"`
	// RestartsRelay: one of Restarts runs a relay. A node upgrade then also upgrades and restarts that relay.
	RestartsRelay bool `json:"restarts_relay,omitempty"`
	// RelayHost: this process also runs the relay. Only the relay operator upgrades it: POST /api/v1/admin/upgrade,
	// or the upgrade of its node through that relay, which the relay runs as the same upgrade.
	RelayHost bool `json:"relay_host,omitempty"`
	// Node (GET /api/v1/admin/update of a relay host): the id of the node that runs in the relay process.
	// Its node upgrade is the relay upgrade.
	Node string `json:"node,omitempty"`
	// Machine: an id of this machine, the same in every Knoll process on it (Linux: an HMAC of
	// /etc/machine-id, so the raw id stays on the machine). The UI uses it to find the node on the
	// relay host machine. Absent on other systems and from Knoll 0.2.22 and older.
	Machine string `json:"machine,omitempty"`
	// Unit (relay host only): the systemd system service of this process, for example knoll-relay.service.
	// A node on the same Machine whose Restarts has Unit upgrades this relay.
	Unit string `json:"unit,omitempty"`
	// Run is the running or the last install of an update by the updater process, with its steps and result.
	Run *UpdateRun `json:"run,omitempty"`
}

// RootHelperStatus is the state of the Knoll root helper (docs/security.md, "The root helper").
type RootHelperStatus struct {
	State   string `json:"state"`             // RootHelper* states
	Version string `json:"version,omitempty"` // the version of the helper, when it answers
	Setup   string `json:"setup,omitempty"`   // missing: RootSetupSilent or RootSetupPrompt
	Reason  string `json:"reason,omitempty"`  // missing or unsupported: why
}

// States of RootHelperStatus.
const (
	RootHelperReady       = "ready"       // the helper answers this user
	RootHelperMissing     = "missing"     // not set up (or not for this user, or not for the binary of a system install)
	RootHelperUnsupported = "unsupported" // no helper on this system
)

// Ways a setup of the root helper gets root (RootHelperStatus.Setup).
const (
	RootSetupSilent = "silent" // root, or sudo without a password: no prompt
	RootSetupPrompt = "prompt" // one password or UAC dialog on the desktop of the machine
)

// States of an UpdateRun.
const (
	UpdateRunRunning    = "running"     // the updater process works
	UpdateRunSucceeded  = "succeeded"   // the new version runs (or is installed, when nothing starts it)
	UpdateRunFailed     = "failed"      // nothing changed, or the change failed and could not be undone
	UpdateRunRolledBack = "rolled_back" // the new version did not start: the old version is back
)

// UpdateRun is one install of an update by the updater process (`knoll update run`).
// The updater writes it to $KNOLL_HOME/updates/run/<id>.json while Knoll restarts,
// and the new process shows it.
type UpdateRun struct {
	ID       string   `json:"id"` // the app_update job
	From     string   `json:"from"`
	To       string   `json:"to"`
	State    string   `json:"state"`    // UpdateRun* states
	Progress Progress `json:"progress"` // step, percent and the steps of the run
	Log      []string `json:"log,omitempty"`
	Result   string   `json:"result,omitempty"`  // one line, for example "Updated to v0.2.5"
	Error    string   `json:"error,omitempty"`   // why the run failed or rolled back
	Command  string   `json:"command,omitempty"` // a command the user can run to finish or repair
	// PkgVersion is the version that Homebrew lists as installed after a rollback ("" when unknown).
	PkgVersion string     `json:"pkg_version,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// FailedRun is why the update of the app_update job id failed or went back to the old version, or "". The new process shows
// the result only there: its State is that of a process that just started.
func (s *UpdateStatus) FailedRun(id string) string {
	if s == nil || s.Run == nil || id == "" || s.Run.ID != id || s.Run.State != UpdateRunFailed && s.Run.State != UpdateRunRolledBack {
		return ""
	}
	return cmp.Or(s.Run.Result, s.Run.Error, "The install failed.")
}

// Runs reports whether the updater works on the app_update job id. It goes on when the job ends because the process stops.
func (s *UpdateStatus) Runs(id string) bool {
	return s != nil && s.Run != nil && id != "" && s.Run.ID == id && s.Run.State == UpdateRunRunning
}

// UpgradeRequest is POST /api/v1/upgrade (Node API) and POST
// /api/v1/admin/upgrade (relay operator). A relay upgrade needs Confirm.
type UpgradeRequest struct {
	Confirm bool `json:"confirm,omitempty"`
	// Version and FromHub (feature upgrade_files): the hub offers the files of Version. Older nodes ignore them.
	// Version alone: the caller knows Version; a node that knows only an older release checks again first.
	Version string `json:"version,omitempty"`
	FromHub bool   `json:"from_hub,omitempty"`
}

// UpgradeResponse answers an upgrade request (202): the update state and the
// app_update job that downloads and installs the new version. The process
// restarts into it when the job is done.
type UpgradeResponse struct {
	Status UpdateStatus `json:"status"`
	Job    *Job         `json:"job,omitempty"`
	// HubFiles: the files that the job waits for from the hub (PUT /api/v1/upgrade/files/{name}), in order.
	HubFiles []string `json:"hub_files,omitempty"`
}

// LatestReleases is GET /api/v1/updates/releases (local hub): the newest
// version of each channel, read with the hub's own token.
type LatestReleases struct {
	Stable    string     `json:"stable,omitempty"`
	Beta      string     `json:"beta,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	Error     string     `json:"error,omitempty"`
}
