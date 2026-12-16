package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/mburakdonmez/knoll/internal/model"
	"strings"
	"time"
)

// ErrPortNotFound is returned for a port the den does not have.
var ErrPortNotFound = errors.New("port not found")

// portSchema keeps the forwarded ports of each den. They go with the den.
// UDP has its own table so an older node's ON CONFLICT (den_id, port) still matches.
const portSchema = `
CREATE TABLE IF NOT EXISTS den_ports (
	den_id  TEXT NOT NULL REFERENCES dens(id) ON DELETE CASCADE,
	port       INTEGER NOT NULL,
	name       TEXT NOT NULL DEFAULT '',
	http       INTEGER NOT NULL DEFAULT 0,
	enabled    INTEGER NOT NULL DEFAULT 1,
	created_by TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	PRIMARY KEY (den_id, port)
);
CREATE TABLE IF NOT EXISTS den_udp_ports (
	den_id  TEXT NOT NULL REFERENCES dens(id) ON DELETE CASCADE,
	port       INTEGER NOT NULL,
	name       TEXT NOT NULL DEFAULT '',
	enabled    INTEGER NOT NULL DEFAULT 1,
	created_by TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	PRIMARY KEY (den_id, port)
);`

// EnabledPorts are the enabled ports of one den, each list ascending.
type EnabledPorts struct {
	TCP, UDP []int
}

// portTable returns the table and the select columns of a protocol.
func portTable(protocol string) (table, columns string, err error) {
	switch protocol {
	case model.PortProtocolTCP, "":
		return "den_ports", `port, name, http, enabled, created_by, created_at`, nil
	case model.PortProtocolUDP:
		return "den_udp_ports", `port, name, 0, enabled, created_by, created_at`, nil
	}
	return "", "", fmt.Errorf("unknown port protocol %q", protocol)
}

// Ports returns the ports of one den: TCP first, then UDP, each
// ascending. Connections is zero.
func (s *Store) Ports(ctx context.Context, denID string) ([]model.Port, error) {
	out := []model.Port{}
	for _, proto := range []string{model.PortProtocolTCP, model.PortProtocolUDP} {
		table, cols, _ := portTable(proto)
		rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM `+table+` WHERE den_id=? ORDER BY port`, denID)
		if err != nil {
			return nil, err
		}
		ps, err := scanPorts(rows, proto)
		if err != nil {
			return nil, err
		}
		out = append(out, ps...)
	}
	return out, nil
}

// Port returns one port of a den, or ErrPortNotFound.
func (s *Store) Port(ctx context.Context, denID string, port int, protocol string) (model.Port, error) {
	table, cols, err := portTable(protocol)
	if err != nil {
		return model.Port{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM `+table+` WHERE den_id=? AND port=?`, denID, port)
	if err != nil {
		return model.Port{}, err
	}
	ps, err := scanPorts(rows, protocol)
	if err != nil {
		return model.Port{}, err
	}
	if len(ps) == 0 {
		return model.Port{}, fmt.Errorf("%w: %d", ErrPortNotFound, port)
	}
	return ps[0], nil
}

// EnabledPorts returns the enabled ports of every den, ascending.
func (s *Store) EnabledPorts(ctx context.Context) (map[string]EnabledPorts, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT den_id, port, 'tcp' FROM den_ports WHERE enabled=1
		UNION ALL SELECT den_id, port, 'udp' FROM den_udp_ports WHERE enabled=1 ORDER BY 1, 3, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]EnabledPorts{}
	for rows.Next() {
		var id, proto string
		var port int
		if err := rows.Scan(&id, &port, &proto); err != nil {
			return nil, err
		}
		e := out[id]
		if proto == model.PortProtocolUDP {
			e.UDP = append(e.UDP, port)
		} else {
			e.TCP = append(e.TCP, port)
		}
		out[id] = e
	}
	return out, rows.Err()
}

// PutPort adds or replaces one port of a den (table by p.Protocol). It
// returns ErrNotFound when the den does not exist.
func (s *Store) PutPort(ctx context.Context, denID string, p model.Port) error {
	return putPort(ctx, s.db, denID, p)
}

func putPort(ctx context.Context, ex execer, denID string, p model.Port) error {
	var err error
	created := p.CreatedAt.UTC().Format(time.RFC3339Nano)
	switch p.Protocol {
	case model.PortProtocolTCP, "":
		_, err = ex.ExecContext(ctx, `INSERT INTO den_ports (den_id, port, name, http, enabled, created_by, created_at) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (den_id, port) DO UPDATE SET name=excluded.name, http=excluded.http, enabled=excluded.enabled`,
			denID, p.Port, p.Name, p.HTTP, p.Enabled, p.CreatedBy, created)
	case model.PortProtocolUDP:
		_, err = ex.ExecContext(ctx, `INSERT INTO den_udp_ports (den_id, port, name, enabled, created_by, created_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT (den_id, port) DO UPDATE SET name=excluded.name, enabled=excluded.enabled`,
			denID, p.Port, p.Name, p.Enabled, p.CreatedBy, created)
	default:
		return fmt.Errorf("unknown port protocol %q", p.Protocol)
	}
	if err != nil && isForeignKey(err) {
		return fmt.Errorf("%w: %s", ErrNotFound, denID)
	}
	return err
}

// DeletePort removes one port of a den, or returns ErrPortNotFound.
func (s *Store) DeletePort(ctx context.Context, denID string, port int, protocol string) error {
	table, _, err := portTable(protocol)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE den_id=? AND port=?`, denID, port)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %d", ErrPortNotFound, port)
	}
	return nil
}

func scanPorts(rows *sql.Rows, protocol string) ([]model.Port, error) {
	defer rows.Close()
	if protocol == "" {
		protocol = model.PortProtocolTCP
	}
	out := []model.Port{}
	for rows.Next() {
		var p model.Port
		var created string
		if err := rows.Scan(&p.Port, &p.Name, &p.HTTP, &p.Enabled, &p.CreatedBy, &created); err != nil {
			return nil, err
		}
		p.Protocol = protocol
		if t, err := time.Parse(time.RFC3339Nano, created); err == nil {
			p.CreatedAt = t
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func isForeignKey(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}
