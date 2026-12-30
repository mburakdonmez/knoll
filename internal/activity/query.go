package activity

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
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
		s, err := scanStored(rows)
		if err != nil {
			return page, err
		}
		e, err := s.event()
		if err != nil {
			return page, err
		}
		page.Events = append(page.Events, e)
	}
	return page, rows.Err()
}

// Export writes the entries that den id has now, oldest first, as JSON Lines or CSV. It holds
// nothing of the log while it writes to w. It fails when entries go before it reads them.
func (l *Log) Export(ctx context.Context, id string, q Query, format string, w io.Writer) error {
	if !l.Known(id) {
		return ErrUnknown
	}
	var cw *csv.Writer
	if format == "csv" {
		cw = csv.NewWriter(w)
		if err := cw.Write([]string{"seq", "time", "group", "action", "detailed", "actor", "via", "ip", "session", "target", "result", "error", "text", "details", "hash"}); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	write := func(e model.ActivityEvent) error {
		if cw == nil {
			return enc.Encode(e)
		}
		details := ""
		if len(e.Details) > 0 {
			raw, _ := json.Marshal(e.Details)
			details = string(raw)
		}
		return cw.Write([]string{strconv.FormatInt(e.Seq, 10), e.Time.Format(time.RFC3339Nano), e.Group, e.Action,
			strconv.FormatBool(e.Detailed), e.Actor.Label, e.Via, e.IP, e.Session, e.Target, e.Result, e.Error, e.Text, details, e.Hash})
	}
	r := newExportReader(l.db, id, q)
	for more := true; more; {
		var page []storedEvent
		var err error
		if page, more, err = r.page(ctx); err != nil {
			return err
		}
		for _, s := range page {
			e, err := s.event()
			if err != nil {
				return err
			}
			if err := write(e); err != nil {
				return err
			}
		}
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
	s, err := l.snapshot(ctx, id)
	if err != nil {
		return model.ActivityVerify{}, err
	}
	defer s.close()
	return s.verify(ctx)
}

// snapshot is the log of a den at one moment: the state in memory, and a read transaction for the entries.
type snapshot struct {
	id      string
	latest  int64
	chains  [numChains]chainState
	unswept bool
	conn    *sql.Conn
	tx      *sql.Tx
}

func (s *snapshot) close() {
	if s.tx != nil {
		s.tx.Rollback()
	}
	s.conn.Close()
}

// snapshot starts the read transaction in the writer, so no write or removal comes between it and the state in memory.
// It gets the connection before, so the writer does not wait for one.
func (l *Log) snapshot(ctx context.Context, id string) (*snapshot, error) {
	conn, err := l.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	s := &snapshot{id: id, conn: conn}
	var readErr error // it is not an error of the writer
	err = l.do(func(*sql.Tx) error {
		l.mu.RLock()
		b := l.dens[id]
		if b != nil {
			s.latest, s.chains, s.unswept = b.seq, b.chains, b.unswept
		}
		l.mu.RUnlock()
		if b == nil {
			readErr = ErrUnknown
			return nil
		}
		if s.tx, readErr = conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); readErr == nil {
			var n int // SQLite takes the snapshot at the first read
			readErr = s.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM dens WHERE id = ?`, id).Scan(&n)
		}
		return nil
	})
	if err = errors.Join(err, readErr); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *snapshot) verify(ctx context.Context) (model.ActivityVerify, error) {
	id, chains := s.id, s.chains
	out := model.ActivityVerify{OK: true, Latest: s.latest}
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
		after := int64(math.MinInt64)
		if s.unswept { // the sweep deletes the rows up to the anchor
			after = cs.anchorCseq
		}
		rows, err := s.tx.QueryContext(ctx, `SELECT seq, cseq, fmt, body, hash FROM events WHERE den = ? AND chain = ? AND cseq > ? ORDER BY cseq`, id, c, after)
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
			if cseq < want {
				fail(seq, "entry %d is not a part of the %s chain", seq, chainNames[c])
				continue
			}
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
	all := func(b *denState) (cuts [numChains]cut, ok bool) {
		for _, c := range []int{chainBasic, chainDetailed} {
			s := b.chains[c]
			cuts[c] = cut{s.headCseq, s.headHash, s.count, s.bytes}
		}
		return cuts, true
	}
	done, err := l.moveAnchors(id, all, func(count int64) model.ActivityEvent {
		return l.event(id, c, "activity.delete", fmt.Sprintf("Deleted the activity log (%d entries)", count), map[string]any{})
	})
	if err != nil {
		return model.ActivityStatus{}, err
	}
	if !done {
		return model.ActivityStatus{}, ErrUnknown
	}
	l.sweep(id)
	l.applyCaps(map[string]bool{id: true})
	return l.Status(id)
}
