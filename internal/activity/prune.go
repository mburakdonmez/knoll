package activity

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

const mb = 1 << 20

// housekeeping applies retention, caps and the disk guard in the background.
func (l *Log) housekeeping(every time.Duration) {
	defer l.wg.Done()
	l.Housekeep()
	prune := time.NewTicker(every)
	defer prune.Stop()
	disk := time.NewTicker(time.Minute)
	defer disk.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-prune.C:
			l.Housekeep()
		case <-disk.C:
			if l.checkDisk() {
				l.updatePauses(l.ids())
			}
		case <-l.kickCh():
			l.mu.Lock()
			ids := l.pending
			l.pending = nil
			l.mu.Unlock()
			l.applyCaps(ids)
		}
	}
}

func (l *Log) kickCh() chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kick == nil {
		l.kick = make(chan struct{}, 1)
	}
	return l.kick
}

// checkCaps asks the housekeeper to check the caps of ids. It never blocks.
func (l *Log) checkCaps(ids map[string]bool) {
	ch := l.kickCh()
	l.mu.Lock()
	if l.pending == nil {
		l.pending = map[string]bool{}
	}
	for id := range ids {
		l.pending[id] = true
	}
	l.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (l *Log) ids() map[string]bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make(map[string]bool, len(l.dens))
	for id := range l.dens {
		out[id] = true
	}
	return out
}

// Housekeep runs retention, the caps, the disk guard and the removal of the
// logs of dens deleted more than DeletedKeep ago. It runs every 10 minutes.
func (l *Log) Housekeep() {
	l.Flush()
	l.checkDisk()
	now := l.now()
	l.mu.RLock()
	type job struct {
		id       string
		deleted  time.Time
		settings model.ActivitySettings
	}
	var jobs []job
	for id, b := range l.dens {
		jobs = append(jobs, job{id, b.deleted, b.settings})
	}
	l.mu.RUnlock()
	for _, j := range jobs {
		if !j.deleted.IsZero() && now.Sub(j.deleted) > DeletedKeep {
			l.purge(j.id)
			continue
		}
		l.retain(j.id, j.settings, now)
	}
	l.applyCaps(l.ids())
}

// purge forgets the whole log of a den.
func (l *Log) purge(id string) {
	err := l.do(func(tx *sql.Tx) error {
		if err := deleteDenRows(tx, id); err != nil {
			return err
		}
		l.mu.Lock()
		delete(l.dens, id)
		l.mu.Unlock()
		return nil
	})
	if err != nil {
		l.log.Warn("cannot remove the activity log of a deleted den", "den", id, "err", err)
	}
}

// retain removes entries older than the retention of their chain.
func (l *Log) retain(id string, s model.ActivitySettings, now time.Time) {
	limits := map[int]time.Time{
		chainBasic:    now.Add(-time.Duration(s.BasicRetentionDays) * 24 * time.Hour),
		chainLog:      now.Add(-time.Duration(s.BasicRetentionDays) * 24 * time.Hour),
		chainDetailed: now.Add(-time.Duration(s.DetailedRetentionDays) * 24 * time.Hour),
	}
	l.remove(id, "retention", func(tx *sql.Tx) (map[int]int64, error) {
		counts := map[int]int64{}
		for c, before := range limits {
			var n int64
			if err := tx.QueryRow(`SELECT COUNT(*) FROM events WHERE den = ? AND chain = ? AND ts < ?`, id, c, before.UnixMilli()).Scan(&n); err != nil {
				return nil, err
			}
			if n > 0 {
				counts[c] = n
			}
		}
		return counts, nil
	})
}

// remove removes the oldest entries and records the removal in the log chain.
func (l *Log) remove(id, reason string, countsForRemoval func(*sql.Tx) (map[int]int64, error)) {
	var removed int64
	anchors, err := l.removeOldest(id, countsForRemoval, &removed)
	if err != nil {
		l.log.Warn("cannot remove old activity entries", "den", id, "err", err)
		return
	}
	if removed == 0 {
		return
	}
	text := fmt.Sprintf("Removed %d old entries (retention)", removed)
	if reason == "cap" {
		text = fmt.Sprintf("Removed %d old entries (size cap)", removed)
	}
	l.Add(l.event(id, NodeCaller(), "activity.pruned", text, map[string]any{"count": removed, "reason": reason, "anchors": anchors}))
	l.Flush()
}

// applyCaps keeps the basic entries under their cap (oldest first) and
// pauses or resumes detailed logging.
func (l *Log) applyCaps(ids map[string]bool) {
	for id := range ids {
		if l.basicExcess(id) > 0 {
			l.trimBasic(id)
		}
	}
	l.updatePauses(ids)
}

// basicExcess returns the number of bytes to free once a log goes over its cap.
func (l *Log) basicExcess(id string) int64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	b := l.dens[id]
	if b == nil {
		return 0
	}
	basic := b.chains[chainBasic].bytes + b.chains[chainLog].bytes
	limit := int64(b.settings.BasicMaxMB) * mb
	if basic <= limit {
		return 0
	}
	return basic - limit*9/10
}

// trimBasic removes the oldest basic entries (then the oldest log entries)
// until the log is below the cap. Recalculate in the writer because a
// concurrent cap or retention check may already have removed entries.
func (l *Log) trimBasic(id string) {
	l.remove(id, "cap", func(tx *sql.Tx) (map[int]int64, error) {
		need := l.basicExcess(id)
		counts := map[int]int64{}
		for _, c := range []int{chainBasic, chainLog} {
			if need <= 0 {
				break
			}
			rows, err := tx.Query(`SELECT size FROM events WHERE den = ? AND chain = ? ORDER BY cseq`, id, c)
			if err != nil {
				return nil, err
			}
			var n int64
			for need > 0 && rows.Next() {
				var size int64
				if err := rows.Scan(&size); err != nil {
					rows.Close()
					return nil, err
				}
				need -= size
				n++
			}
			if err := rows.Close(); err != nil {
				return nil, err
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			if n > 0 {
				counts[c] = n
			}
		}
		return counts, nil
	})
}

// checkDisk reads the free disk share; it reports a change of the low state.
func (l *Log) checkDisk() bool {
	free, total := l.diskBytes()
	pct := 100.0
	if total > 0 {
		pct = float64(free) * 100 / float64(total)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.diskPct = pct
	low := total > 0 && pct < diskLowPct
	changed := low != l.diskLow
	l.diskLow = low
	return changed
}

// updatePauses sets the pause reason of detailed logging of ids and logs a change.
func (l *Log) updatePauses(ids map[string]bool) {
	for id := range ids {
		l.mu.RLock()
		b := l.dens[id]
		if b == nil {
			l.mu.RUnlock()
			continue
		}
		reason := ""
		switch {
		case b.settings.Mode != model.ActivityDetailed:
		case l.diskLow:
			reason = model.ActivityPausedDisk
		case b.chains[chainDetailed].bytes >= int64(b.settings.DetailedMaxMB)*mb:
			reason = model.ActivityPausedCap
		case b.paused == model.ActivityPausedCap && b.chains[chainDetailed].bytes > int64(b.settings.DetailedMaxMB)*mb*9/10:
			reason = model.ActivityPausedCap // resume below 90 %
		}
		old, settings := b.paused, b.settings
		l.mu.RUnlock()
		if reason == old {
			continue
		}
		err := l.do(func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE dens SET paused = ? WHERE id = ?`, reason, id)
			if err == nil {
				l.mu.Lock()
				b.paused = reason
				l.mu.Unlock()
			}
			return err
		})
		if err != nil {
			l.log.Warn("cannot save the activity pause", "den", id, "err", err)
			continue
		}
		switch {
		case reason != "":
			l.log.Warn("detailed activity logging paused", "den", id, "reason", reason)
			l.Add(l.event(id, NodeCaller(), "activity.paused", pausedMessage(reason, settings), map[string]any{"reason": reason}))
		case settings.Mode == model.ActivityDetailed:
			l.Add(l.event(id, NodeCaller(), "activity.resumed", "Detailed logging started again", map[string]any{"after": old}))
		}
	}
}
