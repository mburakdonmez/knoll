package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// The column link_removed of a den is the proof that a user removed its link while the den was there: only such a
// den may be deleted with its link. A new den never has it, and the proof goes with the den.

// LinkUse is a link id that dens have.
type LinkUse struct {
	LinkID  string
	Dens    []string // their ids
	Removed []string // the ones of a removal by a user
}

// MarkRemoved records that a user removed link linkID with these dens. A den that is gone, or that has another
// link now, gets no mark.
func (s *Store) MarkRemoved(ctx context.Context, linkID string, dens []string) error {
	ids, err := json.Marshal(dens)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE dens SET link_removed=1 WHERE link_id=? AND id IN (SELECT value FROM json_each(?))`, linkID, string(ids))
	return err
}

// ClearRemoved takes the proof of a removal back: the dens of the link stay.
func (s *Store) ClearRemoved(ctx context.Context, linkID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE dens SET link_removed=0 WHERE link_id=? AND link_removed<>0`, linkID)
	return err
}

// LinkUses returns the links of the dens in the database at path, by id. It opens the file read-only,
// as LinkDens does. A missing file has no dens, and a file of an older Knoll has no removed links.
func LinkUses(ctx context.Context, path string) ([]LinkUse, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer db.Close()
	uses, err := linkUses(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("read the links of the dens in %s: %w", path, err)
	}
	return uses, nil
}

func linkUses(ctx context.Context, db *sql.DB) ([]LinkUse, error) {
	if _, has, err := linkColumn(ctx, db); err != nil || !has {
		return nil, err // from before node links: the dens have no link yet
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('dens') WHERE name='link_removed'`).Scan(&n); err != nil {
		return nil, err
	}
	removed := `0`
	if n > 0 {
		removed = `link_removed`
	}
	rows, err := db.QueryContext(ctx, `SELECT link_id, id, `+removed+` FROM dens WHERE link_id<>'' ORDER BY link_id, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LinkUse
	for rows.Next() {
		var u LinkUse
		var den string
		var removed bool
		if err := rows.Scan(&u.LinkID, &den, &removed); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].LinkID != u.LinkID {
			out = append(out, u)
		}
		last := &out[len(out)-1]
		last.Dens = append(last.Dens, den)
		if removed {
			last.Removed = append(last.Removed, den)
		}
	}
	return out, rows.Err()
}

// MoveLink moves the dens ids from link from to link to ("": local) in one transaction. The dens lose their
// attached secrets and the entrances that users made through from: these belong to the relay of that link. A
// removal of from that waits ends: the user keeps the dens.
func (s *Store) MoveLink(ctx context.Context, from, to string, ids []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		res, err := tx.ExecContext(ctx, `UPDATE dens SET link_id=?1, link_removed=0,
			labels=CASE WHEN ?1='' THEN json_remove(labels, '$."knoll.link"') ELSE json_set(labels, '$."knoll.link"', ?1) END,
			secrets='[]', secrets_grant='', secrets_by='' WHERE id=?2 AND link_id=?3`, to, id, from)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM den_entrances WHERE listen_den=? AND link_id=?`, id, from); err != nil {
			return err
		}
	}
	return tx.Commit()
}
