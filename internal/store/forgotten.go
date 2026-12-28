package store

import (
	"context"
	"database/sql"
	"time"
)

// forgottenSchema keeps the dens that a user removed from Knoll only, or deleted while their engine was away: their
// container can still be in an engine. When Knoll finds it again, the den comes back without its link. A row goes when the
// den comes back. This is the table of Knoll 0.3.2, see addDeleted.
const forgottenSchema = `
CREATE TABLE IF NOT EXISTS forgotten_dens (
	id           TEXT PRIMARY KEY,
	forgotten_at TEXT NOT NULL
);`

// addDeleted adds the column that tells the two calls apart. Knoll 0.3.2 does not write it: such a row counts as a forget,
// because that loses no files.
func addDeleted(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('forgotten_dens') WHERE name='deleted'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := db.Exec(`ALTER TABLE forgotten_dens ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0`)
	return err
}

// Forget is Delete for a den that the user removes from Knoll only: its files stay in its engine (KeepsFiles).
func (s *Store) Forget(ctx context.Context, id string) error { return s.leave(ctx, id, false) }

// DeleteAway is Delete for a den whose engine is away, so its container stays there.
func (s *Store) DeleteAway(ctx context.Context, id string) error { return s.leave(ctx, id, true) }

func (s *Store) leave(ctx context.Context, id string, deleted bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteDen(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO forgotten_dens (id, forgotten_at, deleted) VALUES (?, ?, ?)`,
		id, time.Now().UTC().Format(time.RFC3339), deleted); err != nil {
		return err
	}
	return tx.Commit()
}

// KeepsFiles reports whether the user removed den id from Knoll only (Forget), so Knoll must not delete its files.
func (s *Store) KeepsFiles(ctx context.Context, id string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM forgotten_dens WHERE id=? AND NOT deleted`, id).Scan(&n)
	return n > 0, err
}

// Forgotten reports whether a container of den id can still come although the den has no record: a user removed the den
// from Knoll only, or deleted it while its engine was away (DeleteAway) or during the create call (DeleteLate). Then no new
// den can have the id.
func (s *Store) Forgotten(ctx context.Context, id string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM forgotten_dens WHERE id=?1) + (SELECT COUNT(*) FROM late_containers WHERE id=?1)`, id).Scan(&n)
	return n > 0, err
}

// Adopt is Insert for a den whose container Knoll found: the den is not forgotten or deleted any more. Its metrics
// stay, for the callers that see the den now.
func (s *Store) Adopt(ctx context.Context, r Record) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insert(ctx, tx, r); err != nil {
		return err
	}
	for _, q := range []string{`DELETE FROM forgotten_dens WHERE id=?`, `DELETE FROM metric_dens WHERE id=?`} {
		if _, err := tx.ExecContext(ctx, q, r.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
