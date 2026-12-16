// Package autostart starts the desktop app at login (Settings.start_at_login) and never replaces an entry it did not write.
// Entries: SMAppService.mainApp (macOS 13+), a LaunchAgent (macOS 11-12), HKCU Run (Windows), XDG autostart (Linux).
package autostart

import (
	"sync"
)

// BackgroundFlag starts the app without its window: only the tray icon (and the notch view on macOS).
const BackgroundFlag = "--background"

// States of Status.State.
const (
	StateOn          = "on"          // the app starts at login
	StateOff         = "off"         // the app does not start at login
	StateApproval    = "approval"    // macOS: the user must allow Knoll in System Settings → General → Login Items
	StateUserOff     = "user_off"    // the entry is there, but the user turned it off (Task Manager, the desktop's startup apps)
	StateConflict    = "conflict"    // an entry the app did not write is in the way
	StateUnsupported = "unsupported" // this copy of the app cannot start at login
	StateError       = "error"
	StatePending     = "pending" // the app has not checked yet
)

// Status is GET /api/v1/desktop/start-at-login, served by the desktop app.
type Status struct {
	Enabled bool   `json:"enabled"`
	State   string `json:"state"`
	Entry   string `json:"entry,omitempty"`   // the login entry: a file, a registry value or "Login Items"
	Command string `json:"command,omitempty"` // what the entry starts
	Message string `json:"message"`
	// OpenSettings: the app can open System Settings → General → Login Items (POST /api/v1/desktop/start-at-login/open-settings).
	OpenSettings bool `json:"open_settings,omitempty"`
}

// Options describe this machine. DetectOptions fills them; tests set them.
type Options struct {
	GOOS string // darwin, linux, windows
	// Exe is what the login entry starts: the executable in Knoll.app,
	// knoll-desktop.exe, the AppImage file ($APPIMAGE) or /usr/bin/knoll-desktop.
	Exe  string
	Home string // user home directory

	LoginItem  LoginItem // macOS 13 and later: SMAppService.mainApp; nil on macOS 11 and 12
	RunKey     RunKey    // Windows: HKCU\...\Run and StartupApproved\Run
	ConfigHome string    // Linux: $XDG_CONFIG_HOME, default ~/.config
}

// Apply adds (enabled) or removes (not enabled) the login entry and returns
// the result. It is idempotent: a second call changes nothing.
func Apply(o Options, enabled bool) Status {
	var st Status
	switch o.GOOS {
	case "darwin":
		st = applyDarwin(o, enabled)
	case "windows":
		st = applyWindows(o, enabled)
	case "linux", "freebsd", "openbsd", "netbsd":
		st = applyLinux(o, enabled)
	default:
		st = Status{State: StateUnsupported, Message: "Knoll cannot start at login on " + o.GOOS + "."}
	}
	st.Enabled = enabled
	return st
}

// OpenSettings opens System Settings → General → Login Items (macOS 13 and later).
func OpenSettings(o Options) error {
	if o.GOOS != "darwin" || o.LoginItem == nil {
		return errNoLoginItems
	}
	return o.LoginItem.OpenSettings()
}

func offStatus() Status {
	return Status{State: StateOff, Message: "Knoll does not start when you log in."}
}

func errorStatus(entry string, err error) Status {
	return Status{State: StateError, Entry: entry, Message: "Cannot change the login entry: " + err.Error()}
}

// Manager applies start_at_login changes and remembers the last result.
type Manager struct {
	mu      sync.Mutex
	opts    Options
	applied bool
	enabled bool
	status  Status
}

// NewManager returns a manager whose status is pending until the first Sync.
func NewManager(o Options) *Manager {
	return &Manager{opts: o, status: Status{State: StatePending, Message: "Knoll is still starting."}}
}

// Sync applies enabled when it changed or the last result waits for the user.
// The first call always applies, so an AppImage that moved gets a new entry.
func (m *Manager) Sync(enabled bool) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.applied && m.enabled == enabled && settled(m.status.State) {
		return m.status
	}
	return m.apply(enabled)
}

// Refresh applies enabled now. Settings uses it, so the status it shows is
// current even when the user changed the entry outside Knoll.
func (m *Manager) Refresh(enabled bool) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.apply(enabled)
}

func (m *Manager) apply(enabled bool) Status {
	m.status = Apply(m.opts, enabled)
	m.applied, m.enabled = true, enabled
	return m.status
}

// Status is the last result.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// OpenSettings opens System Settings → General → Login Items (macOS 13 and later).
func (m *Manager) OpenSettings() error { return OpenSettings(m.opts) }

func settled(state string) bool {
	return state == StateOn || state == StateOff || state == StateUnsupported
}

// Enabled reads Settings.start_at_login: missing means off.
func Enabled(v *bool) bool { return v != nil && *v }

// HasBackgroundFlag reports whether args (without the program name) ask for a background start.
func HasBackgroundFlag(args []string) bool {
	for _, a := range args {
		if a == BackgroundFlag {
			return true
		}
	}
	return false
}

// TakeBackgroundFlag removes BackgroundFlag from args.
func TakeBackgroundFlag(args []string) (background bool, rest []string) {
	for _, a := range args {
		if a == BackgroundFlag {
			background = true
			continue
		}
		rest = append(rest, a)
	}
	return background, rest
}
