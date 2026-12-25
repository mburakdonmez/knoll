package model

import "time"

// Metric keys. MetricNote.Metric and the UI tiles use them.
const (
	MetricCPU     = "cpu"
	MetricMemory  = "memory"
	MetricNetwork = "network"
	MetricBlockIO = "block_io"
	MetricPIDs    = "pids"
	MetricDisk    = "disk"
	MetricHostCPU = "host_cpu" // node only
	MetricEngine  = "engine"   // node only: CPU and memory of the engine processes
)

// MetricNote tells how a metric differs on this den or node, or why it is
// missing. The node writes the text, so every client shows the same words.
type MetricNote struct {
	Metric string `json:"metric"` // a Metric* key
	// Missing is true when the metric has no value here (the tile shows "—").
	Missing bool   `json:"missing,omitempty"`
	Text    string `json:"text"`
}

// DenUsage is the latest sample of one den: GET /api/v1/metrics/current
// of a node, and an entry of the hub list. The node measures it from the
// engine, without code in the den.
type DenUsage struct {
	DenID     string   `json:"den_id"`
	Name      string   `json:"name"`
	Kind      DenKind  `json:"kind"`
	Engine    string   `json:"engine"`
	Isolation string   `json:"isolation"`
	State     DenState `json:"state"`
	// At is the time of the sample. Zero: no sample yet (a den that does not run).
	At time.Time `json:"at"`
	// CPU is the CPU time used, in cores, averaged since the last sample.
	CPU float64 `json:"cpu"`
	// CPULimit is the CPU limit in cores. 0: no limit (NodeCPUs applies).
	CPULimit float64 `json:"cpu_limit"`
	NodeCPUs int     `json:"node_cpus"` // CPUs of the engine of the den
	// Memory is the working set in bytes: the usage minus the inactive file cache.
	Memory      int64 `json:"memory"`
	MemoryLimit int64 `json:"memory_limit"` // bytes; the engine memory when no limit
	// Network bytes since the start of the container, and the rates in bytes per second.
	NetRx     int64   `json:"net_rx"`
	NetTx     int64   `json:"net_tx"`
	NetRxRate float64 `json:"net_rx_rate"`
	NetTxRate float64 `json:"net_tx_rate"`
	// Block IO bytes since the start of the container, and the rates.
	BlockRead      int64   `json:"block_read"`
	BlockWrite     int64   `json:"block_write"`
	BlockReadRate  float64 `json:"block_read_rate"`
	BlockWriteRate float64 `json:"block_write_rate"`
	PIDs           int     `json:"pids"`
	// Disk: the writable layer of the container, the persistent home volume
	// and the image, in bytes. Measured every 5 minutes (DiskAt).
	DiskRW     int64      `json:"disk_rw"`
	DiskHome   int64      `json:"disk_home"`
	DiskImage  int64      `json:"disk_image"`
	DiskAt     *time.Time `json:"disk_at,omitempty"`
	VNCClients int        `json:"vnc_clients"` // open display (VNC) connections through this node
	PortConns  int        `json:"port_conns"`  // open connections of forwarded ports
	// Recording is the CPU (cores) and memory (bytes) of the encoder of a
	// node recording, while one runs.
	RecordingCPU    float64      `json:"recording_cpu,omitempty"`
	RecordingMemory int64        `json:"recording_memory,omitempty"`
	LastActiveAt    *time.Time   `json:"last_active_at,omitempty"`
	Notes           []MetricNote `json:"notes,omitempty"`
}

// Valid is Den.Valid for the den of u.
func (u *DenUsage) Valid() bool { return ValidDenID(u.DenID) && ValidDenName(u.Name) }

// EngineUsage is the share of one engine in NodeUsage.
type EngineUsage struct {
	ID         string  `json:"id"` // docker, builtin
	CPUs       int     `json:"cpus"`
	Memory     int64   `json:"memory"` // bytes the engine has (its VM on macOS and Windows)
	Dens       int     `json:"dens"`
	CPU        float64 `json:"cpu"`         // cores used by its running dens
	MemoryUsed int64   `json:"memory_used"` // working set of its running dens
	DiskFree   int64   `json:"disk_free"`   // bytes free at the data root (see NodeInfo capacity)
	// Images, Containers and Volumes are the bytes of the engine on disk (docker system df).
	Images     int64 `json:"images"`
	Containers int64 `json:"containers"`
	Volumes    int64 `json:"volumes"`
}

// NodeUsage is the latest sample of the node: GET /api/v1/metrics/current.
type NodeUsage struct {
	NodeID string    `json:"node_id"`
	At     time.Time `json:"at"`
	OS     string    `json:"os"` // GOOS of the machine that runs Knoll
	// Host is the machine that runs Knoll.
	CPUs        int     `json:"cpus"`
	CPU         float64 `json:"cpu"` // cores used; see Notes for host_cpu where the OS does not tell
	Load1       float64 `json:"load1"`
	Load5       float64 `json:"load5"`
	Load15      float64 `json:"load15"`
	UptimeSec   int64   `json:"uptime_sec"`
	Memory      int64   `json:"memory"` // bytes in use (total minus available)
	MemoryTotal int64   `json:"memory_total"`
	DiskTotal   int64   `json:"disk_total"` // bytes of the file system of $KNOLL_HOME
	DiskFree    int64   `json:"disk_free"`
	NetRxRate   float64 `json:"net_rx_rate"` // bytes per second, all interfaces but loopback (Linux)
	NetTxRate   float64 `json:"net_tx_rate"`
	// Dens sums the running dens of every engine.
	Dens       int     `json:"dens"`        // running
	DensCPU    float64 `json:"dens_cpu"`    // cores
	DensMemory int64   `json:"dens_memory"` // bytes
	// Engine is the CPU and memory of dockerd, containerd, the shims and
	// runsc on this machine (Linux only, see Notes).
	EngineCPU    float64 `json:"engine_cpu"`
	EngineMemory int64   `json:"engine_memory"`
	// Knoll is the CPU and memory of this Knoll process.
	KnollCPU    float64       `json:"knoll_cpu"`
	KnollMemory int64         `json:"knoll_memory"`
	Engines     []EngineUsage `json:"engines"`
	Notes       []MetricNote  `json:"notes,omitempty"`
}

// MetricsCurrent is GET /api/v1/metrics/current of a node.
type MetricsCurrent struct {
	Node NodeUsage  `json:"node"`
	Dens []DenUsage `json:"dens"`
}

// MetricPoint is one step of a history. Rates and CPU are averages over the
// step, the *Max fields the highest sample in it.
type MetricPoint struct {
	T          time.Time `json:"t"` // start of the step
	CPU        float64   `json:"cpu"`
	CPUMax     float64   `json:"cpu_max"`
	Memory     int64     `json:"memory"`
	MemoryMax  int64     `json:"memory_max"`
	NetRxRate  float64   `json:"net_rx_rate"`
	NetTxRate  float64   `json:"net_tx_rate"`
	BlockRead  float64   `json:"block_read_rate"`
	BlockWrite float64   `json:"block_write_rate"`
	PIDs       int       `json:"pids"`
	Disk       int64     `json:"disk"` // den: rw + home; node: used bytes of the disk
	// Node only.
	Dens int `json:"dens,omitempty"`
}

// MetricHistory is GET /api/v1/metrics/dens/{id} and /api/v1/metrics/node.
type MetricHistory struct {
	DenID  string    `json:"den_id,omitempty"`
	NodeID string    `json:"node_id"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Step   int       `json:"step"` // seconds
	// Limits at the time of the request: cores and bytes (0: none).
	CPULimit    float64       `json:"cpu_limit"`
	MemoryLimit int64         `json:"memory_limit"`
	Points      []MetricPoint `json:"points"`
	Notes       []MetricNote  `json:"notes,omitempty"`
}

// ProcessUsage is one process of GET /api/v1/metrics/dens/{id}/processes,
// read from /proc in the den with exec (no agent).
type ProcessUsage struct {
	PID     int     `json:"pid"`
	User    string  `json:"user"`
	Name    string  `json:"name"`
	Command string  `json:"command"`
	State   string  `json:"state"`
	CPU     float64 `json:"cpu"`    // cores, over about 1 s
	Memory  int64   `json:"memory"` // resident bytes
}

// ProcessList is GET /api/v1/metrics/dens/{id}/processes.
type ProcessList struct {
	At        time.Time      `json:"at"`
	Total     int            `json:"total"`     // processes in the den
	Processes []ProcessUsage `json:"processes"` // by CPU, then memory, at most ?limit= (default 20)
}

// NodeUsageEntry is one node in the hub list GET /api/v1/metrics/current.
type NodeUsageEntry struct {
	Node     NodeUsage `json:"node"`
	NodeRef  string    `json:"node_ref"`
	NodeName string    `json:"node_name"`
	Profile  string    `json:"profile,omitempty"`
	TeamID   string    `json:"team_id,omitempty"`
	TeamName string    `json:"team_name,omitempty"`
	Via      string    `json:"via"`
}

// DenUsageEntry is one den in the hub list GET /api/v1/metrics/current.
type DenUsageEntry struct {
	Usage    DenUsage `json:"usage"`
	NodeRef  string   `json:"node_ref"`
	NodeID   string   `json:"node_id"`
	NodeName string   `json:"node_name"`
	Profile  string   `json:"profile,omitempty"`
	TeamID   string   `json:"team_id,omitempty"`
	TeamName string   `json:"team_name,omitempty"`
	Via      string   `json:"via"`
}

// MetricsListError is a node that GET /api/v1/metrics/current could not read.
type MetricsListError struct {
	NodeRef  string `json:"node_ref"`
	NodeName string `json:"node_name"`
	Error    string `json:"error"`
	// NeedsVersion is set when the node is older than the metrics feature.
	NeedsVersion string `json:"needs_version,omitempty"`
}

// MetricsList is GET /api/v1/metrics/current of a hub or a relay.
type MetricsList struct {
	Nodes  []NodeUsageEntry   `json:"nodes"`
	Dens   []DenUsageEntry    `json:"dens"`
	Errors []MetricsListError `json:"errors"`
}
