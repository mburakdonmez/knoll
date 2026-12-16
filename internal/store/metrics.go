package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Metric history: one series per den (its id) and one for the node (""),
// packed into chunk rows. Tiers: 10 s/1 h, 1 min/24 h, 15 min/30 days, 1 h/metrics_history_days.
const metricSchema = `
CREATE TABLE IF NOT EXISTS metric_chunks (
	series TEXT NOT NULL,
	tier   INTEGER NOT NULL,
	start  INTEGER NOT NULL,
	data   BLOB NOT NULL,
	PRIMARY KEY (series, tier, start)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS metric_rollups (
	tier INTEGER PRIMARY KEY,
	done INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS metric_dens (
	id         TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	kind       TEXT NOT NULL,
	engine     TEXT NOT NULL,
	isolation  TEXT NOT NULL,
	link_id    TEXT NOT NULL,
	cpus       REAL NOT NULL,
	memory_mb  INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL
);`

// MetricTiers is the number of tiers.
const MetricTiers = 4

// DefaultMetricsHistoryDays is the retention of tier 3 (config metrics_history_days).
const DefaultMetricsHistoryDays = 365

// MetricsKeepDeleted is how long the history of a deleted den stays.
const MetricsKeepDeleted = 7 * 24 * time.Hour

var (
	metricRes  = [MetricTiers]int64{10, 60, 15 * 60, 3600}                    // seconds per point
	metricSpan = [MetricTiers]int64{15 * 60, 6 * 3600, 3 * 86400, 15 * 86400} // seconds per chunk row
)

// MetricResolution is the time between two points of tier.
func MetricResolution(tier int) time.Duration { return time.Duration(metricRes[tier]) * time.Second }

// MetricRetention is how long tier keeps its points.
func MetricRetention(tier, historyDays int) time.Duration {
	switch tier {
	case 0:
		return time.Hour
	case 1:
		return 24 * time.Hour
	case 2:
		return 30 * 24 * time.Hour
	}
	if historyDays <= 0 {
		historyDays = DefaultMetricsHistoryDays
	}
	return time.Duration(historyDays) * 24 * time.Hour
}

// A point is packed as varints: the slot (time / resolution) and the
// fields, each as the difference to the previous point of the chunk.
const packedFields = 11

type packed [packedFields]int64

// pack turns p into integers: CPU in millicores, memory and disk in KiB,
// rates in bytes per second. The max fields are kept as the excess over the
// average, which is 0 for samples.
func pack(p model.MetricPoint) packed {
	cpu, cpuMax := milli(p.CPU), milli(p.CPUMax)
	mem, memMax := p.Memory>>10, p.MemoryMax>>10
	return packed{
		cpu, max(cpuMax-cpu, 0), mem, max(memMax-mem, 0),
		round(p.NetRxRate), round(p.NetTxRate), round(p.BlockRead), round(p.BlockWrite),
		int64(p.PIDs), p.Disk >> 10, int64(p.Dens),
	}
}

func (v packed) point(t time.Time) model.MetricPoint {
	return model.MetricPoint{
		T: t, CPU: float64(v[0]) / 1000, CPUMax: float64(v[0]+v[1]) / 1000,
		Memory: v[2] << 10, MemoryMax: (v[2] + v[3]) << 10,
		NetRxRate: float64(v[4]), NetTxRate: float64(v[5]), BlockRead: float64(v[6]), BlockWrite: float64(v[7]),
		PIDs: int(v[8]), Disk: v[9] << 10, Dens: int(v[10]),
	}
}

func milli(f float64) int64 { return round(f * 1000) }

func round(f float64) int64 {
	if f <= 0 || math.IsNaN(f) {
		return 0
	}
	if f > math.MaxInt64/2 {
		return math.MaxInt64 / 2
	}
	return int64(math.Round(f))
}

// chunkTail is the last point of a chunk: the base of the next difference.
type chunkTail struct {
	start int64
	slot  int64
	v     packed
}

type tailKey struct {
	series string
	tier   int
}

// metricTails caches the tail of the newest chunk of each series and tier,
// so an append does not read the chunk.
type metricTails struct {
	mu sync.Mutex
	m  map[tailKey]chunkTail
}

func (c *metricTails) get(k tailKey, start int64) (chunkTail, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.m[k]
	return t, ok && t.start == start
}

func (c *metricTails) put(m map[tailKey]chunkTail) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[tailKey]chunkTail{}
	}
	for k, t := range m {
		c.m[k] = t
	}
}

func (c *metricTails) clear() {
	c.mu.Lock()
	c.m = nil
	c.mu.Unlock()
}

// appendPoints packs pts after tail into buf.
func appendPoints(buf []byte, tail *chunkTail, res int64, pts []model.MetricPoint) []byte {
	for _, p := range pts {
		slot := (p.T.Unix() - tail.start) / res
		v := pack(p)
		buf = binary.AppendVarint(buf, slot-tail.slot)
		for i := range v {
			buf = binary.AppendVarint(buf, v[i]-tail.v[i])
		}
		tail.slot, tail.v = slot, v
	}
	return buf
}

// decodeChunk unpacks the points of a chunk and returns its tail.
func decodeChunk(data []byte, start, res int64, fn func(model.MetricPoint)) (chunkTail, error) {
	tail := chunkTail{start: start}
	for len(data) > 0 {
		d, n := binary.Varint(data)
		if n <= 0 {
			return tail, errors.New("metric chunk: bad varint")
		}
		data = data[n:]
		tail.slot += d
		for i := range tail.v {
			d, n := binary.Varint(data)
			if n <= 0 {
				return tail, errors.New("metric chunk: truncated point")
			}
			data = data[n:]
			tail.v[i] += d
		}
		if fn != nil {
			fn(tail.v.point(time.Unix(start+tail.slot*res, 0).UTC()))
		}
	}
	return tail, nil
}

// AppendMetrics adds points to tier, by series. The points of a series
// must be in time order and newer than the points it has.
func (s *Store) AppendMetrics(ctx context.Context, tier int, pts map[string][]model.MetricPoint) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tails, err := s.appendTx(ctx, tx, tier, pts)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.tails.put(tails)
	return nil
}

func (s *Store) appendTx(ctx context.Context, tx *sql.Tx, tier int, pts map[string][]model.MetricPoint) (map[tailKey]chunkTail, error) {
	if tier < 0 || tier >= MetricTiers {
		return nil, fmt.Errorf("metric tier %d", tier)
	}
	res, span := metricRes[tier], metricSpan[tier]
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO metric_chunks (series, tier, start, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (series, tier, start) DO UPDATE SET data = data || excluded.data`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	out := map[tailKey]chunkTail{}
	var buf []byte
	for series, list := range pts {
		k := tailKey{series, tier}
		for len(list) > 0 {
			start := floorDiv(list[0].T.Unix(), span) * span
			n := 1
			for n < len(list) && floorDiv(list[n].T.Unix(), span)*span == start {
				n++
			}
			tail, ok := out[k]
			if !ok || tail.start != start {
				if tail, ok = s.tails.get(k, start); !ok {
					if tail, err = readTail(ctx, tx, series, tier, start); err != nil {
						return nil, err
					}
				}
			}
			buf = appendPoints(buf[:0], &tail, res, list[:n])
			if _, err := stmt.ExecContext(ctx, series, tier, start, buf); err != nil {
				return nil, err
			}
			out[k] = tail
			list = list[n:]
		}
	}
	return out, nil
}

func readTail(ctx context.Context, tx *sql.Tx, series string, tier int, start int64) (chunkTail, error) {
	var data []byte
	err := tx.QueryRowContext(ctx, `SELECT data FROM metric_chunks WHERE series = ? AND tier = ? AND start = ?`, series, tier, start).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return chunkTail{start: start}, nil
	}
	if err != nil {
		return chunkTail{}, err
	}
	return decodeChunk(data, start, metricRes[tier], nil)
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

// MetricPoints returns the points of series in tier from from to to (both
// included), in time order.
func (s *Store) MetricPoints(ctx context.Context, series string, tier int, from, to time.Time) ([]model.MetricPoint, error) {
	out := []model.MetricPoint{}
	err := s.scanMetrics(ctx, s.db, tier, &series, from.Unix(), to.Unix()+1, func(_ string, p model.MetricPoint) {
		out = append(out, p)
	})
	slices.SortStableFunc(out, func(a, b model.MetricPoint) int { return a.T.Compare(b.T) })
	return out, err
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// scanMetrics calls fn for each point of tier in [from, to) (unix seconds),
// of one series or of all (series nil).
func (s *Store) scanMetrics(ctx context.Context, q querier, tier int, series *string, from, to int64, fn func(string, model.MetricPoint)) error {
	query := `SELECT series, start, data FROM metric_chunks WHERE tier = ? AND start > ? AND start < ?`
	args := []any{tier, from - metricSpan[tier], to}
	if series != nil {
		query += ` AND series = ?`
		args = append(args, *series)
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var start int64
		var data []byte
		if err := rows.Scan(&name, &start, &data); err != nil {
			return err
		}
		if _, err := decodeChunk(data, start, metricRes[tier], func(p model.MetricPoint) {
			if t := p.T.Unix(); t >= from && t < to {
				fn(name, p)
			}
		}); err != nil {
			return fmt.Errorf("series %q tier %d chunk %d: %w", name, tier, start, err)
		}
	}
	return rows.Err()
}

// Aggregate is the average of pts (the max of the *Max fields) at t.
func Aggregate(t time.Time, pts []model.MetricPoint) model.MetricPoint {
	out := model.MetricPoint{T: t}
	if len(pts) == 0 {
		return out
	}
	var pids, dens, mem, disk float64
	for _, p := range pts {
		out.CPU += p.CPU
		out.CPUMax = max(out.CPUMax, p.CPUMax)
		mem += float64(p.Memory)
		out.MemoryMax = max(out.MemoryMax, p.MemoryMax)
		out.NetRxRate += p.NetRxRate
		out.NetTxRate += p.NetTxRate
		out.BlockRead += p.BlockRead
		out.BlockWrite += p.BlockWrite
		pids += float64(p.PIDs)
		disk += float64(p.Disk)
		dens += float64(p.Dens)
	}
	n := float64(len(pts))
	out.CPU /= n
	out.NetRxRate /= n
	out.NetTxRate /= n
	out.BlockRead /= n
	out.BlockWrite /= n
	out.Memory = int64(math.Round(mem / n))
	out.PIDs = int(math.Round(pids / n))
	out.Disk = int64(math.Round(disk / n))
	out.Dens = int(math.Round(dens / n))
	return out
}

// RollupMetrics adds the points of each tier from the finer tier, for the
// steps that ended at now. It remembers how far each tier is done.
func (s *Store) RollupMetrics(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tails := map[tailKey]chunkTail{}
	for tier := 1; tier < MetricTiers; tier++ {
		res := metricRes[tier]
		end := floorDiv(now.Unix(), res) * res
		var done int64
		err := tx.QueryRowContext(ctx, `SELECT done FROM metric_rollups WHERE tier = ?`, tier).Scan(&done)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if done == 0 {
			done = floorDiv(now.Add(-MetricRetention(tier-1, 0)).Unix(), res) * res
		}
		if end <= done {
			continue
		}
		buckets := map[string]map[int64][]model.MetricPoint{}
		if err := s.scanMetrics(ctx, tx, tier-1, nil, done, end, func(series string, p model.MetricPoint) {
			b := buckets[series]
			if b == nil {
				b = map[int64][]model.MetricPoint{}
				buckets[series] = b
			}
			slot := floorDiv(p.T.Unix(), res) * res
			b[slot] = append(b[slot], p)
		}); err != nil {
			return err
		}
		pts := make(map[string][]model.MetricPoint, len(buckets))
		for series, b := range buckets {
			list := make([]model.MetricPoint, 0, len(b))
			for slot, ps := range b {
				list = append(list, Aggregate(time.Unix(slot, 0).UTC(), ps))
			}
			slices.SortFunc(list, func(a, b model.MetricPoint) int { return a.T.Compare(b.T) })
			pts[series] = list
		}
		t, err := s.appendTx(ctx, tx, tier, pts)
		if err != nil {
			return err
		}
		for k, v := range t {
			tails[k] = v
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO metric_rollups (tier, done) VALUES (?, ?)
			ON CONFLICT (tier) DO UPDATE SET done = excluded.done`, tier, end); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.tails.put(tails)
	return nil
}

// PruneMetrics removes the chunks older than the retention of their tier,
// the history of dens deleted more than MetricsKeepDeleted ago, and the
// history of dens the node does not know.
func (s *Store) PruneMetrics(ctx context.Context, now time.Time, historyDays int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var removed int64
	exec := func(query string, args ...any) error {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		removed += n
		return nil
	}
	for tier := range MetricTiers {
		cut := now.Add(-MetricRetention(tier, historyDays)).Unix()
		if err := exec(`DELETE FROM metric_chunks WHERE tier = ? AND start + ? <= ?`, tier, metricSpan[tier], cut); err != nil {
			return err
		}
	}
	gone := now.Add(-MetricsKeepDeleted).Unix()
	if err := exec(`DELETE FROM metric_dens WHERE deleted_at <= ?`, gone); err != nil {
		return err
	}
	if err := exec(`DELETE FROM metric_chunks WHERE series <> ''
		AND series NOT IN (SELECT id FROM dens) AND series NOT IN (SELECT id FROM metric_dens)`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if removed > 0 {
		s.tails.clear()
	}
	return nil
}

// DeletedDen is a deleted den whose history the node still keeps.
type DeletedDen struct {
	ID        string
	Name      string
	Kind      model.DenKind
	Engine    string
	Isolation string
	LinkID    string
	Resources model.Resources
	DeletedAt time.Time
}

// DeletedDen returns a deleted den with history, or ErrNotFound.
func (s *Store) DeletedDen(ctx context.Context, id string) (DeletedDen, error) {
	var d DeletedDen
	var kind string
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, kind, engine, isolation, link_id, cpus, memory_mb, deleted_at
		FROM metric_dens WHERE id = ?`, id).Scan(&d.ID, &d.Name, &kind, &d.Engine, &d.Isolation, &d.LinkID,
		&d.Resources.CPUs, &d.Resources.MemoryMB, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	d.Kind, d.DeletedAt = model.DenKind(kind), time.Unix(at, 0).UTC()
	return d, err
}
