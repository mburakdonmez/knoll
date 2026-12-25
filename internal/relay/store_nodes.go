package relay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// pairings

func (s *store) createPairing(ctx context.Context, teamID, userID string) (model.Pairing, error) {
	now := s.now()
	exp := now.Add(PairingTTL).UTC().Truncate(time.Millisecond)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM pairings WHERE expires_at <= ?`, ms(now)); err != nil {
		return model.Pairing{}, fmt.Errorf("prune pairings: %w", err)
	}
	for range 5 {
		code := newCode()
		_, err := s.db.ExecContext(ctx, `INSERT INTO pairings(code_hash, team_id, created_by, expires_at) VALUES(?,?,?,?)`,
			hashToken(code), teamID, userID, ms(exp))
		if err == nil {
			return model.Pairing{Code: code, TeamID: teamID, ExpiresAt: exp}, nil
		}
		if !isUnique(err) {
			return model.Pairing{}, fmt.Errorf("insert pairing: %w", err)
		}
	}
	return model.Pairing{}, errors.New("could not allocate a unique pairing code")
}

// consumePairing deletes a valid code and returns its team and creator. A code works once.
func (s *store) consumePairing(ctx context.Context, code string) (teamID, createdBy string, err error) {
	err = s.db.QueryRowContext(ctx,
		`DELETE FROM pairings WHERE code_hash = ? AND expires_at > ? RETURNING team_id, created_by`,
		hashToken(normalizeCode(code)), ms(s.now())).Scan(&teamID, &createdBy)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", errNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("consume pairing: %w", err)
	}
	return teamID, createdBy, nil
}

// nodeRow is one registration: a node in a team.
type nodeRow struct {
	TeamID       string
	NodeID       string
	Name         string // as the node reports it
	DisplayName  string // set by a manager; wins over Name
	OS           string
	Arch         string
	Tags         []string
	LastSeen     time.Time
	RegisteredBy string // the owner of this registration; "" when unknown
}

func (n nodeRow) name() string {
	if n.DisplayName != "" {
		return n.DisplayName
	}
	return n.Name
}

const nodeCols = `team_id, node_id, name, display_name, os, arch, tags, last_seen, registered_by`

func scanNode(sc interface{ Scan(...any) error }) (nodeRow, error) {
	var n nodeRow
	var tags string
	var seen int64
	if err := sc.Scan(&n.TeamID, &n.NodeID, &n.Name, &n.DisplayName, &n.OS, &n.Arch, &tags, &seen, &n.RegisteredBy); err != nil {
		return nodeRow{}, err
	}
	n.Tags, n.LastSeen = decodeList(tags), fromMS(seen)
	return n, nil
}

// errNodeTaken refuses a registration of a node id that another user registered in the team.
var errNodeTaken = errors.New("this node id is registered in the team by another user: " +
	"that user, or a team owner who removes the node first, may register it again")

// registerNode inserts or re-registers a node and returns a fresh token; a re-registration never counts against maxNodes.
// Without takeover, only the current owner or a holder of the current node token may re-register.
func (s *store) registerNode(ctx context.Context, teamID, owner string, req model.RegisterNodeRequest, maxNodes int, takeover bool) (string, error) {
	token := "wn_" + randomHex(32)
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var curOwner, curHash string
		err := tx.QueryRowContext(ctx, `SELECT registered_by, token_hash FROM nodes WHERE team_id = ? AND node_id = ?`,
			teamID, req.NodeID).Scan(&curOwner, &curHash)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("query node: %w", err)
		}
		now := ms(s.now())
		if err == nil {
			if !takeover && curOwner != owner && !slices.ContainsFunc(req.NodeTokens, func(t string) bool { return hashToken(t) == curHash }) {
				return errNodeTaken
			}
			_, err := tx.ExecContext(ctx,
				`UPDATE nodes SET name = ?, os = ?, arch = ?, token_hash = ?, registered_by = ? WHERE team_id = ? AND node_id = ?`,
				req.Name, req.OS, req.Arch, hashToken(token), owner, teamID, req.NodeID)
			return err
		}
		if maxNodes > 0 {
			n, err := s.countNodes(ctx, tx, teamID)
			if err != nil {
				return err
			}
			if n >= maxNodes {
				return errQuota
			}
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO nodes(team_id, node_id, name, os, arch, token_hash, created_at, last_seen, registered_by) VALUES(?,?,?,?,?,?,?,?,?)`,
			teamID, req.NodeID, req.Name, req.OS, req.Arch, hashToken(token), now, now, owner)
		return err
	})
	return token, err
}

func (s *store) nodeByToken(ctx context.Context, token string) (nodeRow, error) {
	n, err := scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE token_hash = ?`, hashToken(token)))
	if errors.Is(err, sql.ErrNoRows) {
		return nodeRow{}, errNotFound
	}
	return n, err
}

func (s *store) node(ctx context.Context, teamID, nodeID string) (nodeRow, error) {
	n, err := scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE team_id = ? AND node_id = ?`, teamID, nodeID))
	if errors.Is(err, sql.ErrNoRows) {
		return nodeRow{}, errNotFound
	}
	return n, err
}

// nodes lists a team's nodes, or every registration when teamID is "".
func (s *store) nodes(ctx context.Context, teamID string) ([]nodeRow, error) {
	q := `SELECT ` + nodeCols + ` FROM nodes WHERE team_id = ? ORDER BY created_at, node_id`
	args := []any{teamID}
	if teamID == "" {
		q, args = `SELECT `+nodeCols+` FROM nodes ORDER BY created_at, node_id`, nil
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query nodes: %w", err)
	}
	defer rows.Close()
	var out []nodeRow
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *store) touchNode(ctx context.Context, teamID, nodeID string, info *model.NodeInfo) error {
	now := ms(s.now())
	if info == nil {
		_, err := s.db.ExecContext(ctx, `UPDATE nodes SET last_seen = ? WHERE team_id = ? AND node_id = ?`, now, teamID, nodeID)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE nodes SET last_seen = ?, name = COALESCE(NULLIF(?, ''), name), os = COALESCE(NULLIF(?, ''), os), arch = COALESCE(NULLIF(?, ''), arch)
		 WHERE team_id = ? AND node_id = ?`,
		now, info.Name, info.OS, info.Arch, teamID, nodeID)
	return err
}

func (s *store) updateNode(ctx context.Context, teamID, nodeID string, name *string, tags *[]string) error {
	if name != nil {
		if _, err := s.db.ExecContext(ctx, `UPDATE nodes SET display_name = ? WHERE team_id = ? AND node_id = ?`, *name, teamID, nodeID); err != nil {
			return err
		}
	}
	if tags != nil {
		if _, err := s.db.ExecContext(ctx, `UPDATE nodes SET tags = ? WHERE team_id = ? AND node_id = ?`, encodeList(*tags), teamID, nodeID); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) deleteNode(ctx context.Context, teamID, nodeID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM nodes WHERE team_id = ? AND node_id = ?`, teamID, nodeID)
	if err != nil {
		return fmt.Errorf("delete node: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// den_meta

type denMeta struct {
	CreatorID string
	Tags      []string
}

func (s *store) denMeta(ctx context.Context, teamID, nodeID, denID string) (denMeta, error) {
	var m denMeta
	var tags string
	err := s.db.QueryRowContext(ctx, `SELECT creator_id, tags FROM den_meta WHERE team_id = ? AND node_id = ? AND den_id = ?`,
		teamID, nodeID, denID).Scan(&m.CreatorID, &tags)
	if errors.Is(err, sql.ErrNoRows) {
		return denMeta{Tags: []string{}}, errNotFound
	}
	m.Tags = decodeList(tags)
	return m, err
}

func (s *store) denMetas(ctx context.Context, teamID, nodeID string) (map[string]denMeta, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT den_id, creator_id, tags FROM den_meta WHERE team_id = ? AND node_id = ?`, teamID, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]denMeta{}
	for rows.Next() {
		var id, tags string
		var m denMeta
		if err := rows.Scan(&id, &m.CreatorID, &tags); err != nil {
			return nil, err
		}
		m.Tags = decodeList(tags)
		out[id] = m
	}
	return out, rows.Err()
}

// recordDen notes a den the relay created (creator known) or saw in a
// node's list (creator ""). A known creator is never overwritten by "".
func (s *store) recordDen(ctx context.Context, teamID, nodeID, denID, creatorID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO den_meta(team_id, node_id, den_id, creator_id, created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(team_id, node_id, den_id) DO UPDATE SET creator_id = CASE WHEN excluded.creator_id != '' THEN excluded.creator_id ELSE creator_id END`,
		teamID, nodeID, denID, creatorID, ms(s.now()))
	return err
}

func (s *store) setDenTags(ctx context.Context, teamID, nodeID, denID string, tags []string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO den_meta(team_id, node_id, den_id, tags, created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(team_id, node_id, den_id) DO UPDATE SET tags = excluded.tags`,
		teamID, nodeID, denID, encodeList(tags), ms(s.now()))
	return err
}

func (s *store) forgetDen(ctx context.Context, teamID, nodeID, denID string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return forgetDenTx(ctx, tx, teamID, nodeID, denID) })
}

// forgetDenTx drops the metadata, entrances, entrance grants and secret
// attachments of a den.
func forgetDenTx(ctx context.Context, tx *sql.Tx, teamID, nodeID, denID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM den_meta WHERE team_id = ? AND node_id = ? AND den_id = ?`, teamID, nodeID, denID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM entrances WHERE team_id = ? AND node_id = ? AND den_id = ?`, teamID, nodeID, denID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM den_entrance_grants WHERE team_id = ? AND
		(listen_node = ? AND listen_den = ? OR node_id = ? AND den_id = ?)`, teamID, nodeID, denID, nodeID, denID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM den_secrets WHERE team_id = ? AND node_id = ? AND den_id = ?`, teamID, nodeID, denID)
	return err
}

// syncDens makes den_meta of one registration match the node's list:
// unknown dens are added (creator unknown). Dens that are gone are
// forgotten as on a delete (forgetDenTx) unless they were recorded after
// listedAt (a create that the list could not include yet). A node deletes
// a den with delete_on_stop by itself when it stops. gone is the forgotten dens.
func (s *store) syncDens(ctx context.Context, teamID, nodeID string, ids []string, listedAt time.Time) (gone []string, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now := ms(s.now())
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO den_meta(team_id, node_id, den_id, created_at) VALUES(?,?,?,?)`,
				teamID, nodeID, id, now); err != nil {
				return err
			}
		}
		q := `SELECT den_id FROM den_meta WHERE team_id = ? AND node_id = ? AND created_at < ?`
		args := []any{teamID, nodeID, ms(listedAt)}
		if len(ids) > 0 {
			q += ` AND den_id NOT IN (?` + strings.Repeat(",?", len(ids)-1) + `)`
			for _, id := range ids {
				args = append(args, id)
			}
		}
		rows, err := tx.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			gone = append(gone, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range gone {
			if err := forgetDenTx(ctx, tx, teamID, nodeID, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return gone, nil
}

// countDensOn counts the known dens of one registration.
func (s *store) countDensOn(ctx context.Context, teamID, nodeID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM den_meta WHERE team_id = ? AND node_id = ?`, teamID, nodeID).Scan(&n)
	return n, err
}
