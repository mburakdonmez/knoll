package store

import "context"

// engineEndpointSchema keeps the last endpoint of each engine identity, so that Knoll can tell where the
// containers of a den are while another engine is in use.
const engineEndpointSchema = `
CREATE TABLE IF NOT EXISTS engine_endpoints (
	identity TEXT PRIMARY KEY,
	endpoint TEXT NOT NULL
);`

// SetEngineEndpoint saves the last endpoint of an engine. The same endpoint writes nothing.
func (s *Store) SetEngineEndpoint(ctx context.Context, identity, endpoint string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO engine_endpoints (identity, endpoint) VALUES (?, ?)
		ON CONFLICT (identity) DO UPDATE SET endpoint=excluded.endpoint WHERE endpoint<>excluded.endpoint`, identity, endpoint)
	return err
}

// EngineEndpoints returns the last endpoint of each engine identity.
func (s *Store) EngineEndpoints(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT identity, endpoint FROM engine_endpoints`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var identity, endpoint string
		if err := rows.Scan(&identity, &endpoint); err != nil {
			return nil, err
		}
		out[identity] = endpoint
	}
	return out, rows.Err()
}
