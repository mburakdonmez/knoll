package store

import (
	"context"
	"time"
)

// forgottenSchema keeps the dens that a user removed from Knoll only: their container can still be in an engine. When
// Knoll finds it again, the den comes back without its link. A row goes when the den comes back.
const forgottenSchema = `
CREATE TABLE IF NOT EXISTS forgotten_dens (
	id           TEXT PRIMARY KEY,
	forgotten_at TEXT NOT NULL
);`

// Forget is Delete for a den whose container stays in its engine.
func (s *Store) Forget(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteDen(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO forgotten_dens (id, forgotten_at) VALUES (?, ?)`,
		id, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	// Such a den can come back. It has a row here only when an older Knoll found its container.
	if _, err := tx.ExecContext(ctx, `DELETE FROM late_containers WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Forgotten reports whether a container of den id can still come although the den has no record: a user removed the den
// from Knoll only, or deleted it during the create call (DeleteLate). Then no new den can have the id.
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
