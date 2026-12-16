package model

import "time"

// Kinds of an UpgradeAllTarget.
const (
	UpgradeAllNode  = "node"  // a node of a profile: POST /api/v1/nodes/{ref}/api/v1/upgrade
	UpgradeAllRelay = "relay" // the relay host of a profile: POST /api/v1/profiles/{name}/relay/api/v1/admin/upgrade
	UpgradeAllLocal = "local" // this machine: POST /api/v1/updates/apply
)

// States of an UpgradeAllTarget. A plan has only pending and skipped targets.
const (
	UpgradeAllPending  = "pending"
	UpgradeAllRunning  = "running"
	UpgradeAllDone     = "done"
	UpgradeAllSkipped  = "skipped"
	UpgradeAllFailed   = "failed"
	UpgradeAllCanceled = "canceled"
)

// States of an UpgradeAll run.
const (
	UpgradeAllRunRunning  = "running"
	UpgradeAllRunDone     = "done"
	UpgradeAllRunCanceled = "canceled"
)

// UpgradeAllTarget is one Knoll of an upgrade of all: a node, a relay host or this machine.
type UpgradeAllTarget struct {
	ID   string `json:"id"` // "node:<node id>", "relay:<relay URL>" or "local"
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Ref (node): the node ref on the hub. Profile (relay): the profile of the relay operator.
	Ref     string `json:"ref,omitempty"`
	Profile string `json:"profile,omitempty"`
	// Node (relay): the name of the node that runs in the relay process. It upgrades with the relay.
	Node string `json:"node,omitempty"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"` // the newest version that the hub or the target knows
	// RestartsRelay: the upgrade restarts a relay, and every node and user of it loses the relay for a few seconds.
	RestartsRelay bool   `json:"restarts_relay,omitempty"`
	State         string `json:"state"`
	// Reason: why a target is skipped, or the error of a failed target.
	Reason string `json:"reason,omitempty"`
	// Job: the app_update job of a node, or the update run of a relay host.
	Job      string    `json:"job,omitempty"`
	Progress *Progress `json:"progress,omitempty"`
}

// UpgradeAll is GET /api/v1/updates/all/plan (State "") and a run of POST /api/v1/updates/all. The targets are in
// the order of the run: the nodes (three at a time), then the relay hosts and the nodes that restart a relay (one
// at a time), then this machine, which restarts the app.
type UpgradeAll struct {
	Targets   []UpgradeAllTarget `json:"targets"`
	State     string             `json:"state,omitempty"`
	StartedAt *time.Time         `json:"started_at,omitempty"`
	EndedAt   *time.Time         `json:"ended_at,omitempty"`
}

// UpgradeAllRequest is POST /api/v1/updates/all (Confirm) and POST /api/v1/updates/all/retry (ID).
type UpgradeAllRequest struct {
	Confirm bool   `json:"confirm,omitempty"`
	ID      string `json:"id,omitempty"`
}
