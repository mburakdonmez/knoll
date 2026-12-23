package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

// removedLinkSchema keeps the proof that a user removed a node link: only the dens of these links
// may be deleted with their link. A row goes when no den has the link id any more.
const removedLinkSchema = `
CREATE TABLE IF NOT EXISTS removed_links (
	link_id    TEXT PRIMARY KEY,
	removed_at TEXT NOT NULL
);`

// LinkUse is a link id that dens have.
type LinkUse struct {
	LinkID  string
	Dens    int
	Removed bool // the link has a row in removed_links
}

// AddRemovedLink records that a user removed a link. A link that has a row keeps it.
func (s *Store) AddRemovedLink(ctx context.Context, linkID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO removed_links (link_id, removed_at) VALUES (?, ?)`,
		linkID, time.Now().UTC().Format(time.RFC3339))
	return err
}

// RemovedLinks returns the links that a user removed and whose dens can still be here.
func (s *Store) RemovedLinks(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT link_id FROM removed_links ORDER BY removed_at, link_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// DeleteRemovedLink takes the proof of a removal back. A missing row is not an error.
func (s *Store) DeleteRemovedLink(ctx context.Context, linkID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM removed_links WHERE link_id=?`, linkID)
	return err
}

// EndRemovedLink deletes the row of a link that no den has any more.
func (s *Store) EndRemovedLink(ctx context.Context, linkID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM removed_links WHERE link_id=?1 AND NOT EXISTS (SELECT 1 FROM dens WHERE link_id=?1)`, linkID)
	return err
}

// LinkUses returns the links of the dens in the database at path, by id. It opens the file read-only,
// as CountLink does. A missing file has no dens, and a file of an older Knoll has no removed links.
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
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='removed_links'`).Scan(&n); err != nil {
		return nil, err
	}
	removed := `0`
	if n > 0 {
		removed = `EXISTS (SELECT 1 FROM removed_links r WHERE r.link_id=dens.link_id)`
	}
	rows, err := db.QueryContext(ctx, `SELECT link_id, COUNT(*), `+removed+` FROM dens WHERE link_id<>'' GROUP BY link_id ORDER BY link_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LinkUse
	for rows.Next() {
		var u LinkUse
		if err := rows.Scan(&u.LinkID, &u.Dens, &u.Removed); err != nil {
			return nil, err
		}
		out = append(out, u)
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
		res, err := tx.ExecContext(ctx, `UPDATE dens SET link_id=?1,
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
	if _, err := tx.ExecContext(ctx, `DELETE FROM removed_links WHERE link_id=?`, from); err != nil {
		return err
	}
	return tx.Commit()
}
