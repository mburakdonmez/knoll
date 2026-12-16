package relay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// schemaV7 holds the persistent relay entrances. Ephemeral ones live in
// memory only. link_hash is the SHA-256 of the secret link (D5).
const schemaV7 = `CREATE TABLE IF NOT EXISTS entrances (
	id               TEXT PRIMARY KEY,
	team_id          TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	kind             TEXT NOT NULL,
	name             TEXT NOT NULL,
	node_id          TEXT NOT NULL,
	den_id        TEXT NOT NULL,
	port             INTEGER NOT NULL,
	protocol         TEXT NOT NULL,
	relay_port       INTEGER NOT NULL DEFAULT 0,
	running          INTEGER NOT NULL DEFAULT 1,
	idle_timeout_sec INTEGER NOT NULL,
	access           TEXT NOT NULL,
	link_hash        TEXT NOT NULL DEFAULT '',
	options          TEXT NOT NULL DEFAULT '{}',
	created_by       TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	client           TEXT NOT NULL,
	created_at       INTEGER NOT NULL,
	UNIQUE (team_id, name),
	FOREIGN KEY (team_id, node_id) REFERENCES nodes(team_id, node_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX IF NOT EXISTS entrances_relay_port ON entrances(relay_port) WHERE relay_port > 0;`

// migrateV10 adds entrances.quick. A quick route made before it gets 0: it
// stays as a normal route, and the next quick request makes a new one.
// Idempotent: a database that has the column keeps it.
func migrateV10(ctx context.Context, tx *sql.Tx) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('entrances') WHERE name = 'quick'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE entrances ADD COLUMN quick INTEGER NOT NULL DEFAULT 0`)
	return err
}

// entranceRow is one relay entrance. Ephemeral rows are not in relay.db.
type entranceRow struct {
	ID, TeamID, Kind, Name string
	NodeID, DenID          string
	Port                   int
	Protocol               string
	RelayPort              int
	Running                bool
	IdleTimeoutSec         int
	Access                 model.EntranceAccess // Link is never set here
	LinkHash               string
	Options                model.RouteOptions
	CreatedBy, Client      string
	CreatedAt              time.Time
	Ephemeral              bool
	// Quick: a quick request made it (the Relay button, ports url, open_port_url).
	// Only such a route is reused by the next quick request.
	Quick bool
}

const entranceCols = `id, team_id, kind, name, node_id, den_id, port, protocol, relay_port, running, idle_timeout_sec,
	access, link_hash, options, created_by, client, created_at, quick`

func scanEntrance(sc interface{ Scan(...any) error }) (entranceRow, error) {
	var e entranceRow
	var access, options string
	var created int64
	err := sc.Scan(&e.ID, &e.TeamID, &e.Kind, &e.Name, &e.NodeID, &e.DenID, &e.Port, &e.Protocol, &e.RelayPort, &e.Running,
		&e.IdleTimeoutSec, &access, &e.LinkHash, &options, &e.CreatedBy, &e.Client, &created, &e.Quick)
	if errors.Is(err, sql.ErrNoRows) {
		return entranceRow{}, errNotFound
	}
	if err != nil {
		return entranceRow{}, err
	}
	_ = json.Unmarshal([]byte(access), &e.Access)
	_ = json.Unmarshal([]byte(options), &e.Options)
	e.CreatedAt = fromMS(created)
	return e, nil
}

func (s *store) entrance(ctx context.Context, id string) (entranceRow, error) {
	return scanEntrance(s.db.QueryRowContext(ctx, `SELECT `+entranceCols+` FROM entrances WHERE id = ?`, id))
}

func (s *store) entranceByName(ctx context.Context, teamID, name string) (entranceRow, error) {
	return scanEntrance(s.db.QueryRowContext(ctx, `SELECT `+entranceCols+` FROM entrances WHERE team_id = ? AND name = ?`, teamID, name))
}

func (s *store) entrances(ctx context.Context, teamID string) ([]entranceRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+entranceCols+` FROM entrances WHERE team_id = ? ORDER BY name`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []entranceRow
	for rows.Next() {
		e, err := scanEntrance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func entranceArgs(e entranceRow) (access, options string) {
	a := e.Access
	a.Link, a.NewLink = "", false
	ab, _ := json.Marshal(a)
	ob, _ := json.Marshal(e.Options)
	return string(ab), string(ob)
}

// insertEntrance stores e. A taken name is errEntranceTaken..
func (s *store) insertEntrance(ctx context.Context, e entranceRow) error {
	access, options := entranceArgs(e)
	_, err := s.db.ExecContext(ctx, `INSERT INTO entrances (`+entranceCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.ID, e.TeamID, e.Kind, e.Name, e.NodeID, e.DenID, e.Port, e.Protocol, e.RelayPort, e.Running, e.IdleTimeoutSec,
		access, e.LinkHash, options, e.CreatedBy, e.Client, ms(e.CreatedAt), e.Quick)
	if isUnique(err) {
		return errEntranceTaken
	}
	return err
}

// updateEntrance writes the changeable fields of e.
func (s *store) updateEntrance(ctx context.Context, e entranceRow) error {
	access, options := entranceArgs(e)
	res, err := s.db.ExecContext(ctx, `UPDATE entrances SET running = ?, idle_timeout_sec = ?, access = ?, link_hash = ?, options = ?
		WHERE id = ?`, e.Running, e.IdleTimeoutSec, access, e.LinkHash, options, e.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// moveExpiry sets the expires_at of the access of entrance id to at, when
// the stored access is still old (a concurrent change wins).
func (s *store) moveExpiry(ctx context.Context, id string, old model.EntranceAccess, at time.Time) error {
	oldJSON, _ := entranceArgs(entranceRow{Access: old})
	next := old
	next.ExpiresAt = &at
	nextJSON, _ := entranceArgs(entranceRow{Access: next})
	_, err := s.db.ExecContext(ctx, `UPDATE entrances SET access = ? WHERE id = ? AND access = ?`, nextJSON, id, oldJSON)
	return err
}

// setRelayPort sets the port of route id in port mode.
func (s *store) setRelayPort(ctx context.Context, id string, port int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE entrances SET relay_port = ? WHERE id = ?`, port, id)
	return err
}

// routeEntrances lists every stored route.
func (s *store) routeEntrances(ctx context.Context) ([]entranceRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+entranceCols+` FROM entrances WHERE kind = ?`, model.EntranceRoute)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []entranceRow
	for rows.Next() {
		e, err := scanEntrance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *store) deleteEntrance(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM entrances WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// teamBySlug finds a team by its slug.
func (s *store) teamBySlug(ctx context.Context, slug string) (teamRow, error) {
	t, err := scanTeam(s.db.QueryRowContext(ctx, `SELECT `+teamCols+` FROM teams t WHERE t.slug = ?`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return teamRow{}, errNotFound
	}
	return t, err
}
