package activity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/mburakdonmez/knoll/internal/model"
)

// An export keeps at most one page in memory: this many entries and stored bytes, but always one entry.
const (
	exportRows  = 500
	exportBytes = 256 << 10
)

// errRemoved ends an export that cannot be complete any more.
var errRemoved = errors.New("the node removed entries of the activity log during the export: start the export again")

// storedEvent is a row of seq, fmt, body, hash.
type storedEvent struct {
	seq, format int64
	body        []byte
	hash        string
}

func scanStored(rows *sql.Rows) (s storedEvent, err error) {
	err = rows.Scan(&s.seq, &s.format, &s.body, &s.hash)
	return s, err
}

func (s storedEvent) event() (model.ActivityEvent, error) {
	var e model.ActivityEvent
	plain, err := decodeBody(s.format, s.body)
	if err == nil {
		err = json.Unmarshal(plain, &e)
	}
	if err != nil {
		return e, fmt.Errorf("activity entry %d: %w", s.seq, err)
	}
	e.Hash = s.hash
	return e, nil
}

// exportReader reads the entries of an export in pages. Between two pages it holds nothing: the client can take any
// time, and the log can lose entries. All removals take the oldest entries of a chain (or the whole log). So when the
// first unread entry of each chain is still there, all unread entries are.
type exportReader struct {
	db   *sql.DB
	den  string
	q    Query // After: all entries up to it are done. Before: the first seq after the start of the export.
	next [numChains]struct {
		seq, cseq int64 // the first unread entry of the export in this chain; seq 0: none
		hash      string
	}
}

func newExportReader(db *sql.DB, den string, q Query) *exportReader {
	q.After, q.Before, q.Floor = q.Floor, 0, 0
	return &exportReader{db: db, den: den, q: q}
}

// page reads the next entries. The connection is free again when it returns.
func (x *exportReader) page(ctx context.Context) (page []storedEvent, more bool, err error) {
	tx, err := x.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}) // one snapshot for all reads of the page
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if x.q.Before == 0 {
		var last sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM events WHERE den = ?`, x.den).Scan(&last); err != nil {
			return nil, false, err
		}
		x.q.Before = last.Int64 + 1
	}
	for _, n := range x.next {
		if n.seq == 0 {
			continue
		}
		var hash string
		err := tx.QueryRowContext(ctx, `SELECT hash FROM events WHERE den = ? AND seq = ?`, x.den, n.seq).Scan(&hash)
		if errors.Is(err, sql.ErrNoRows) || err == nil && hash != n.hash {
			return nil, false, errRemoved
		}
		if err != nil {
			return nil, false, err
		}
	}
	query, args := x.pageQuery()
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	size := 0
	for rows.Next() {
		s, err := scanStored(rows)
		if err != nil {
			return nil, false, err
		}
		size += len(s.body)
		if len(page) == exportRows || len(page) > 0 && size > exportBytes {
			more, x.q.After = true, s.seq-1
			break
		}
		page = append(page, s)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || !more {
		return page, false, err
	}
	return page, true, x.findNext(ctx, tx)
}

// pageQuery reads in the order of the primary key: each page starts where the last one ended.
func (x *exportReader) pageQuery() (string, []any) {
	where, args := x.q.where(x.den)
	return `SELECT seq, fmt, body, hash FROM events WHERE ` + where + ` ORDER BY seq LIMIT ?`, append(args, exportRows+1)
}

// nextQuery continues in chain c after the entry that it found before.
func (x *exportReader) nextQuery(c int) (string, []any) {
	where, args := x.q.where(x.den)
	return `SELECT seq, cseq, hash FROM events INDEXED BY events_chain WHERE ` + where + ` AND chain = ? AND cseq > ? ORDER BY cseq LIMIT 1`,
		append(args, c, x.next[c].cseq)
}

// findNext sets the first unread entry of each chain of the export. It reads each chain at most one time in an export.
func (x *exportReader) findNext(ctx context.Context, tx *sql.Tx) error {
	for c := range x.next {
		n := &x.next[c]
		if n.seq > x.q.After || c == chainDetailed && !x.q.Detailed {
			continue
		}
		query, args := x.nextQuery(c)
		err := tx.QueryRowContext(ctx, query, args...).Scan(&n.seq, &n.cseq, &n.hash)
		if errors.Is(err, sql.ErrNoRows) {
			n.seq, n.cseq = 0, math.MaxInt64
		} else if err != nil {
			return err
		}
	}
	return nil
}
