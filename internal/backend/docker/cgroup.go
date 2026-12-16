package docker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// A stats call costs the engine about 10 ms of CPU; a local engine's cgroup v2 files give the same numbers almost free.

// cgroupRoot is where cgroup v2 is mounted; procRoot is /proc. Tests change them.
var (
	cgroupRoot = "/sys/fs/cgroup"
	procRoot   = "/proc"
)

// cgroupRetry is how long a container that the reader cannot use goes to the API.
const cgroupRetry = 5 * time.Minute

type cgroupEntry struct {
	pid    int
	dir    string    // the cgroup folder; "" when the reader cannot use this container
	retry  time.Time // with dir "": when to try again
	cgLine string    // the cgroup of pid, to see that pid is still the container
}

type cgroupReader struct {
	mu      sync.Mutex
	entries map[string]*cgroupEntry
}

// statsLocal reads the stats of container id from its cgroup; false: use the API.
func (b *Backend) statsLocal(ctx context.Context, id string) (backend.ContainerStats, bool) {
	if runtime.GOOS != "linux" || !strings.HasPrefix(b.host, "unix://") {
		return backend.ContainerStats{}, false
	}
	r := &b.cgroups
	r.mu.Lock()
	if r.entries == nil {
		r.entries = map[string]*cgroupEntry{}
	}
	e := r.entries[id]
	r.mu.Unlock()
	now := time.Now()
	if e != nil && e.dir == "" && now.Before(e.retry) {
		return backend.ContainerStats{}, false
	}
	if e == nil || e.dir == "" {
		e = b.findCgroup(ctx, id)
		r.mu.Lock()
		r.entries[id] = e
		r.mu.Unlock()
		if e.dir == "" {
			return backend.ContainerStats{}, false
		}
	}
	st, err := readCgroup(e)
	if err != nil {
		// A restart gives a new pid: look again on the next call.
		r.mu.Lock()
		delete(r.entries, id)
		r.mu.Unlock()
		return backend.ContainerStats{}, false
	}
	return st, true
}

func (r *cgroupReader) forget(id string) {
	r.mu.Lock()
	delete(r.entries, id)
	r.mu.Unlock()
}

// findCgroup takes the cgroup folder of the container's first process when
// its path names the container id (never true for a remote engine).
func (b *Backend) findCgroup(ctx context.Context, id string) *cgroupEntry {
	fail := &cgroupEntry{retry: time.Now().Add(cgroupRetry)}
	res, err := b.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil || res.Container.State == nil || !res.Container.State.Running || res.Container.State.Pid <= 0 {
		return fail
	}
	full := res.Container.ID
	pid := res.Container.State.Pid
	line, err := cgroupOf(pid)
	if err != nil || full == "" || !strings.Contains(line, full) {
		return fail
	}
	dir := filepath.Join(cgroupRoot, filepath.FromSlash(line))
	if _, err := os.Stat(filepath.Join(dir, "cpu.stat")); err != nil {
		return fail
	}
	return &cgroupEntry{pid: pid, dir: dir, cgLine: line}
}

// cgroupOf is the cgroup v2 path of pid ("0::/system.slice/docker-<id>.scope").
func cgroupOf(pid int) (string, error) {
	data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return p, nil
		}
	}
	return "", errors.New("no cgroup v2 line")
}

// readCgroup fails when pid is no longer the container (a restart) or a file is missing.
func readCgroup(e *cgroupEntry) (backend.ContainerStats, error) {
	if line, err := cgroupOf(e.pid); err != nil || line != e.cgLine {
		return backend.ContainerStats{}, errors.New("the container has another process")
	}
	st := backend.ContainerStats{Read: time.Now(), OnlineCPUs: runtime.NumCPU()}
	kv, err := keyValues(filepath.Join(e.dir, "cpu.stat"))
	if err != nil {
		return st, err
	}
	st.CPUTotal = uint64(kv["usage_usec"]) * 1000
	if st.MemUsage, err = intFile(filepath.Join(e.dir, "memory.current")); err != nil {
		return st, err
	}
	if st.MemLimit, err = intFile(filepath.Join(e.dir, "memory.max")); err != nil {
		st.MemLimit = 0 // "max": no limit; the collector takes the engine memory
	}
	if kv, err = keyValues(filepath.Join(e.dir, "memory.stat")); err != nil {
		return st, err
	}
	st.MemInactiveFile = kv["inactive_file"]
	if pids, err := intFile(filepath.Join(e.dir, "pids.current")); err == nil {
		st.PIDs = int(pids)
	}
	if data, err := os.ReadFile(filepath.Join(e.dir, "io.stat")); err == nil {
		st.BlockRead, st.BlockWrite = parseIOStat(data)
	}
	data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(e.pid), "net", "dev"))
	if err != nil {
		return st, err
	}
	st.NetRx, st.NetTx = parseNetDev(data)
	return st, nil
}

func intFile(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
}

// keyValues reads a "key value" file such as cpu.stat or memory.stat.
func keyValues(path string) (map[string]int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			out[k] = n
		}
	}
	return out, nil
}

// parseIOStat sums rbytes and wbytes over the devices of io.stat.
func parseIOStat(data []byte) (read, write int64) {
	for _, f := range strings.Fields(string(data)) {
		if v, ok := strings.CutPrefix(f, "rbytes="); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			read += n
		} else if v, ok := strings.CutPrefix(f, "wbytes="); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			write += n
		}
	}
	return read, write
}

// parseNetDev sums the bytes of /proc/<pid>/net/dev without loopback.
func parseNetDev(data []byte) (rx, tx int64) {
	for line := range strings.SplitSeq(string(data), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "lo" {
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
		rx += r
		tx += t
	}
	return rx, tx
}
