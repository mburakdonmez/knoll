package runner

import (
	"runtime"
	"strings"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
)

// kindDefaults are the limits of a new den before the cap at the node capacity.
var kindDefaults = map[model.DenKind]model.Resources{
	model.KindDesktop: {CPUs: 2, MemoryMB: 4096},
	model.KindShell:   {CPUs: 1, MemoryMB: 2048},
}

// engineCapacity is the CPUs and memory the engine offers. A value the engine
// does not give is 0.
func engineCapacity(info backend.EngineInfo) model.Capacity {
	return model.Capacity{CPUs: info.NCPU, MemoryMB: int(info.MemoryBytes >> 20)}
}

// defaultResources is the default of kind, capped at the capacity c.
func defaultResources(kind model.DenKind, c model.Capacity) model.Resources {
	d := kindDefaults[kind]
	if c.CPUs > 0 {
		d.CPUs = min(d.CPUs, float64(c.CPUs))
	}
	if c.MemoryMB > 0 {
		d.MemoryMB = min(d.MemoryMB, c.MemoryMB)
	}
	return d
}

// nodeCapacity adds the free disk to the engine capacity: at the engine data
// root when the engine runs on this machine, else at the Knoll home.
func (r *Runner) nodeCapacity(info backend.EngineInfo, endpoint string) model.Capacity {
	c := engineCapacity(info)
	path := r.cfg.Home
	if engineLocal(info, endpoint) {
		path = info.RootDir
	}
	c.DiskFreeMB = int(hostinfo.DiskFree(path) >> 20)
	return c
}

// engineLocal reports whether the engine data root is a path on this machine.
func engineLocal(info backend.EngineInfo, endpoint string) bool {
	return runtime.GOOS == "linux" && info.OS == "linux" && !info.DockerDesktop &&
		info.RootDir != "" && strings.HasPrefix(endpoint, "unix://")
}
