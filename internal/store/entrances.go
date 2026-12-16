package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrEntranceNotFound is returned for an entrance the node does not keep.
	ErrEntranceNotFound = errors.New("entrance not found")
	// ErrEntrancePortTaken: another entrance of the listen den has the port and protocol.
	ErrEntrancePortTaken = errors.New("another entrance of the den has the port")
)

// entranceSchema keeps the persistent den entrances: a port in a listen
// den that goes to a port of a target den. Ephemeral entrances live
// only in the memory of the runner. An entrance goes with its listen den.
const entranceSchema = `
CREATE TABLE IF NOT EXISTS den_entrances (
	id               TEXT PRIMARY KEY,
	listen_den    TEXT NOT NULL REFERENCES dens(id) ON DELETE CASCADE,
	bind             TEXT NOT NULL,
	port             INTEGER NOT NULL,
	protocol         TEXT NOT NULL,
	target_node      TEXT NOT NULL DEFAULT '',
	target_den    TEXT NOT NULL,
	target_port      INTEGER NOT NULL,
	running          INTEGER NOT NULL,
	idle_timeout_sec INTEGER NOT NULL,
	link_id          TEXT NOT NULL DEFAULT '',
	created_by       TEXT NOT NULL,
	client           TEXT NOT NULL,
	created_at       TEXT NOT NULL,
	UNIQUE (listen_den, port, protocol)
);`

// Entrance is one persistent den entrance.
type Entrance struct {
	ID         string
	ListenDen  string
	Bind       string
	Port       int
	Protocol   string
	TargetNode string // "": this node; else the relay node id of the target
	TargetDen  string
	TargetPort int
	Running    bool // the user wants it to run
	IdleSec    int
	LinkID     string // the link of the create; "" for a local create
	CreatedBy  string // the relay user id, or "local"
	Client     string // ui | cli | mcp | api
	CreatedAt  time.Time
}

const entranceColumns = `id, listen_den, bind, port, protocol, target_node, target_den, target_port,
	running, idle_timeout_sec, link_id, created_by, client, created_at`

// Entrances returns every persistent entrance, oldest first.
func (s *Store) Entrances(ctx context.Context) ([]Entrance, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+entranceColumns+` FROM den_entrances ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entrance
	for rows.Next() {
		var e Entrance
		var created string
		if err := rows.Scan(&e.ID, &e.ListenDen, &e.Bind, &e.Port, &e.Protocol, &e.TargetNode, &e.TargetDen, &e.TargetPort,
			&e.Running, &e.IdleSec, &e.LinkID, &e.CreatedBy, &e.Client, &created); err != nil {
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339Nano, created); err == nil {
			e.CreatedAt = t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PutEntrance adds or replaces an entrance by id. It returns ErrNotFound when
// the listen den does not exist, and ErrEntrancePortTaken when another
// entrance of the den has the port and protocol.
func (s *Store) PutEntrance(ctx context.Context, e Entrance) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO den_entrances (`+entranceColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET bind=excluded.bind, port=excluded.port, running=excluded.running,
		idle_timeout_sec=excluded.idle_timeout_sec`,
		e.ID, e.ListenDen, e.Bind, e.Port, e.Protocol, e.TargetNode, e.TargetDen, e.TargetPort,
		e.Running, e.IdleSec, e.LinkID, e.CreatedBy, e.Client, e.CreatedAt.UTC().Format(time.RFC3339Nano))
	switch {
	case err != nil && isForeignKey(err):
		return fmt.Errorf("%w: %s", ErrNotFound, e.ListenDen)
	case err != nil && isUnique(err, "den_entrances.listen_den"):
		return fmt.Errorf("%w: %s port %d", ErrEntrancePortTaken, e.Protocol, e.Port)
	}
	return err
}

// DeleteEntrance removes an entrance, or returns ErrEntranceNotFound.
func (s *Store) DeleteEntrance(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM den_entrances WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrEntranceNotFound, id)
	}
	return nil
}
