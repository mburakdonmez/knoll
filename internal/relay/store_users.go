package relay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// userRow is a user with the fields the API does not show.
type userRow struct {
	model.User
	Disabled bool
	LastSeen time.Time
}

const userCols = `u.id, u.email, u.name, u.email_verified, u.disabled, u.created_at, u.last_seen`

func scanUser(sc interface{ Scan(...any) error }) (userRow, error) {
	var u userRow
	var verified, disabled int
	var created, seen int64
	if err := sc.Scan(&u.ID, &u.Email, &u.Name, &verified, &disabled, &created, &seen); err != nil {
		return userRow{}, err
	}
	u.EmailVerified, u.Disabled = verified != 0, disabled != 0
	u.CreatedAt, u.LastSeen = fromMS(created), fromMS(seen)
	return u, nil
}

func (s *store) createUser(ctx context.Context, q dbtx, email, name string, passwordHash []byte, verified bool) (model.User, error) {
	u := model.User{ID: randomHex(8), Email: email, Name: name, EmailVerified: verified, CreatedAt: s.now().UTC().Truncate(time.Millisecond)}
	_, err := q.ExecContext(ctx,
		`INSERT INTO users(id, email, name, password_hash, email_verified, created_at) VALUES(?,?,?,?,?,?)`,
		u.ID, u.Email, u.Name, passwordHash, verified, ms(u.CreatedAt))
	if isUnique(err) {
		return model.User{}, errEmailTaken
	}
	if err != nil {
		return model.User{}, fmt.Errorf("insert user: %w", err)
	}
	return u, nil
}

func (s *store) userByEmail(ctx context.Context, email string) (userRow, []byte, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+userCols+`, u.password_hash FROM users u WHERE u.email = ?`, email)
	var u userRow
	var hash []byte
	var verified, disabled int
	var created, seen int64
	err := row.Scan(&u.ID, &u.Email, &u.Name, &verified, &disabled, &created, &seen, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return userRow{}, nil, errNotFound
	}
	if err != nil {
		return userRow{}, nil, fmt.Errorf("query user: %w", err)
	}
	u.EmailVerified, u.Disabled = verified != 0, disabled != 0
	u.CreatedAt, u.LastSeen = fromMS(created), fromMS(seen)
	return u, hash, nil
}

func (s *store) userByID(ctx context.Context, id string) (userRow, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users u WHERE u.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return userRow{}, errNotFound
	}
	if err != nil {
		return userRow{}, fmt.Errorf("query user: %w", err)
	}
	return u, nil
}

func (s *store) passwordHash(ctx context.Context, userID string) ([]byte, error) {
	var h []byte
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	return h, err
}

// firstUser is the oldest user: the operator when no owner email is set.
func (s *store) firstUser(ctx context.Context) (userRow, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users u ORDER BY u.created_at, u.rowid LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return userRow{}, errNotFound
	}
	return u, err
}

func (s *store) users(ctx context.Context) ([]userRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users u ORDER BY u.created_at, u.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []userRow
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *store) usersByID(ctx context.Context, ids []string) (map[string]model.User, error) {
	out := map[string]model.User{}
	for _, id := range ids {
		if _, ok := out[id]; ok || id == "" {
			continue
		}
		u, err := s.userByID(ctx, id)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[id] = u.User
	}
	return out, nil
}

func (s *store) setUserName(ctx context.Context, id, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET name = ? WHERE id = ?`, name, id)
	return err
}

func (s *store) setPassword(ctx context.Context, id string, hash []byte) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	return err
}

func (s *store) setVerified(ctx context.Context, q dbtx, id string) error {
	_, err := q.ExecContext(ctx, `UPDATE users SET email_verified = 1 WHERE id = ?`, id)
	return err
}

// claimEmail marks the email of a user verified, and removes the password, sessions, API tokens,
// one-time tokens and device approvals made before.
func (s *store) claimEmail(ctx context.Context, id string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET email_verified = 1, password_hash = ? WHERE id = ?`, []byte{}, id); err != nil {
			return fmt.Errorf("claim email: %w", err)
		}
		for _, table := range []string{"sessions", "api_tokens", "login_tokens", "device_codes"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id = ?`, id); err != nil {
				return fmt.Errorf("claim email: %w", err)
			}
		}
		return nil
	})
}

// setDisabled flags a user; disabling also ends their sessions.
func (s *store) setDisabled(ctx context.Context, id string, disabled bool) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE users SET disabled = ? WHERE id = ?`, disabled, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNotFound
		}
		if disabled {
			_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, id)
		}
		return err
	})
}

// sessions

type sessionRow struct {
	ID      string
	UserID  string
	Expires time.Time
}

func (s *store) createSession(ctx context.Context, userID, client string) (string, time.Time, error) {
	token := newToken(prefixSession)
	now := s.now()
	exp := now.Add(SessionTTL).UTC().Truncate(time.Millisecond)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions(id, token_hash, user_id, client, created_at, last_used_at, expires_at) VALUES(?,?,?,?,?,?,?)`,
		randomHex(8), hashToken(token), userID, truncate(client, 200), ms(now), ms(now), ms(exp)); err != nil {
		return "", time.Time{}, fmt.Errorf("insert session: %w", err)
	}
	// Opportunistic cleanup keeps the tables small without a background job.
	for _, q := range []string{
		`DELETE FROM sessions WHERE expires_at <= ?`,
		`DELETE FROM login_tokens WHERE expires_at <= ?`,
		`DELETE FROM device_codes WHERE expires_at <= ?`,
		`DELETE FROM pairings WHERE expires_at <= ?`,
	} {
		if _, err := s.db.ExecContext(ctx, q, ms(now)); err != nil {
			return "", time.Time{}, fmt.Errorf("prune: %w", err)
		}
	}
	return token, exp, nil
}

// sessionUser resolves a session token and renews it (at most once a
// minute). Expired sessions are not found.
func (s *store) sessionUser(ctx context.Context, token string) (userRow, sessionRow, error) {
	now := s.now()
	var sr sessionRow
	var lastUsed, exp int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, last_used_at, expires_at FROM sessions WHERE token_hash = ? AND expires_at > ?`,
		hashToken(token), ms(now)).Scan(&sr.ID, &sr.UserID, &lastUsed, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return userRow{}, sessionRow{}, errNotFound
	}
	if err != nil {
		return userRow{}, sessionRow{}, fmt.Errorf("query session: %w", err)
	}
	sr.Expires = fromMS(exp)
	if now.Sub(fromMS(lastUsed)) >= time.Minute {
		sr.Expires = now.Add(SessionTTL).UTC().Truncate(time.Millisecond)
		if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_used_at = ?, expires_at = ? WHERE id = ?`,
			ms(now), ms(sr.Expires), sr.ID); err != nil {
			return userRow{}, sessionRow{}, err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE users SET last_seen = ? WHERE id = ?`, ms(now), sr.UserID); err != nil {
			return userRow{}, sessionRow{}, err
		}
	}
	u, err := s.userByID(ctx, sr.UserID)
	return u, sr, err
}

func (s *store) deleteSessionByToken(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}

func (s *store) deleteSession(ctx context.Context, userID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

func (s *store) deleteOtherSessions(ctx context.Context, userID, keepID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id != ?`, userID, keepID)
	return err
}

func (s *store) sessions(ctx context.Context, userID string) ([]model.SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, client, created_at, last_used_at, expires_at FROM sessions WHERE user_id = ? AND expires_at > ? ORDER BY last_used_at DESC`,
		userID, ms(s.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.SessionInfo{}
	for rows.Next() {
		var si model.SessionInfo
		var c, l, e int64
		if err := rows.Scan(&si.ID, &si.Client, &c, &l, &e); err != nil {
			return nil, err
		}
		si.CreatedAt, si.LastUsedAt, si.ExpiresAt = fromMS(c), fromMS(l), fromMS(e)
		out = append(out, si)
	}
	return out, rows.Err()
}

// API tokens

func (s *store) createAPIToken(ctx context.Context, userID string, req model.APITokenRequest) (model.APIToken, error) {
	token := newToken(prefixAPI)
	now := s.now().UTC().Truncate(time.Millisecond)
	t := model.APIToken{ID: randomHex(8), Name: req.Name, Prefix: token[:10], TeamID: req.TeamID, Token: token, CreatedAt: now}
	var exp int64
	if req.ExpiresInDays > 0 {
		e := now.Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
		t.ExpiresAt, exp = &e, ms(e)
	}
	var team any
	if req.TeamID != "" {
		team = req.TeamID
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO api_tokens(id, token_hash, user_id, team_id, name, prefix, created_at, expires_at) VALUES(?,?,?,?,?,?,?,?)`,
		t.ID, hashToken(token), userID, team, t.Name, t.Prefix, ms(now), exp)
	if err != nil {
		return model.APIToken{}, fmt.Errorf("insert api token: %w", err)
	}
	return t, nil
}

// apiToken is the id, name and team scope of an API token.
type apiToken struct{ id, name, team string }

// apiTokenUser resolves an API token: its user and the token.
func (s *store) apiTokenUser(ctx context.Context, token string) (userRow, apiToken, error) {
	now := s.now()
	var t apiToken
	var userID string
	var team sql.NullString
	var exp, lastUsed int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, user_id, team_id, expires_at, last_used_at FROM api_tokens WHERE token_hash = ?`, hashToken(token)).
		Scan(&t.id, &t.name, &userID, &team, &exp, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) || err == nil && exp != 0 && exp <= ms(now) {
		return userRow{}, apiToken{}, errNotFound
	}
	if err != nil {
		return userRow{}, apiToken{}, fmt.Errorf("query api token: %w", err)
	}
	t.team = team.String
	if now.Sub(fromMS(lastUsed)) >= time.Minute {
		if _, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, ms(now), t.id); err != nil {
			return userRow{}, apiToken{}, err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE users SET last_seen = ? WHERE id = ?`, ms(now), userID); err != nil {
			return userRow{}, apiToken{}, err
		}
	}
	u, err := s.userByID(ctx, userID)
	return u, t, err
}

func (s *store) apiTokens(ctx context.Context, userID string) ([]model.APIToken, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, prefix, team_id, created_at, expires_at, last_used_at FROM api_tokens WHERE user_id = ? ORDER BY created_at, rowid`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.APIToken{}
	for rows.Next() {
		var t model.APIToken
		var team sql.NullString
		var c, e, l int64
		if err := rows.Scan(&t.ID, &t.Name, &t.Prefix, &team, &c, &e, &l); err != nil {
			return nil, err
		}
		t.TeamID, t.CreatedAt, t.ExpiresAt, t.LastUsedAt = team.String, fromMS(c), msPtr(e), msPtr(l)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *store) deleteAPIToken(ctx context.Context, userID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// One-time tokens: login (wl_), email login (we_) and email verification (wv_).

const (
	kindLogin  = "login"
	kindEmail  = "email_login"
	kindVerify = "verify"
)

func (s *store) createLoginToken(ctx context.Context, q dbtx, kind, prefix, userID string, ttl time.Duration) (string, time.Time, error) {
	token := newToken(prefix)
	now := s.now()
	exp := now.Add(ttl).UTC().Truncate(time.Millisecond)
	_, err := q.ExecContext(ctx,
		`INSERT INTO login_tokens(token_hash, kind, user_id, created_at, expires_at) VALUES(?,?,?,?,?)`,
		hashToken(token), kind, userID, ms(now), ms(exp))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("insert login token: %w", err)
	}
	return token, exp, nil
}

// consumeLoginToken deletes a valid token of kind and returns its user. A token works once.
func (s *store) consumeLoginToken(ctx context.Context, kind, token string) (string, error) {
	var userID string
	err := s.db.QueryRowContext(ctx,
		`DELETE FROM login_tokens WHERE token_hash = ? AND kind = ? AND expires_at > ? RETURNING user_id`,
		hashToken(token), kind, ms(s.now())).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errNotFound
	}
	return userID, err
}

// Device codes

type deviceRow struct {
	Status   string
	UserID   string
	Client   string
	UserCode string
	Expires  time.Time
	LastPoll time.Time
}

func (s *store) createDevice(ctx context.Context, client string) (string, string, time.Time, error) {
	device := newToken(prefixDevice)
	now := s.now()
	exp := now.Add(DeviceTTL).UTC().Truncate(time.Millisecond)
	for range 5 {
		code := newCode()
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO device_codes(device_hash, user_code, client, created_at, expires_at) VALUES(?,?,?,?,?)`,
			hashToken(device), code, truncate(client, 200), ms(now), ms(exp))
		if err == nil {
			return device, code, exp, nil
		}
		if !isUnique(err) {
			return "", "", time.Time{}, fmt.Errorf("insert device code: %w", err)
		}
	}
	return "", "", time.Time{}, errors.New("could not allocate a unique user code")
}

func (s *store) deviceByUserCode(ctx context.Context, code string) (deviceRow, error) {
	var d deviceRow
	var exp int64
	err := s.db.QueryRowContext(ctx,
		`SELECT status, user_id, client, user_code, expires_at FROM device_codes WHERE user_code = ? AND expires_at > ?`,
		normalizeCode(code), ms(s.now())).Scan(&d.Status, &d.UserID, &d.Client, &d.UserCode, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return deviceRow{}, errNotFound
	}
	d.Expires = fromMS(exp)
	return d, err
}

// decideDevice approves or denies a pending code.
func (s *store) decideDevice(ctx context.Context, code, userID string, approve bool) error {
	status := "denied"
	if approve {
		status = "approved"
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE device_codes SET status = ?, user_id = ? WHERE user_code = ? AND status = 'pending' AND expires_at > ?`,
		status, userID, normalizeCode(code), ms(s.now()))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// pollDevice returns the state of a device code and records the poll. An
// approved or denied code is deleted: the answer is given once.
func (s *store) pollDevice(ctx context.Context, device string) (deviceRow, error) {
	var d deviceRow
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var exp, last int64
		err := tx.QueryRowContext(ctx,
			`SELECT status, user_id, client, user_code, expires_at, last_poll FROM device_codes WHERE device_hash = ?`,
			hashToken(device)).Scan(&d.Status, &d.UserID, &d.Client, &d.UserCode, &exp, &last)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		d.Expires, d.LastPoll = fromMS(exp), fromMS(last)
		now := s.now()
		if d.Status != "pending" || !now.Before(d.Expires) {
			_, err = tx.ExecContext(ctx, `DELETE FROM device_codes WHERE device_hash = ?`, hashToken(device))
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE device_codes SET last_poll = ? WHERE device_hash = ?`, ms(now), hashToken(device))
		return err
	})
	return d, err
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
