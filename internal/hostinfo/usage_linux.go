package hostinfo

import (
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// userHZ is the unit of the CPU ticks in /proc (USER_HZ on every Linux
// architecture Knoll supports).
const userHZ = 100

func readOS() Usage {
	var u Usage
	if data, err := os.ReadFile("/proc/stat"); err == nil {
		u.CPUBusy, u.CPUTotal, u.CPUOK = parseCPUStat(data)
	}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		u.MemTotal, u.MemAvailable, _ = parseMeminfo(data)
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		u.Load1, u.Load5, u.Load15, u.LoadOK = parseLoadavg(data)
	}
	var si unix.Sysinfo_t
	if unix.Sysinfo(&si) == nil {
		u.Uptime = time.Duration(si.Uptime) * time.Second
	}
	if data, err := os.ReadFile("/proc/net/dev"); err == nil {
		u.NetRx, u.NetTx, u.NetOK = parseNetDev(data)
	}
	return u
}

func selfOS() Process {
	var p Process
	var ru unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &ru) == nil {
		p.CPU = time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
	}
	p.RSS = statmRSS("/proc/self/statm")
	return p
}

// statmRSS is the resident bytes of a /proc/[pid]/statm file.
func statmRSS(path string) int64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	f := strings.Fields(string(data))
	if len(f) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return 0
	}
	return pages * int64(os.Getpagesize())
}

// engineRescan is how many reads trust the names of known pids before
// reading them again (a pid may be reused).
const engineRescan = 6

func (s *EngineScanner) read(now time.Time) (float64, int64, bool) {
	d, err := os.Open("/proc")
	if err != nil {
		return 0, 0, false
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return 0, 0, false
	}
	if s.known == nil || s.reads%engineRescan == 0 {
		s.known = map[int]bool{}
	}
	s.reads++
	ticks := map[int]uint64{}
	var rss int64
	var used uint64
	for _, n := range names {
		pid, err := strconv.Atoi(n)
		if err != nil {
			continue
		}
		engine, seen := s.known[pid]
		if seen && !engine {
			continue
		}
		data, err := os.ReadFile("/proc/" + n + "/stat")
		if err != nil {
			continue
		}
		st, ok := ParseProcStat(string(data))
		if !ok {
			continue
		}
		s.known[pid] = EngineProcess(st.Comm)
		if !s.known[pid] {
			continue
		}
		ticks[pid] = st.Ticks
		rss += statmRSS("/proc/" + n + "/statm")
		if prev, ok := s.ticks[pid]; ok && st.Ticks >= prev {
			used += st.Ticks - prev
		}
	}
	for pid := range s.known {
		if _, ok := ticks[pid]; !ok && s.known[pid] {
			delete(s.known, pid)
		}
	}
	var cores float64
	if !s.at.IsZero() && now.After(s.at) {
		cores = float64(used) / userHZ / now.Sub(s.at).Seconds()
	}
	s.ticks, s.at = ticks, now
	return cores, rss, true
}
