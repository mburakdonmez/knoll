package runner

import (
	"context"
	"maps"
	"net"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const (
	metricsInterval    = 10 * time.Second
	metricsMaxInterval = 60 * time.Second
	metricsParallel    = 4
	metricsCallTimeout = 5 * time.Second
	metricsDiskEvery   = 5 * time.Minute
	metricsDiskSoon    = 30 * time.Second // a new den waits at most this long for its disk
	metricsDiskTimeout = time.Minute
	// A container list costs the engine about 0.6 s of CPU with 50 containers (gVisor engine, a WSL test machine).
	metricsListEvery  = 5 * time.Minute
	metricsPruneEvery = 5 * time.Minute
)

// metrics is the state of the collector: the last stats of each container
// (the base of the next rates) and the last samples.
type metrics struct {
	mu       sync.Mutex
	prev     map[string]backend.ContainerStats // container id -> last stats
	samples  map[string]containerSample        // container id -> last sample
	encoders map[string]string                 // den id -> encoder container that runs
	images   map[string]string                 // den container id -> image id
	disk     map[string]backend.DiskUsage      // engine -> last docker system df
	diskAt   map[string]time.Time
	diskBusy map[string]bool
	lists    map[string][]backend.Container // engine -> last container list of the dens
	listAt   map[string]time.Time
	node     model.NodeUsage
	host     hostinfo.Usage
	hostAt   time.Time
	self     hostinfo.Process
	selfAt   time.Time
	engine   hostinfo.EngineScanner
	pruneAt  time.Time
}

func newMetrics() *metrics {
	return &metrics{
		prev: map[string]backend.ContainerStats{}, samples: map[string]containerSample{},
		encoders: map[string]string{}, images: map[string]string{},
		disk: map[string]backend.DiskUsage{}, diskAt: map[string]time.Time{}, diskBusy: map[string]bool{},
		lists: map[string][]backend.Container{}, listAt: map[string]time.Time{},
	}
}

// attachedEngines are the engines with a connection that answer. Unlike
// readyEngines it never looks for an engine.
func (r *Runner) attachedEngines(ctx context.Context) []liveEngine {
	r.engineMu.Lock()
	ids := slices.DeleteFunc(slices.Clone(engineIDs), func(id string) bool { return r.conns[id].be == nil })
	r.engineMu.Unlock()
	r.askAll(ids...)
	var out []liveEngine
	for _, id := range ids {
		if e, err := r.engine(ctx, id); err == nil {
			out = append(out, e)
		}
	}
	return out
}

// startMetrics runs the collector until Close: a cycle every 10 s, slower
// while cycles take more than half the interval.
func (r *Runner) startMetrics() {
	done, ok := r.track()
	if !ok {
		return
	}
	go func() {
		defer done()
		interval := metricsInterval
		t := time.NewTimer(time.Second)
		defer t.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-t.C:
			}
			start := time.Now()
			r.collect(r.ctx)
			interval = nextInterval(interval, time.Since(start))
			t.Reset(interval)
		}
	}()
}

// nextInterval doubles the interval (up to 60 s) after a cycle that took
// more than half of it, and goes back to 10 s after a fast one.
func nextInterval(cur, took time.Duration) time.Duration {
	switch {
	case took > cur/2:
		return min(cur*2, metricsMaxInterval)
	case took < metricsInterval/2:
		return metricsInterval
	}
	return cur
}

// statsJob is one stats call of a cycle.
type statsJob struct {
	be  backend.Backend
	eng string // engine id
	cid string
	st  backend.ContainerStats
	err error
}

// collect runs one cycle: the stats of every running den (and recording
// encoder), the node totals, the history and its rollups. It never touches
// the last use of a den.
func (r *Runner) collect(ctx context.Context) {
	now := r.now()
	recs, err := r.store.List(ctx)
	if err != nil {
		r.log.Warn("metrics: list dens", "err", err)
		return
	}
	byContainer := make(map[string]store.Record, len(recs))
	for _, rec := range recs {
		if rec.ContainerID != "" {
			byContainer[rec.ContainerID] = rec
		}
	}
	engines := r.attachedEngines(ctx)
	recording := len(r.recordingDens()) > 0
	var jobs []*statsJob
	encoders := map[string]string{}
	running := map[string]map[string]bool{} // engine -> running den containers
	images := map[string]string{}
	for _, e := range engines {
		if e.slow {
			continue
		}
		conts, ok := r.denContainers(ctx, e, now)
		if !ok {
			continue
		}
		running[e.id] = map[string]bool{}
		for _, c := range conts {
			images[c.ID] = c.ImageID
			if rec, ok := byContainer[c.ID]; ok && c.Running && rec.Engine == e.id && rec.State == model.StateRunning {
				running[e.id][c.ID] = true
				jobs = append(jobs, &statsJob{be: e.be, eng: e.id, cid: c.ID})
			}
		}
		// A den that started after the last list.
		for _, rec := range recs {
			if rec.Engine == e.id && homeIdentity(rec) == e.info.Identity && rec.State == model.StateRunning && rec.ContainerID != "" && !running[e.id][rec.ContainerID] {
				running[e.id][rec.ContainerID] = true
				jobs = append(jobs, &statsJob{be: e.be, eng: e.id, cid: rec.ContainerID})
			}
		}
		if recording {
			encs, err := ask(ctx, callWait, func(ctx context.Context) ([]backend.Container, error) {
				return e.be.List(ctx, map[string]string{labelRecorder: r.nodeID})
			})
			if err == nil {
				for _, c := range encs {
					if c.Running && c.Labels[backend.LabelDen] != "" {
						encoders[c.Labels[backend.LabelDen]] = c.ID
						jobs = append(jobs, &statsJob{be: e.be, eng: e.id, cid: c.ID})
					}
				}
			}
		}
		r.refreshDisk(e.id, e.be, now, running[e.id])
	}
	runStats(ctx, jobs)

	m := r.metrics
	m.mu.Lock()
	seen := make(map[string]bool, len(jobs))
	for _, j := range jobs {
		if j.err != nil {
			continue
		}
		prev, ok := m.prev[j.cid]
		s := sampleOf(prev, ok, j.st)
		s.At = now
		m.prev[j.cid], m.samples[j.cid] = j.st, s
		seen[j.cid] = true
	}
	for cid := range m.prev {
		if !seen[cid] {
			delete(m.prev, cid)
			delete(m.samples, cid)
		}
	}
	m.encoders, m.images = encoders, images
	pts := map[string][]model.MetricPoint{}
	for cid := range seen {
		rec, ok := byContainer[cid]
		if !ok || !m.samples[cid].Rated {
			continue
		}
		rw, home, _ := m.diskOf(rec, cid)
		pts[rec.ID] = []model.MetricPoint{denPoint(m.samples[cid], rw+home)}
	}
	node, rated := r.nodeUsageLocked(now, engines, running)
	m.node = node
	if rated {
		pts[""] = []model.MetricPoint{nodePoint(node)}
	}
	prune := now.Sub(m.pruneAt) >= metricsPruneEvery
	if prune {
		m.pruneAt = now
	}
	m.mu.Unlock()

	if len(pts) > 0 {
		if err := r.store.AppendMetrics(ctx, 0, pts); err != nil {
			r.log.Warn("metrics: write history", "err", err)
		}
	}
	if err := r.store.RollupMetrics(ctx, now); err != nil {
		r.log.Warn("metrics: roll up history", "err", err)
	}
	if prune {
		if err := r.store.PruneMetrics(ctx, now, r.cfg.MetricsHistoryDays); err != nil {
			r.log.Warn("metrics: prune history", "err", err)
		}
	}
}

// denContainers is the container list of the dens on e, at most
// metricsListEvery old. false: the engine did not answer.
func (r *Runner) denContainers(ctx context.Context, e liveEngine, now time.Time) ([]backend.Container, bool) {
	m := r.metrics
	m.mu.Lock()
	conts, at := m.lists[e.id], m.listAt[e.id]
	m.mu.Unlock()
	if !at.IsZero() && now.Sub(at) < metricsListEvery && now.Sub(at) >= 0 {
		return conts, true
	}
	conts, err := ask(ctx, callWait, func(ctx context.Context) ([]backend.Container, error) { return listDens(ctx, e.be, r.nodeLabels()) })
	if isSilent(err) {
		r.lateList(e)
	}
	if err != nil {
		r.log.Debug("metrics: list containers", "engine", e.id, "err", err)
		return nil, false
	}
	m.mu.Lock()
	m.lists[e.id], m.listAt[e.id] = conts, now
	m.mu.Unlock()
	return conts, true
}

// runStats runs the stats calls, metricsParallel at a time, each with its
// own timeout. After a timeout it asks that engine no more in this cycle.
func runStats(ctx context.Context, jobs []*statsJob) {
	sem := make(chan struct{}, metricsParallel)
	var wg sync.WaitGroup
	var late sync.Map // engine id
	for _, j := range jobs {
		sem <- struct{}{}
		if _, ok := late.Load(j.eng); ok {
			j.err = errNoAnswer
			<-sem
			continue
		}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			j.st, j.err = ask(ctx, metricsCallTimeout, func(ctx context.Context) (backend.ContainerStats, error) { return j.be.Stats(ctx, j.cid) })
			if isSilent(j.err) {
				late.Store(j.eng, true)
			}
		}()
	}
	wg.Wait()
}

// refreshDisk starts a docker system df of engine when the last one is
// metricsDiskEvery old, or metricsDiskSoon old when a running container is
// not in it yet (a new den). It runs beside the cycles: df takes longer.
func (r *Runner) refreshDisk(engine string, be backend.Backend, now time.Time, running map[string]bool) {
	m := r.metrics
	m.mu.Lock()
	age := now.Sub(m.diskAt[engine])
	due := !m.diskBusy[engine] && age >= metricsDiskEvery
	if !due && !m.diskBusy[engine] && age >= metricsDiskSoon {
		for cid := range running {
			if _, ok := m.disk[engine].ContainerRW[cid]; !ok {
				due = true
				break
			}
		}
	}
	if due {
		m.diskBusy[engine] = true
	}
	m.mu.Unlock()
	if !due {
		return
	}
	done, ok := r.track()
	if !ok {
		return
	}
	go func() {
		defer done()
		ctx, cancel := context.WithTimeout(r.ctx, metricsDiskTimeout)
		du, err := be.DiskUsage(ctx)
		cancel()
		m.mu.Lock()
		defer m.mu.Unlock()
		m.diskBusy[engine] = false
		m.diskAt[engine] = now
		if err != nil {
			r.log.Debug("metrics: disk usage", "engine", engine, "err", err)
			return
		}
		m.disk[engine] = du
	}()
}

// diskOf is the writable layer and the home volume of a den container,
// and when df measured them. A zero time: the last df did not have the
// container yet. Callers hold m.mu.
func (m *metrics) diskOf(rec store.Record, cid string) (rw, home int64, at time.Time) {
	du, ok := m.disk[rec.Engine]
	if !ok {
		return 0, 0, time.Time{}
	}
	rw, ok = du.ContainerRW[cid]
	if !ok {
		return 0, 0, time.Time{}
	}
	return rw, du.VolumeSize[homeVolume(rec.ID)], m.diskAt[rec.Engine]
}

// homeVolume is the persistent home volume of a den (see create).
func homeVolume(id string) string { return "knoll-" + id + "-home" }

// nodeUsageLocked measures the machine and sums the dens. rated is
// false on the first reading (no rates yet). Callers hold m.mu.
func (r *Runner) nodeUsageLocked(now time.Time, engines []liveEngine, running map[string]map[string]bool) (model.NodeUsage, bool) {
	m := r.metrics
	n := model.NodeUsage{NodeID: r.nodeID, At: now, OS: runtime.GOOS, CPUs: runtime.NumCPU(), Engines: []model.EngineUsage{}}
	host := hostinfo.Read(r.cfg.Home)
	rated := !m.hostAt.IsZero() && now.After(m.hostAt)
	if host.CPUOK && rated {
		n.CPU, _ = cpuShare(m.host.CPUBusy, m.host.CPUTotal, host.CPUBusy, host.CPUTotal, n.CPUs)
	}
	if host.NetOK && rated {
		dt := now.Sub(m.hostAt)
		n.NetRxRate, _ = rate(m.host.NetRx, host.NetRx, dt)
		n.NetTxRate, _ = rate(m.host.NetTx, host.NetTx, dt)
	}
	n.Load1, n.Load5, n.Load15 = host.Load1, host.Load5, host.Load15
	n.UptimeSec = int64(host.Uptime / time.Second)
	n.MemoryTotal = host.MemTotal
	if host.MemAvailable > 0 {
		n.Memory = host.MemTotal - host.MemAvailable
	}
	n.DiskTotal, n.DiskFree = host.DiskTotal, host.DiskFree
	m.host, m.hostAt = host, now

	self := hostinfo.Self()
	if !m.selfAt.IsZero() && now.After(m.selfAt) && self.CPU >= m.self.CPU {
		n.KnollCPU = (self.CPU - m.self.CPU).Seconds() / now.Sub(m.selfAt).Seconds()
	}
	n.KnollMemory = self.RSS
	m.self, m.selfAt = self, now

	local := false
	for _, e := range engines {
		eu := model.EngineUsage{ID: e.id, CPUs: e.info.NCPU, Memory: e.info.MemoryBytes, Dens: len(running[e.id])}
		for cid := range running[e.id] {
			if s, ok := m.samples[cid]; ok {
				eu.CPU += s.CPU
				eu.MemoryUsed += s.Memory
			}
		}
		path := r.cfg.Home
		if engineLocal(e.info, e.endpoint) {
			path, local = e.info.RootDir, true
		}
		eu.DiskFree = int64(hostinfo.DiskFree(path))
		if du, ok := m.disk[e.id]; ok {
			eu.Images, eu.Containers, eu.Volumes = du.Images, du.Containers, du.Volumes
		}
		n.Dens += eu.Dens
		n.DensCPU += eu.CPU
		n.DensMemory += eu.MemoryUsed
		n.Engines = append(n.Engines, eu)
	}
	engineOK := false
	if local {
		n.EngineCPU, n.EngineMemory, engineOK = m.engine.Read(now)
	}
	n.Notes = nodeNotes(runtime.GOOS, host, engineOK)
	return n, rated
}

// nodeNotes tell which node metrics this OS does not give.
func nodeNotes(goos string, host hostinfo.Usage, engineOK bool) []model.MetricNote {
	var out []model.MetricNote
	switch {
	case !host.CPUOK && goos == "darwin":
		out = append(out, model.MetricNote{Metric: model.MetricHostCPU, Missing: true,
			Text: "macOS does not give the CPU use of the machine to Knoll."})
	case !host.CPUOK:
		out = append(out, model.MetricNote{Metric: model.MetricHostCPU, Missing: true,
			Text: "This OS does not give the CPU use of the machine to Knoll."})
	case goos == "windows":
		out = append(out, model.MetricNote{Metric: model.MetricHostCPU, Text: "Windows has no load average."})
	}
	if !engineOK {
		out = append(out, model.MetricNote{Metric: model.MetricEngine, Missing: true,
			Text: "Knoll sees the runtime processes only on Linux, with the runtime on this machine."})
	}
	if !host.NetOK {
		out = append(out, model.MetricNote{Metric: model.MetricNetwork, Missing: true,
			Text: "Knoll reads the network rates of the machine only on Linux."})
	}
	return out
}

// denNotes tell how the metrics of a den differ with its isolation
// and its engine. vm: the engine runs in a virtual machine.
func denNotes(isolation string, vm bool) []model.MetricNote {
	var out []model.MetricNote
	if vm {
		out = append(out, model.MetricNote{Metric: model.MetricCPU,
			Text: "The runtime runs in a virtual machine. CPU and memory are shares of that machine."})
	}
	if isolation == model.RuntimeRunsc {
		out = append(out,
			model.MetricNote{Metric: model.MetricMemory,
				Text: "gVisor: memory includes the sandbox kernel and its file cache. Files in /tmp use memory."},
			model.MetricNote{Metric: model.MetricPIDs,
				Text: "gVisor: this is the number of sandbox threads, not the processes in the den."},
			model.MetricNote{Metric: model.MetricDisk,
				Text: "gVisor: /tmp is in memory, so the disk use does not include it."})
	}
	return out
}

// engineVM reports whether an engine runs in a virtual machine on this machine.
func engineVM(info backend.EngineInfo) bool {
	return info.DockerDesktop || (runtime.GOOS != "linux" && info.OS == "linux")
}

// vncConn counts an open VNC connection of a den until it closes.
type vncConn struct {
	activeConn
	once sync.Once
	done func()
}

func (c *vncConn) Close() error {
	c.once.Do(c.done)
	return c.activeConn.Close()
}

// openVNC wraps a VNC connection of den id: each write is a use of the
// den, and the connection counts in vncClients until it closes.
func (r *Runner) openVNC(id string, conn net.Conn) net.Conn {
	end, ok := r.sessions.Add(id, conn)
	if !ok {
		_ = conn.Close()
	}
	r.mu.Lock()
	r.vnc[id]++
	r.mu.Unlock()
	return &vncConn{activeConn: activeConn{Conn: conn, touch: func() { r.touch(id) }}, done: func() {
		end()
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.vnc[id]--; r.vnc[id] <= 0 {
			delete(r.vnc, id)
		}
	}}
}

// vncClients is the count of open VNC connections of each den.
func (r *Runner) vncClients() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.vnc)
}
