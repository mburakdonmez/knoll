package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ErrNoRecording is a recording id the store does not know.
var ErrNoRecording = errors.New("recording not found")

// Recordings outlive their den: the files stay, so the rows stay too.
const recordingSchema = `
CREATE TABLE IF NOT EXISTS recordings (
	id         TEXT PRIMARY KEY,
	den_id  TEXT NOT NULL,
	started_at TEXT NOT NULL,
	data       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS recordings_den ON recordings (den_id);`

// PutRecording adds or replaces a recording.
func (s *Store) PutRecording(ctx context.Context, r model.Recording) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO recordings (id, den_id, started_at, data) VALUES (?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data`, r.ID, r.DenID, r.StartedAt.UTC().Format("2006-01-02T15:04:05.000000000Z"), string(data))
	return err
}

// Recording returns one recording.
func (s *Store) Recording(ctx context.Context, id string) (model.Recording, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM recordings WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Recording{}, ErrNoRecording
	}
	if err != nil {
		return model.Recording{}, err
	}
	var r model.Recording
	if err := json.Unmarshal([]byte(data), &r); err != nil {
		return r, fmt.Errorf("recording %s: %w", id, err)
	}
	return r, nil
}

// Recordings lists the recordings of a den (every den when denID
// is ""), newest first.
func (s *Store) Recordings(ctx context.Context, denID string) ([]model.Recording, error) {
	q, args := `SELECT data FROM recordings ORDER BY started_at DESC`, []any{}
	if denID != "" {
		q, args = `SELECT data FROM recordings WHERE den_id = ? ORDER BY started_at DESC`, []any{denID}
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Recording{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var r model.Recording
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteRecording forgets a recording.
func (s *Store) DeleteRecording(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM recordings WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoRecording
	}
	return nil
}
