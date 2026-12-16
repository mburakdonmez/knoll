package relay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Keys of relay_settings.
const (
	settingSignup          = "signup"
	settingSecretsStore    = "secrets_store"
	settingSecretsPassFile = "secrets_passphrase_file"
)

// errLastOwnerOf refuses a user delete: the user is the last owner of teams
// that have other members.
type errLastOwnerOf struct{ teams []string }

func (e errLastOwnerOf) Error() string {
	return "transfer the ownership of " + strings.Join(e.teams, ", ") + " first"
}

// setting reads a stored relay setting. ok is false when it is not stored.
func (s *store) setting(ctx context.Context, key string) (value string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT value FROM relay_settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("query setting %s: %w", key, err)
	}
	return value, true, nil
}

func (s *store) setSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO relay_settings(key, value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (s *store) clearSetting(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM relay_settings WHERE key = ?`, key)
	return err
}

// setSecretsSetting stores the key store and its passphrase file in one
// transaction. kind "" removes both, so the --secrets-store flag applies.
func (s *store) setSecretsSetting(ctx context.Context, kind, passFile string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	put := func(key, value string) error {
		if value == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM relay_settings WHERE key = ?`, key)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO relay_settings(key, value) VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
		return err
	}
	if kind == "" {
		passFile = ""
	}
	if err := put(settingSecretsStore, kind); err != nil {
		return err
	}
	if err := put(settingSecretsPassFile, passFile); err != nil {
		return err
	}
	return tx.Commit()
}

// teamByRef resolves a team by id or slug.
func (s *store) teamByRef(ctx context.Context, ref string) (teamRow, error) {
	t, err := scanTeam(s.db.QueryRowContext(ctx, `SELECT `+teamCols+` FROM teams t WHERE t.id = ? OR t.slug = ?
		ORDER BY t.id = ? DESC LIMIT 1`, ref, ref, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return teamRow{}, errNotFound
	}
	return t, err
}

// userByRef resolves a user by id or email.
func (s *store) userByRef(ctx context.Context, ref string) (userRow, error) {
	u, err := s.userByID(ctx, ref)
	if errors.Is(err, errNotFound) && strings.Contains(ref, "@") {
		u, _, err = s.userByEmail(ctx, normalizeEmail(ref))
	}
	return u, err
}

// hasPassword reports whether the user has a password. Users that the
// operator made or reset have none until they set one.
func (s *store) hasPassword(ctx context.Context, userID string) (bool, error) {
	h, err := s.passwordHash(ctx, userID)
	return len(h) > 0, err
}

// adminCreateUser makes a verified user without a password, its team
// membership and a one-time login link token, in one transaction. A team
// given: the user joins it with role. Else the user gets an own team.
func (s *store) adminCreateUser(ctx context.Context, email, name string, team *teamRow, role model.Role) (model.User, string, time.Time, error) {
	var u model.User
	var token string
	var exp time.Time
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if u, err = s.createUser(ctx, tx, email, name, []byte{}, true); err != nil {
			return err
		}
		if team != nil {
			err = addMember(ctx, tx, team.ID, u.ID, role, s.now())
		} else {
			local, _, _ := strings.Cut(email, "@")
			_, err = s.createTeam(ctx, tx, u.ID, local+"'s team", "", 0, nil)
		}
		if err != nil {
			return err
		}
		token, exp, err = s.createLoginToken(ctx, tx, kindEmail, prefixEmail, u.ID, AdminLinkTTL)
		return err
	})
	return u, token, exp, err
}

// resetUser ends every session of the user, clears the password, voids the
// unused email login links and returns a new one-time link token.
func (s *store) resetUser(ctx context.Context, userID string) (string, time.Time, error) {
	var token string
	var exp time.Time
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = x'' WHERE id = ?`, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNotFound
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM login_tokens WHERE user_id = ? AND kind = ?`, userID, kindEmail); err != nil {
			return err
		}
		token, exp, err = s.createLoginToken(ctx, tx, kindEmail, prefixEmail, userID, AdminLinkTTL)
		return err
	})
	return token, exp, err
}

// userTeamRow is one team of a user with what a delete of the user does to it.
type userTeamRow struct {
	membership
	Members int // members, without pending invites
	Owners  int
}

func (r userTeamRow) onDelete() string {
	switch {
	case r.Members <= 1:
		return model.OnDeleteDelete
	case r.Role == model.RoleOwner && r.Owners <= 1:
		return model.OnDeleteBlocked
	}
	return model.OnDeleteLeave
}

// userTeamRows lists the teams of a user with their member and owner counts.
func (s *store) userTeamRows(ctx context.Context, q dbtx, userID string) ([]userTeamRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+teamCols+`, m.role,
		(SELECT COUNT(*) FROM members x WHERE x.team_id = t.id),
		(SELECT COUNT(*) FROM members x WHERE x.team_id = t.id AND x.role = 'owner')
		FROM teams t JOIN members m ON m.team_id = t.id WHERE m.user_id = ? ORDER BY lower(t.name), t.created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []userTeamRow
	for rows.Next() {
		var r userTeamRow
		var role string
		t, err := scanTeam(scanFunc(func(dest ...any) error {
			return rows.Scan(append(dest, &role, &r.Members, &r.Owners)...)
		}))
		if err != nil {
			return nil, err
		}
		r.Team, r.Role = t, model.Role(role)
		out = append(out, r)
	}
	return out, rows.Err()
}

// scanFunc adapts a function to the Scan interface of scanTeam and scanUser.
type scanFunc func(dest ...any) error

func (f scanFunc) Scan(dest ...any) error { return f(dest...) }

// deleteUser deletes a user and the teams where the user is the only member.
// Rows of the user cascade. Dens and links of the user lose their creator.
func (s *store) deleteUser(ctx context.Context, userID string) ([]string, error) {
	var deleted []string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		teams, err := s.userTeamRows(ctx, tx, userID)
		if err != nil {
			return err
		}
		var blocked []string
		for _, t := range teams {
			switch t.onDelete() {
			case model.OnDeleteBlocked:
				blocked = append(blocked, t.Team.Name)
			case model.OnDeleteDelete:
				deleted = append(deleted, t.Team.ID)
			}
		}
		if len(blocked) > 0 {
			return errLastOwnerOf{teams: blocked}
		}
		for _, id := range deleted {
			if _, err := tx.ExecContext(ctx, `DELETE FROM teams WHERE id = ?`, id); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`UPDATE den_meta SET creator_id = '' WHERE creator_id = ?`,
			`UPDATE nodes SET registered_by = '' WHERE registered_by = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, userID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNotFound
		}
		return nil
	})
	return deleted, err
}

// transferOwnership makes the user the owner of the team (and a member
// when the user is not one). Every other owner becomes a manager.
func (s *store) transferOwnership(ctx context.Context, teamID, userID string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO members(team_id, user_id, role, joined_at) VALUES(?,?,?,?)
			ON CONFLICT(team_id, user_id) DO UPDATE SET role = excluded.role`, teamID, userID, model.RoleOwner, ms(s.now())); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE members SET role = ? WHERE team_id = ? AND role = ? AND user_id != ?`,
			model.RoleManager, teamID, model.RoleOwner, userID)
		return err
	})
}

// teamOwners lists the owners of a team by join time.
func (s *store) teamOwners(ctx context.Context, teamID string) ([]model.User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM members m JOIN users u ON u.id = m.user_id
		WHERE m.team_id = ? AND m.role = 'owner' ORDER BY m.joined_at, m.rowid`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u.User)
	}
	return out, rows.Err()
}

// densCreatedBy counts the known dens that the user created, in every team.
func (s *store) densCreatedBy(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM den_meta WHERE creator_id = ?`, userID).Scan(&n)
	return n, err
}
