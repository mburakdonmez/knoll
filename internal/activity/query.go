package activity

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Query selects entries of one den.
type Query struct {
	Before, After int64
	Floor         int64 // only entries after this seq, also in an export
	Limit         int
	Since, Until  time.Time
	Groups        []string
	Actor         string
	Text          string
	Session       string
	Detailed      bool // include detailed entries
}

const maxLimit = 1000

func (q Query) where(id string) (string, []any) {
	var sb strings.Builder
	sb.WriteString("den = ?")
	args := []any{id}
	add := func(cond string, v ...any) {
		sb.WriteString(" AND " + cond)
		args = append(args, v...)
	}
	if !q.Detailed {
		add("chain != ?", chainDetailed)
	}
	if q.Before > 0 {
		add("seq < ?", q.Before)
	}
	if q.After > 0 {
		add("seq > ?", q.After)
	}
	if q.Floor > 0 {
		add("seq > ?", q.Floor)
	}
	if !q.Since.IsZero() {
		add("ts >= ?", q.Since.UnixMilli())
	}
	if !q.Until.IsZero() {
		add("ts <= ?", q.Until.UnixMilli())
	}
	if len(q.Groups) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(q.Groups)), ",")
		vals := make([]any, len(q.Groups))
		for i, g := range q.Groups {
			vals[i] = g
		}
		add("grp IN ("+marks+")", vals...)
	}
	if q.Actor != "" {
		add("instr(actor, ?) > 0", strings.ToLower(q.Actor))
	}
	if q.Text != "" {
		add("instr(lower(knoll_activity_body(fmt, body)), ?) > 0", strings.ToLower(q.Text))
	}
	if q.Session != "" {
		add("session = ?", q.Session)
	}
	return sb.String(), args
}

// Query returns entries of den id, newest first.
func (l *Log) Query(ctx context.Context, id string, q Query) (model.ActivityPage, error) {
	l.mu.RLock()
	b := l.dens[id]
	var latest int64
	if b != nil {
		latest = b.seq
	}
	l.mu.RUnlock()
	if b == nil {
		return model.ActivityPage{}, ErrUnknown
	}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	if q.Limit > maxLimit {
		q.Limit = maxLimit
	}
	where, args := q.where(id)
	rows, err := l.db.QueryContext(ctx, `SELECT seq, fmt, body, hash FROM events WHERE `+where+` ORDER BY seq DESC LIMIT ?`, append(args, q.Limit+1)...)
	if err != nil {
		return model.ActivityPage{}, err
	}
	defer rows.Close()
	page := model.ActivityPage{Events: []model.ActivityEvent{}, Latest: latest}
	for rows.Next() {
		if len(page.Events) == q.Limit {
			page.Before = page.Events[len(page.Events)-1].Seq
			break
		}
		e, err := scanEvent(rows)
		if err != nil {
			return page, err
		}
		page.Events = append(page.Events, e)
	}
	return page, rows.Err()
}

// scanEvent reads a row of seq, fmt, body, hash.
func scanEvent(rows *sql.Rows) (model.ActivityEvent, error) {
	var e model.ActivityEvent
	var seq, format int64
	var stored []byte
	var hash string
	if err := rows.Scan(&seq, &format, &stored, &hash); err != nil {
		return e, err
	}
	plain, err := decodeBody(format, stored)
	if err != nil {
		return e, fmt.Errorf("activity entry %d: %w", seq, err)
	}
	if err := json.Unmarshal(plain, &e); err != nil {
		return e, fmt.Errorf("activity entry %d: %w", seq, err)
	}
	e.Hash = hash
	return e, nil
}

// Export writes entries of den id oldest first as JSON Lines or CSV.
func (l *Log) Export(ctx context.Context, id string, q Query, format string, w io.Writer) error {
	if !l.Known(id) {
		return ErrUnknown
	}
	q.Before, q.After = 0, 0
	where, args := q.where(id)
	rows, err := l.db.QueryContext(ctx, `SELECT seq, fmt, body, hash FROM events WHERE `+where+` ORDER BY seq`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var cw *csv.Writer
	if format == "csv" {
		cw = csv.NewWriter(w)
		if err := cw.Write([]string{"seq", "time", "group", "action", "detailed", "actor", "via", "ip", "session", "target", "result", "error", "text", "details", "hash"}); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return err
		}
		if cw == nil {
			if err := enc.Encode(e); err != nil {
				return err
			}
			continue
		}
		details := ""
		if len(e.Details) > 0 {
			raw, _ := json.Marshal(e.Details)
			details = string(raw)
		}
		if err := cw.Write([]string{strconv.FormatInt(e.Seq, 10), e.Time.Format(time.RFC3339Nano), e.Group, e.Action,
			strconv.FormatBool(e.Detailed), e.Actor.Label, e.Via, e.IP, e.Session, e.Target, e.Result, e.Error, e.Text, details, e.Hash}); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if cw != nil {
		cw.Flush()
		return cw.Error()
	}
	return nil
}

// Verify checks every chain of den id: each kept entry must hash from the
// one before it, the first kept entry from the recorded anchor, the newest
// to the recorded head, and the anchor of each chain must be the value that
// the log's own entry of the last removal wrote.
func (l *Log) Verify(ctx context.Context, id string) (model.ActivityVerify, error) {
	l.Flush()
	l.mu.RLock()
	b := l.dens[id]
	if b == nil {
		l.mu.RUnlock()
		return model.ActivityVerify{}, ErrUnknown
	}
	chains := b.chains
	out := model.ActivityVerify{OK: true, Latest: b.seq}
	l.mu.RUnlock()
	fail := func(seq int64, format string, a ...any) {
		if out.OK {
			out.OK, out.BrokenAt, out.Problem = false, seq, fmt.Sprintf(format, a...)
		}
	}
	recorded := map[int]string{} // chain -> anchor written by the newest removal entry
	for c := range numChains {
		cs := chains[c]
		info := model.ActivityChain{Name: chainNames[c], First: cs.anchorCseq + 1, Last: cs.headCseq, Removed: cs.anchorCseq, Anchor: cs.anchorHash, Head: cs.headHash}
		out.Chains = append(out.Chains, info)
		rows, err := l.db.QueryContext(ctx, `SELECT seq, cseq, fmt, body, hash FROM events WHERE den = ? AND chain = ? ORDER BY cseq`, id, c)
		if err != nil {
			return out, err
		}
		running, want := cs.anchorHash, cs.anchorCseq+1
		for rows.Next() {
			var seq, cseq, format int64
			var stored []byte
			var hash string
			if err := rows.Scan(&seq, &cseq, &format, &stored, &hash); err != nil {
				rows.Close()
				return out, err
			}
			out.Checked++
			if cseq != want {
				fail(seq, "%s entries %d to %d are missing", chainNames[c], want, cseq-1)
				want = cseq
			}
			var e model.ActivityEvent
			body, err := decodeBody(format, stored)
			switch {
			case err != nil:
				fail(seq, "entry %d cannot be read: %v", seq, err)
			case json.Unmarshal(body, &e) != nil || e.Seq != seq || e.Den != id:
				fail(seq, "entry %d does not match its record", seq)
			case chainHash(running, string(body)) != hash:
				fail(seq, "entry %d was changed, or the entry before it in the %s chain was removed", seq, chainNames[c])
			}
			if c == chainLog && (e.Action == "activity.pruned" || e.Action == "activity.delete") {
				if anchors, ok := e.Details["anchors"].(map[string]any); ok {
					for i, name := range chainNames {
						if v, ok := anchors[name].(string); ok {
							recorded[i] = v
						}
					}
				}
			}
			running = hash
			want++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return out, err
		}
		if want-1 != cs.headCseq || running != cs.headHash {
			fail(0, "the newest %s entries were removed", chainNames[c])
		}
	}
	for c := range numChains {
		cs := chains[c]
		if cs.anchorCseq == 0 {
			continue
		}
		if v, ok := recorded[c]; ok && v == cs.anchorHash {
			continue
		}
		fail(0, "the removal of old %s entries is not recorded in the log", chainNames[c])
	}
	return out, nil
}

// Delete removes the basic and detailed entries of den id and writes an
// activity.delete entry. The log's own entries stay.
func (l *Log) Delete(ctx context.Context, id string, c Caller) (model.ActivityStatus, error) {
	if !l.Known(id) {
		return model.ActivityStatus{}, ErrUnknown
	}
	l.Flush()
	var count int64
	anchors, err := l.removeOldest(id, func(*sql.Tx) (map[int]int64, error) {
		return map[int]int64{chainBasic: -1, chainDetailed: -1}, nil
	}, &count)
	if err != nil {
		return model.ActivityStatus{}, err
	}
	l.Add(l.event(id, c, "activity.delete", fmt.Sprintf("Deleted the activity log (%d entries)", count),
		map[string]any{"count": count, "anchors": anchors}))
	l.Flush()
	l.applyCaps(map[string]bool{id: true})
	return l.Status(id)
}

// removeOldest removes the oldest entries of chains: n entries of each chain
// determined in the same write transaction (-1: all). It returns the new
// anchor of every chain.
func (l *Log) removeOldest(id string, countsForRemoval func(*sql.Tx) (map[int]int64, error), removed *int64) (map[string]any, error) {
	anchors := map[string]any{}
	err := l.do(func(tx *sql.Tx) error {
		l.mu.RLock()
		b := l.dens[id]
		l.mu.RUnlock()
		if b == nil {
			return ErrUnknown
		}
		counts, err := countsForRemoval(tx)
		if err != nil || len(counts) == 0 {
			return err
		}
		chains := make([]int, 0, len(counts))
		for c := range counts {
			chains = append(chains, c)
		}
		sort.Ints(chains)
		for _, c := range chains {
			n := counts[c]
			l.mu.RLock()
			cs := b.chains[c]
			l.mu.RUnlock()
			through := cs.headCseq
			if n >= 0 {
				through = min(cs.anchorCseq+n, cs.headCseq)
			}
			if through <= cs.anchorCseq {
				continue
			}
			var hash string
			if err := tx.QueryRow(`SELECT hash FROM events WHERE den = ? AND chain = ? AND cseq = ?`, id, c, through).Scan(&hash); err != nil {
				return fmt.Errorf("anchor of %s: %w", chainNames[c], err)
			}
			var cnt, size sql.NullInt64
			if err := tx.QueryRow(`SELECT COUNT(*), SUM(size) FROM events WHERE den = ? AND chain = ? AND cseq <= ?`, id, c, through).Scan(&cnt, &size); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM events WHERE den = ? AND chain = ? AND cseq <= ?`, id, c, through); err != nil {
				return err
			}
			l.mu.Lock()
			s := &b.chains[c]
			s.anchorCseq, s.anchorHash = through, hash
			s.bytes = max(0, s.bytes-size.Int64)
			s.count = max(0, s.count-cnt.Int64)
			l.mu.Unlock()
			*removed += cnt.Int64
		}
		l.mu.RLock()
		for c := range numChains {
			if b.chains[c].anchorCseq > 0 {
				anchors[chainNames[c]] = b.chains[c].anchorHash
			}
		}
		l.mu.RUnlock()
		return l.saveHeads(tx, map[string]bool{id: true})
	})
	return anchors, err
}
