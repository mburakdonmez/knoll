package model

import "time"

// Activity modes of a den (ActivitySettings.Mode).
const (
	// ActivityBasic logs actions: lifecycle, commands, files, ports,
	// display connections, secrets. Always on.
	ActivityBasic = "basic"
	// ActivityDetailed also logs input: terminal input lines, display
	// input, clipboard events, typing through the input API.
	ActivityDetailed = "detailed"
)

// Activity groups (ActivityEvent.Group): the filter chips of the UI.
const (
	ActivityGroupLifecycle = "lifecycle" // create, start, stop, delete, state changes, tags, upgrades
	ActivityGroupCommands  = "commands"  // exec, terminal sessions
	ActivityGroupFiles     = "files"     // file changes, uploads, downloads
	ActivityGroupPorts     = "ports"     // ports, forwards, proxy links
	ActivityGroupDisplay   = "display"   // display connections, screenshots, recordings
	ActivityGroupSecrets   = "secrets"   // secrets attached and used (names only)
	ActivityGroupInput     = "input"     // detailed mode: terminal input, display input, clipboard, typing
	ActivityGroupLog       = "log"       // the activity log itself: mode, settings, delete, pause
)

// ActivityGroups lists every group in display order.
var ActivityGroups = []string{
	ActivityGroupLifecycle, ActivityGroupCommands, ActivityGroupFiles, ActivityGroupPorts,
	ActivityGroupDisplay, ActivityGroupSecrets, ActivityGroupInput, ActivityGroupLog,
}

// Activity results (ActivityEvent.Result).
const (
	ActivityOK     = "ok"
	ActivityFailed = "error"
	ActivityDenied = "denied"
)

// Actor kinds (ActivityActor.Kind).
const (
	ActorUser  = "user"  // a relay user (through a node link)
	ActorLocal = "local" // the local hub of the node: the person at this machine
	ActorNode  = "node"  // the node itself: reconcile, retention, disk guard
	ActorRelay = "relay" // the relay reported it (tag changes, port links)
)

// ActivityActor is who did an action.
type ActivityActor struct {
	Kind  string `json:"kind"`            // user, local, node, relay
	ID    string `json:"id,omitempty"`    // relay user id
	Email string `json:"email,omitempty"` // relay user email
	Token string `json:"token,omitempty"` // API token name, when the call used one
	// Client is the program that sent the call: ui, cli, mcp, api (reported
	// by the client, not checked).
	Client string `json:"client,omitempty"`
	// Agent is the AI agent harness of an MCP call (the MCP client name),
	// for example "claude-code". Reported by the client, not checked.
	Agent string `json:"agent,omitempty"`
	// Label is the short text the UI and the CLI show, for example
	// "ana@example.com", "agent:claude-code via ana@example.com", "CLI (local)", "node".
	Label string `json:"label"`
}

// ActivityEvent is one entry of the activity log of a den.
type ActivityEvent struct {
	Seq   int64     `json:"seq"`   // 1, 2, 3 … per den; never reused
	Time  time.Time `json:"time"`  // UTC, millisecond resolution
	Den   string    `json:"den"`   // den id
	Group string    `json:"group"` // ActivityGroup*
	// Action names what happened, for example "den.start", "exec.run",
	// "file.upload", "terminal.input". See docs/activity.md.
	Action string `json:"action"`
	// Detailed is true for detailed-mode entries. They need manage on the
	// den to read (they hold typed text).
	Detailed bool          `json:"detailed,omitempty"`
	Actor    ActivityActor `json:"actor"`
	// Via is the path of the call: local (the hub of the node), relay, node (system).
	Via       string `json:"via"`
	Relay     string `json:"relay,omitempty"`      // relay host for via relay
	IP        string `json:"ip,omitempty"`         // source IP, when known
	RequestID string `json:"request_id,omitempty"` // relay request id, when known
	// Session groups the entries of one terminal or display connection.
	Session string `json:"session,omitempty"`
	Target  string `json:"target,omitempty"` // path, port, command, secret name …
	Result  string `json:"result"`           // ok, error, denied
	Error   string `json:"error,omitempty"`
	Text    string `json:"text"` // one short line for lists
	// Details are action-specific values (exit code, sizes, ports, bytes,
	// key events …). Never secret values or file contents.
	Details map[string]any `json:"details,omitempty"`
	// Hash is the SHA-256 chain hash of this entry (hex): the hash of the
	// previous entry and this entry. See ActivityVerify.
	Hash string `json:"hash"`
}

// ActivityPage is GET /api/v1/dens/{id}/activity: entries newest first.
type ActivityPage struct {
	Events []ActivityEvent `json:"events"`
	// Before is the cursor for older entries (pass as ?before=), 0 when there are none.
	Before int64 `json:"before,omitempty"`
	// Latest is the newest seq of the log (pass as ?after= to follow).
	Latest int64 `json:"latest"`
}

// ActivitySettings are the activity log settings of a den, or the
// node defaults for new dens.
type ActivitySettings struct {
	Mode string `json:"mode"` // basic (default) or detailed
	// ClipboardText also stores the text of clipboard events in detailed
	// mode. Off: only the length and the SHA-256.
	ClipboardText         bool `json:"clipboard_text,omitempty"`
	BasicRetentionDays    int  `json:"basic_retention_days"`    // default 30
	BasicMaxMB            int  `json:"basic_max_mb"`            // default 50; the oldest entries go first
	DetailedRetentionDays int  `json:"detailed_retention_days"` // default 7
	DetailedMaxMB         int  `json:"detailed_max_mb"`         // default 1024; at the cap detailed logging pauses
}

// ActivitySettingsRequest is PUT /api/v1/dens/{id}/activity/settings
// and PUT /api/v1/activity/defaults. Nil fields keep their value.
type ActivitySettingsRequest struct {
	Mode                  *string `json:"mode,omitempty"`
	ClipboardText         *bool   `json:"clipboard_text,omitempty"`
	BasicRetentionDays    *int    `json:"basic_retention_days,omitempty"`
	BasicMaxMB            *int    `json:"basic_max_mb,omitempty"`
	DetailedRetentionDays *int    `json:"detailed_retention_days,omitempty"`
	DetailedMaxMB         *int    `json:"detailed_max_mb,omitempty"`
}

// Reasons why detailed logging is paused (ActivityStatus.Paused).
const (
	ActivityPausedDisk = "disk_low"    // the node disk has less than 5 % free
	ActivityPausedCap  = "cap_reached" // the detailed entries reached detailed_max_mb
)

// ActivityEstimate is the measured disk use of detailed mode.
type ActivityEstimate struct {
	DesktopMBPerHour  float64 `json:"desktop_mb_per_hour"`  // an hour of active desktop use
	TerminalMBPerHour float64 `json:"terminal_mb_per_hour"` // an hour of active terminal use
}

// ActivityStatus is GET /api/v1/dens/{id}/activity/status.
type ActivityStatus struct {
	Den      string           `json:"den"`
	Settings ActivitySettings `json:"settings"`
	Defaults ActivitySettings `json:"defaults"` // the node defaults
	// Capturing is true while detailed entries are written.
	Capturing bool `json:"capturing"`
	// Paused is why detailed logging stopped: disk_low, cap_reached, or "".
	Paused        string           `json:"paused,omitempty"`
	PausedMessage string           `json:"paused_message,omitempty"`
	BasicBytes    int64            `json:"basic_bytes"`
	DetailedBytes int64            `json:"detailed_bytes"`
	Events        int64            `json:"events"`
	Oldest        *time.Time       `json:"oldest,omitempty"`
	Latest        int64            `json:"latest"`               // newest seq
	Head          string           `json:"head,omitempty"`       // hash of the newest entry
	DiskFreePct   float64          `json:"disk_free_pct"`        // free disk of the node's log folder
	Estimate      ActivityEstimate `json:"estimate"`             // for the warning of detailed mode
	DeletedAt     *time.Time       `json:"deleted_at,omitempty"` // the den is deleted; the log stays 7 days
}

// ActivityChain is one hash chain of a den log: basic, detailed or log
// (the log's own entries, which a log delete keeps). Retention and deletes
// remove only the oldest entries of a chain; Anchor is the hash of the last
// removed entry.
type ActivityChain struct {
	Name    string `json:"name"`
	First   int64  `json:"first"`   // first kept position in the chain (1-based)
	Last    int64  `json:"last"`    // newest position
	Removed int64  `json:"removed"` // entries before First that retention or a delete removed
	Anchor  string `json:"anchor"`
	Head    string `json:"head"`
}

// ActivityVerify is GET /api/v1/dens/{id}/activity/verify: the check of
// every hash chain of the log.
type ActivityVerify struct {
	OK      bool            `json:"ok"`
	Checked int64           `json:"checked"`
	Latest  int64           `json:"latest"`
	Chains  []ActivityChain `json:"chains"`
	// BrokenAt is the seq of the first entry that does not match (edited, or
	// next to a removed entry). 0 when OK or when the problem has no entry.
	BrokenAt int64  `json:"broken_at,omitempty"`
	Problem  string `json:"problem,omitempty"`
}

// ActivityDeleteRequest is POST /api/v1/dens/{id}/activity/delete.
// Confirm must be the den name.
type ActivityDeleteRequest struct {
	Confirm string `json:"confirm"`
}

// ActivityReport is POST /api/v1/dens/{id}/activity/events: an action of a
// hub or relay for the den outside the node. The node adds the actor.
type ActivityReport struct {
	Action  string         `json:"action"` // one of ActivityReportActions
	Target  string         `json:"target,omitempty"`
	Result  string         `json:"result,omitempty"` // default ok
	Error   string         `json:"error,omitempty"`
	Text    string         `json:"text,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// LocalActivityExportRequest is POST /api/v1/local/activity-exports of a
// local hub: it saves the export of a den log to path on this machine.
type LocalActivityExportRequest struct {
	Node     string `json:"node"`
	Den      string `json:"den"`
	Format   string `json:"format"` // jsonl (default) or csv
	Detailed bool   `json:"detailed,omitempty"`
	Path     string `json:"path"`
}

// ActivityReportActions are the actions a report may carry, with their group.
var ActivityReportActions = map[string]string{
	"forward.start":          ActivityGroupPorts,
	"forward.stop":           ActivityGroupPorts,
	"forward.error":          ActivityGroupPorts,
	"port_link.create":       ActivityGroupPorts,
	"den.tags":               ActivityGroupLifecycle,
	"recording.local.start":  ActivityGroupDisplay,
	"recording.local.stop":   ActivityGroupDisplay,
	"screenshot.local":       ActivityGroupDisplay,
	"file.download.local":    ActivityGroupFiles,
	"display.clipboard.sync": ActivityGroupInput,
	"entrance.create":        ActivityGroupPorts,
	"entrance.start":         ActivityGroupPorts,
	"entrance.stop":          ActivityGroupPorts,
	"entrance.remove":        ActivityGroupPorts,
	"entrance.access":        ActivityGroupPorts,
	"entrance.error":         ActivityGroupPorts,
	"entrance.requests":      ActivityGroupPorts,
	"entrance.connections":   ActivityGroupPorts,
}

// ActivityDetailedReports are report actions that the node keeps only in
// detailed mode (as every report of the input group).
var ActivityDetailedReports = map[string]bool{"entrance.requests": true, "entrance.connections": true}

// Headers of the activity actor. The relay sets the X-Knoll-* identity
// headers on proxied calls and drops client copies. Clients may send
// X-Knoll-Client and X-Knoll-Agent; the relay passes a cleaned copy.
const (
	HeaderUserEmail = "X-Knoll-User-Email"
	HeaderTokenName = "X-Knoll-Token-Name"
	HeaderClientIP  = "X-Knoll-Client-IP"
	HeaderRequestID = "X-Knoll-Request-Id"
	HeaderRelayHost = "X-Knoll-Relay"
	HeaderClient    = "X-Knoll-Client" // ui, cli, mcp, api
	HeaderAgent     = "X-Knoll-Agent"  // MCP client name of an AI agent
)
