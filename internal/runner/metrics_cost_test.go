//go:build !windows

package runner

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// TestCollectorCost runs one hour of cycles (360) for 10 and 50 dens: the
// budget is 2 % of one core. Each stats call decodes a real engine answer.
func TestCollectorCost(t *testing.T) {
	if raceEnabled || testing.Short() {
		t.Skip("CPU time needs a build without -race")
	}
	fixture, err := os.ReadFile(filepath.Join("..", "backend", "docker", "testdata", "stats-runc.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{10, 50} {
		pct := collectorCost(t, n, fixture)
		t.Logf("%d dens: %.3f %% of one core at a %s interval", n, pct, metricsInterval)
		if pct >= 2 {
			t.Errorf("%d dens: %.2f %% of one core, budget 2 %%", n, pct)
		}
	}
}

func collectorCost(t *testing.T, n int, fixture []byte) float64 {
	f := seedImages(newFake())
	var mu sync.Mutex
	calls := map[string]int{}
	f.statsHook = func(id string) (backend.ContainerStats, error) {
		st, err := docker.ParseStats(bytes.NewReader(fixture))
		if err != nil {
			return st, err
		}
		mu.Lock()
		i := calls[id]
		calls[id]++
		mu.Unlock()
		st.Read = st.Read.Add(time.Duration(i) * metricsInterval)
		st.CPUTotal += uint64(i) * 3e9
		st.NetRx += int64(i) * 2e6
		st.BlockWrite += int64(i) * 1e5
		return st, nil
	}
	r := newTestRunner(t, tempHome(t), f, Config{})
	clock := newClock()
	r.now = clock.now
	ctx := context.Background()
	for i := range n {
		id := fmt.Sprintf("%012x", i+1)
		cid := fmt.Sprintf("c%063x", i+1)
		f.addContainer(backend.Container{ID: cid, Name: "knoll-" + id, Image: "img", ImageID: "sha256:img", Running: true, Status: "running",
			Labels: map[string]string{backend.LabelManaged: "true", backend.LabelNode: r.nodeID, backend.LabelDen: id}})
		rec := store.Record{Den: model.Den{ID: id, Name: "b" + id, Kind: model.KindShell, Isolation: model.RuntimeRunc,
			Image: "img", State: model.StateRunning, Engine: model.EngineDocker, CreatedAt: clock.now(),
			Resources: model.Resources{CPUs: 1, MemoryMB: 2048}}, ContainerID: cid}
		if err := r.store.Insert(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	r.collect(ctx) // first cycle: connects, reads the engine info
	const cycles = 360
	start := cpuTime()
	for range cycles {
		clock.add(metricsInterval)
		r.collect(ctx)
	}
	perCycle := cpuTime() - start
	perCycle /= cycles
	if pts, err := r.store.MetricPoints(ctx, fmt.Sprintf("%012x", 1), 1, clock.now().Add(-time.Hour), clock.now()); err != nil || len(pts) < 55 {
		t.Fatalf("minute rollups after an hour: %d, %v", len(pts), err)
	}
	t.Logf("%d dens: %v CPU per cycle", n, perCycle)
	return float64(perCycle) / float64(metricsInterval) * 100
}

// cpuTime is the user and system CPU time of this process.
func cpuTime() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
