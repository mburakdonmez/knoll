package store

import (
	"context"
	"time"
)

// lateSchema keeps the dens that a user deleted while their engine could still finish the create call of the container.
// Such a container comes after the delete. Knoll removes it, and the den never comes back. A row goes only when the
// container is removed.
const lateSchema = `
CREATE TABLE IF NOT EXISTS late_containers (
	id         TEXT PRIMARY KEY,
	engine     TEXT NOT NULL,
	deleted_at TEXT NOT NULL
);`

// LateContainer is a container that can come after the delete of its den.
type LateContainer struct {
	ID     string // the den
	Engine string // its engine option, for example docker
}

// DeleteLate is Delete for a den whose container can still come.
func (s *Store) DeleteLate(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO late_containers (id, engine, deleted_at) SELECT id, engine, ? FROM dens WHERE id=?`,
		time.Now().UTC().Format(time.RFC3339), id); err != nil {
		return err
	}
	if err := deleteDen(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// LateContainers returns the containers that can still come. A den that has a record again is not one of them: an older
// Knoll, which does not know the table, found its container.
func (s *Store) LateContainers(ctx context.Context) ([]LateContainer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, engine FROM late_containers WHERE id NOT IN (SELECT id FROM dens) ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LateContainer
	for rows.Next() {
		var c LateContainer
		if err := rows.Scan(&c.ID, &c.Engine); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DropLate forgets a late container after its removal.
func (s *Store) DropLate(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM late_containers WHERE id=?`, id)
	return err
}
