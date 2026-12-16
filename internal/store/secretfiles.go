package store

import (
	"context"
	"time"
)

// secretFileSchema keeps the secret files that a den must lose at a
// deadline: path and inode only, never a value. They go with the den.
const secretFileSchema = `
CREATE TABLE IF NOT EXISTS den_secret_files (
	den_id TEXT NOT NULL REFERENCES dens(id) ON DELETE CASCADE,
	path      TEXT NOT NULL,
	inode     TEXT NOT NULL,
	delete_at TEXT NOT NULL,
	PRIMARY KEY (den_id, path)
);`

// SecretFile is a pending delete of a secret file in a den.
type SecretFile struct {
	DenID    string
	Path     string
	Inode    string
	DeleteAt time.Time
}

// PutSecretFile records (or replaces) the pending delete of a file.
func (s *Store) PutSecretFile(ctx context.Context, f SecretFile) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO den_secret_files (den_id, path, inode, delete_at) VALUES (?, ?, ?, ?)`,
		f.DenID, f.Path, f.Inode, f.DeleteAt.UTC().Format(time.RFC3339Nano))
	return err
}

// SecretFiles returns the pending deletes of one den, or of all dens when denID is "".
func (s *Store) SecretFiles(ctx context.Context, denID string) ([]SecretFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT den_id, path, inode, delete_at FROM den_secret_files
		WHERE ?='' OR den_id=? ORDER BY den_id, path`, denID, denID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SecretFile
	for rows.Next() {
		var f SecretFile
		var at string
		if err := rows.Scan(&f.DenID, &f.Path, &f.Inode, &at); err != nil {
			return nil, err
		}
		if f.DeleteAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DeleteSecretFile forgets one pending delete.
func (s *Store) DeleteSecretFile(ctx context.Context, denID, path string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM den_secret_files WHERE den_id=? AND path=?`, denID, path)
	return err
}
