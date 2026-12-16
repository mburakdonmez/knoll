package runner

import (
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// containerSample is what two stats samples of one container give.
type containerSample struct {
	At       time.Time
	CPU      float64 // cores, averaged since the previous sample
	Memory   int64   // working set
	MemLimit int64
	NetRx    int64
	NetTx    int64
	BlockR   int64
	BlockW   int64
	PIDs     int
	// Rates per second since the previous sample.
	NetRxRate, NetTxRate, BlockRRate, BlockWRate float64
	// Rated is false for the first sample and after a restart of the
	// container: CPU and the rates are then 0, not a spike.
	Rated bool
}

// sampleOf computes the sample of cur. prev is the previous stats of the
// same container (ok false: none). A counter that goes down means the
// container started again: cur is then a new start.
func sampleOf(prev backend.ContainerStats, ok bool, cur backend.ContainerStats) containerSample {
	s := containerSample{
		At: cur.Read, Memory: cur.WorkingSet(), MemLimit: cur.MemLimit,
		NetRx: cur.NetRx, NetTx: cur.NetTx, BlockR: cur.BlockRead, BlockW: cur.BlockWrite, PIDs: cur.PIDs,
	}
	if !ok || !cur.Read.After(prev.Read) || cur.CPUTotal < prev.CPUTotal ||
		cur.NetRx < prev.NetRx || cur.NetTx < prev.NetTx || cur.BlockRead < prev.BlockRead || cur.BlockWrite < prev.BlockWrite {
		return s
	}
	dt := cur.Read.Sub(prev.Read).Seconds()
	s.CPU = float64(cur.CPUTotal-prev.CPUTotal) / 1e9 / dt
	s.NetRxRate = float64(cur.NetRx-prev.NetRx) / dt
	s.NetTxRate = float64(cur.NetTx-prev.NetTx) / dt
	s.BlockRRate = float64(cur.BlockRead-prev.BlockRead) / dt
	s.BlockWRate = float64(cur.BlockWrite-prev.BlockWrite) / dt
	s.Rated = true
	return s
}

// cpuShare is the cores used between two readings of busy and total CPU
// time of a machine with cpus CPUs.
func cpuShare(busy0, total0, busy1, total1 float64, cpus int) (float64, bool) {
	dt := total1 - total0
	if dt <= 0 || busy1 < busy0 {
		return 0, false
	}
	return (busy1 - busy0) / dt * float64(cpus), true
}

// rate is the per-second change of a counter; ok is false after a reset.
func rate(prev, cur int64, dt time.Duration) (float64, bool) {
	if dt <= 0 || cur < prev {
		return 0, false
	}
	return float64(cur-prev) / dt.Seconds(), true
}

// denPoint is the history point of a sample.
func denPoint(s containerSample, disk int64) model.MetricPoint {
	return model.MetricPoint{
		T: s.At, CPU: s.CPU, CPUMax: s.CPU, Memory: s.Memory, MemoryMax: s.Memory,
		NetRxRate: s.NetRxRate, NetTxRate: s.NetTxRate, BlockRead: s.BlockRRate, BlockWrite: s.BlockWRate,
		PIDs: s.PIDs, Disk: disk,
	}
}

// nodePoint is the history point of a node sample.
func nodePoint(n model.NodeUsage) model.MetricPoint {
	return model.MetricPoint{
		T: n.At, CPU: n.CPU, CPUMax: n.CPU, Memory: n.Memory, MemoryMax: n.Memory,
		NetRxRate: n.NetRxRate, NetTxRate: n.NetTxRate, Disk: n.DiskTotal - n.DiskFree, Dens: n.Dens,
	}
}

// historyPlan is how GET /api/v1/metrics/... reads a range.
type historyPlan struct {
	From, To time.Time
	Step     int // seconds, a multiple of the tier resolution
	Tier     int
}

const (
	maxHistoryRange  = 400 * 24 * time.Hour
	maxHistoryPoints = 2000
	// historySlack lets a range that starts a little before the retention
	// of a tier still use it (the clocks of the client and the node differ).
	historySlack = 5 * time.Minute
)

// planHistory checks a range and picks the tier: the finest one that keeps
// from and whose resolution is at most the step. The step defaults to the
// range / 360 and is never below the resolution of the tier.
func planHistory(now, from, to time.Time, step, historyDays int) (historyPlan, error) {
	if to.IsZero() {
		to = now
	}
	if from.IsZero() {
		from = to.Add(-time.Hour)
	}
	if from.After(to) {
		return historyPlan{}, badRequest("from must not be after to")
	}
	span := to.Sub(from)
	if span > maxHistoryRange {
		return historyPlan{}, badRequest("the range must not be longer than 400 days")
	}
	if step < 0 {
		return historyPlan{}, badRequest("step must be a positive number of seconds")
	}
	want := step
	if want == 0 {
		want = max(int((span+359*time.Second)/(360*time.Second)), 1)
	}
	// Retention grows with the tier, so the first tier that keeps from is the finest.
	tier := store.MetricTiers - 1
	for t := range store.MetricTiers {
		if !from.Before(now.Add(-store.MetricRetention(t, historyDays) - historySlack)) {
			tier = t
			break
		}
	}
	res := int(store.MetricResolution(tier) / time.Second)
	step = max(want, res)
	step = (step + res - 1) / res * res
	if points := int(span/time.Second)/step + 1; points > maxHistoryPoints {
		return historyPlan{}, badRequest("the range has %d steps of %d s; at most %d are allowed: use a larger step", points, step, maxHistoryPoints)
	}
	return historyPlan{From: from, To: to, Step: step, Tier: tier}, nil
}

// stepPoints averages points into steps of plan.Step (max fields: max).
// Steps without points are left out.
func stepPoints(pts []model.MetricPoint, step int) []model.MetricPoint {
	out := []model.MetricPoint{}
	var bucket []model.MetricPoint
	var cur int64
	flush := func() {
		if len(bucket) > 0 {
			out = append(out, store.Aggregate(time.Unix(cur, 0).UTC(), bucket))
			bucket = bucket[:0]
		}
	}
	s := int64(step)
	for _, p := range pts {
		b := p.T.Unix() / s * s
		if b != cur {
			flush()
			cur = b
		}
		bucket = append(bucket, p)
	}
	flush()
	return out
}
