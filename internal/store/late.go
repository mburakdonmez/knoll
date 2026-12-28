package store

import (
	"context"
	"fmt"
	"time"
)

// lateSchema keeps the dens that a user deleted while their engine could still finish the create call of the container.
// Knoll removes such a container when it comes, and then the row goes.
const lateSchema = `
CREATE TABLE IF NOT EXISTS late_containers (
	id         TEXT PRIMARY KEY,
	engine     TEXT NOT NULL,
	deleted_at TEXT NOT NULL
);
DELETE FROM late_containers WHERE ` + notLate + `;`

// notLate: a Knoll without this table found the container and added the den again. Its row goes when the store opens.
const notLate = `(id IN (SELECT id FROM dens) OR id IN (SELECT id FROM forgotten_dens))`

// LateContainer is a container that can come after the delete of its den.
type LateContainer struct {
	ID        string // the den
	Engine    string // its engine option, for example docker
	DeletedAt time.Time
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

// LateContainers returns the containers that can still come.
func (s *Store) LateContainers(ctx context.Context) ([]LateContainer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, engine, deleted_at FROM late_containers WHERE NOT `+notLate+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LateContainer
	for rows.Next() {
		var c LateContainer
		var at string
		if err := rows.Scan(&c.ID, &c.Engine, &at); err != nil {
			return nil, err
		}
		if c.DeletedAt, err = time.Parse(time.RFC3339, at); err != nil {
			return nil, fmt.Errorf("late container %s: deleted_at: %w", c.ID, err)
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
