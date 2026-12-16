package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ErrCloneNotFound is returned for a clone journal row that does not exist.
var ErrCloneNotFound = errors.New("clone not found")

// Clone journal directions.
const (
	CloneLocal = "local" // a clone on this node (same or other engine)
	CloneOut   = "out"   // this node sends a clone to another node
	CloneIn    = "in"    // this node receives a clone from another node
)

// cloneSchema is the journal of running clone jobs. A row lives from the
// first step to the end of the job; recovery at start reads what is left.
// No foreign key: the clone record can go before the row.
const cloneSchema = `
CREATE TABLE IF NOT EXISTS den_clones (
	id        TEXT PRIMARY KEY,
	source_id TEXT NOT NULL,
	direction TEXT NOT NULL,
	phase     TEXT NOT NULL,
	data      TEXT NOT NULL
);`

// Clone is one journal row. ID is the clone den id. Data is JSON that
// the runner owns.
type Clone struct {
	ID        string
	SourceID  string
	Direction string
	Phase     string
	Data      json.RawMessage
}

// PutClone adds or replaces a journal row.
func (s *Store) PutClone(ctx context.Context, c Clone) error {
	return putClone(ctx, s.db, c)
}

func putClone(ctx context.Context, ex execer, c Clone) error {
	data := c.Data
	if len(data) == 0 {
		data = json.RawMessage(`{}`)
	}
	_, err := ex.ExecContext(ctx, `INSERT OR REPLACE INTO den_clones (id, source_id, direction, phase, data) VALUES (?,?,?,?,?)`,
		c.ID, c.SourceID, c.Direction, c.Phase, string(data))
	return err
}

// InsertClone adds the clone record, its ports and its journal row in one
// transaction. It returns ErrNameTaken when the name is in use.
func (s *Store) InsertClone(ctx context.Context, rec Record, ports []model.Port, c Clone) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insert(ctx, tx, rec); err != nil {
		return err
	}
	for _, p := range ports {
		if err := putPort(ctx, tx, rec.ID, p); err != nil {
			return err
		}
	}
	if err := putClone(ctx, tx, c); err != nil {
		return err
	}
	return tx.Commit()
}

// Clone returns one journal row, or ErrCloneNotFound.
func (s *Store) Clone(ctx context.Context, id string) (Clone, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, source_id, direction, phase, data FROM den_clones WHERE id=?`, id)
	if err != nil {
		return Clone{}, err
	}
	cs, err := scanClones(rows)
	if err != nil {
		return Clone{}, err
	}
	if len(cs) == 0 {
		return Clone{}, fmt.Errorf("%w: %s", ErrCloneNotFound, id)
	}
	return cs[0], nil
}

// Clones returns every journal row.
func (s *Store) Clones(ctx context.Context) ([]Clone, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, source_id, direction, phase, data FROM den_clones ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return scanClones(rows)
}

// DeleteClone forgets a journal row. A missing row is not an error.
func (s *Store) DeleteClone(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM den_clones WHERE id=?`, id)
	return err
}

func scanClones(rows *sql.Rows) ([]Clone, error) {
	defer rows.Close()
	var out []Clone
	for rows.Next() {
		var c Clone
		var data string
		if err := rows.Scan(&c.ID, &c.SourceID, &c.Direction, &c.Phase, &data); err != nil {
			return nil, err
		}
		c.Data = json.RawMessage(data)
		out = append(out, c)
	}
	return out, rows.Err()
}
