package activity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

const mb = 1 << 20

// housekeeping applies retention, caps and the disk guard in the background. Its reads have a connection of their own:
// they can read many entries that stay, and no write waits for them.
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
		id      string
		deleted time.Time
	}
	var jobs []job
	for id, b := range l.dens {
		jobs = append(jobs, job{id, b.deleted})
	}
	l.mu.RUnlock()
	for _, j := range jobs {
		if !j.deleted.IsZero() && now.Sub(j.deleted) > DeletedKeep {
			l.purge(j.id)
			continue
		}
		l.retain(j.id)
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

// A cut is the oldest entries of a chain that a removal takes: all up to the cseq to, with the hash of the last one.
type cut struct {
	to           int64
	hash         string
	count, bytes int64
}

// A pruneCheck is a reason to remove old entries. find sets the cuts, and uses no other settings than limits.
type pruneCheck struct {
	reason, name string
	limits       func(s model.ActivitySettings) [2]int
	find         func(r *removal) error
}

// removal is the calculation of a removal: the state in memory at its start, and the cuts that a check found.
type removal struct {
	l      *Log
	tx     *sql.Tx
	id     string
	den    *denState
	limits [2]int // of the check
	check  pruneCheck
	chains [numChains]chainState
	cuts   [numChains]cut
}

var errMoved = errors.New("the activity log changed during the calculation of a removal")

// fits reports whether the calculation is right for b: it is the same log, and no other removal and no change of the
// limits came after the start.
func (r *removal) fits(b *denState) bool {
	if b != r.den || r.check.limits(b.settings) != r.limits {
		return false
	}
	for c, s := range r.chains {
		if b.chains[c].anchorCseq != s.anchorCseq {
			return false
		}
	}
	return true
}

// walk reads chain c from its oldest entry until step says stop. The cut of the chain ends at the last entry for which
// step says take.
func (r *removal) walk(c int, step func(ts, size int64) (take, stop bool)) error {
	rows, err := r.tx.Query(`SELECT cseq, ts, size, hash FROM events WHERE den = ? AND chain = ? AND cseq > ? ORDER BY cseq`,
		r.id, c, r.chains[c].anchorCseq)
	if err != nil {
		return err
	}
	defer rows.Close()
	var count, bytes int64
	for rows.Next() {
		var cseq, ts, size int64
		var hash string
		if err := rows.Scan(&cseq, &ts, &size, &hash); err != nil {
			return err
		}
		take, stop := step(ts, size)
		if stop {
			break
		}
		count++
		bytes += size
		if take {
			r.cuts[c] = cut{cseq, hash, count, bytes}
		}
		if count%1000 == 0 { // a long read for nothing would stop the checkpoints, and one write would pay for them
			r.l.mu.RLock()
			fits := r.fits(r.l.dens[r.id])
			r.l.mu.RUnlock()
			if !fits || r.l.closing.Load() {
				return errMoved
			}
		}
	}
	return rows.Err()
}

// calculate finds the cuts of check. It holds the connection of the housekeeping, not the writer.
func (l *Log) calculate(id string, check pruneCheck) (*removal, error) {
	tx, err := l.hdb.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r := &removal{l: l, tx: tx, id: id, check: check}
	l.mu.RLock()
	b := l.dens[id]
	if b != nil { // after the wait for the connection
		r.den, r.limits, r.chains = b, check.limits(b.settings), b.chains
	}
	l.mu.RUnlock()
	if b == nil {
		return nil, ErrUnknown
	}
	return r, check.find(r)
}

// pruneTries is the limit of the calculations of one check: changes of one den do not stop the work for the others.
const pruneTries = 3

// prune removes the entries that check cuts off, and sweeps. It calculates again when the log changed in between.
func (l *Log) prune(id string, check pruneCheck) {
	entry := func(count int64) model.ActivityEvent {
		return l.event(id, NodeCaller(), "activity.pruned", fmt.Sprintf("Removed %d old entries (%s)", count, check.name), map[string]any{"reason": check.reason})
	}
	for try, done := 1, false; !done; try++ {
		if l.closing.Load() {
			return
		}
		if try > pruneTries {
			l.log.Warn("the activity log changes too often to remove old entries now; the next check tries again", "den", id)
			break
		}
		r, err := l.calculate(id, check)
		if err == nil {
			if r.cuts == [numChains]cut{} {
				break
			}
			done, err = l.moveAnchors(id, func(b *denState) ([numChains]cut, bool) { return r.cuts, r.fits(b) }, entry)
		}
		if err != nil && !errors.Is(err, errMoved) {
			l.log.Warn("cannot remove old activity entries", "den", id, "err", err)
			return
		}
	}
	l.sweep(id)
}

// moveAnchors takes cuts out of the log of den id and writes the one entry that records it, in one short transaction.
// The rows stay until sweep, but they do not belong to the log any more. cuts runs in the writer with l.mu held: false
// changes nothing. moveAnchors adds the count and the anchors to entry.
func (l *Log) moveAnchors(id string, cuts func(b *denState) ([numChains]cut, bool), entry func(count int64) model.ActivityEvent) (done bool, err error) {
	err = l.do(func(tx *sql.Tx) error {
		l.mu.Lock()
		b := l.dens[id]
		var cs [numChains]cut
		if b != nil {
			cs, done = cuts(b)
		}
		if !done {
			l.mu.Unlock()
			return nil
		}
		var count int64
		anchors := map[string]any{}
		for c, x := range cs {
			s := &b.chains[c]
			if x.to > s.anchorCseq {
				s.anchorCseq, s.anchorHash = x.to, x.hash
				s.bytes = max(0, s.bytes-x.bytes)
				s.count = max(0, s.count-x.count)
				count += x.count
			}
			if s.anchorCseq > 0 {
				anchors[chainNames[c]] = s.anchorHash
			}
		}
		b.unswept = true
		l.mu.Unlock()
		e := entry(count)
		e.Details["count"], e.Details["anchors"] = count, anchors
		e.Time = l.now().UTC().Truncate(time.Millisecond)
		_, err := l.insert(tx, []*model.ActivityEvent{&e})
		return err
	})
	if err != nil || !done {
		return false, err
	}
	l.wake(map[string]bool{id: true})
	return true, nil
}

// One transaction of the sweep deletes at most this many rows and stored bytes, but always one row.
const (
	sweepRows  = 100
	sweepBytes = 1 << 20
)

// sweepCheckpoint is the number of transactions of the sweep between two checkpoints.
const sweepCheckpoint = 10

// sweep deletes the rows up to the anchors of den id, in small transactions: queued writes run between them. When it
// fails or Knoll ends in it, the next housekeeping goes on (retain).
func (l *Log) sweep(id string) {
	for part := 1; ; part++ {
		l.mu.RLock()
		b := l.dens[id]
		left := b != nil && b.unswept
		l.mu.RUnlock()
		if !left {
			return
		}
		if err := l.do(func(tx *sql.Tx) error { return l.sweepPart(tx, id) }); err != nil {
			l.log.Warn("cannot delete the rows of removed activity entries", "den", id, "err", err)
			return
		}
		// The sweep changes many pages. Without this, SQLite copies them from the WAL to the database in the commit that
		// makes the WAL too long, and all writes wait. This connection does it next to the writer. The sweep does not
		// wait for a calculation that uses the connection. After an error, a commit does the work.
		if part%sweepCheckpoint == 0 && l.hdb.Stats().InUse == 0 {
			_, _ = l.hdb.Exec(`PRAGMA wal_checkpoint(PASSIVE)`)
		}
	}
}

// sweepPart is one transaction of sweep. The caller holds the writer.
func (l *Log) sweepPart(tx *sql.Tx, id string) error {
	l.mu.RLock()
	b := l.dens[id]
	var chains [numChains]chainState
	if b != nil {
		chains = b.chains
	}
	l.mu.RUnlock()
	if b == nil {
		return nil
	}
	for c, s := range chains {
		last, found, err := sweepEnd(tx, id, c, s.anchorCseq)
		if err != nil {
			return err
		}
		if found {
			_, err := tx.Exec(`DELETE FROM events WHERE den = ? AND chain = ? AND cseq <= ?`, id, c, last)
			return err
		}
	}
	l.mu.Lock()
	b.unswept = false
	l.mu.Unlock()
	return nil
}

// sweepEnd gives the last cseq that one transaction deletes from chain c. found is false when no row up to the anchor is left.
func sweepEnd(tx *sql.Tx, id string, c int, anchor int64) (last int64, found bool, err error) {
	rows, err := tx.Query(`SELECT cseq, size FROM events WHERE den = ? AND chain = ? AND cseq <= ? ORDER BY cseq LIMIT ?`, id, c, anchor, sweepRows)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	var bytes int64
	for rows.Next() {
		var cseq, size int64
		if err := rows.Scan(&cseq, &size); err != nil {
			return 0, false, err
		}
		if bytes += size; found && bytes > sweepBytes {
			break
		}
		last, found = cseq, true
	}
	return last, found, rows.Err()
}

// retain removes entries older than the retention of their chain.
func (l *Log) retain(id string) { l.prune(id, retentionCheck) }

var retentionCheck = pruneCheck{"retention", "retention", func(s model.ActivitySettings) [2]int {
	return [2]int{s.BasicRetentionDays, s.DetailedRetentionDays}
}, func(r *removal) error {
	now := r.l.now()
	for c := range numChains {
		days := r.limits[0]
		if c == chainDetailed {
			days = r.limits[1]
		}
		before := now.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
		// The clock can change, so the times do not always go up. The cut ends before the first entry that is not old,
		// and at an entry that is old. An entry with a time after now has a wrong time: it goes with the old entries
		// after it, so it does not keep them.
		if err := r.walk(c, func(ts, _ int64) (take, stop bool) {
			return ts < before, ts >= before && ts <= now.UnixMilli()
		}); err != nil {
			return err
		}
	}
	return nil
}}

// applyCaps keeps the basic entries under their cap (oldest first) and
// pauses or resumes detailed logging.
func (l *Log) applyCaps(ids map[string]bool) {
	for id := range ids {
		l.mu.RLock()
		b := l.dens[id]
		check := b != nil && b.chains[chainBasic].bytes+b.chains[chainLog].bytes > int64(b.settings.BasicMaxMB)*mb
		l.mu.RUnlock()
		if check {
			l.trimBasic(id)
		}
	}
	l.updatePauses(ids)
}

// trimBasic removes the oldest basic entries (then the oldest log entries)
// until the log has 90 % of its cap. It removes nothing when the log is not over the cap.
func (l *Log) trimBasic(id string) { l.prune(id, capCheck) }

var capCheck = pruneCheck{"cap", "size cap", func(s model.ActivitySettings) [2]int { return [2]int{s.BasicMaxMB} }, capCuts}

func capCuts(r *removal) error {
	limit := int64(r.limits[0]) * mb
	size := r.chains[chainBasic].bytes + r.chains[chainLog].bytes
	if size <= limit {
		return nil
	}
	need := size - limit*9/10
	for _, c := range []int{chainBasic, chainLog} {
		if err := r.walk(c, func(_, size int64) (take, stop bool) {
			if need <= 0 {
				return false, true
			}
			need -= size
			return true, false
		}); err != nil {
			return err
		}
	}
	return nil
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
