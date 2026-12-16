package model

import "time"

// Modes of a local forward.
const (
	// ForwardPersistent forwards are saved in $KNOLL_HOME. The hub starts
	// them again when it starts. Stop keeps them.
	ForwardPersistent = "persistent"
	// ForwardEphemeral forwards end when they stop, when the hub stops, or
	// when their owner process ends.
	ForwardEphemeral = "ephemeral"
)

// States of a local forward.
const (
	ForwardListening = "listening" // the local port accepts connections
	ForwardStopped   = "stopped"   // no local listener
	// ForwardWaiting: the local port is open, but the den does not run
	// or its node does not answer. The hub tries again.
	ForwardWaiting  = "waiting"
	ForwardDisabled = "disabled" // the port is disabled on the node: stopped
	ForwardError    = "error"    // Message says why
)

// Who made a local forward.
const (
	ForwardByUI  = "ui"
	ForwardByCLI = "cli"
	ForwardByMCP = "mcp"
)

// DefaultForwardBind is the local address of a forward without one.
const DefaultForwardBind = "127.0.0.1"

// Forward is a local port of this machine that the local hub forwards to a
// port of a den (GET /api/v1/local/forwards).
type Forward struct {
	ID string `json:"id"`
	// Node is the node ref of the hub, as in /api/v1/nodes/{ref} (not escaped).
	Node       string `json:"node"`
	Den        string `json:"den"` // den id
	DenName    string `json:"den_name,omitempty"`
	RemotePort int    `json:"remote_port"`
	Protocol   string `json:"protocol"` // tcp or udp; "" in old files is tcp
	Bind       string `json:"bind"`     // local address: 127.0.0.1, 0.0.0.0, ...
	LocalPort  int    `json:"local_port"`
	Mode       string `json:"mode"`  // ForwardPersistent or ForwardEphemeral
	State      string `json:"state"` // Forward* state
	// Message says why a forward waits, stopped on its own or failed.
	Message     string `json:"message,omitempty"`
	Connections int    `json:"connections"` // open connections now
	Flows       int    `json:"flows"`       // open UDP flows now
	// IdleTimeoutSec closes an idle UDP flow (0: 60 s).
	IdleTimeoutSec int       `json:"idle_timeout_sec,omitempty"`
	BytesIn        int64     `json:"bytes_in"`   // from the den, since the start of the hub
	BytesOut       int64     `json:"bytes_out"`  // to the den
	CreatedBy      string    `json:"created_by"` // ForwardBy*
	OwnerPID       int       `json:"owner_pid,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// ForwardRequest is the body of POST /api/v1/local/forwards.
type ForwardRequest struct {
	Node       string `json:"node"` // node ref, not escaped
	Den        string `json:"den"`  // den id
	RemotePort int    `json:"remote_port"`
	Protocol   string `json:"protocol,omitempty"` // "" is tcp; udp needs hub feature udp
	// IdleTimeoutSec closes an idle UDP flow (0: 60 s).
	IdleTimeoutSec int `json:"idle_timeout_sec,omitempty"`
	// LocalPort 0 is the remote port when it is free, else the next free port.
	LocalPort int    `json:"local_port,omitempty"`
	Bind      string `json:"bind,omitempty"` // "" is DefaultForwardBind
	Mode      string `json:"mode,omitempty"` // "" is ForwardEphemeral
	CreatedBy string `json:"created_by,omitempty"`
	// OwnerPID ties an ephemeral forward to a process of this machine: the
	// hub removes the forward when that process ends.
	OwnerPID int `json:"owner_pid,omitempty"`
}

// ForwardPatch is the body of PATCH /api/v1/local/forwards/{id}. A nil
// field keeps the value. LocalPort and Bind change only while the forward
// is stopped. Running true starts it, false stops it: a stopped ephemeral
// forward is removed.
type ForwardPatch struct {
	Running   *bool   `json:"running,omitempty"`
	LocalPort *int    `json:"local_port,omitempty"`
	Bind      *string `json:"bind,omitempty"`
	Mode      *string `json:"mode,omitempty"`
	// IdleTimeoutSec is the flow idle timeout of a UDP forward, 0 to 86400 (0: 60).
	// A running forward listens again on the same port: open flows end.
	IdleTimeoutSec *int `json:"idle_timeout_sec,omitempty"`
}
