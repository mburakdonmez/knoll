// Package backend defines how the runner talks to an isolation engine.
// The first implementation is internal/backend/docker. A VM backend
// (firecracker, qemu) implements the same interface with a guest agent.
package backend

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"syscall"
	"time"
)

// Errors a backend returns. Implementations wrap them, test with errors.Is.
var (
	ErrNotFound    = errors.New("not found")
	ErrNotRunning  = errors.New("not running")
	ErrIsDirectory = errors.New("is a directory")
	ErrConflict    = errors.New("conflict")
	ErrUnavailable = errors.New("engine unavailable")
	// ErrRefused: nothing accepts connections on a container port.
	ErrRefused = errors.New("connection refused")
	// ErrNoRelay: the container image has no program to relay a port with.
	ErrNoRelay = errors.New("no relay program in the image")
	// ErrNoUDPRelay: the container image has no perl or python3 for UDP.
	ErrNoUDPRelay = errors.New("no UDP relay program in the image")
	// ErrAddrInUse: a listener cannot bind its address in the container.
	ErrAddrInUse = errors.New("address already in use")
	// ErrNoSocket and ErrAway: the engine did not take the call (see Proof).
	ErrNoSocket = errors.New("no such socket")
	ErrAway     = errors.New("the engine refused or closed the connection")
)

// Proof tells what the error of a connection to an engine proves: ErrNoSocket, ErrAway (connection refused, permission
// denied, or closed without an answer), or nil. Every other error, also a time limit, a reset or an HTTP error, proves
// nothing about the engine.
func Proof(err error) error {
	const wsaRefused = syscall.Errno(10061) // WSAECONNREFUSED of Windows, which syscall.ECONNREFUSED does not match
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrNoSocket
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, wsaRefused), errors.Is(err, fs.ErrPermission), errors.Is(err, io.EOF):
		return ErrAway
	}
	return nil
}

type provenError struct {
	error
	proof error
}

func (e provenError) Unwrap() []error { return []error{e.error, e.proof} }

// WithProof is err, which also wraps proof (nil: nothing is proven).
func WithProof(err, proof error) error {
	if proof == nil {
		return err
	}
	return provenError{err, proof}
}

// Labels every den container carries.
const (
	LabelManaged = "knoll.managed"
	LabelDen     = "knoll.den"
	LabelNode    = "knoll.node"
	LabelKind    = "knoll.kind"
	LabelName    = "knoll.name"
	// LabelLink is the node link a den was created through (none: local).
	LabelLink = "knoll.link"
	// LabelDeleteOnStop is "true" on the container of a den created with
	// delete_on_stop. A label cannot change later: the restart policy
	// (Container.RestartPolicy, changed with SetRestart) tells the current value.
	LabelDeleteOnStop = "knoll.delete-on-stop"
)

// Backend runs dens. Methods that take a container id return an error
// wrapping ErrNotFound when the container does not exist.
type Backend interface {
	// Name is the backend name shown in NodeInfo, for example "docker".
	Name() string
	Info(ctx context.Context) (EngineInfo, error)

	ImageExists(ctx context.Context, ref string) (bool, error)
	// ListImages lists the images of a repository, for example "knoll/desktop".
	ListImages(ctx context.Context, repository string) ([]Image, error)
	// RemoveImage removes the tag ref and the image when no other tag has it.
	// It never forces: an image a container uses fails with ErrConflict.
	RemoveImage(ctx context.Context, ref string) error
	// AllImages lists every image of the engine, untagged build layers
	// included. Tags holds every repository:tag of the image.
	AllImages(ctx context.Context) ([]Image, error)
	// RemoveImageID removes an image by id. It never forces: an image a
	// container uses, or one with child images, fails with ErrConflict.
	RemoveImageID(ctx context.Context, id string) error
	// TagImage gives the image source (a ref or an id) the tag ref; ref moves when another image has it.
	TagImage(ctx context.Context, source, ref string) error
	PullImage(ctx context.Context, ref string, progress func(ImageProgress)) error
	// BuildImage builds ref from a tar build context with the Dockerfile at its root.
	BuildImage(ctx context.Context, ref string, buildContext io.Reader, progress func(ImageProgress)) error
	// LoadImage loads a "docker save" archive (plain or compressed) into the engine.
	LoadImage(ctx context.Context, archive io.Reader, progress func(ImageProgress)) error

	// Create makes a container that does not run. An error wraps ErrUnavailable, or ctx ended, when the engine did not
	// answer the call: it can still make the container. Any other error is the refusal of the engine.
	Create(ctx context.Context, spec Spec) (id string, err error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, grace time.Duration) error
	Remove(ctx context.Context, id string) error
	// SetRestart changes whether the engine restarts the container when its
	// main process ends and when the engine starts again (Spec.NoRestart).
	SetRestart(ctx context.Context, id string, restart bool) error
	Inspect(ctx context.Context, id string) (Container, error)
	// List returns the containers that carry every given label.
	List(ctx context.Context, labels map[string]string) ([]Container, error)
	// RemoveVolumes removes the volumes that carry every given label.
	RemoveVolumes(ctx context.Context, labels map[string]string) error

	Exec(ctx context.Context, id string, opts ExecOptions) (ExecResult, error)
	PTY(ctx context.Context, id string, opts PTYOptions) (PTY, error)
	// Dial connects to a TCP port of a running container.
	Dial(ctx context.Context, id string, port int) (net.Conn, error)
	// Forward connects to a TCP port from inside a running container (loopback
	// listeners too); ErrRefused when nothing listens there.
	Forward(ctx context.Context, id string, port int) (Conn, error)
	// ForwardUDP connects a datagram flow to a UDP port from inside a
	// running container (127.0.0.1, then ::1 after a refusal).
	ForwardUDP(ctx context.Context, id string, port int) (DatagramConn, error)
	// Listen starts a listener program in a running container (den
	// entrances). ErrAddrInUse when the address is taken, ErrNoRelay when
	// the image has no perl or python3.
	Listen(ctx context.Context, id string, spec ListenSpec) (Listener, error)
	// ForwardUnix connects to a unix socket path inside a running container
	// (the handoff socket of a Listener).
	ForwardUnix(ctx context.Context, id, path string) (Conn, error)
	// Stream starts a program in a running container and waits for its status line. It returns the line without
	// the prefix. The program runs on only after a status "ok <pid> ...": then Conn is its stdin and stdout, and
	// Close ends it. For every other status Conn is nil.
	Stream(ctx context.Context, id string, opts StreamOptions) (Conn, string, error)
	// Logs returns the last tail lines of the container output as plain text.
	Logs(ctx context.Context, id string, tail int) (io.ReadCloser, error)

	// Stats reads one sample of the resource use of a running container.
	// It does not wait for a second sample: the caller keeps the previous one.
	Stats(ctx context.Context, id string) (ContainerStats, error)
	// DiskUsage reads the bytes the engine uses on disk (docker system df):
	// the writable layer of each container, each image and each volume.
	DiskUsage(ctx context.Context) (DiskUsage, error)

	// Commit makes image ref from the container, writable layer and deletes included, with
	// Dockerfile changes ("ENV K=", "LABEL k=v"); pause freezes a running container. It returns the image id.
	Commit(ctx context.Context, containerID, ref string, changes []string, pause bool) (string, error)
	// SaveImage streams a plain "docker save" archive of ref.
	SaveImage(ctx context.Context, ref string) (io.ReadCloser, error)
	// InspectImage reads one image by ref or id; Arch is filled only here.
	InspectImage(ctx context.Context, ref string) (Image, error)
	// CopyFrom streams a tar of path; entries start with its base name ("knoll/..." for /home/knoll).
	CopyFrom(ctx context.Context, containerID, path string) (io.ReadCloser, error)
	// CopyTo extracts tar into dir, volumes included, keeping each entry's uid and gid; the container may be only created.
	CopyTo(ctx context.Context, containerID, dir string, tar io.Reader) error

	Close() error
}

// ContainerStats is one sample of the resource use of a container. The
// counters (CPU, network, block IO) count from the start of the container.
type ContainerStats struct {
	Read       time.Time // time of the sample, on the engine clock
	CPUTotal   uint64    // CPU time used, in nanoseconds
	OnlineCPUs int
	// Memory: the usage, the inactive file cache in it, and the limit (bytes).
	MemUsage        int64
	MemInactiveFile int64
	MemLimit        int64
	NetRx, NetTx    int64 // bytes, summed over the interfaces
	BlockRead       int64 // bytes
	BlockWrite      int64
	PIDs            int
}

// WorkingSet is the memory in use: the usage minus the inactive file cache
// (the value of docker stats).
func (s ContainerStats) WorkingSet() int64 {
	if s.MemInactiveFile > 0 && s.MemInactiveFile < s.MemUsage {
		return s.MemUsage - s.MemInactiveFile
	}
	return s.MemUsage
}

// DiskUsage is the disk use of an engine, in bytes.
type DiskUsage struct {
	Images      int64            // docker system df: all images
	Containers  int64            // docker system df: all writable layers
	Volumes     int64            // docker system df: all volumes
	ContainerRW map[string]int64 // container id -> writable layer
	ImageSize   map[string]int64 // image id -> size
	VolumeSize  map[string]int64 // volume name -> size; missing when the engine does not tell
}

// Image is one image of the engine.
type Image struct {
	ID      string
	Tags    []string // repository:tag references
	Size    int64    // bytes on the engine
	Created time.Time
	Arch    string // GOARCH style; only filled by InspectImage
}

// ImageProgress is one progress message of a pull, build or load. Build
// output lines come with an empty ID ("Step 3/9 : RUN ..."); layer messages
// carry the layer ID and, while bytes move, Current and Total.
type ImageProgress struct {
	ID      string
	Status  string
	Current int64
	Total   int64
}

// EngineInfo describes the engine behind a backend.
type EngineInfo struct {
	Engine         string   // human readable, for example "docker 29.3.1 (Docker Desktop)"
	OS             string   // GOOS style, of the engine
	Arch           string   // GOARCH style, of the engine
	Runtimes       []string // OCI runtimes the engine offers
	DefaultRuntime string
	DockerDesktop  bool
	// Facts for the gVisor drivers: docker info OperatingSystem, Name, KernelVersion and Labels, and rootless mode.
	OperatingSystem string
	Name            string
	KernelVersion   string
	Labels          []string
	Rootless        bool
	NCPU            int
	MemoryBytes     int64
	RootDir         string // data root of the engine, a path on the engine machine
	// Identity names the engine and its set of containers, as an opaque string. It stays the same after a
	// restart, an update or a change of the endpoint. "": the engine has none. Podman gives another one at each call.
	Identity string
}

// HasRuntime reports whether the engine offers runtime name.
func (e EngineInfo) HasRuntime(name string) bool {
	for _, r := range e.Runtimes {
		if r == name {
			return true
		}
	}
	return false
}

// Spec describes a container to create.
type Spec struct {
	Name          string
	Hostname      string
	Image         string
	Entrypoint    []string // nil keeps the image default
	Cmd           []string // nil keeps the image default
	Init          bool     // run an init process as PID 1 that reaps zombies
	Env           map[string]string
	Labels        map[string]string
	Runtime       string // empty uses the engine default
	CPUs          float64
	MemoryBytes   int64
	ShmSizeBytes  int64
	LoopbackPorts []int // TCP ports published on 127.0.0.1 with a random host port
	// Volumes are persistent directories, created on first use with the Spec labels.
	Volumes []Volume
	// Helper is a container of Knoll itself: no network, never restarted.
	Helper bool
	// NoRestart: the engine never restarts the container, also not when its
	// main process ends or the engine starts again (a den deleted when it stops).
	NoRestart bool
	// Tmpfs mounts memory file systems: path → mount options, for example
	// "rw,nosuid,nodev,noexec,size=16m,mode=0755".
	Tmpfs map[string]string
}

// Volume mounts a named persistent volume at Target.
type Volume struct {
	Name   string
	Target string
	// NoCopy: a new volume stays empty; the engine does not copy the image
	// files at Target into it.
	NoCopy bool
}

// Container is the engine view of one container.
type Container struct {
	ID        string
	Name      string
	Image     string
	ImageID   string // id of the image; empty when the engine does not say
	Labels    map[string]string
	Env       map[string]string // only filled by Inspect
	Runtime   string            // only filled by Inspect
	Running   bool
	Status    string // engine state: created, running, exited, ...
	ExitCode  int
	OOMKilled bool
	Error     string
	CreatedAt time.Time
	StartedAt time.Time // last start, on the engine clock; only filled by Inspect
	Volumes   []string  // names of the mounted named volumes; only filled by Inspect
	// RestartPolicy is the restart policy: "no", "unless-stopped", ... Only
	// filled by Inspect; empty when the engine does not tell.
	RestartPolicy string
}

// ExecOptions runs one process in a container.
type ExecOptions struct {
	Cmd     []string
	User    string
	Workdir string
	Env     map[string]string
	Stdin   io.Reader // nil: no stdin
	Stdout  io.Writer // nil: discarded
	Stderr  io.Writer // nil: discarded
	// Timeout kills the process after this long (0: none). The result then has TimedOut set.
	Timeout time.Duration
}

// ExecResult is the outcome of an exec.
type ExecResult struct {
	ExitCode int
	TimedOut bool
}

// StreamOptions runs a program for Backend.Stream.
type StreamOptions struct {
	Name   string // for errors, for example "sound helper"
	Cmd    []string
	User   string
	Prefix string // the first line on stderr with this prefix is the status line
}

// PTYOptions starts an interactive process on a pseudo terminal.
type PTYOptions struct {
	Cmd     []string
	User    string
	Workdir string
	Env     map[string]string
	Cols    int
	Rows    int
}

// PTY is an interactive process. Read returns terminal output, Write sends input.
// Close ends the session; the process gets a hangup.
type PTY interface {
	io.ReadWriteCloser
	Resize(ctx context.Context, cols, rows int) error
}

// Conn is a byte stream to a container port. CloseWrite sends EOF to the
// port and keeps reading. Read returns io.EOF when the port side closes.
type Conn interface {
	net.Conn
	CloseWrite() error
}

// MaxDatagram is the largest UDP payload a flow carries (65535 - 8 - 20).
const MaxDatagram = 65507

// DatagramConn is one UDP flow into a container: each call moves one datagram.
type DatagramConn interface {
	// ReadDatagram reads one datagram; p must hold MaxDatagram bytes.
	ReadDatagram(p []byte) (int, error)
	WriteDatagram(p []byte) error
	Close() error
}

// ListenSpec is a listener of a den entrance in a container.
type ListenSpec struct {
	ID       string // entrance id: names the handoff folder
	Bind     string // address in the container, for example 127.0.0.1 or 0.0.0.0
	Port     int
	Protocol string // tcp | udp
}

// Frame types of a UDP Listener.
const (
	FlowOpen   byte = 1 // listener → node: a new flow, payload "<host> <port>"
	FlowData   byte = 2 // both ways: one datagram of the flow
	FlowForget byte = 3 // node → listener: forget the flow
)

// Listener is a listener program in a container. TCP listeners hand each
// accepted connection n to a unix socket at Path(n): connect to it with
// ForwardUnix within 30 s. UDP listeners carry flows. Accept and ReadFlow
// fail when the program ends; Close ends it and its children.
type Listener interface {
	// Accept waits for the next TCP connection: its number and peer "host port".
	Accept() (n int, peer string, err error)
	// Path is the handoff socket of connection n.
	Path(n int) string
	// ReadFlow reads the next UDP frame: open is the peer "host port" of a
	// new flow (data is nil), else data is one datagram of the flow.
	ReadFlow() (flow uint32, data []byte, open string, err error)
	// WriteFlow sends a datagram (FlowData) or forgets a flow (FlowForget).
	WriteFlow(flow uint32, typ byte, data []byte) error
	Close() error
}
