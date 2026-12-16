package hostinfo

import (
	"bufio"
	"bytes"
	"runtime/metrics"
	"strconv"
	"strings"
	"time"
)

// Usage is one reading of this machine. A value the OS does not give is 0,
// with its OK flag false.
type Usage struct {
	// CPUBusy and CPUTotal are CPU time since the boot, in an OS unit. The
	// share of busy time between two readings is ΔCPUBusy / ΔCPUTotal.
	CPUBusy, CPUTotal float64
	CPUOK             bool
	MemTotal          int64 // bytes
	MemAvailable      int64
	Load1             float64
	Load5             float64
	Load15            float64
	LoadOK            bool
	Uptime            time.Duration
	DiskTotal         int64 // bytes of the file system of the path given to Read
	DiskFree          int64
	// NetRx and NetTx are the bytes since the boot of the physical
	// interfaces (Linux).
	NetRx, NetTx int64
	NetOK        bool
}

// Read reads the usage of this machine; path selects the file system.
func Read(path string) Usage {
	u := readOS()
	free, total := DiskBytes(path)
	u.DiskFree, u.DiskTotal = int64(free), int64(total)
	return u
}

// Process is the CPU time and the resident memory of one or more processes.
type Process struct {
	CPU time.Duration
	RSS int64 // bytes
}

// Self is the usage of this process.
func Self() Process { return selfOS() }

// EngineScanner measures the processes of the container engine on this
// machine (Linux only). It is not safe for concurrent use.
type EngineScanner struct {
	known map[int]bool   // pid -> an engine process
	ticks map[int]uint64 // engine pid -> CPU ticks at the last Read
	at    time.Time
	reads int
}

// Read returns the CPU (cores, averaged since the last Read) and the
// resident memory of the engine processes. ok is false where the OS does not tell.
func (s *EngineScanner) Read(now time.Time) (cpu float64, rss int64, ok bool) { return s.read(now) }

// goMemory is the memory the Go runtime holds from the OS, for the OSes
// where the resident size of a process needs cgo.
func goMemory() int64 {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 || s[1].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return int64(s[0].Value.Uint64() - s[1].Value.Uint64())
}

// parseCPUStat reads the "cpu" line of /proc/stat: busy and total in ticks.
// Guest time is already in user time, so only the first 8 fields count.
func parseCPUStat(data []byte) (busy, total float64, ok bool) {
	line, _, _ := bytes.Cut(data, []byte("\n"))
	f := strings.Fields(string(line))
	if len(f) < 5 || f[0] != "cpu" {
		return 0, 0, false
	}
	var v [8]float64
	for i := 1; i < len(f) && i <= 8; i++ {
		n, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return 0, 0, false
		}
		v[i-1] = n
	}
	for _, n := range v {
		total += n
	}
	return total - v[3] - v[4], total, true // idle, iowait
}

// parseMeminfo reads MemTotal and MemAvailable of /proc/meminfo, in bytes.
func parseMeminfo(data []byte) (total, avail int64, ok bool) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	var haveT, haveA bool
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total, haveT = n<<10, true
		case "MemAvailable:":
			avail, haveA = n<<10, true
		}
	}
	return total, avail, haveT && haveA
}

// parseLoadavg reads /proc/loadavg.
func parseLoadavg(data []byte) (l1, l5, l15 float64, ok bool) {
	f := strings.Fields(string(data))
	if len(f) < 3 {
		return 0, 0, 0, false
	}
	var v [3]float64
	for i := range v {
		n, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return 0, 0, 0, false
		}
		v[i] = n
	}
	return v[0], v[1], v[2], true
}

// virtualIface is an interface whose bytes a physical one carries too:
// loopback, and the veth pairs and bridges of containers.
func virtualIface(name string) bool {
	return name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-")
}

// parseNetDev sums the received and sent bytes of /proc/net/dev.
func parseNetDev(data []byte) (rx, tx int64, ok bool) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		name, rest, found := strings.Cut(sc.Text(), ":")
		if !found {
			continue
		}
		if virtualIface(strings.TrimSpace(name)) {
			ok = true
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, err1 := strconv.ParseInt(f[0], 10, 64)
		t, err2 := strconv.ParseInt(f[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		rx, tx, ok = rx+r, tx+t, true
	}
	return rx, tx, ok
}

// ProcStat is the part of a /proc/[pid]/stat line Knoll reads.
type ProcStat struct {
	PID   int
	Comm  string // may hold spaces and parentheses
	State string
	PPID  int
	Ticks uint64 // CPU time in user and system mode, in USER_HZ ticks
}

// ParseProcStat reads a /proc/[pid]/stat line.
func ParseProcStat(line string) (ProcStat, bool) {
	open, end := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
	if open < 1 || end < open {
		return ProcStat{}, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line[:open]))
	if err != nil {
		return ProcStat{}, false
	}
	f := strings.Fields(line[end+1:])
	if len(f) < 13 {
		return ProcStat{}, false
	}
	u, err1 := strconv.ParseUint(f[11], 10, 64)
	k, err2 := strconv.ParseUint(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return ProcStat{}, false
	}
	ppid, _ := strconv.Atoi(f[1])
	return ProcStat{PID: pid, Comm: line[open+1 : end], State: f[0], PPID: ppid, Ticks: u + k}, true
}

// EngineProcess reports whether comm is a process of the container engine.
// The gVisor sandbox and gofer run as "exe" and belong to their den.
func EngineProcess(comm string) bool {
	for _, p := range []string{"dockerd", "containerd", "docker-proxy", "runsc"} {
		if strings.HasPrefix(comm, p) {
			return true
		}
	}
	return false
}
