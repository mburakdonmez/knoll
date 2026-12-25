package runner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/model"
)

func readStats(t testing.TB, name string) backend.ContainerStats {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "backend", "docker", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := docker.ParseStats(f)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func near(got, want, tol float64) bool { return math.Abs(got-want) <= tol*math.Abs(want) }

// The fixtures are two samples of a runc and a runsc container 68 s apart,
// with one core busy, after a 210 MB download.
func TestSampleFromFixtures(t *testing.T) {
	for _, tt := range []struct {
		iso        string
		workingMiB float64 // docker stats
		pids       int
	}{
		{"runc", 3.195, 3},
		{"runsc", 99.2, 39},
	} {
		a, b := readStats(t, "stats-"+tt.iso+".json"), readStats(t, "stats-"+tt.iso+"-2.json")
		first := sampleOf(backend.ContainerStats{}, false, a)
		if first.Rated || first.CPU != 0 || first.NetRxRate != 0 {
			t.Errorf("%s: a first sample has no rates: %+v", tt.iso, first)
		}
		if mib := float64(first.Memory) / (1 << 20); !near(mib, tt.workingMiB, 0.01) {
			t.Errorf("%s: working set %.3f MiB, docker stats shows %.3f MiB", tt.iso, mib, tt.workingMiB)
		}
		if first.PIDs != tt.pids || first.MemLimit != 512<<20 {
			t.Errorf("%s: pids %d limit %d", tt.iso, first.PIDs, first.MemLimit)
		}
		s := sampleOf(a, true, b)
		if !s.Rated || !near(s.CPU, 1, 0.02) {
			t.Errorf("%s: CPU %.3f cores, want about 1", tt.iso, s.CPU)
		}
		dt := b.Read.Sub(a.Read).Seconds()
		if want := 210e6 / dt; !near(s.NetRxRate, want, 0.01) {
			t.Errorf("%s: rx rate %.0f B/s, want about %.0f", tt.iso, s.NetRxRate, want)
		}
		if s.NetRx != b.NetRx || s.BlockR != b.BlockRead || s.BlockWRate < 0 || s.BlockRRate < 0 {
			t.Errorf("%s: counters %+v", tt.iso, s)
		}
	}
	// cgroup v1 names: total_inactive_file and Read/Write ops.
	v1 := `{"read":"2026-11-02T14:29:05Z","cpu_stats":{"cpu_usage":{"total_usage":5},"online_cpus":2},
		"memory_stats":{"usage":1000,"limit":4000,"stats":{"total_inactive_file":400}},
		"networks":{"eth0":{"rx_bytes":10,"tx_bytes":1},"eth1":{"rx_bytes":5,"tx_bytes":2}},
		"blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":7},{"op":"Write","value":3},{"op":"Total","value":10}]}}`
	st, err := docker.ParseStats(strings.NewReader(v1))
	if err != nil {
		t.Fatal(err)
	}
	if st.WorkingSet() != 600 || st.NetRx != 15 || st.NetTx != 3 || st.BlockRead != 7 || st.BlockWrite != 3 || st.OnlineCPUs != 2 {
		t.Fatalf("cgroup v1 stats %+v", st)
	}
}

// A counter that goes down is a restart of the container: no spike.
func TestSampleAfterRestart(t *testing.T) {
	a, b := readStats(t, "stats-runc-2.json"), readStats(t, "stats-runc.json")
	b.Read = a.Read.Add(10 * time.Second)
	if s := sampleOf(a, true, b); s.Rated || s.CPU != 0 || s.NetRxRate != 0 || s.BlockWRate != 0 {
		t.Fatalf("after a restart: %+v", s)
	}
	// The same read time twice gives no rate either.
	if s := sampleOf(a, true, a); s.Rated {
		t.Fatalf("same sample twice: %+v", s)
	}
}

func TestCPUShareAndRate(t *testing.T) {
	if c, ok := cpuShare(100, 1000, 160, 1100, 8); !ok || !near(c, 4.8, 1e-9) {
		t.Fatalf("cpu share %v %v", c, ok)
	}
	if _, ok := cpuShare(100, 1000, 90, 1100, 8); ok {
		t.Fatal("busy going down is a reset")
	}
	if r, ok := rate(100, 600, 5*time.Second); !ok || r != 100 {
		t.Fatalf("rate %v %v", r, ok)
	}
	if _, ok := rate(600, 100, 5*time.Second); ok {
		t.Fatal("a counter going down is a reset")
	}
}

func TestNextInterval(t *testing.T) {
	for _, tt := range []struct{ cur, took, want time.Duration }{
		{10 * time.Second, time.Second, 10 * time.Second},
		{10 * time.Second, 6 * time.Second, 20 * time.Second},
		{40 * time.Second, 30 * time.Second, 60 * time.Second},
		{60 * time.Second, 50 * time.Second, 60 * time.Second},
		{20 * time.Second, 7 * time.Second, 20 * time.Second},
		{60 * time.Second, 2 * time.Second, 10 * time.Second},
	} {
		if got := nextInterval(tt.cur, tt.took); got != tt.want {
			t.Errorf("nextInterval(%v, %v) = %v, want %v", tt.cur, tt.took, got, tt.want)
		}
	}
}

func TestPlanHistory(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	day := 24 * time.Hour
	for _, tt := range []struct {
		name     string
		from, to time.Time
		step     int
		tier     int
		wantStep int
	}{
		{"default: the last hour", time.Time{}, time.Time{}, 0, 0, 10},
		{"1 h", ago(time.Hour), now, 10, 0, 10},
		{"24 h", ago(day), now, 300, 1, 300},
		{"24 h default step", ago(day), now, 0, 1, 240},
		{"7 d", ago(7 * day), now, 1800, 2, 1800},
		{"30 d", ago(30 * day), now, 7200, 2, 7200},
		{"1 y", ago(365 * day), now, 86400, 3, 86400},
		{"step below the resolution", ago(3 * day), now, 300, 2, 900},
		{"step rounded to the resolution", ago(day), now, 90, 1, 120},
		{"old short range", ago(100 * day), ago(99 * day), 0, 3, 3600},
	} {
		p, err := planHistory(now, tt.from, tt.to, tt.step, 365)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if p.Tier != tt.tier || p.Step != tt.wantStep {
			t.Errorf("%s: tier %d step %d, want tier %d step %d", tt.name, p.Tier, p.Step, tt.tier, tt.wantStep)
		}
	}
	for _, tt := range []struct {
		name     string
		from, to time.Time
		step     int
	}{
		{"from after to", now, ago(time.Hour), 0},
		{"over 400 days", ago(401 * day), now, 86400},
		{"too many points", ago(30 * day), now, 900},
		{"negative step", ago(time.Hour), now, -5},
	} {
		if _, err := planHistory(now, tt.from, tt.to, tt.step, 365); Code(err) != model.ErrBadRequest {
			t.Errorf("%s: want bad_request, got %v", tt.name, err)
		}
	}
}

func TestStepPoints(t *testing.T) {
	base := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	pts := []model.MetricPoint{
		{T: base, CPU: 1, CPUMax: 1, Memory: 100, MemoryMax: 100},
		{T: base.Add(10 * time.Second), CPU: 3, CPUMax: 3, Memory: 300, MemoryMax: 300},
		{T: base.Add(130 * time.Second), CPU: 2, CPUMax: 2, Memory: 200, MemoryMax: 200},
	}
	got := stepPoints(pts, 60)
	if len(got) != 2 || got[0].CPU != 2 || got[0].CPUMax != 3 || got[0].Memory != 200 || got[0].MemoryMax != 300 ||
		!got[1].T.Equal(base.Add(2*time.Minute)) {
		t.Fatalf("steps (the empty minute is left out): %+v", got)
	}
}

// statsSeq answers Stats like an engine: per call 10 s later, 0.5 core,
// 1 MB received, 600 MiB of memory with 100 MiB of inactive files.
type statsSeq struct {
	mu   sync.Mutex
	n    map[string]int
	base time.Time
}

func (s *statsSeq) stats(id string) (backend.ContainerStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n == nil {
		s.n = map[string]int{}
	}
	i := s.n[id]
	s.n[id]++
	return backend.ContainerStats{
		Read: s.base.Add(time.Duration(i) * 10 * time.Second), CPUTotal: uint64(i) * 5e9, OnlineCPUs: 4,
		MemUsage: 600 << 20, MemInactiveFile: 100 << 20, MemLimit: 2 << 30,
		NetRx: int64(i) * 1e6, NetTx: int64(i) * 1e5, BlockWrite: int64(i) * 4096, PIDs: 12,
	}, nil
}

// waitDisk waits for the docker system df that a cycle started.
func waitDisk(t *testing.T, r *Runner, engine string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r.metrics.mu.Lock()
		_, ok := r.metrics.disk[engine]
		r.metrics.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no disk usage")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCollectorCycle(t *testing.T) {
	f := seedImages(newFake())
	seq := &statsSeq{base: time.Now()}
	f.statsHook = seq.stats
	r := newTestRunner(t, tempHome(t), f, Config{})
	r.cfg.MetricsOff = false
	clock := newClock()
	r.now = clock.now
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindDesktop, Isolation: model.RuntimeRunsc})
	if err != nil {
		t.Fatal(err)
	}
	b = waitState(t, r, b.ID, model.StateRunning)
	rec, _ := r.store.Get(ctx, b.ID)
	f.mu.Lock()
	f.disk = backend.DiskUsage{Images: 5 << 30, Containers: 1 << 30, Volumes: 2 << 30,
		ContainerRW: map[string]int64{rec.ContainerID: 30 << 20}, VolumeSize: map[string]int64{homeVolume(b.ID): 70 << 20},
		ImageSize: map[string]int64{"sha256:" + rec.Image: 900 << 20}}
	f.mu.Unlock()
	active := lastActive(t, r, b.ID)
	conn, err := r.DialVNC(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	clock.add(time.Minute) // a touch now would move last_active_at

	r.collect(ctx)
	waitDisk(t, r, model.EngineDocker)
	clock.add(10 * time.Second)
	r.collect(ctx)

	cur, err := r.MetricsCurrent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cur.Dens) != 1 {
		t.Fatalf("dens %+v", cur.Dens)
	}
	u := cur.Dens[0]
	if !u.At.Equal(clock.now()) || !near(u.CPU, 0.5, 1e-9) || u.Memory != 500<<20 || u.MemoryLimit != int64(b.Resources.MemoryMB)<<20 ||
		u.NetRxRate != 1e5 || u.NetRx != 1e6 || u.PIDs != 12 || u.VNCClients != 1 || u.NodeCPUs != 4 || u.CPULimit != b.Resources.CPUs {
		t.Fatalf("usage %+v", u)
	}
	if u.DiskRW != 30<<20 || u.DiskHome != 70<<20 || u.DiskImage != 900<<20 || u.DiskAt == nil {
		t.Fatalf("disk %+v", u)
	}
	if !hasNote(u.Notes, model.MetricPIDs) || !hasNote(u.Notes, model.MetricMemory) {
		t.Fatalf("runsc notes %+v", u.Notes)
	}
	n := cur.Node
	if n.NodeID != r.nodeID || n.Dens != 1 || !near(n.DensCPU, 0.5, 1e-9) || n.DensMemory != 500<<20 ||
		len(n.Engines) != 1 || n.Engines[0].Images != 5<<30 || n.Engines[0].Dens != 1 || n.MemoryTotal <= 0 || n.KnollMemory <= 0 {
		t.Fatalf("node %+v", n)
	}
	conn.Close()
	conn.Close() // twice: counted once
	if cur, _ := r.MetricsCurrent(ctx); cur.Dens[0].VNCClients != 0 {
		t.Fatalf("VNC clients after close: %d", cur.Dens[0].VNCClients)
	}

	// The second cycle wrote a point (the first had no rates); the node too.
	h, err := r.MetricsHistory(ctx, b.ID, HistoryQuery{From: clock.now().Add(-time.Hour), To: clock.now()})
	if err != nil {
		t.Fatal(err)
	}
	if h.Step != 10 || len(h.Points) != 1 || !near(h.Points[0].CPU, 0.5, 1e-3) || h.Points[0].Disk != 100<<20 ||
		h.MemoryLimit != int64(b.Resources.MemoryMB)<<20 {
		t.Fatalf("history %+v", h)
	}
	nh, err := r.MetricsHistory(ctx, "", HistoryQuery{})
	if err != nil || len(nh.Points) != 1 || nh.Points[0].Dens != 1 {
		t.Fatalf("node history %+v %v", nh, err)
	}
	// With metrics off the history answers without points.
	r.cfg.MetricsOff = true
	if off, err := r.MetricsHistory(ctx, b.ID, HistoryQuery{}); err != nil || len(off.Points) != 0 || off.Step != 10 {
		t.Fatalf("history with metrics off %+v %v", off, err)
	}
	r.cfg.MetricsOff = false

	// The encoder container of a node recording counts on its den.
	r.recMu.Lock()
	r.recs["rec_test"] = &liveRec{rec: model.Recording{ID: "rec_test", DenID: b.ID}}
	r.recMu.Unlock()
	f.addContainer(backend.Container{ID: "encoder", Running: true, Status: "running",
		Labels: map[string]string{labelRecorder: r.nodeID, labelRecording: "rec_test", backend.LabelDen: b.ID}})
	for range 2 {
		clock.add(10 * time.Second)
		r.collect(ctx)
	}
	cur, _ = r.MetricsCurrent(ctx)
	if u := cur.Dens[0]; !near(u.RecordingCPU, 0.5, 1e-9) || u.RecordingMemory != 500<<20 || cur.Node.Dens != 1 {
		t.Fatalf("recording usage %+v, node dens %d", u, cur.Node.Dens)
	}
	r.recMu.Lock()
	delete(r.recs, "rec_test")
	r.recMu.Unlock()
	f.mu.Lock()
	delete(f.conts, "encoder")
	f.mu.Unlock()

	// The collector and the process list never count as a use.
	f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		data, err := os.ReadFile(filepath.Join("testdata", "procs-ubuntu.txt"))
		if err != nil {
			return backend.ExecResult{}, err
		}
		if opts.User != "0" || len(opts.Cmd) != 3 || opts.Cmd[2] != processScript {
			return backend.ExecResult{ExitCode: 1}, errors.New("unexpected exec")
		}
		_, err = opts.Stdout.Write(data)
		return backend.ExecResult{}, err
	}
	list, err := r.Processes(ctx, b.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if list.Total != 5 || len(list.Processes) != 2 || list.Processes[0].Name != "node" {
		t.Fatalf("processes %+v", list)
	}
	if got := lastActive(t, r, b.ID); !got.Equal(active) {
		t.Fatalf("last_active_at moved from %v to %v", active, got)
	}

	// Stopped: no sample, a zero At; Processes is a conflict.
	if _, err := r.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	clock.add(10 * time.Second)
	r.collect(ctx)
	cur, _ = r.MetricsCurrent(ctx)
	if !cur.Dens[0].At.IsZero() || cur.Dens[0].CPU != 0 || cur.Node.Dens != 0 {
		t.Fatalf("stopped den %+v", cur.Dens[0])
	}
	if _, err := r.Processes(ctx, b.ID, 0); Code(err) != model.ErrConflict {
		t.Fatalf("processes of a stopped den: %v", err)
	}
}

// A den that the last docker system df does not have shows no disk
// (not 0 B), and the next df comes after metricsDiskSoon, not 5 minutes.
func TestDiskOfNewDen(t *testing.T) {
	f := seedImages(newFake())
	f.statsHook = (&statsSeq{base: time.Now()}).stats
	r := newTestRunner(t, tempHome(t), f, Config{})
	r.cfg.MetricsOff = false
	clock := newClock()
	r.now = clock.now
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	rec, _ := r.store.Get(ctx, b.ID)
	waitDiskDone := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			r.metrics.mu.Lock()
			busy := r.metrics.diskBusy[model.EngineDocker]
			_, ok := r.metrics.disk[model.EngineDocker]
			r.metrics.mu.Unlock()
			if ok && !busy {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("no disk usage")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	r.collect(ctx) // df without the container
	waitDiskDone()
	if cur, _ := r.MetricsCurrent(ctx); cur.Dens[0].DiskAt != nil {
		t.Fatalf("disk of a den that df did not measure: %+v", cur.Dens[0])
	}
	f.mu.Lock()
	f.disk = backend.DiskUsage{ContainerRW: map[string]int64{rec.ContainerID: 4 << 20}, VolumeSize: map[string]int64{homeVolume(b.ID): 6 << 20}}
	f.mu.Unlock()
	clock.add(metricsDiskSoon)
	r.collect(ctx)
	waitDiskDone()
	if u := func() model.DenUsage { cur, _ := r.MetricsCurrent(ctx); return cur.Dens[0] }(); u.DiskAt == nil || u.DiskRW != 4<<20 || u.DiskHome != 6<<20 {
		t.Fatalf("disk after the early df: %+v", u)
	}
}

func hasNote(notes []model.MetricNote, metric string) bool {
	for _, n := range notes {
		if n.Metric == metric {
			return true
		}
	}
	return false
}

// The history of a den follows the link scope, also after the delete.
func TestMetricsScope(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	r.cfg.MetricsOff = false
	local := context.Background()
	linkA, linkB := WithLink(local, "link-a"), WithLink(local, "link-b")
	a, err := r.Create(linkA, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, a.ID, model.StateRunning)
	for _, tt := range []struct {
		ctx  context.Context
		want string
	}{{local, ""}, {linkA, ""}, {linkB, model.ErrNotFound}} {
		if _, err := r.MetricsHistory(tt.ctx, a.ID, HistoryQuery{}); Code(err) != tt.want {
			t.Errorf("history: %v, want %q", err, tt.want)
		}
		if _, err := r.Processes(tt.ctx, a.ID, 0); tt.want != "" && Code(err) != tt.want {
			t.Errorf("processes: %v, want %q", err, tt.want)
		}
		cur, err := r.MetricsCurrent(tt.ctx)
		if err != nil || (len(cur.Dens) == 1) != (tt.want == "") {
			t.Errorf("current: %+v %v", cur.Dens, err)
		}
	}
	if err := r.Delete(linkA, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.MetricsHistory(linkA, a.ID, HistoryQuery{}); err != nil {
		t.Errorf("history of a deleted den: %v", err)
	}
	if _, err := r.MetricsHistory(linkB, a.ID, HistoryQuery{}); Code(err) != model.ErrNotFound {
		t.Errorf("history of a deleted den of another link: %v", err)
	}
	if _, err := r.MetricsHistory(local, "0123456789ab", HistoryQuery{}); Code(err) != model.ErrNotFound {
		t.Errorf("unknown den: %v", err)
	}
	if _, err := r.Processes(local, a.ID, 0); Code(err) != model.ErrNotFound {
		t.Errorf("processes of a deleted den: %v", err)
	}
	if _, err := r.Processes(local, a.ID, 201); Code(err) != model.ErrBadRequest {
		t.Errorf("limit 201: %v", err)
	}
}

func TestParseProcesses(t *testing.T) {
	type want struct {
		name, user, cmd, state string
		cpu                    float64
		mem                    int64
	}
	for _, tt := range []struct {
		file  string
		total int
		top   []want
	}{
		{"procs-busybox.txt", 4, []want{
			{"yes", "knoll", "yes", "R", 100 / 1.01 / 100, 1024 << 10},
			{"sleep", "root", "sleep infinity", "S", 0, 932 << 10},
			{"docker-init", "root", "/sbin/docker-init -- sleep infinity", "S", 0, 4 << 10},
			{"defunct", "knoll", "[defunct]", "Z", 0, 0},
		}},
		{"procs-ubuntu.txt", 5, []want{
			{"node", "ubuntu", "node /home/ubuntu/app/server.js --port=3000", "R", 0.51 / 1.02, 184320 << 10},
			{"python3", "ubuntu", "python3 -m http.server 8000", "S", 0.2 / 1.02, 20480 << 10},
			{"tmux: server", "ubuntu", "tmux new -s w", "S", 0, 5120 << 10},
			{"bash", "ubuntu", "/bin/bash -l", "S", 0, 3584 << 10},
			{"new", "root", "new", "R", 0, 1000 << 10},
		}},
	} {
		data, err := os.ReadFile(filepath.Join("testdata", tt.file))
		if err != nil {
			t.Fatal(err)
		}
		list := parseProcesses(data)
		if list.Total != tt.total || len(list.Processes) != len(tt.top) {
			t.Fatalf("%s: total %d, %d processes: %+v", tt.file, list.Total, len(list.Processes), list.Processes)
		}
		for i, w := range tt.top {
			p := list.Processes[i]
			if p.Name != w.name || p.User != w.user || p.Command != w.cmd || p.State != w.state || !near(p.CPU, w.cpu, 1e-6) || p.Memory != w.mem {
				t.Errorf("%s #%d: %+v, want %+v", tt.file, i, p, w)
			}
		}
	}
}

// TestProcessScript runs processScript with the sh of this machine on a
// copy of /proc, and on Linux on the real /proc.
func TestProcessScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("proc/uptime", "100.00 50.00\n")
	write("proc/1/stat", "1 (init) S 0 1 1 0 -1 0 0 0 0 0 4 1 0 0 20 0 1 0 1 1 1\n")
	write("proc/1/status", "Name:\tinit\nUid:\t0\t0\t0\t0\nVmRSS:\t     900 kB\n")
	write("proc/1/cmdline", "/sbin/init\x00--quiet\x00")
	write("proc/42/stat", "42 (my app) R 1 42 42 0 -1 0 0 0 0 0 70 30 0 0 20 0 1 0 1 1 1\n")
	write("proc/42/status", "Name:\tmy app\nUid:\t1000\t1000\t1000\t1000\nVmRSS:\t   20480 kB\n")
	write("proc/42/cmdline", "app\x00--flag=a b\x00")
	write("etc/passwd", "root:x:0:0::/root:/bin/sh\nalice:x:1000:1000::/home/alice:/bin/sh\n")
	script := strings.NewReplacer("/proc", dir+"/proc", "/etc/passwd", dir+"/etc/passwd").Replace(processScript)
	out, err := exec.Command(sh, "-c", script).Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	list := parseProcesses(out)
	if list.Total != 2 || list.Processes[0].Name != "my app" || list.Processes[0].User != "alice" ||
		list.Processes[0].Command != "app --flag=a b" || list.Processes[0].Memory != 20480<<10 || list.Processes[1].Command != "/sbin/init --quiet" {
		t.Fatalf("processes %+v\noutput %q", list, out)
	}
	if runtime.GOOS != "linux" {
		return
	}
	out, err = exec.Command(sh, "-c", processScript).Output()
	if err != nil {
		t.Fatal(err)
	}
	list = parseProcesses(out)
	for _, p := range list.Processes {
		if p.PID == os.Getpid() {
			if p.Memory <= 0 || p.User == "" || !strings.Contains(p.Command, "test") {
				t.Fatalf("this process: %+v", p)
			}
			return
		}
	}
	t.Fatalf("this process (%d) is not in the list of %d", os.Getpid(), list.Total)
}

// Real output of processScript in a gVisor and a runc den (a WSL test machine),
// each with one busy loop under a 1 CPU limit, run through the exec wrapper.
// gVisor counts CPU ticks coarsely: 1 s of one loop reads 0.89 cores there.
func TestParseProcessesReal(t *testing.T) {
	for _, name := range []string{"procs-gvisor.txt", "procs-runc.txt"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		list := parseProcesses(data)
		top := list.Processes[0]
		if top.Name != "sh" || top.CPU < 0.8 || top.CPU > 1.2 || top.User != "knoll" {
			t.Errorf("%s: top %+v", name, top)
		}
		for _, p := range list.Processes {
			if strings.Contains(p.Command, "snap()") || p.Name == "sleep" && p.Command == "sleep 1" || p.Name == "cat" {
				t.Errorf("%s: the measurement is in the list: %+v", name, p)
			}
		}
	}
}

// The collector lists the containers every 5 minutes, not every cycle, and still
// measures a den that started after the last list.
func TestCollectorListsOncePerMinute(t *testing.T) {
	for _, noIdentity := range []bool{false, true} {
		t.Run(fmt.Sprintf("no identity %v", noIdentity), func(t *testing.T) { testCollectorLists(t, noIdentity) })
	}
}

func testCollectorLists(t *testing.T, noIdentity bool) {
	f := seedImages(newFake())
	f.newIdentity = noIdentity
	seq := &statsSeq{base: time.Now()}
	f.statsHook = seq.stats
	r := newTestRunner(t, tempHome(t), f, Config{})
	r.cfg.MetricsOff = false
	clock := newClock()
	r.now = clock.now
	ctx := context.Background()
	a, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, a.ID, model.StateRunning)
	lists := func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.lists }
	r.collect(ctx)
	before := lists()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	start := lists()
	for range 3 {
		clock.add(10 * time.Second)
		r.collect(ctx)
	}
	if n := lists() - start; n != 0 {
		t.Fatalf("%d lists in 30 s after the first (%d)", n, before)
	}
	cur, err := r.MetricsCurrent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rated := 0
	for _, u := range cur.Dens {
		if !u.At.IsZero() {
			rated++
		}
	}
	if rated != 2 {
		t.Fatalf("rated dens %d, want 2: %+v", rated, cur.Dens)
	}
	clock.add(metricsListEvery)
	r.collect(ctx)
	if lists() == start {
		t.Fatal("no list after metricsListEvery")
	}
}
