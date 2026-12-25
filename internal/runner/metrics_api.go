package runner

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// MetricsCurrent is GET /api/v1/metrics/current: the latest sample of the
// node and of every den in the caller's link scope. A den that does
// not run has a zero At.
func (r *Runner) MetricsCurrent(ctx context.Context) (model.MetricsCurrent, error) {
	recs, err := r.list(ctx)
	if err != nil {
		return model.MetricsCurrent{}, err
	}
	infos := map[string]backend.EngineInfo{}
	for _, e := range r.attachedEngines(ctx) {
		infos[e.id] = e.info
	}
	vnc, ports := r.vncClients(), r.portConns.perDen()
	m := r.metrics
	m.mu.Lock()
	defer m.mu.Unlock()
	out := model.MetricsCurrent{Node: m.node, Dens: []model.DenUsage{}}
	if out.Node.NodeID == "" {
		out.Node = model.NodeUsage{NodeID: r.nodeID, OS: runtime.GOOS, CPUs: runtime.NumCPU(), Engines: []model.EngineUsage{}}
	}
	for _, rec := range recs {
		if !visible(ctx, rec) {
			continue
		}
		info := infos[rec.Engine]
		u := model.DenUsage{
			DenID: rec.ID, Name: rec.Name, Kind: rec.Kind, Engine: rec.Engine, Isolation: rec.Isolation, State: rec.State,
			CPULimit: rec.Resources.CPUs, NodeCPUs: info.NCPU, MemoryLimit: int64(rec.Resources.MemoryMB) << 20,
			VNCClients: vnc[rec.ID], PortConns: ports[rec.ID], LastActiveAt: rec.LastActiveAt,
			Notes: denNotes(rec.Isolation, engineVM(info)),
		}
		if u.MemoryLimit == 0 {
			u.MemoryLimit = info.MemoryBytes
		}
		if rw, home, at := m.diskOf(rec, rec.ContainerID); !at.IsZero() {
			u.DiskRW, u.DiskHome, u.DiskAt = rw, home, &at
			u.DiskImage = m.disk[rec.Engine].ImageSize[m.images[rec.ContainerID]]
		}
		if s, ok := m.samples[rec.ContainerID]; ok && rec.State == model.StateRunning {
			u.At, u.CPU, u.Memory, u.PIDs = s.At, s.CPU, s.Memory, s.PIDs
			u.NetRx, u.NetTx, u.NetRxRate, u.NetTxRate = s.NetRx, s.NetTx, s.NetRxRate, s.NetTxRate
			u.BlockRead, u.BlockWrite, u.BlockReadRate, u.BlockWriteRate = s.BlockR, s.BlockW, s.BlockRRate, s.BlockWRate
			if rec.Resources.MemoryMB == 0 && s.MemLimit > 0 {
				u.MemoryLimit = s.MemLimit
			}
		}
		if cid, ok := m.encoders[rec.ID]; ok {
			if s, ok := m.samples[cid]; ok {
				u.RecordingCPU, u.RecordingMemory = s.CPU, s.Memory
			}
		}
		out.Dens = append(out.Dens, u)
	}
	return out, nil
}

// HistoryQuery is the range of a history request. Zero values take the
// defaults: to now, from to - 1 h, step range / 360.
type HistoryQuery struct {
	From, To time.Time
	Step     int // seconds
}

// MetricsHistory is GET /api/v1/metrics/node (denID "") and
// GET /api/v1/metrics/dens/{id}. A deleted den keeps its history
// MetricsKeepDeleted, in the link scope it had.
func (r *Runner) MetricsHistory(ctx context.Context, denID string, q HistoryQuery) (model.MetricHistory, error) {
	h := model.MetricHistory{DenID: denID, NodeID: r.nodeID, Points: []model.MetricPoint{}}
	if denID == "" {
		h.CPULimit = float64(runtime.NumCPU())
		h.MemoryLimit = int64(hostinfo.Capacity(r.cfg.Home).MemoryMB) << 20
		r.metrics.mu.Lock()
		h.Notes = r.metrics.node.Notes
		r.metrics.mu.Unlock()
	} else {
		res, isolation, engine, err := r.historyDen(ctx, denID)
		if err != nil {
			return h, err
		}
		h.CPULimit, h.MemoryLimit = res.CPUs, int64(res.MemoryMB)<<20
		vm := false
		for _, e := range r.attachedEngines(ctx) {
			if e.id == engine {
				vm = engineVM(e.info)
			}
		}
		h.Notes = denNotes(isolation, vm)
	}
	plan, err := planHistory(r.now(), q.From, q.To, q.Step, r.cfg.MetricsHistoryDays)
	if err != nil {
		return h, err
	}
	h.From, h.To, h.Step = plan.From, plan.To, plan.Step
	if r.cfg.MetricsOff {
		return h, nil
	}
	pts, err := r.store.MetricPoints(ctx, denID, plan.Tier, plan.From, plan.To)
	if err != nil {
		return h, err
	}
	h.Points = stepPoints(pts, plan.Step)
	return h, nil
}

// historyDen finds a den, or a deleted one that still has history,
// in the caller's link scope.
func (r *Runner) historyDen(ctx context.Context, id string) (model.Resources, string, string, error) {
	if !model.ValidDenID(id) {
		return model.Resources{}, "", "", notFound("no den %q on this node", id)
	}
	rec, err := r.store.Get(ctx, id)
	if err == nil && visible(ctx, rec) {
		return rec.Resources, rec.Isolation, rec.Engine, nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return model.Resources{}, "", "", err
	}
	d, err := r.store.DeletedDen(ctx, id)
	if err == nil && visible(ctx, store.Record{LinkID: d.LinkID}) {
		return d.Resources, d.Isolation, d.Engine, nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return model.Resources{}, "", "", err
	}
	return model.Resources{}, "", "", notFound("no den %q on this node", id)
}
