package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestMetricChunkRoundTrip(t *testing.T) {
	s, path := openTemp(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	var want []model.MetricPoint
	for i := range 200 { // crosses chunk rows (15 min each)
		want = append(want, model.MetricPoint{
			T: base.Add(time.Duration(i) * 10 * time.Second), CPU: 0.25 + float64(i%7)/10, Memory: int64(100+i) << 20,
			NetRxRate: float64(i * 1000), NetTxRate: 12, BlockRead: 0, BlockWrite: float64(i * 3), PIDs: 30 + i%3,
			Disk: 5 << 30, Dens: i % 4,
		})
		want[i].CPUMax, want[i].MemoryMax = want[i].CPU, want[i].Memory
	}
	// Two appends: the second continues the chunk the first wrote.
	if err := s.AppendMetrics(ctx, 0, map[string][]model.MetricPoint{"b1": want[:50]}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendMetrics(ctx, 0, map[string][]model.MetricPoint{"b1": want[50:]}); err != nil {
		t.Fatal(err)
	}
	check := func(s *Store) {
		t.Helper()
		got, err := s.MetricPoints(ctx, "b1", 0, base, base.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("%d points, want %d", len(got), len(want))
		}
		for i := range want {
			g, w := got[i], want[i]
			if !g.T.Equal(w.T) || math.Abs(g.CPU-w.CPU) > 0.001 || g.Memory != w.Memory || g.NetRxRate != w.NetRxRate ||
				g.BlockWrite != w.BlockWrite || g.PIDs != w.PIDs || g.Disk != w.Disk || g.Dens != w.Dens || g.CPUMax != g.CPU {
				t.Fatalf("point %d:\n got %+v\nwant %+v", i, g, w)
			}
		}
	}
	check(s)
	// A new process has no cached tails: it reads the chunk to continue it.
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	more := want[len(want)-1]
	more.T = more.T.Add(10 * time.Second)
	more.PIDs = 99
	if err := s2.AppendMetrics(ctx, 0, map[string][]model.MetricPoint{"b1": {more}}); err != nil {
		t.Fatal(err)
	}
	want = append(want, more)
	check(s2)
}

func TestMetricRollups(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	start := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	// Fill 2 h of samples like the collector: append, then roll up.
	for i := range 720 {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		cpu := 1.0
		if i%6 == 0 {
			cpu = 4 // one spike a minute
		}
		p := model.MetricPoint{T: at, CPU: cpu, CPUMax: cpu, Memory: 600 << 20, MemoryMax: 600 << 20, PIDs: 10}
		if err := s.AppendMetrics(ctx, 0, map[string][]model.MetricPoint{"b1": {p}, "": {p}}); err != nil {
			t.Fatal(err)
		}
		if err := s.RollupMetrics(ctx, at.Add(10*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	end := start.Add(2 * time.Hour)
	mins, err := s.MetricPoints(ctx, "b1", 1, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(mins) != 120 {
		t.Fatalf("%d minute points, want 120", len(mins))
	}
	for _, p := range mins {
		if math.Abs(p.CPU-1.5) > 0.001 || p.CPUMax != 4 || p.Memory != 600<<20 || p.PIDs != 10 {
			t.Fatalf("minute point %+v: want cpu 1.5, max 4", p)
		}
	}
	q, err := s.MetricPoints(ctx, "", 2, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(q) != 8 || math.Abs(q[0].CPU-1.5) > 0.001 || q[0].CPUMax != 4 || !q[0].T.Equal(start) {
		t.Fatalf("15 min points: %d, first %+v", len(q), q)
	}
	h, err := s.MetricPoints(ctx, "b1", 3, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != 2 || math.Abs(h[1].CPU-1.5) > 0.001 || h[1].CPUMax != 4 {
		t.Fatalf("hour points: %+v", h)
	}
	// A second rollup of the same time adds nothing.
	if err := s.RollupMetrics(ctx, end); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.MetricPoints(ctx, "b1", 1, start, end); len(again) != 120 {
		t.Fatalf("rollup again: %d minute points", len(again))
	}
}

func TestMetricRetentionAndPurge(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Hour)
	live, gone := sample("aaaaaaaaaaaa", "live"), sample("bbbbbbbbbbbb", "gone")
	gone.LinkID = "link-1"
	for _, r := range []Record{live, gone} {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	add := func(series string, tier int, at time.Time) {
		t.Helper()
		if err := s.AppendMetrics(ctx, tier, map[string][]model.MetricPoint{series: {{T: at, CPU: 1, CPUMax: 1}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{live.ID, gone.ID, "orphan000000", ""} {
		add(id, 0, now.Add(-3*time.Hour))
		add(id, 0, now)
		add(id, 3, now.Add(-400*24*time.Hour))
		add(id, 3, now.Add(-10*24*time.Hour))
	}
	if err := s.Delete(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	d, err := s.DeletedDen(ctx, gone.ID)
	if err != nil || d.Name != "gone" || d.LinkID != "link-1" || d.Isolation != "runsc" || d.Resources.MemoryMB != 2048 {
		t.Fatalf("deleted den %+v, %v", d, err)
	}
	count := func(series string, tier int) int {
		t.Helper()
		pts, err := s.MetricPoints(ctx, series, tier, now.Add(-500*24*time.Hour), now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return len(pts)
	}
	if err := s.PruneMetrics(ctx, now, 365); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{live.ID, gone.ID, ""} {
		if n := count(id, 0); n != 1 {
			t.Errorf("series %q tier 0: %d points after prune, want 1 (the old one goes)", id, n)
		}
		if n := count(id, 3); n != 1 {
			t.Errorf("series %q tier 3: %d points after prune, want 1", id, n)
		}
	}
	if n := count("orphan000000", 3); n != 0 {
		t.Errorf("orphan series: %d points, want 0", n)
	}
	// 8 days after the delete the history of the deleted den goes.
	later := time.Now().Add(8 * 24 * time.Hour)
	add(live.ID, 0, later)
	if err := s.PruneMetrics(ctx, later, 365); err != nil {
		t.Fatal(err)
	}
	if n := count(gone.ID, 3); n != 0 {
		t.Errorf("deleted den: %d points 8 days after the delete", n)
	}
	if _, err := s.DeletedDen(ctx, gone.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted den after purge: %v", err)
	}
	if n := count(live.ID, 3); n != 1 {
		t.Errorf("live den: %d hour points", n)
	}
}

// TestMetricsSizeYear fills 100 dens and the node for the full retention
// of every tier and checks the size of knoll.db after VACUUM.
func TestMetricsSizeYear(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	s, path := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 101 {
		series := ""
		if i > 0 {
			series = fmt.Sprintf("b%011d", i)
		}
		g := newSeriesGen(rng, series == "")
		for tier := MetricTiers - 1; tier >= 0; tier-- {
			res := MetricResolution(tier)
			keep := MetricRetention(tier, DefaultMetricsHistoryDays)
			var pts []model.MetricPoint
			for at := now.Add(-keep).Truncate(res); !at.After(now); at = at.Add(res) {
				pts = append(pts, g.point(at, tier > 0))
			}
			if err := s.AppendMetrics(ctx, tier, map[string][]model.MetricPoint{series: pts}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mb := float64(fi.Size()) / (1 << 20)
	t.Logf("knoll.db with 100 dens and the node, %d days: %.1f MB", DefaultMetricsHistoryDays, mb)
	if mb > 50 {
		t.Fatalf("knoll.db is %.1f MB, budget 50 MB", mb)
	}
}

// seriesGen makes values like a real den: a daily rhythm, noise, bursts
// of network and disk IO, memory and disk that drift.
type seriesGen struct {
	rng                   *rand.Rand
	node                  bool
	cpu, mem, pids, disk  float64
	burstRx, burstBlock   float64
	memLimit, diskGrowths float64
}

func newSeriesGen(rng *rand.Rand, node bool) *seriesGen {
	g := &seriesGen{rng: rng, node: node, cpu: 0.05 + rng.Float64()*1.5, mem: float64(200+rng.IntN(2800)) * (1 << 20),
		pids: float64(20 + rng.IntN(130)), disk: float64(1+rng.IntN(20)) * (1 << 30)}
	if node {
		g.cpu, g.mem, g.pids, g.disk = 30, 120<<30, 0, 900<<30
	}
	return g
}

func (g *seriesGen) point(at time.Time, rollup bool) model.MetricPoint {
	r := g.rng
	day := 0.6 + 0.4*math.Sin(float64(at.Unix()%86400)/86400*2*math.Pi)
	cpu := g.cpu * day * math.Exp(r.NormFloat64()*0.4)
	g.mem = max(g.mem*(1+r.NormFloat64()*0.01), 50<<20)
	if r.IntN(20) == 0 {
		g.pids = max(g.pids+float64(r.IntN(7)-3), 1)
	}
	if r.IntN(30) == 0 {
		g.disk += float64(r.IntN(50 << 20))
	}
	rx, tx := r.Float64()*4000, r.Float64()*1500
	if r.IntN(4) == 0 {
		rx += r.Float64() * (2 << 20)
		tx += r.Float64() * (200 << 10)
	}
	rd, wr := 0.0, r.Float64()*2000
	if r.IntN(6) == 0 {
		rd, wr = r.Float64()*(8<<20), r.Float64()*(4<<20)
	}
	p := model.MetricPoint{T: at, CPU: cpu, CPUMax: cpu, Memory: int64(g.mem), MemoryMax: int64(g.mem),
		NetRxRate: rx, NetTxRate: tx, BlockRead: rd, BlockWrite: wr, PIDs: int(g.pids), Disk: int64(g.disk)}
	if rollup {
		p.CPUMax = cpu * (1 + r.Float64()*1.5)
		p.MemoryMax = int64(g.mem * (1 + r.Float64()*0.1))
	}
	if g.node {
		p.Dens = 100
	}
	return p
}
