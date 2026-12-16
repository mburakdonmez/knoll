package clipath

import (
	"sync"
)

// Manager applies install_cli changes once each and remembers the last result.
type Manager struct {
	mu      sync.Mutex
	opts    Options
	applied bool
	enabled bool
	status  Status
}

// NewManager returns a manager whose status is pending until the first Sync.
func NewManager(o Options) *Manager {
	return &Manager{opts: o, status: Status{State: StatePending, Message: "The app has not checked the knoll command yet."}}
}

// Sync applies enabled when it differs from the last applied value, or when
// the last result was a conflict or an error (the user may have fixed it).
func (m *Manager) Sync(enabled bool) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.applied && m.enabled == enabled && m.status.State != StateConflict && m.status.State != StateError {
		return m.status
	}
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

// Enabled reads Settings.install_cli: missing means on.
func Enabled(v *bool) bool { return v == nil || *v }

// AgentCommand is the knoll that AI agents run: the command on the PATH when
// the app keeps it there, else the bundled binary. It is "" until the first
// Sync: before it, the app does not know yet whether it keeps a command on the
// PATH, and an agent update would write the bundled path into the MCP entries.
func (m *Manager) AgentCommand() string {
	st := m.Status()
	switch {
	case st.State == StatePending:
		return ""
	case st.State == StateInstalled && st.Path != "":
		return st.Path
	}
	return m.opts.Source
}
