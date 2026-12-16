package model

// Den clone contract (docs/ARCHITECTURE.md): a copy with a new id; the source never changes.

// CloneGrantHeader carries the clone id that the relay granted. A node takes
// POST /api/v1/dens/{id}/clone to another node, and every
// /api/v1/clones/{cid}... call, only through a link with this header.
const CloneGrantHeader = "X-Knoll-Clone-Grant"

// CloneRequest.RootFS values.
const (
	RootFSKeep = "keep" // copy the writable layer (files outside the volumes) as a commit image
	RootFSDrop = "drop" // start from the base image; only /home/knoll is copied
)

// DenClone.Role values.
const (
	CloneRoleSource = "source" // the den is being copied for a clone
	CloneRoleTarget = "target" // the clone, while its job runs
)

// Section names of PUT /api/v1/clones/{cid}/sections/{name}, sent in this order.
const (
	CloneSectionRootFS = "rootfs" // docker save of the commit image (RootFSKeep only)
	CloneSectionHome   = "home"   // tar of /home/knoll (only with a home volume)
)

// CloneState.State values.
const (
	CloneStateReceiving = "receiving"
	CloneStateFinished  = "finished"
)

// CloneProblem.Code values: the blockers of a clone plan. The 400 and 409
// answers of a clone call use the same strings as ErrorDetail.Detail.
const (
	CloneProblemState           = "state"                // the source is creating, being copied, or its container is gone
	CloneProblemNeedsRelay      = DetailNeedsRelay       // a local den (no link) to another node
	CloneProblemOtherTeam       = DetailOtherTeam        // the target node is not in the team of the den
	CloneProblemNeedsUpgrade    = DetailNeedsUpgrade     // a node, or the relay for another node, lacks the clone feature
	CloneProblemEngineNotReady  = DetailEngineNotReady   // the target engine is not ready (Engine set)
	CloneProblemIsolation       = "isolation"            // the target engine cannot run the isolation
	CloneProblemArchMismatch    = "arch_mismatch"        // RootFSKeep and the image arch is not the target engine arch
	CloneProblemImageMissing    = DetailImageMissing     // RootFSDrop and no knoll image of Kind on Engine
	CloneProblemResources       = "resources"            // the resources do not fit the target engine
	CloneProblemDisk            = "disk"                 // not enough free disk on the target (or source) engine
	CloneProblemNameTaken       = "name_taken"           // the requested name exists on the target node
	CloneProblemSecretFiles     = "secret_files_pending" // secret files that a stop has not removed yet
	CloneProblemNothingToClone  = "nothing_to_clone"     // RootFSDrop and no home volume
	CloneProblemLiveUnsupported = "live_unsupported"     // Live and the runtime cannot pause the den
	CloneProblemQuota           = ErrQuotaExceeded       // the team has no free den slot
	// CloneProblemTemporary: the source has DeleteOnStop, so it is copied live, and a live copy is not possible.
	CloneProblemTemporary = "temporary"
)

// CloneProblem.Code values of the warnings of a clone plan. ui/src/api/types.ts
// (CloneWarningCode) mirrors them.
const (
	CloneWarnDowntime  = "downtime"     // a stop copy: the source stops for DowntimeSec
	CloneWarnLive      = "live"         // a live copy: files in /home/knoll can change during the copy
	CloneWarnNotCopied = "not_copied"   // no forwards, entrances, routes or secrets; port settings are copied
	CloneWarnDrop      = "root_fs_drop" // RootFSDrop: files outside /home/knoll are not copied
	CloneWarnRecording = "recording"    // a desktop clone on an engine without the desktop image cannot record
	CloneWarnTemporary = "temporary"    // the source has DeleteOnStop: a stop would delete it, so the copy is live
)

// CloneRequest is the body of POST /api/v1/dens/{id}/clone.
type CloneRequest struct {
	// Node is "" or the relay id of this node for this node, else the relay
	// node id of the target (same team).
	Node string `json:"node,omitempty"`
	// Engine "": on the same node the source engine, on another node its default engine.
	Engine string `json:"engine,omitempty"`
	// Isolation "": the source isolation when the target engine has it, else its default. On another node only runsc stays.
	Isolation string `json:"isolation,omitempty"`
	// Name "": <name>-copy, then <name>-copy-2, -3, ... cut to fit ValidName.
	Name string `json:"name,omitempty"`
	// Resources: zero fields keep the source value.
	Resources Resources `json:"resources,omitzero"`
	// RootFS is RootFSKeep (default when empty) or RootFSDrop.
	RootFS string `json:"root_fs,omitempty"`
	// Live copies a running source without a stop. Files in /home/knoll can
	// change during the copy.
	Live bool `json:"live,omitempty"`
	// DeleteOnStop gives the clone "delete when stopped" (node feature
	// delete_on_stop). The clone never inherits it from the source.
	DeleteOnStop bool `json:"delete_on_stop,omitempty"`
}

// CloneResponse is the 202 answer of POST /api/v1/dens/{id}/clone.
type CloneResponse struct {
	Job Job `json:"job"` // JobDenClone on the source node
	// Clone is the clone record in state creating. On another node it has
	// only id and name until the target node prepared it.
	Clone Den `json:"clone"`
}

// DenClone is Den.Clone: the den takes part in a running clone job.
type DenClone struct {
	Role  string `json:"role"`             // CloneRoleSource or CloneRoleTarget
	JobID string `json:"job_id,omitempty"` // the job on the source node
	Peer  string `json:"peer"`             // the other den id
	Node  string `json:"node,omitempty"`   // the other node (relay id), when it is another node
}

// CloneSource is GET /api/v1/dens/{id}/clone/source: what a clone of the
// den would copy. Sizes are raw bytes.
type CloneSource struct {
	Den         Den    `json:"den"`
	LinkScoped  bool   `json:"link_scoped"` // created through a link: it can go to other nodes of the team
	Arch        string `json:"arch"`        // of the container image
	HomeVolume  bool   `json:"home_volume"` // the container mounts knoll-<id>-home
	RootFSBytes int64  `json:"rootfs_bytes"`
	ImageBytes  int64  `json:"image_bytes"`
	HomeBytes   int64  `json:"home_bytes"` // -1: unknown
	Ports       []Port `json:"ports"`
	SecretFiles int    `json:"secret_files"` // secret files not yet removed
}

// CloneCheckRequest is the body of POST /api/v1/clones/check on the target node.
type CloneCheckRequest struct {
	Source  CloneSource  `json:"source"`
	Request CloneRequest `json:"request"`
}

// CloneProblem is a blocker or a warning of a ClonePlan.
type CloneProblem struct {
	Code    string  `json:"code"` // a CloneProblem* constant
	Message string  `json:"message"`
	Kind    DenKind `json:"kind,omitempty"`   // image_missing
	Engine  string  `json:"engine,omitempty"` // image_missing, engine_not_ready
}

// ClonePlan is the answer of POST /api/v1/clones/check. The check advises;
// POST /api/v1/dens/{id}/clone checks again and decides.
type ClonePlan struct {
	Engine        string         `json:"engine"`
	Isolation     string         `json:"isolation"`
	Name          string         `json:"name"`
	TransferBytes int64          `json:"transfer_bytes"`
	DowntimeSec   int            `json:"downtime_sec"` // 0: the source does not stop
	Steps         []string       `json:"steps"`
	Blockers      []CloneProblem `json:"blockers"`
	Warnings      []CloneProblem `json:"warnings"`
}

// CloneManifest is the body of POST /api/v1/clones (relay to the target node):
// the target node prepares the clone record from it.
type CloneManifest struct {
	CloneID    string `json:"clone_id"`
	Source     string `json:"source"` // source den id, for the log
	SourceNode string `json:"source_node"`
	// Isolation is the isolation the user asked for ("" or auto: none); the relay sets it from the clone request.
	Isolation string `json:"isolation,omitempty"`
	// Den has name, kind, image (base ref), engine, the isolation of the
	// source, resources, display and labels.
	Den        Den               `json:"den"`
	Managed    bool              `json:"managed"`
	Env        map[string]string `json:"env,omitempty"`
	HomeVolume bool              `json:"home_volume"`
	RootFS     string            `json:"root_fs"`
	ImageRef   string            `json:"image_ref,omitempty"` // RootFSKeep: the commit ref that the rootfs section loads
	Arch       string            `json:"arch"`
	Ports      []Port            `json:"ports"`
	Activity   *ActivitySettings `json:"activity,omitempty"`
	Bytes      map[string]int64  `json:"bytes"` // expected raw bytes per section
}

// CloneSection is the answer of PUT /api/v1/clones/{cid}/sections/{name}:
// the raw (decoded) bytes and their SHA-256 (hex).
type CloneSection struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// CloneFinish is the body of POST /api/v1/clones/{cid}/finish: the sections
// as the sender counted them. A mismatch answers 409 conflict, detail checksum.
type CloneFinish struct {
	Sections []CloneSection `json:"sections"`
}

// CloneState is GET /api/v1/clones/{cid}.
type CloneState struct {
	ID    string `json:"id"`
	State string `json:"state"` // CloneStateReceiving or CloneStateFinished
}
