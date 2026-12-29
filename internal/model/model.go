// Package model holds the JSON types of every Knoll API.
// docs/ARCHITECTURE.md is the contract. Change both together.
package model

import "time"

// DenKind is what a den offers.
type DenKind string

const (
	KindDesktop DenKind = "desktop"
	KindShell   DenKind = "shell"
)

// DenState is the lifecycle state of a den.
type DenState string

const (
	StateCreating DenState = "creating"
	StateRunning  DenState = "running"
	StateStopped  DenState = "stopped"
	StateError    DenState = "error"
)

// Runtime names. RuntimeAuto picks runsc when the engine has it, else runc.
const (
	RuntimeAuto  = "auto"
	RuntimeRunc  = "runc"
	RuntimeRunsc = "runsc"
)

// Relay modes.
const (
	RelayOff     = "off"
	RelayHost    = "host"
	RelayConnect = "connect"
)

// Resources of a den. A zero field in a create request takes the kind default.
// A zero field in a den means no limit (dens from before the defaults).
type Resources struct {
	CPUs     float64 `json:"cpus,omitempty"`
	MemoryMB int     `json:"memory_mb,omitempty"`
}

// DefaultResources are the limits a new den of each kind gets when the
// create request leaves them at zero. They never exceed the node capacity.
type DefaultResources struct {
	Desktop Resources `json:"desktop"`
	Shell   Resources `json:"shell"`
}

// Display of a desktop den.
type Display struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Den is one isolated environment on a node.
type Den struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	NodeID string  `json:"node_id"`
	Kind   DenKind `json:"kind"`
	// Engine is the engine the den runs on ("docker", "builtin"). The UI
	// calls it the runtime. It never changes after create.
	Engine string `json:"engine"`
	// Isolation is the OCI runtime of the container: runc or runsc (gVisor).
	Isolation   string    `json:"isolation"`
	Image       string    `json:"image"`
	State       DenState  `json:"state"`
	Error       string    `json:"error,omitempty"`
	Resources   Resources `json:"resources"`
	Display     *Display  `json:"display,omitempty"`
	VNCPassword string    `json:"vnc_password,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	// LastActiveAt is the last use of the den (display input, VNC,
	// terminal, exec, files, create, start). It is coarse: the node
	// stores it at most every 10 s. Nil: no use since this field exists.
	LastActiveAt *time.Time        `json:"last_active_at,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	// Progress of the pull of a custom image while the den is creating.
	Progress *Progress `json:"progress,omitempty"`
	// Ports lists the enabled forwarded ports, ascending.
	Ports []int `json:"ports,omitempty"`
	// UDPPorts lists the enabled UDP ports, ascending.
	UDPPorts []int `json:"udp_ports,omitempty"`
	// Recording is true while a recording written on the node runs.
	Recording bool `json:"recording,omitempty"`
	// RestartNeeded tells why the running den needs a restart, for
	// example new runsc arguments of the built-in engine. Empty: no restart.
	RestartNeeded string `json:"restart_needed,omitempty"`
	// Filled by a relay: tags, creator and the caller's allowed actions.
	Tags      []string `json:"tags,omitempty"`
	CreatedBy *User    `json:"created_by,omitempty"`
	Allowed   []string `json:"allowed,omitempty"`
	// Secrets are the attached team secrets (names and targets, never
	// values). A node fetches the values from its relay at each start.
	Secrets []SecretRef `json:"secrets,omitempty"`
	// SecretsBy is the id of the user who attached Secrets. Starts use that
	// user's use right.
	SecretsBy string `json:"secrets_by,omitempty"`
	// Activity is the activity log mode of the den: basic or detailed. Node feature activity.
	Activity string `json:"activity,omitempty"`
	// Clone is set while the den takes part in a clone job. Node feature clone.
	Clone *DenClone `json:"clone,omitempty"`
	// DeleteOnStop: the node deletes the den when it stops: a stop call,
	// the end of its main process, a stop by the engine, a creation that
	// fails, or a restart that does not start it again. Else a restart
	// (POST .../restart) keeps it. Node feature delete_on_stop.
	DeleteOnStop bool `json:"delete_on_stop,omitempty"`
	// Deleted is true only in the answer of a stop that deleted the den
	// (DeleteOnStop): the den is gone.
	Deleted bool `json:"deleted,omitempty"`
	// EngineOther: the container of the den is not in the engine that the node uses now. State is stopped and
	// Error tells what to do. Calls answer 409 engine_other. Node feature den_forget.
	EngineOther bool `json:"engine_other,omitempty"`
}

// CreateDenRequest is the body of POST /api/v1/dens.
type CreateDenRequest struct {
	Name string  `json:"name,omitempty"`
	Kind DenKind `json:"kind"`
	// Engine to run on; empty takes the default engine of the node. It must be ready.
	Engine string `json:"engine,omitempty"`
	// Isolation is runc, runsc or auto (default: the node setting, else auto).
	Isolation string            `json:"isolation,omitempty"`
	Image     string            `json:"image,omitempty"`
	Resources Resources         `json:"resources,omitempty"`
	Display   *Display          `json:"display,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	// Secrets attaches team secrets. Only through a relay; the relay checks
	// use on each secret.
	Secrets []SecretRef `json:"secrets,omitempty"`
	// Activity sets the activity log of the new den; nil takes the node defaults.
	Activity *ActivitySettings `json:"activity,omitempty"`
	// DeleteOnStop deletes the den when it stops. Node feature delete_on_stop.
	DeleteOnStop bool `json:"delete_on_stop,omitempty"`
}

// UpdateDenRequest is the body of PATCH /api/v1/dens/{id} (node
// feature delete_on_stop). A nil field keeps its value.
type UpdateDenRequest struct {
	// DeleteOnStop turns "delete when stopped" on or off. On needs a
	// running den, off only its container.
	DeleteOnStop *bool `json:"delete_on_stop,omitempty"`
}

// ExecRequest is the body of POST /api/v1/dens/{id}/exec.
// Exactly one of Cmd or Shell is set. Shell runs with /bin/bash -lc.
type ExecRequest struct {
	Cmd        []string          `json:"cmd,omitempty"`
	Shell      string            `json:"shell,omitempty"`
	Stdin      string            `json:"stdin,omitempty"`
	Workdir    string            `json:"workdir,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	User       string            `json:"user,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
}

// ExecResult is the response of an exec. Output is UTF-8 (invalid bytes replaced).
type ExecResult struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// Input actions for POST /api/v1/dens/{id}/input.
const (
	InputClick       = "click"
	InputDoubleClick = "double_click"
	InputMove        = "move"
	InputDrag        = "drag"
	InputType        = "type"
	InputKey         = "key"
	InputScroll      = "scroll"
)

// InputRequest drives the desktop of a den. Coordinates are display pixels.
// Key uses xdotool names joined with "+", for example "ctrl+c" or "Return".
type InputRequest struct {
	Action string `json:"action"`
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	ToX    int    `json:"to_x,omitempty"`
	ToY    int    `json:"to_y,omitempty"`
	Button string `json:"button,omitempty"` // left (default), right, middle
	Text   string `json:"text,omitempty"`
	Keys   string `json:"keys,omitempty"`
	DX     int    `json:"dx,omitempty"`
	DY     int    `json:"dy,omitempty"`
	// Typing sets the wait between keys of type and key (default immediate). Node feature typing.
	Typing *TypingOptions `json:"typing,omitempty"`
	// Motion sets how the pointer moves to the target of move, click,
	// double_click and drag (default instant). Node feature motion.
	Motion *MotionOptions `json:"motion,omitempty"`
}

// InputResult is the response of POST /api/v1/dens/{id}/input. Nodes before 0.2.4 answer 204.
type InputResult struct {
	Keys int    `json:"keys,omitempty"` // characters of a type action, combinations of a key action
	Mode string `json:"mode,omitempty"` // typing mode of a type or key action, motion mode of a move
	// DurationMS is the time of the action. For a motion other than instant:
	// the time of the pointer moves, from the start position to the target.
	DurationMS int64 `json:"duration_ms"`
	// Steps is the number of pointer positions of a motion other than instant.
	Steps int `json:"steps,omitempty"`
	// StepsPerSec is the rate of the motion. It is lower than the request
	// when the den cannot move the pointer that often.
	StepsPerSec int `json:"steps_per_sec,omitempty"`
	// Final is the pointer position that the den reports after the
	// motion, before a press. It is always the target.
	Final *Position `json:"final,omitempty"`
}

// Position is a pointer position in display pixels.
type Position struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// DenCounts summarizes the dens of a node.
type DenCounts struct {
	Running int `json:"running"`
	Total   int `json:"total"`
}

// NodeInfo is GET /api/v1/node of one node.
type NodeInfo struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	OS      string    `json:"os"`   // of the host (GOOS of Knoll); Engines[].os is the OS of an engine. Knoll 0.2.23 and older: of the default engine when it is ready
	Arch    string    `json:"arch"` // same
	Version string    `json:"version"`
	Backend string    `json:"backend"`
	Dens    DenCounts `json:"dens"`
	MaxDens int       `json:"max_dens,omitempty"`
	// DefaultEngine is the engine new dens use when the create request
	// names none ("docker", "builtin"), or "" when none is chosen and none answers.
	DefaultEngine string `json:"default_engine"`
	// Engines lists every engine option of the node, the default first.
	// Dens can be created on each engine that is ready.
	Engines []NodeEngine `json:"engines"`
	// Ready is true when the default engine is ready and every knoll image
	// of it (Images) is ready or outdated: the node can create any den at once.
	Ready bool `json:"ready"`
	// Images are the knoll images of the default engine. Empty when it is not ready.
	Images []NodeImage `json:"images"`
	// ImageUpdateMode and ImageSource are the node's image_update_mode and image_source settings.
	ImageUpdateMode string `json:"image_update_mode"`
	ImageSource     string `json:"image_source"`
	// APIFeatures are the Node API features of this node (model.Feature*).
	// Nodes older than 0.2.3 do not send it: see InferFeatures.
	APIFeatures []string `json:"api_features"`
	// Update is the update state of the node's Knoll (latest is set after a
	// check), or nil when the node has no updater. notes_md is left out.
	Update *UpdateStatus `json:"update,omitempty"`
}

// NodeEngine is one engine in NodeInfo and NodeSummary.
type NodeEngine struct {
	ID      string `json:"id"`   // docker, builtin
	Name    string `json:"name"` // "Docker", "Built-in (gVisor)"
	Default bool   `json:"default"`
	Ready   bool   `json:"ready"` // answers: dens can be created on it
	// The fields below are set only when the engine is ready.
	Engine           string    `json:"engine,omitempty"` // version text, for example "docker 29.3.1 (Docker Desktop)"
	OS               string    `json:"os,omitempty"`
	Arch             string    `json:"arch,omitempty"`
	Isolations       []string  `json:"isolations"`                  // runc, runsc
	DefaultIsolation string    `json:"default_isolation,omitempty"` // isolation of a create that names none
	Kinds            []DenKind `json:"kinds"`
	Hints            []string  `json:"hints,omitempty"`
	// Of this engine (macOS built-in: its VM).
	Capacity         *Capacity         `json:"capacity,omitempty"`
	DefaultResources *DefaultResources `json:"default_resources,omitempty"`
	Dens             DenCounts         `json:"dens"` // dens on this engine
}

// NodeImage is the state of one knoll image of the default engine.
type NodeImage struct {
	Kind   DenKind `json:"kind"`
	Status string  `json:"status"` // an Image* status
}

// NodeSummary is one row of GET /api/v1/nodes. Ref is the path segment for
// /api/v1/nodes/{ref}/...; it equals ID except on a local hub with profiles.
type NodeSummary struct {
	ID       string    `json:"id"`
	Ref      string    `json:"ref"`
	Profile  string    `json:"profile,omitempty"` // local hub: the profile it came from
	TeamID   string    `json:"team_id,omitempty"`
	TeamName string    `json:"team_name,omitempty"`
	Tags     []string  `json:"tags,omitempty"`
	Allowed  []string  `json:"allowed,omitempty"` // the caller's actions on the node
	Name     string    `json:"name"`
	OS       string    `json:"os"`
	Arch     string    `json:"arch"`
	Online   bool      `json:"online"`
	Local    bool      `json:"local"`
	Via      string    `json:"via"`            // "local", "relay" or "self" (this node through a relay)
	Link     string    `json:"link,omitempty"` // local hub: the id of the link that proves via "self" ("host": the relay in its process)
	LastSeen time.Time `json:"last_seen,omitempty"`
	// Same meaning as the NodeInfo fields of the same names (relay: only
	// while the node is online).
	Dens            DenCounts    `json:"dens"`
	DefaultEngine   string       `json:"default_engine"`
	Engines         []NodeEngine `json:"engines"`
	Ready           bool         `json:"ready"`
	Images          []NodeImage  `json:"images"`
	ImageUpdateMode string       `json:"image_update_mode,omitempty"`
	// Version, APIFeatures and Update are those of NodeInfo; relay: only while
	// the node is online.
	Version     string        `json:"version,omitempty"`
	APIFeatures []string      `json:"api_features,omitempty"`
	Update      *UpdateStatus `json:"update,omitempty"`
}

// Engine returns the engine id of n, or nil when n has no such engine.
func (n NodeInfo) Engine(id string) *NodeEngine { return findEngine(n.Engines, id) }

// Engine returns the engine id of n, or nil when n has no such engine.
func (n NodeSummary) Engine(id string) *NodeEngine { return findEngine(n.Engines, id) }

func findEngine(es []NodeEngine, id string) *NodeEngine {
	for i := range es {
		if es[i].ID == id {
			return &es[i]
		}
	}
	return nil
}

// CopyInfo sets the fields of s that come from GET /api/v1/node of the node.
func (s *NodeSummary) CopyInfo(info NodeInfo) {
	s.Dens, s.DefaultEngine, s.Engines, s.Ready, s.Images = info.Dens, info.DefaultEngine, info.Engines, info.Ready, info.Images
	s.ImageUpdateMode = info.ImageUpdateMode
	s.Version, s.Update = info.Version, info.Update
	s.APIFeatures = InferFeatures(info.Version, info.APIFeatures, NodeFeatureSince)
	s.Normalize()
}

// Normalize makes nil lists empty, so JSON has [] instead of null.
func (s *NodeSummary) Normalize() {
	if s.Engines == nil {
		s.Engines = []NodeEngine{}
	}
	if s.Images == nil {
		s.Images = []NodeImage{}
	}
}

// NodeList is GET /api/v1/nodes?missing=true of a local hub: the nodes, and what
// is not in the list. Hubs before 0.3.2 and relays answer only the nodes, as an array.
type NodeList struct {
	Nodes   []NodeSummary  `json:"nodes"`
	Missing []MissingNodes `json:"missing"`
}

// MissingNodes is a relay profile, or one team of it, whose nodes a local hub
// could not list.
type MissingNodes struct {
	Ref      string `json:"ref"` // "<profile>" or "<profile>:<team id>"
	Profile  string `json:"profile"`
	TeamID   string `json:"team_id,omitempty"` // "": every team of the profile
	TeamName string `json:"team_name,omitempty"`
	Error    string `json:"error"`
}

// AllProfiles is the Ref and the Profile of a MissingNodes when no profile is known: the
// hub could not read its profiles, or did not tell them.
const AllProfiles = "(all)"

// Name is what lists and errors show of m.
func (m MissingNodes) Name() string {
	if m.Profile == AllProfiles {
		return "all profiles"
	}
	if m.TeamID == "" {
		return "profile " + m.Profile
	}
	name := m.TeamName
	if name == "" {
		name = m.TeamID
	}
	return "team " + name + " of profile " + m.Profile
}

// DenList is GET /api/v1/dens: the dens of every node the caller
// sees, and one error for each node that did not answer.
type DenList struct {
	Dens   []DenEntry     `json:"dens"`
	Errors []DenListError `json:"errors"`
	// Missing are the profiles and teams whose nodes are not in the list (local
	// hub only). Without ?node= they are in Errors too. Nil: the server does not
	// tell (a relay, or a hub before 0.3.2).
	Missing []MissingNodes `json:"missing,omitzero"`
}

// DenEntry is one den with the node it runs on. NodeRef is the
// NodeSummary.Ref of that node: use it in /api/v1/nodes/{ref}/...
type DenEntry struct {
	Den      Den    `json:"den"`
	NodeRef  string `json:"node_ref"`
	NodeID   string `json:"node_id"`
	NodeName string `json:"node_name"`
	Profile  string `json:"profile,omitempty"`
	TeamID   string `json:"team_id,omitempty"`
	TeamName string `json:"team_name,omitempty"`
	RelayURL string `json:"relay_url,omitempty"`
	Via      string `json:"via"` // as NodeSummary.Via
}

// DenListError is a node whose dens GET /api/v1/dens could not list, or a
// MissingNodes of the list (NodeRef and NodeName are then its Ref and Name).
type DenListError struct {
	NodeRef  string `json:"node_ref"`
	NodeName string `json:"node_name"`
	Error    string `json:"error"`
	// Profile is set for a MissingNodes: there is no node with this NodeRef.
	Profile string `json:"profile,omitempty"`
	// Listed: the node answered and its other dens are in the list (InvalidDen).
	Listed bool `json:"listed,omitempty"`
}

// Me is GET /api/v1/me. Relay context: the user, their teams and the
// current team (X-Knoll-Team header or ?team=, else the first team).
type Me struct {
	Context string `json:"context"` // "local" or "relay"
	User    *User  `json:"user,omitempty"`
	Team    *Team  `json:"team,omitempty"`
	Teams   []Team `json:"teams,omitempty"`
	Version string `json:"version"`
	// APIFeatures of the local hub (HubFeatures); empty on a relay.
	APIFeatures []string `json:"api_features,omitempty"`
	// Instance is a random id of the local hub process: a new value means that
	// the hub restarted and lost its ephemeral forwards. Empty on a relay and
	// on a hub of Knoll 0.3.1 and older.
	Instance string `json:"instance,omitempty"`
	// PID is the process id of the local hub: the updater names it in its
	// result. 0 on a relay and on a hub of Knoll 0.3.2 and older.
	PID int `json:"pid,omitempty"`
	// Operator: the user is the operator of this relay (--owner-email).
	Operator bool `json:"operator,omitempty"`
	// NoPassword: the user has no password yet (made by the operator, or
	// reset). Setting a password then needs no current password.
	NoPassword bool `json:"no_password,omitempty"`
}

// Engine ids. An engine is where dens run. The UI calls it a "runtime".
const (
	EngineDocker  = "docker"  // an existing Docker-compatible engine
	EngineBuiltin = "builtin" // the engine Knoll installs and runs itself, with gVisor
)

// EngineStatus is the state of one engine option on a node.
type EngineStatus string

const (
	EngineUnsupported  EngineStatus = "unsupported"   // cannot run on this OS or hardware
	EngineNotFound     EngineStatus = "not_found"     // docker: no engine answers
	EngineNotInstalled EngineStatus = "not_installed" // builtin: not set up yet
	EngineInstalling   EngineStatus = "installing"
	EngineStopped      EngineStatus = "stopped"
	EngineStarting     EngineStatus = "starting"
	EngineRunning      EngineStatus = "running"
	EngineStopping     EngineStatus = "stopping"
	EngineError        EngineStatus = "error"
)

// Engine actions for POST /api/v1/engines/{id}.
const (
	// EngineActionSetDefault makes it the default engine of new dens. It
	// installs and starts builtin first when needed (with progress).
	EngineActionSetDefault = "set_default"
	EngineActionInstall    = "install" // builtin: download and set up, no start
	EngineActionStart      = "start"
	EngineActionStop       = "stop"
	EngineActionRemove     = "remove"  // builtin: delete it and its data (dens on it are lost)
	EngineActionRefresh    = "refresh" // probe again (docker after the user starts Docker)
	EngineActionCancel     = "cancel"  // builtin: stop a running install or start; downloads stay for the next try
	// EngineActionSetIsolation saves Isolation (runc or runsc) as the default isolation of the engine.
	EngineActionSetIsolation = "set_isolation"
	// docker on OrbStack (Engine.GVisor): a job that changes the runsc runtime of the engine and restarts Docker.
	// builtin: update_gvisor is a job that replaces runsc with the pinned release, without a restart of Docker.
	EngineActionAddGVisor    = "add_gvisor"
	EngineActionUpdateGVisor = "update_gvisor"
	EngineActionRemoveGVisor = "remove_gvisor"
	// EngineActionSetAutoUpdate saves AutoUpdate as the setting engine_auto_update (builtin).
	EngineActionSetAutoUpdate = "set_auto_update"
)

// Progress step states.
const (
	StepPending = "pending"
	StepActive  = "active"
	StepDone    = "done"
	StepFailed  = "failed"
)

// ProgressStep is one step of a long engine action. The server lists all
// steps of the action when it starts.
type ProgressStep struct {
	ID    string `json:"id"`    // stable, for example "image", "boot"
	Label string `json:"label"` // short, for example "Debian image"
	State string `json:"state"` // pending, active, done or failed
	// Weight is the share of the step in the whole action, in percent. The
	// weights of all steps add up to 100.
	Weight     float64 `json:"weight"`
	BytesDone  int64   `json:"bytes_done,omitempty"`  // downloads only
	BytesTotal int64   `json:"bytes_total,omitempty"` // downloads only
}

// Progress of a long engine action.
type Progress struct {
	Step    string         `json:"step"`              // labels of the active steps, for example "Debian image, gVisor"
	Percent float64        `json:"percent,omitempty"` // 0-100: the weights of the done steps plus the parts of the active steps
	Steps   []ProgressStep `json:"steps,omitempty"`
	// Sums of all download steps.
	BytesDone  int64 `json:"bytes_done,omitempty"`
	BytesTotal int64 `json:"bytes_total,omitempty"`
	// BytesPerSec is the download speed over the last seconds; EtaSec the
	// time the downloads still need at that speed. 0 when not downloading.
	BytesPerSec int64 `json:"bytes_per_sec,omitempty"`
	EtaSec      int64 `json:"eta_sec,omitempty"`
	// ElapsedSec is the length so far of a recording job (BytesDone is its size).
	ElapsedSec int64 `json:"elapsed_sec,omitempty"`
}

// EngineResources is the size of the builtin engine's VM (macOS).
type EngineResources struct {
	CPUs     int `json:"cpus,omitempty"`
	MemoryMB int `json:"memory_mb,omitempty"`
	DiskGB   int `json:"disk_gb,omitempty"`
}

// Capacity is what a machine or an engine offers: CPUs, memory and free disk.
type Capacity struct {
	CPUs       int `json:"cpus"`
	MemoryMB   int `json:"memory_mb"`
	DiskFreeMB int `json:"disk_free_mb"`
}

// Requirement kinds.
const (
	RequirementOS     = "os"
	RequirementArch   = "arch"
	RequirementCPU    = "cpu"
	RequirementMemory = "memory"
	RequirementDisk   = "disk"
	RequirementOther  = "other"
)

// Requirement is one thing an engine needs, checked on this node.
type Requirement struct {
	Kind  string `json:"kind"`  // os, arch, cpu, memory, disk or other
	Label string `json:"label"` // short, for example "macOS 13+", "3 GB free"
	Met   *bool  `json:"met"`   // null when the node cannot tell
}

// Help action kinds.
const (
	HelpLink    = "link"    // open URL
	HelpAction  = "action"  // run Action on engine Engine
	HelpCommand = "command" // run Command in a terminal
)

// HelpItem is one way to fix the status of an engine.
type HelpItem struct {
	Kind    string `json:"kind"`              // link, action or command
	Label   string `json:"label"`             // short, for example "OrbStack", "Use Built-in"
	URL     string `json:"url,omitempty"`     // link
	Engine  string `json:"engine,omitempty"`  // action: engine id
	Action  string `json:"action,omitempty"`  // action: engine action
	Command string `json:"command,omitempty"` // command
}

// Engine is one row of GET /api/v1/engines.
type Engine struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`        // "Docker", "Built-in (gVisor)"
	Description string       `json:"description"` // one short line for the picker
	Status      EngineStatus `json:"status"`
	Detail      string       `json:"detail,omitempty"` // why, for example the raw error of the Docker probe
	// Default is the engine new dens use when the create request names none.
	Default bool `json:"default"`
	// Recommended marks the best first choice. It is set only while the node
	// has no default engine yet, and never on the default engine.
	Recommended bool     `json:"recommended,omitempty"`
	Isolations  []string `json:"isolations"` // runc, runsc; when running
	// DefaultIsolation is the isolation of new dens on this engine when the create request names none
	// (runc or runsc; when running). The set_isolation action changes it.
	DefaultIsolation string    `json:"default_isolation,omitempty"`
	Dens             DenCounts `json:"dens"` // dens on this engine
	// OtherEngines are the dens in Dens whose container is in another engine than the one in use, for each of
	// these engines. Node feature den_forget.
	OtherEngines []OtherEngine `json:"other_engines,omitempty"`
	Endpoint     string        `json:"endpoint,omitempty"` // Docker endpoint in use
	// NoAnswerSince is set while the engine takes calls and does not answer them: the time of its last answer, or of
	// the first call. Status is then not_found (docker) or error (builtin), and Detail tells what to do.
	NoAnswerSince *time.Time    `json:"no_answer_since,omitempty"`
	Actions       []string      `json:"actions"`            // actions allowed now
	Progress      *Progress     `json:"progress,omitempty"` // while busy, and the failed action with status error
	JobID         string        `json:"job_id,omitempty"`   // queued or running job of install, start or set_default
	Requirements  []Requirement `json:"requirements,omitempty"`
	// Resources is the VM size the builtin engine runs with, or would use
	// (macOS). Nil where the engine shares the host (Linux, Windows).
	Resources *EngineResources `json:"resources,omitempty"`
	Host      *Capacity        `json:"host,omitempty"` // builtin: this machine, for limits and display
	Help      []HelpItem       `json:"help,omitempty"` // ways to fix Detail
	// GVisor is set when Knoll knows how to add gVisor to this Docker engine (or found it there already).
	GVisor *EngineGVisor `json:"gvisor,omitempty"`
	// Versions are the installed and pinned versions of the components of the built-in engine, once installed.
	Versions []EngineVersion `json:"versions,omitempty"`
	// AutoUpdate is the automatic gVisor update of the built-in engine; set with Versions.
	AutoUpdate *EngineAutoUpdate `json:"auto_update,omitempty"`
}

// OtherEngine is an engine that has containers of dens, but is not the engine in use.
type OtherEngine struct {
	Dens     int    `json:"dens"`
	Endpoint string `json:"endpoint,omitempty"` // its last known endpoint; only for the local hub
}

// Setups of EngineGVisor: the kind of Docker engine.
const (
	GVisorOrbStack       = "orbstack"        // ~/.orbstack/config/docker.json, orbctl restart docker
	GVisorDockerDesktop  = "docker_desktop"  // ~/.docker/daemon.json, docker desktop restart
	GVisorLinux          = "linux"           // the --config-file of dockerd (/etc/docker/daemon.json), systemctl restart
	GVisorColima         = "colima"          // the docker key of colima.yaml, colima restart
	GVisorLima           = "lima"            // /etc/docker/daemon.json in the VM, systemctl restart docker in the VM
	GVisorRancherDesktop = "rancher_desktop" // /etc/docker/daemon.json in the VM and a provisioning script
)

// EngineGVisor is the gVisor of a Docker engine that Knoll can add, update and remove.
type EngineGVisor struct {
	Setup  string `json:"setup"`  // a GVisor* setup
	Name   string `json:"name"`   // "OrbStack", "Docker Engine"
	Config string `json:"config"` // the daemon config that the actions change
	// Present: the engine already has runsc. With Version "", Knoll did not set it up and does not change it.
	Present bool   `json:"present,omitempty"`
	Version string `json:"version,omitempty"` // gVisor release that Knoll set up
	Latest  string `json:"latest"`            // gVisor release of this Knoll: update_gvisor installs it
	// Running is the count of containers that run on the engine: the Docker restart of a gVisor action restarts them.
	Running int `json:"running"`
	// Problem says why the actions are not available, for example that orbctl is missing.
	Problem string `json:"problem,omitempty"`
}

// EngineActionRequest is the body of POST /api/v1/engines/{id}.
type EngineActionRequest struct {
	Action    string           `json:"action"`
	Endpoint  string           `json:"endpoint,omitempty"`  // docker: custom DOCKER_HOST
	Resources *EngineResources `json:"resources,omitempty"` // builtin install/start
	Isolation string           `json:"isolation,omitempty"` // set_isolation: runc or runsc
	// AutoUpdate is the new value of the setting engine_auto_update (builtin set_auto_update).
	AutoUpdate *bool `json:"auto_update,omitempty"`
}

// Components of the built-in engine (EngineVersion.Component).
const (
	ComponentGVisor = "gvisor"
	ComponentDocker = "docker"
	ComponentLima   = "lima" // macOS only
)

// EngineVersion is the installed and the pinned version of one component of the built-in engine.
type EngineVersion struct {
	Component string `json:"component"` // a Component* name
	Name      string `json:"name"`      // "gVisor", "Docker Engine", "Lima"
	Installed string `json:"installed,omitempty"`
	Pinned    string `json:"pinned"` // the version that this Knoll installs
	// Outdated: Installed is not Pinned. An unknown gVisor counts as outdated: update_gvisor reads the real one.
	Outdated bool `json:"outdated,omitempty"`
	// Action updates this component (update_gvisor); "" when Knoll only reports the version.
	Action string `json:"action,omitempty"`
}

// EngineAutoUpdate is the automatic gVisor update of the built-in engine.
type EngineAutoUpdate struct {
	On bool `json:"on"` // setting engine_auto_update (default on)
	// Last is the last gVisor update of the engine on this node (automatic or not); nil before the first.
	Last *EngineUpdateRun `json:"last,omitempty"`
}

// EngineUpdateRun is one gVisor update of the built-in engine.
type EngineUpdateRun struct {
	From    string    `json:"from,omitempty"` // gVisor release before
	To      string    `json:"to"`             // the pinned release
	At      time.Time `json:"at"`
	Auto    bool      `json:"auto,omitempty"`  // after a Knoll update, not a click
	Version string    `json:"version"`         // Knoll version that ran it
	Error   string    `json:"error,omitempty"` // why it failed; the old runsc runs again
}

// Image statuses (ImageStatus.Status, NodeImage.Status).
const (
	ImageMissing     = "missing"     // not on the engine; dens of this kind cannot be created
	ImageQueued      = "queued"      // a download, load or build job waits in the job queue
	ImageDownloading = "downloading" // release source: the tarball downloads
	ImageLoading     = "loading"     // release source: the engine loads the tarball
	ImageBuilding    = "building"    // build source: the engine builds the embedded Dockerfile
	ImageReady       = "ready"
	ImageOutdated    = "outdated" // only older versions are on the engine; dens start from the newest of them
	ImageError       = "error"    // the last prepare failed (Error says why); the image is missing
)

// Image sources.
const (
	ImageSourceRelease = "release" // download the signed image tarball of this Knoll release, then load it
	ImageSourceBuild   = "build"   // build the embedded Dockerfile on the engine
)

// Image actions for POST /api/v1/images/{kind}.
const (
	ImageActionPrepare = "prepare" // queue the jobs: download + load (release) or build (build)
	ImageActionCancel  = "cancel"  // cancel its queued or running jobs; nothing they made stays
	ImageActionRemove  = "remove"  // delete every version of the kind that no den uses; also dismiss
	ImageActionDismiss = "dismiss" // drop its failed and canceled jobs from the job list
)

// ImageStatus is one row of GET /api/v1/images: a knoll image on one engine.
type ImageStatus struct {
	Engine  string  `json:"engine"`
	Kind    DenKind `json:"kind"`
	Ref     string  `json:"ref"`     // knoll/<kind>:<version>
	Version string  `json:"version"` // the image version this Knoll build uses
	Status  string  `json:"status"`
	// SizeBytes is the size on the engine (ready). DownloadBytes is the size
	// of the release tarball, when the release has one.
	SizeBytes     int64     `json:"size_bytes,omitempty"`
	DownloadBytes int64     `json:"download_bytes,omitempty"`
	Source        string    `json:"source,omitempty"`   // of the running or last prepare
	Progress      *Progress `json:"progress,omitempty"` // of the running job
	Error         string    `json:"error,omitempty"`
	JobID         string    `json:"job_id,omitempty"`     // queued or running job (download, load or build)
	BuildSecs     int64     `json:"build_secs,omitempty"` // last build of this version on this engine; 0 when unknown
	// AvailableSources are the sources that can prepare the image now, best
	// first. ReleaseDetail says why release is not one of them.
	AvailableSources []string `json:"available_sources"`
	ReleaseDetail    string   `json:"release_detail,omitempty"`
	// OldVersions are older versions of the kind on the engine. UsedBy names
	// the dens that use any version of the kind (they block its removal).
	OldVersions []string `json:"old_versions,omitempty"`
	UsedBy      []string `json:"used_by,omitempty"`
	Actions     []string `json:"actions"` // image actions allowed now
}

// ImageActionRequest is the body of POST /api/v1/images/{kind}.
type ImageActionRequest struct {
	Action string `json:"action"`
	Engine string `json:"engine,omitempty"` // empty: the default engine
	Source string `json:"source,omitempty"` // prepare: release or build; empty: the image_source setting
}

// PrepareRequest is POST /api/v1/prepare: queue the jobs that set up a
// runtime and its knoll images.
type PrepareRequest struct {
	// Engine to set up (install and start when needed). Nil: the default engine.
	Engine *PrepareEngine `json:"engine,omitempty"`
	// Images to prepare on that engine. Empty: none. Ready images are skipped.
	Images []DenKind `json:"images"`
	Source string    `json:"source,omitempty"` // release or build; empty: the image_source setting
}

// PrepareEngine selects the engine of a prepare.
type PrepareEngine struct {
	ID          string           `json:"id"`
	Resources   *EngineResources `json:"resources,omitempty"` // builtin on macOS
	MakeDefault bool             `json:"make_default,omitempty"`
}

// PrepareResponse is POST /api/v1/prepare: the jobs of the prepare, in run order.
type PrepareResponse struct {
	Jobs []Job `json:"jobs"`
}

// Job kinds.
const (
	JobRuntime       = "runtime"        // install, start or set_default of an engine (Target: the action)
	JobImageDownload = "image_download" // download of a release image tarball (Target: the kind)
	JobImageLoad     = "image_load"     // load of a downloaded tarball into the engine (Target: the kind)
	JobImageBuild    = "image_build"    // build of a knoll image (Target: the kind)
	JobAppUpdate     = "app_update"     // download of a Knoll update (Target: the version)
	JobRecording     = "recording"      // a screen recording written on the node (Target: the recording id, DenID set)
	JobDenClone      = "den_clone"      // a clone (Target: the clone id, DenID: the source id; on the target node of a clone from another node: the clone id)
)

// Job states.
const (
	JobQueued   = "queued"
	JobRunning  = "running"
	JobDone     = "done"
	JobFailed   = "failed"
	JobCanceled = "canceled"
)

// Job actions (Job.Actions).
const (
	JobActionCancel = "cancel" // DELETE /api/v1/jobs/{id}: queued or running
	JobActionRetry  = "retry"  // POST /api/v1/jobs/{id}/retry: failed or canceled
)

// Job is one long task of a node (GET /api/v1/jobs). One heavy job (runtime,
// image_load, image_build) runs per engine at a time; downloads run beside them.
type Job struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`  // a Job* kind
	Title      string     `json:"title"` // short, for example "Build Desktop image"
	NodeID     string     `json:"node_id"`
	Engine     string     `json:"engine,omitempty"` // runtime and image jobs
	Target     string     `json:"target"`
	DenID      string     `json:"den_id,omitempty"` // recording jobs; den_clone: the source, or the clone on its target node
	State      string     `json:"state"`
	Progress   *Progress  `json:"progress,omitempty"` // while running; the last one after the end
	CreatedAt  time.Time  `json:"created_at"`
	QueuedAt   *time.Time `json:"queued_at,omitempty"` // when a retry put the job back in the queue
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error,omitempty"`
	Actions    []string   `json:"actions"` // cancel, retry
}

// Settings of a local process (GET/PUT /api/v1/settings).
type Settings struct {
	NodeName    string `json:"node_name"`
	RelayHost   *bool  `json:"relay_host,omitempty"` // this process also runs a relay
	RelayListen string `json:"relay_listen,omitempty"`
	// PublicURL, RoutesURL and TrustedProxy are options of the relay in this process. PUT "" clears one. Not in Knoll 0.3.3 and older.
	PublicURL    *string `json:"public_url,omitempty"`
	RoutesURL    *string `json:"routes_url,omitempty"`
	TrustedProxy *string `json:"trusted_proxy,omitempty"`
	// RelaySetupCode is read only: the owner setup code of the relay of this process while it has no owner.
	RelaySetupCode string     `json:"relay_setup_code,omitempty"`
	Links          []NodeLink `json:"links"` // read only here: use /api/v1/links
	RunnerEnabled  *bool      `json:"runner_enabled,omitempty"`
	DefaultRuntime string     `json:"default_runtime"`
	Onboarded      *bool      `json:"onboarded,omitempty"`
	NotchView      *bool      `json:"notch_view,omitempty"`      // desktop app on macOS
	NotchMaxItems  *int       `json:"notch_max_items,omitempty"` // dens the expanded notch view lists (1-10, default 5)
	NotchPreviews  *bool      `json:"notch_previews,omitempty"`  // desktop thumbnails in the notch view (default on)
	InstallCLI     *bool      `json:"install_cli,omitempty"`     // desktop app keeps `knoll` on the PATH
	UpdateMode     string     `json:"update_mode,omitempty"`     // auto, ask (default) or off
	UpdateChannel  string     `json:"update_channel,omitempty"`  // stable (default) or beta
	// ImageUpdateMode after an app update: auto (queue the update), ask (default: offer it) or off.
	ImageUpdateMode string `json:"image_update_mode,omitempty"`
	ImageSource     string `json:"image_source,omitempty"` // release (default: download) or build
	// UpdateToken is write only: an optional GitHub token for the releases. It raises the GitHub
	// limit for requests without a token and reads a private fork. PUT "" removes it; GET never returns it.
	UpdateToken    *string `json:"update_token,omitempty"`
	UpdateTokenSet *bool   `json:"update_token_set,omitempty"` // read only
	// AgentsAutoUpdate refreshes the skills and MCP entries that Knoll
	// installed in AI agents after an update of Knoll (default on).
	AgentsAutoUpdate *bool `json:"agents_auto_update,omitempty"`
	// EngineAutoUpdate updates gVisor of the built-in engine once after an update of Knoll (default on).
	EngineAutoUpdate *bool `json:"engine_auto_update,omitempty"`
	// StartAtLogin makes the desktop app start, in the background, when the user logs in (default off).
	// Only the desktop app applies it: GET /api/v1/desktop/start-at-login shows the result.
	StartAtLogin *bool `json:"start_at_login,omitempty"`
	// InApp is read only: the server runs in the desktop app.
	InApp bool `json:"in_app,omitempty"`
}

// Range and default of Settings.NotchMaxItems.
const (
	NotchMaxItemsMin     = 1
	NotchMaxItemsMax     = 10
	NotchMaxItemsDefault = 5
)

// RelayInfo is GET /api/v1/relay/info.
type RelayInfo struct {
	Name        string      `json:"name"`
	Version     string      `json:"version"`
	Signup      string      `json:"signup"` // open, invite or closed
	Plans       PlanCatalog `json:"plans"`
	EmailLogin  bool        `json:"email_login"` // a mail service is set up
	DeviceLogin bool        `json:"device_login"`
	// APIFeatures are the relay features (model.RelayFeature*); relays older
	// than 0.2.3 do not send it.
	APIFeatures []string `json:"api_features"`
	// Latest is the newest Knoll version of the relay host's update channel,
	// after a check; "" when unknown.
	Latest string `json:"latest,omitempty"`
	// Secrets is the state of the secret manager (relays from 0.2.4).
	Secrets *SecretsInfo `json:"secrets,omitempty"`
	// Entrances are the relay entrance modes and the routes host (relay feature routes).
	Entrances *RelayEntrances `json:"entrances,omitempty"`
	// OwnerSetup: the relay has no owner yet, and the first signup needs its owner setup code (Credentials.SetupCode).
	OwnerSetup bool `json:"owner_setup,omitempty"`
	// OwnerSetupEmail: the owner email of the relay has no account yet, and its signup needs the owner setup code.
	// The relay checks no emails, so the code stops a stranger who signs up with that email first.
	OwnerSetupEmail bool `json:"owner_setup_email,omitempty"`
}

// Credentials for signup and login. Invite (signup only) joins that team
// instead of creating a first team, and verifies the email.
type Credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Name     string `json:"name,omitempty"`
	Invite   string `json:"invite,omitempty"`
	Client   string `json:"client,omitempty"`
	// SetupCode is the owner setup code of a relay without owner (signup only).
	SetupCode string `json:"setup_code,omitempty"`
}

// Session is returned by signup and login.
type Session struct {
	Token     string    `json:"token"`
	User      User      `json:"user"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Pairing is a one-time code that attaches a node to a team.
type Pairing struct {
	Code      string    `json:"code"`
	TeamID    string    `json:"team_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// RegisterNodeRequest is POST /api/v1/nodes/register: a session (with TeamID) or a pairing Code.
// The creator of the code owns a code registration. Relays 0.2.3 to 0.2.24 do
// that only with PairingOwner, so nodes always send it with a code.
type RegisterNodeRequest struct {
	Code         string `json:"code,omitempty"`
	PairingOwner bool   `json:"pairing_owner,omitempty"`
	TeamID       string `json:"team_id,omitempty"`
	NodeID       string `json:"node_id"` // stable id from $KNOLL_HOME/node-id
	Name         string `json:"name"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	// NodeTokens are node tokens the node holds on this relay: one of them proves the node when its id is registered already.
	NodeTokens []string `json:"node_tokens,omitempty"`
}

// RegisterNodeResponse carries the token the node uses for /api/v1/tunnel.
type RegisterNodeResponse struct {
	NodeID    string `json:"node_id"`
	NodeToken string `json:"node_token"`
	TeamID    string `json:"team_id"`
	TeamName  string `json:"team_name"`
	OwnerID   string `json:"owner_id,omitempty"` // the user who owns this registration on the relay
}

// Error codes.
const (
	ErrNotFound      = "not_found"
	ErrBadRequest    = "bad_request"
	ErrConflict      = "conflict"
	ErrQuotaExceeded = "quota_exceeded"
	ErrUnauthorized  = "unauthorized"
	ErrForbidden     = "forbidden"
	ErrUnavailable   = "unavailable"
	ErrInternal      = "internal"
)

// Error details: a finer reason inside an error code.
const (
	// DetailImageMissing (409 conflict): the knoll image of ErrorDetail.Kind
	// is not ready on ErrorDetail.Engine. Prepare it, then create again.
	DetailImageMissing = "image_missing"
	// DetailEngineNotReady (409 conflict): ErrorDetail.Engine does not answer.
	DetailEngineNotReady = "engine_not_ready"
	// DetailEngineOther (409 conflict): the container of the den is in another engine than the one that
	// ErrorDetail.Engine uses now. Nothing changed.
	DetailEngineOther = "engine_other"
	// DetailManualUpdate (409 conflict): Knoll cannot update this
	// installation itself. ErrorDetail.Command is what to run on that machine.
	DetailManualUpdate = "manual_update"
	// DetailNeedsUpgrade (404 not_found): the node does not have the endpoint;
	// a newer Knoll has it. Clients make this error, nodes do not send it.
	DetailNeedsUpgrade = "needs_upgrade"
	// DetailPortInUse (409 conflict): another program uses the local port of
	// a forward. ErrorDetail.SuggestedPort is a free port.
	DetailPortInUse = "port_in_use"
	// DetailMissingPermission (403 forbidden): the caller lacks the action
	// ErrorDetail.Permission.
	DetailMissingPermission = "missing_permission"
	// DetailNoUDPRelay (409 conflict): the den has no perl or python3.
	DetailNoUDPRelay = "no_udp_relay"
	// DetailRangeFull (409 conflict): no free relay port in the range.
	DetailRangeFull = "range_full"
	// DetailModeOff (403 forbidden): the relay operator turned the mode off.
	DetailModeOff = "mode_off"
	// DetailLimit (429 too many requests): a team entrance limit stopped traffic.
	DetailLimit = "limit"
	// DetailNeedsRelay (400 bad_request): a den without a link clones only to this node.
	DetailNeedsRelay = "needs_relay"
	// DetailOtherTeam (400 bad_request): the clone target node is not in the team of the den.
	DetailOtherTeam = "other_team"
	// DetailChecksum (409 conflict): a clone section differs from what the sender counted.
	DetailChecksum = "checksum"
	// DetailURLNotVouched (409 conflict): the relay does not vouch for the URL that the
	// node dials. It is not the public URL of the relay and not a loopback URL.
	DetailURLNotVouched = "url_not_vouched"
)

// ErrorBody is the JSON error envelope of every API.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail describes one error.
type ErrorDetail struct {
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Detail  string  `json:"detail,omitempty"`  // a Detail* constant
	Kind    DenKind `json:"kind,omitempty"`    // image_missing
	Engine  string  `json:"engine,omitempty"`  // image_missing, engine_not_ready, engine_other
	Command string  `json:"command,omitempty"` // manual_update
	// NeedsToken (manual_update): the node or relay host upgrades from here once it has a GitHub token of
	// its own (Settings, Updates on that machine), or once the hub can send it the release files.
	NeedsToken bool `json:"needs_token,omitempty"`
	// RootSetup (manual_update): the node upgrades from here once its root helper is set up
	// (POST /api/v1/root-helper/setup).
	RootSetup bool `json:"root_setup,omitempty"`
	// SuggestedPort is a free local port (port_in_use).
	SuggestedPort int `json:"suggested_port,omitempty"`
	// Permission is the missing action (missing_permission).
	Permission string `json:"permission,omitempty"`
}
