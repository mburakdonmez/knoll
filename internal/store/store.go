// Package store keeps the dens of a node in SQLite ($KNOLL_HOME/knoll.db).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mburakdonmez/knoll/internal/model"
)

var (
	ErrNotFound  = errors.New("den not found")
	ErrNameTaken = errors.New("den name is taken")
)

// Record is a den plus what only the node needs to know.
type Record struct {
	model.Den
	ContainerID string
	Env         map[string]string
	// Managed is true for knoll images and for custom images with a user knoll.
	Managed bool
	// LinkID is the node link the den was created through; "" when it
	// was created locally. Only that link (and the local hub) sees it.
	LinkID string
	// SecretsGrant is the relay grant id that resolves Secrets at a start.
	// The node never stores secret values.
	SecretsGrant string
	// ContainerImage is the image the container runs when it is not Image:
	// the commit image of a clone (knoll-clone/<id>:<tag>). Delete removes it.
	ContainerImage string
	// HomeEngine is the identity (backend.EngineInfo.Identity) of the engine that has the
	// container; "" for a den of Knoll 0.3.1. The runner also saves words for a den without
	// a container and for an engine without an identity (internal/runner/home.go).
	HomeEngine string
}

// Store is safe for concurrent use.
type Store struct {
	db    *sql.DB
	tails metricTails
}

const schema = `
CREATE TABLE IF NOT EXISTS dens (
	id           TEXT PRIMARY KEY,
	name         TEXT NOT NULL UNIQUE,
	kind         TEXT NOT NULL,
	runtime      TEXT NOT NULL,
	image        TEXT NOT NULL,
	managed      INTEGER NOT NULL DEFAULT 0,
	state        TEXT NOT NULL,
	error        TEXT NOT NULL DEFAULT '',
	cpus         REAL NOT NULL DEFAULT 0,
	memory_mb    INTEGER NOT NULL DEFAULT 0,
	display_w    INTEGER NOT NULL DEFAULT 0,
	display_h    INTEGER NOT NULL DEFAULT 0,
	vnc_password TEXT NOT NULL DEFAULT '',
	created_at   TEXT NOT NULL,
	labels       TEXT NOT NULL DEFAULT '{}',
	env          TEXT NOT NULL DEFAULT '{}',
	container_id TEXT NOT NULL DEFAULT '',
	engine       TEXT NOT NULL DEFAULT 'docker',
	link_id      TEXT NOT NULL DEFAULT '',
	last_active_at TEXT NOT NULL DEFAULT '',
	secrets      TEXT NOT NULL DEFAULT '[]',
	secrets_grant TEXT NOT NULL DEFAULT '',
	secrets_by   TEXT NOT NULL DEFAULT '',
	container_image TEXT NOT NULL DEFAULT '',
	delete_on_stop INTEGER NOT NULL DEFAULT 0,
	home_engine  TEXT NOT NULL DEFAULT '',
	link_removed INTEGER NOT NULL DEFAULT 0
);`

const addLinkColumn = `ALTER TABLE dens ADD COLUMN link_id TEXT NOT NULL DEFAULT ''`

// migrations add columns to databases created by older builds.
var migrations = []struct{ column, ddl string }{
	{"engine", `ALTER TABLE dens ADD COLUMN engine TEXT NOT NULL DEFAULT 'docker'`},
	{"link_id", addLinkColumn},
	{"last_active_at", `ALTER TABLE dens ADD COLUMN last_active_at TEXT NOT NULL DEFAULT ''`},
	{"secrets", `ALTER TABLE dens ADD COLUMN secrets TEXT NOT NULL DEFAULT '[]'`},
	{"secrets_grant", `ALTER TABLE dens ADD COLUMN secrets_grant TEXT NOT NULL DEFAULT ''`},
	{"secrets_by", `ALTER TABLE dens ADD COLUMN secrets_by TEXT NOT NULL DEFAULT ''`},
	{"container_image", `ALTER TABLE dens ADD COLUMN container_image TEXT NOT NULL DEFAULT ''`},
	{"delete_on_stop", `ALTER TABLE dens ADD COLUMN delete_on_stop INTEGER NOT NULL DEFAULT 0`},
	{"home_engine", `ALTER TABLE dens ADD COLUMN home_engine TEXT NOT NULL DEFAULT ''`},
	// A build before the release had the table removed_links. It named no den, so it is no proof for one.
	{"link_removed", `ALTER TABLE dens ADD COLUMN link_removed INTEGER NOT NULL DEFAULT 0; DROP TABLE IF EXISTS removed_links`},
}

// Open opens or creates the database at path.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema + portSchema + recordingSchema + secretFileSchema + metricSchema + entranceSchema + cloneSchema + engineEndpointSchema + forgottenSchema + lateSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init %s: %w", path, err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func migrate(db *sql.DB) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info('dens')`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, m := range migrations {
		if !have[m.column] {
			if _, err := db.Exec(m.ddl); err != nil {
				return err
			}
		}
	}
	return nil
}

// columns ends with last_active_at: Update leaves it out. link_removed is not here: only removedlinks.go writes it.
const columns = `id, name, kind, runtime, image, managed, state, error, cpus, memory_mb, display_w, display_h,
	vnc_password, created_at, labels, env, container_id, engine, link_id, secrets, secrets_grant, secrets_by, container_image, delete_on_stop,
	home_engine, last_active_at`

// execer is *sql.DB or *sql.Tx.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Insert adds a den. It returns ErrNameTaken when the name is in use.
func (s *Store) Insert(ctx context.Context, r Record) error {
	return insert(ctx, s.db, r)
}

func insert(ctx context.Context, ex execer, r Record) error {
	args, err := values(r)
	if err != nil {
		return err
	}
	_, err = ex.ExecContext(ctx, `INSERT INTO dens (`+columns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, args...)
	if err != nil && isUnique(err, "dens.name") {
		return fmt.Errorf("%w: %s", ErrNameTaken, r.Name)
	}
	return err
}

// Update replaces every field of an existing den but last_active_at. A copy of the record that is older undoes other
// changes, so the runner uses the narrow writes (SetState, SetCreated and so on). Only tests use Update.
func (s *Store) Update(ctx context.Context, r Record) error {
	args, err := values(r)
	if err != nil {
		return err
	}
	args = args[:len(args)-1] // last_active_at
	res, err := s.db.ExecContext(ctx, `UPDATE dens SET id=?, name=?, kind=?, runtime=?, image=?, managed=?, state=?, error=?,
		cpus=?, memory_mb=?, display_w=?, display_h=?, vnc_password=?, created_at=?, labels=?, env=?, container_id=?, engine=?, link_id=?,
		secrets=?, secrets_grant=?, secrets_by=?, container_image=?, delete_on_stop=?, home_engine=?
		WHERE id=?`, append(args, r.ID)...)
	if err != nil {
		if isUnique(err, "dens.name") {
			return fmt.Errorf("%w: %s", ErrNameTaken, r.Name)
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, r.ID)
	}
	return nil
}

// SetCreated changes only what the creation of a den finds out: its container, the image of the container, and Managed.
func (s *Store) SetCreated(ctx context.Context, r Record) error {
	return s.setOne(ctx, r.ID, `UPDATE dens SET container_id=?, container_image=?, managed=? WHERE id=?`, r.ContainerID, r.ContainerImage, r.Managed, r.ID)
}

// SetState changes only the state and error of a den.
func (s *Store) SetState(ctx context.Context, id string, state model.DenState, msg string) error {
	return s.setOne(ctx, id, `UPDATE dens SET state=?, error=? WHERE id=?`, string(state), msg, id)
}

// SetRunningError changes only the error of a den, and only while its state is running. For work that does not
// change the state: a newer state stays.
func (s *Store) SetRunningError(ctx context.Context, id, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE dens SET error=? WHERE id=? AND state=?`, msg, id, string(model.StateRunning))
	return err
}

// SetContainer changes only the container, the state and the error of a den. The engine sync uses it: it
// holds no lock of the den, so a full Update with its older copy could undo another change.
func (s *Store) SetContainer(ctx context.Context, id, containerID string, state model.DenState, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE dens SET container_id=?, state=?, error=? WHERE id=?`, containerID, string(state), msg, id)
	return err
}

// SetHomeEngine changes only the home engine of a den.
func (s *Store) SetHomeEngine(ctx context.Context, id, identity string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE dens SET home_engine=? WHERE id=?`, identity, id)
	return err
}

// SetDeleteOnStop changes only delete_on_stop of a den. It needs no lock of the den: each other write changes other columns.
func (s *Store) SetDeleteOnStop(ctx context.Context, id string, on bool) error {
	return s.setOne(ctx, id, `UPDATE dens SET delete_on_stop=? WHERE id=?`, on, id)
}

// SetSecrets changes only the attached secrets of a den, with their grant and the user who attached them.
func (s *Store) SetSecrets(ctx context.Context, id string, refs []model.SecretRef, grant, by string) error {
	if refs == nil {
		refs = []model.SecretRef{}
	}
	data, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	return s.setOne(ctx, id, `UPDATE dens SET secrets=?, secrets_grant=?, secrets_by=? WHERE id=?`, string(data), grant, by, id)
}

// setOne runs an UPDATE of den id. It returns ErrNotFound when there is no such den.
func (s *Store) setOne(ctx context.Context, id, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}

// Touch sets the last use of a den.
func (s *Store) Touch(ctx context.Context, id string, at time.Time) error {
	return s.setOne(ctx, id, `UPDATE dens SET last_active_at=? WHERE id=?`, at.UTC().Format(time.RFC3339Nano), id)
}

// AssignFirstLink gives every den in the database at path to linkID, in the first migration of a node to node
// links. The proof that this is the first one is the missing column link_id: every version with node links adds
// it. The column and the dens change in one transaction, so a stop leaves both or none. In a database that has
// the column, it changes nothing and returns the number of dens without a link as local. Open adds the column,
// so the migration must come before each Open.
func AssignFirstLink(ctx context.Context, path, linkID string) (moved, local int, err error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rw&_txlock=immediate&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, 0, fmt.Errorf("open %s: %w", path, err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("open %s: %w", path, err)
	}
	defer tx.Rollback()
	columns, has, err := linkColumn(ctx, tx)
	if err != nil || columns == 0 { // no table: no dens
		return 0, 0, err
	}
	if has {
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM dens WHERE link_id=''`).Scan(&local)
		return 0, local, err
	}
	if _, err := tx.ExecContext(ctx, addLinkColumn); err != nil {
		return 0, 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE dens SET link_id=?1, labels=json_set(labels, '$."knoll.link"', ?1)`, linkID)
	if err != nil {
		return 0, 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	return int(n), 0, tx.Commit()
}

// linkColumn counts the columns of the table dens (0: no table) and tells if one is link_id.
func linkColumn(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (columns int, has bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(name='link_id'), 0) FROM pragma_table_info('dens')`).Scan(&columns, &has)
	return columns, has, err
}

// Delete forgets a den. Its history stays MetricsKeepDeleted, with the
// name, kind, isolation, limits and link of the den.
func (s *Store) Delete(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteDen(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteDen(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO metric_dens
		(id, name, kind, engine, isolation, link_id, cpus, memory_mb, deleted_at)
		SELECT id, name, kind, engine, runtime, link_id, cpus, memory_mb, ? FROM dens WHERE id=?`, time.Now().Unix(), id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM dens WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}

func (s *Store) Get(ctx context.Context, id string) (Record, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM dens WHERE id=?`, id)
	if err != nil {
		return Record{}, err
	}
	recs, err := scan(rows)
	if err != nil {
		return Record{}, err
	}
	if len(recs) == 0 {
		return Record{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return recs[0], nil
}

// LinkDens returns the ids of the dens of a link in the database at path, never nil without an error. It opens
// the file read-only, so it works without a runner and creates nothing.
func LinkDens(ctx context.Context, path, linkID string) ([]string, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer db.Close()
	var ids string
	if err := db.QueryRowContext(ctx, `SELECT json_group_array(id) FROM dens WHERE link_id=?`, linkID).Scan(&ids); err != nil {
		return nil, fmt.Errorf("read the dens in %s: %w", path, err)
	}
	var out []string
	return out, json.Unmarshal([]byte(ids), &out)
}

// NameExists reports whether a den uses name.
func (s *Store) NameExists(ctx context.Context, name string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dens WHERE name=?`, name).Scan(&n)
	return n > 0, err
}

// List returns every den, oldest first.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM dens ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

func values(r Record) ([]any, error) {
	labels, err := json.Marshal(nonNil(r.Labels))
	if err != nil {
		return nil, err
	}
	env, err := json.Marshal(nonNil(r.Env))
	if err != nil {
		return nil, err
	}
	refs := r.Secrets
	if refs == nil {
		refs = []model.SecretRef{}
	}
	secrets, err := json.Marshal(refs)
	if err != nil {
		return nil, err
	}
	var w, h int
	if r.Display != nil {
		w, h = r.Display.Width, r.Display.Height
	}
	return []any{r.ID, r.Name, string(r.Kind), r.Isolation, r.Image, r.Managed, string(r.State), r.Error,
		r.Resources.CPUs, r.Resources.MemoryMB, w, h, r.VNCPassword, r.CreatedAt.UTC().Format(time.RFC3339Nano),
		string(labels), string(env), r.ContainerID, nonEmpty(r.Engine, model.EngineDocker), r.LinkID,
		string(secrets), r.SecretsGrant, r.SecretsBy, r.ContainerImage, r.DeleteOnStop, r.HomeEngine, formatTime(r.LastActiveAt)}, nil
}

func scan(rows *sql.Rows) ([]Record, error) {
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		var kind, state, created, labels, env, secrets, active string
		var w, h int
		if err := rows.Scan(&r.ID, &r.Name, &kind, &r.Isolation, &r.Image, &r.Managed, &state, &r.Error,
			&r.Resources.CPUs, &r.Resources.MemoryMB, &w, &h, &r.VNCPassword, &created, &labels, &env, &r.ContainerID, &r.Engine, &r.LinkID,
			&secrets, &r.SecretsGrant, &r.SecretsBy, &r.ContainerImage, &r.DeleteOnStop, &r.HomeEngine, &active); err != nil {
			return nil, err
		}
		r.Kind, r.State = model.DenKind(kind), model.DenState(state)
		if w > 0 && h > 0 {
			r.Display = &model.Display{Width: w, Height: h}
		}
		t, err := time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, fmt.Errorf("den %s: created_at: %w", r.ID, err)
		}
		r.CreatedAt = t
		if active != "" {
			at, err := time.Parse(time.RFC3339Nano, active)
			if err != nil {
				return nil, fmt.Errorf("den %s: last_active_at: %w", r.ID, err)
			}
			r.LastActiveAt = &at
		}
		if err := json.Unmarshal([]byte(labels), &r.Labels); err != nil {
			return nil, fmt.Errorf("den %s: labels: %w", r.ID, err)
		}
		if len(r.Labels) == 0 {
			r.Labels = nil
		}
		if err := json.Unmarshal([]byte(env), &r.Env); err != nil {
			return nil, fmt.Errorf("den %s: env: %w", r.ID, err)
		}
		if err := json.Unmarshal([]byte(secrets), &r.Secrets); err != nil {
			return nil, fmt.Errorf("den %s: secrets: %w", r.ID, err)
		}
		if len(r.Secrets) == 0 {
			r.Secrets = nil
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// formatTime stores a nil time as "".
func formatTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func isUnique(err error, column string) bool {
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") && strings.Contains(msg, column)
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
