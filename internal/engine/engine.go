// Package engine is the builtin engine: Docker Engine with gVisor (runsc), run
// by Knoll (Lima VM on macOS, system service on Linux, WSL2 distribution on Windows).
package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Manager controls one builtin engine.
type Manager interface {
	// Info reports the status. It never waits for long work.
	Info(ctx context.Context) model.Engine
	// Do runs an action. Long actions (install, start, use, stop, remove)
	// return at once and run in the background; Info reports their progress.
	Do(ctx context.Context, req model.EngineActionRequest) error
	// DockerHost is the Docker endpoint while the engine runs.
	DockerHost(ctx context.Context) (string, error)
}

// TLSProvider is implemented by managers whose Docker endpoint needs mutual
// TLS (Windows). TLSDir has ca.pem, cert.pem and key.pem (the DOCKER_CERT_PATH
// layout), or is "" when the endpoint needs no TLS.
type TLSProvider interface {
	TLSDir() string
}

// Errors of Do and DockerHost. Test with errors.Is.
var (
	ErrConflict   = errors.New("not allowed now")
	ErrBadRequest = errors.New("bad request")
	ErrNotRunning = errors.New("the built-in engine is not running")
	// ErrBusy: the engine does not run, because an action of Knoll starts, stops or updates it now. It is an
	// ErrNotRunning that ends soon.
	ErrBusy = fmt.Errorf("%w, because Knoll starts or stops it now", ErrNotRunning)
	// ErrNoAnswer: the engine does not answer, and nothing proves that it is stopped (backend.Proof).
	ErrNoAnswer = errors.New("the built-in engine does not answer")
)

// Options configure a builtin engine. Zero values take the defaults. Tests
// and the enginectl tool use other names so that they never collide with a
// real install on the same machine.
type Options struct {
	Home string // $KNOLL_HOME; data goes to Home/engine
	// Name of the Linux system service and socket (/run/<Name>.sock), of the
	// WSL distribution, and of the directories on the Linux host or guest.
	Name string
	// Instance is the Lima instance name (macOS).
	Instance string
	// Subnet is the /16 for the engine's bridge and networks (Linux, WSL).
	Subnet string
	// Bridge is the name of the default bridge (Linux, WSL).
	Bridge string
	// Group may use the Docker socket (Linux).
	Group string
	// Port is the TCP port of the Docker API on Windows (0: 23750).
	Port int
}

// Defaults.
const (
	DefaultName     = "knoll-engine"
	DefaultInstance = "knoll"
	DefaultSubnet   = "10.213.0.0/16"
	DefaultBridge   = "knoll0"
	DefaultGroup    = "knoll"
	DefaultPort     = 23750

	DefaultCPUs     = 4
	DefaultMemoryMB = 4096
	DefaultDiskGB   = 40
)

func (o Options) withDefaults() Options {
	if o.Name == "" {
		o.Name = DefaultName
	}
	if o.Instance == "" {
		o.Instance = DefaultInstance
	}
	if o.Subnet == "" {
		o.Subnet = DefaultSubnet
	}
	if o.Bridge == "" {
		o.Bridge = DefaultBridge
	}
	if o.Group == "" {
		o.Group = DefaultGroup
	}
	if o.Port == 0 {
		o.Port = DefaultPort
	}
	return o
}

// dir is $KNOLL_HOME/engine.
func (o Options) dir() string { return filepath.Join(o.Home, "engine") }

// NewBuiltin returns the builtin engine of this OS with the default names.
func NewBuiltin(home string) Manager { return New(Options{Home: home}) }

// New returns the builtin engine of this OS. On an OS without one, Info
// reports status "unsupported".
func New(o Options) Manager {
	o = o.withDefaults()
	return newBuiltin(newPlatform(o))
}

// Info texts shared by every OS.
const (
	engineName        = "Built-in (gVisor)"
	engineDescription = "Docker Engine with gVisor, run by Knoll."
)

var engineRuntimes = []string{"runsc", "runc"}

// req is a requirement. met is nil when the node cannot tell.
func req(kind, label string, met *bool) model.Requirement {
	return model.Requirement{Kind: kind, Label: label, Met: met}
}

// diskReq is a free-disk requirement of mb at the capacity c.
func diskReq(mb int, c model.Capacity) model.Requirement {
	label := fmt.Sprintf("%d MB free", mb)
	if mb >= 1024 {
		label = fmt.Sprintf("%d GB free", mb/1024)
	}
	var met *bool
	if c.DiskFreeMB > 0 {
		met = new(c.DiskFreeMB >= mb)
	}
	return req(model.RequirementDisk, label, met)
}

// actionHelp is a help button that runs an action of the builtin engine.
func actionHelp(label, action string) model.HelpItem {
	return model.HelpItem{Kind: model.HelpAction, Label: label, Engine: model.EngineBuiltin, Action: action}
}

func commandHelp(label, command string) model.HelpItem {
	return model.HelpItem{Kind: model.HelpCommand, Label: label, Command: command}
}

func defaultResources() model.EngineResources {
	return model.EngineResources{CPUs: DefaultCPUs, MemoryMB: DefaultMemoryMB, DiskGB: DefaultDiskGB}
}

// mergeResources fills zero fields of r from base.
func mergeResources(base model.EngineResources, r *model.EngineResources) model.EngineResources {
	if r == nil {
		return base
	}
	if r.CPUs > 0 {
		base.CPUs = r.CPUs
	}
	if r.MemoryMB > 0 {
		base.MemoryMB = r.MemoryMB
	}
	if r.DiskGB > 0 {
		base.DiskGB = r.DiskGB
	}
	return base
}
