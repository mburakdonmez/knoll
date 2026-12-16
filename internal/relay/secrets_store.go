package relay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/secrets"
)

// schemaV4 adds team secrets, their sealed versions, the secret audit log
// and the secrets attached to dens.
const schemaV4 = `
CREATE TABLE secrets (
	id              TEXT PRIMARY KEY,
	team_id         TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	name            TEXT NOT NULL,
	description     TEXT NOT NULL DEFAULT '',
	tags            TEXT NOT NULL DEFAULT '[]',
	current_version INTEGER NOT NULL,
	expires_at      INTEGER NOT NULL DEFAULT 0,
	created_by      TEXT NOT NULL,
	created_at      INTEGER NOT NULL,
	updated_by      TEXT NOT NULL,
	updated_at      INTEGER NOT NULL,
	UNIQUE (team_id, name)
);
CREATE TABLE secret_versions (
	secret_id   TEXT NOT NULL REFERENCES secrets(id) ON DELETE CASCADE,
	version     INTEGER NOT NULL,
	key_id      TEXT NOT NULL,
	wrapped_key BLOB NOT NULL,
	nonce       BLOB NOT NULL,
	ciphertext  BLOB NOT NULL,
	size        INTEGER NOT NULL,
	is_binary   INTEGER NOT NULL,
	created_by  TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	PRIMARY KEY (secret_id, version)
);
CREATE TABLE secret_audit (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	team_id    TEXT NOT NULL,
	secret_id  TEXT NOT NULL DEFAULT '',
	secret     TEXT NOT NULL,
	action     TEXT NOT NULL,
	version    INTEGER NOT NULL DEFAULT 0,
	user_id    TEXT NOT NULL DEFAULT '',
	user_email TEXT NOT NULL DEFAULT '',
	node_id    TEXT NOT NULL DEFAULT '',
	den_id  TEXT NOT NULL DEFAULT '',
	from_addr  TEXT NOT NULL DEFAULT '',
	detail     TEXT NOT NULL DEFAULT '',
	at         INTEGER NOT NULL
);
CREATE INDEX secret_audit_team ON secret_audit(team_id, secret, id);
CREATE TABLE den_secrets (
	grant_id    TEXT PRIMARY KEY,
	team_id     TEXT NOT NULL,
	node_id     TEXT NOT NULL,
	den_id   TEXT NOT NULL DEFAULT '',
	refs        TEXT NOT NULL,
	attached_by TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL,
	FOREIGN KEY (team_id, node_id) REFERENCES nodes(team_id, node_id) ON DELETE CASCADE
);
`

// schemaV6 adds the kind of each secret version (plain or totp) and the
// public part of a TOTP seed (JSON of model.TOTPInfo).
var schemaV6 = []struct{ column, ddl string }{
	{"kind", `ALTER TABLE secret_versions ADD COLUMN kind TEXT NOT NULL DEFAULT 'plain'`},
	{"totp", `ALTER TABLE secret_versions ADD COLUMN totp TEXT NOT NULL DEFAULT ''`},
}

// migrateV6 adds the columns of schemaV6 that are missing, so the step is
// safe to run again.
func migrateV6(ctx context.Context, tx *sql.Tx) error {
	for _, c := range schemaV6 {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('secret_versions') WHERE name = ?`, c.column).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, c.ddl); err != nil {
			return err
		}
	}
	return nil
}

var errSecretTaken = errors.New("a secret with this name exists in the team")

// secretRow is a secret as stored, with the size and kind of its current
// version and the number of kept versions.
type secretRow struct {
	ID          string
	TeamID      string
	Name        string
	Description string
	Tags        []string
	Version     int
	ExpiresAt   time.Time // zero: no expiry
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedBy   string
	UpdatedAt   time.Time
	Size        int
	Binary      bool
	Versions    int
	Kind        string          // of the current version: plain or totp
	TOTP        *model.TOTPInfo // of the current version, when Kind is totp
}

const secretCols = `s.id, s.team_id, s.name, s.description, s.tags, s.current_version, s.expires_at,
	s.created_by, s.created_at, s.updated_by, s.updated_at,
	COALESCE(v.size, 0), COALESCE(v.is_binary, 0),
	(SELECT COUNT(*) FROM secret_versions c WHERE c.secret_id = s.id),
	COALESCE(v.kind, 'plain'), COALESCE(v.totp, '')`

const secretFrom = ` FROM secrets s LEFT JOIN secret_versions v ON v.secret_id = s.id AND v.version = s.current_version`

func scanSecret(sc interface{ Scan(...any) error }) (secretRow, error) {
	var s secretRow
	var tags, otp string
	var exp, created, updated int64
	var binary int
	if err := sc.Scan(&s.ID, &s.TeamID, &s.Name, &s.Description, &tags, &s.Version, &exp,
		&s.CreatedBy, &created, &s.UpdatedBy, &updated, &s.Size, &binary, &s.Versions, &s.Kind, &otp); err != nil {
		return secretRow{}, err
	}
	s.Tags, s.ExpiresAt, s.CreatedAt, s.UpdatedAt, s.Binary = decodeList(tags), fromMS(exp), fromMS(created), fromMS(updated), binary != 0
	s.TOTP = decodeTOTP(otp)
	return s, nil
}

// encodeTOTP is the totp column of a version: "" for a plain one.
func encodeTOTP(info *model.TOTPInfo) string {
	if info == nil {
		return ""
	}
	b, _ := json.Marshal(info)
	return string(b)
}

func decodeTOTP(s string) *model.TOTPInfo {
	if s == "" {
		return nil
	}
	var info model.TOTPInfo
	if json.Unmarshal([]byte(s), &info) != nil {
		return nil
	}
	return &info
}

func (s *store) secrets(ctx context.Context, teamID string) ([]secretRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+secretCols+secretFrom+` WHERE s.team_id = ? ORDER BY s.name`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secretRow
	for rows.Next() {
		sr, err := scanSecret(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sr)
	}
	return out, rows.Err()
}

func (s *store) secretByName(ctx context.Context, teamID, name string) (secretRow, error) {
	sr, err := scanSecret(s.db.QueryRowContext(ctx, `SELECT `+secretCols+secretFrom+` WHERE s.team_id = ? AND s.name = ?`, teamID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return secretRow{}, errNotFound
	}
	return sr, err
}

// versionRow is one kept version. Sealed is empty in lists.
type versionRow struct {
	Version   int
	Size      int
	Binary    bool
	CreatedBy string
	CreatedAt time.Time
	Sealed    secrets.Sealed
	Kind      string          // plain or totp
	TOTP      *model.TOTPInfo // when Kind is totp
}

// newVersion is a value to store as the next version of a secret.
type newVersion struct {
	Sealed secrets.Sealed
	Size   int
	Binary bool
	Kind   string          // plain or totp
	TOTP   *model.TOTPInfo // when Kind is totp
}

func insertVersion(ctx context.Context, q dbtx, secretID string, version int, v newVersion, by string, at time.Time) error {
	binary := 0
	if v.Binary {
		binary = 1
	}
	kind := v.Kind
	if kind == "" {
		kind = model.SecretKindPlain
	}
	_, err := q.ExecContext(ctx, `INSERT INTO secret_versions(secret_id, version, key_id, wrapped_key, nonce, ciphertext, size, is_binary, created_by, created_at, kind, totp)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, secretID, version, v.Sealed.KeyID, v.Sealed.WrappedKey, v.Sealed.Nonce, v.Sealed.Ciphertext,
		v.Size, binary, by, ms(at), kind, encodeTOTP(v.TOTP))
	return err
}

// createSecret stores a secret with its first version.
func (s *store) createSecret(ctx context.Context, sr secretRow, v newVersion) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO secrets(id, team_id, name, description, tags, current_version, expires_at,
			created_by, created_at, updated_by, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			sr.ID, sr.TeamID, sr.Name, sr.Description, encodeList(sr.Tags), sr.Version, msOrZero(sr.ExpiresAt),
			sr.CreatedBy, ms(sr.CreatedAt), sr.UpdatedBy, ms(sr.UpdatedAt))
		if isUnique(err) {
			return errSecretTaken
		}
		if err != nil {
			return err
		}
		return insertVersion(ctx, tx, sr.ID, sr.Version, v, sr.CreatedBy, sr.CreatedAt)
	})
}

// addVersion stores v as version of the secret, makes it current and drops
// all but the newest keep versions.
func (s *store) addVersion(ctx context.Context, secretID string, version int, v newVersion, by string, keep int) error {
	now := s.now().UTC()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := insertVersion(ctx, tx, secretID, version, v, by, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE secrets SET current_version = ?, updated_by = ?, updated_at = ? WHERE id = ?`,
			version, by, ms(now), secretID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM secret_versions WHERE secret_id = ?1 AND version NOT IN
			(SELECT version FROM secret_versions WHERE secret_id = ?1 ORDER BY version DESC LIMIT ?2)`, secretID, keep)
		return err
	})
}

func (s *store) updateSecretMeta(ctx context.Context, sr secretRow, by string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE secrets SET description = ?, tags = ?, expires_at = ?, updated_by = ?, updated_at = ? WHERE id = ?`,
		sr.Description, encodeList(sr.Tags), msOrZero(sr.ExpiresAt), by, ms(s.now()), sr.ID)
	return err
}

func (s *store) deleteSecret(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM secrets WHERE id = ?`, id)
	return err
}

// versions lists the kept versions of a secret, newest first, without the
// sealed values.
func (s *store) versions(ctx context.Context, secretID string) ([]versionRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT version, size, is_binary, created_by, created_at, kind, totp FROM secret_versions
		WHERE secret_id = ? ORDER BY version DESC`, secretID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []versionRow
	for rows.Next() {
		var v versionRow
		var binary int
		var created int64
		var otp string
		if err := rows.Scan(&v.Version, &v.Size, &binary, &v.CreatedBy, &created, &v.Kind, &otp); err != nil {
			return nil, err
		}
		v.Binary, v.CreatedAt, v.TOTP = binary != 0, fromMS(created), decodeTOTP(otp)
		out = append(out, v)
	}
	return out, rows.Err()
}

// version loads one version with its sealed value.
func (s *store) version(ctx context.Context, secretID string, version int) (versionRow, error) {
	var v versionRow
	var binary int
	var created int64
	var otp string
	err := s.db.QueryRowContext(ctx, `SELECT version, size, is_binary, created_by, created_at, key_id, wrapped_key, nonce, ciphertext, kind, totp
		FROM secret_versions WHERE secret_id = ? AND version = ?`, secretID, version).Scan(
		&v.Version, &v.Size, &binary, &v.CreatedBy, &created, &v.Sealed.KeyID, &v.Sealed.WrappedKey, &v.Sealed.Nonce, &v.Sealed.Ciphertext, &v.Kind, &otp)
	if errors.Is(err, sql.ErrNoRows) {
		return versionRow{}, errNotFound
	}
	v.Binary, v.CreatedAt, v.TOTP = binary != 0, fromMS(created), decodeTOTP(otp)
	return v, err
}

// sealedRow is one stored version with its binding, for rotate and import.
type sealedRow struct {
	Binding secrets.Binding
	Sealed  secrets.Sealed
}

func scanSealedRows(rows *sql.Rows) ([]sealedRow, error) {
	defer rows.Close()
	var out []sealedRow
	for rows.Next() {
		var r sealedRow
		if err := rows.Scan(&r.Binding.TeamID, &r.Binding.SecretID, &r.Binding.Version,
			&r.Sealed.KeyID, &r.Sealed.WrappedKey, &r.Sealed.Nonce, &r.Sealed.Ciphertext); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

const sealedQuery = `SELECT s.team_id, v.secret_id, v.version, v.key_id, v.wrapped_key, v.nonce, v.ciphertext
	FROM secret_versions v JOIN secrets s ON s.id = v.secret_id`

func (s *store) allSealed(ctx context.Context) ([]sealedRow, error) {
	rows, err := s.db.QueryContext(ctx, sealedQuery)
	if err != nil {
		return nil, err
	}
	return scanSealedRows(rows)
}

// rewrapAll rewraps the data key of every version with the current key of
// r, in one transaction.
func (s *store) rewrapAll(ctx context.Context, r *secrets.Keyring) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, sealedQuery)
		if err != nil {
			return err
		}
		all, err := scanSealedRows(rows)
		if err != nil {
			return err
		}
		for _, row := range all {
			ns, err := r.Rewrap(row.Binding, row.Sealed)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE secret_versions SET key_id = ?, wrapped_key = ? WHERE secret_id = ? AND version = ?`,
				ns.KeyID, ns.WrappedKey, row.Binding.SecretID, row.Binding.Version); err != nil {
				return err
			}
		}
		return nil
	})
}

// secretCounts counts the secrets and the sealed versions of the relay.
func (s *store) secretCounts(ctx context.Context) (secretsN, versionsN int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM secrets), (SELECT COUNT(*) FROM secret_versions)`).Scan(&secretsN, &versionsN)
	return secretsN, versionsN, err
}

// audit

// auditRow is one audit entry to write.
type auditRow struct {
	TeamID, SecretID, Secret, Action string
	Version                          int
	UserID, UserEmail                string
	NodeID, DenID, From, Detail      string
}

func (s *store) addAudit(ctx context.Context, a auditRow) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO secret_audit(team_id, secret_id, secret, action, version, user_id, user_email,
		node_id, den_id, from_addr, detail, at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.TeamID, a.SecretID, a.Secret, a.Action, a.Version, a.UserID, a.UserEmail, a.NodeID, a.DenID, a.From, a.Detail, ms(s.now()))
	return err
}

// auditFilter selects audit entries; empty fields match all.
type auditFilter struct {
	TeamID string
	Secret string
	Limit  int
}

// auditEntries lists audit entries newest first. User is the current user
// row when it still exists, else the id and email at the time.
func (s *store) auditEntries(ctx context.Context, f auditFilter) ([]model.SecretAuditEntry, error) {
	var where []string
	var args []any
	if f.TeamID != "" {
		where, args = append(where, "team_id = ?"), append(args, f.TeamID)
	}
	if f.Secret != "" {
		where, args = append(where, "secret = ?"), append(args, f.Secret)
	}
	q := `SELECT id, team_id, secret, action, version, user_id, user_email, node_id, den_id, from_addr, detail, at FROM secret_audit`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, f.Limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := []model.SecretAuditEntry{}
	var ids []string
	emails := map[string]string{}
	for rows.Next() {
		var e model.SecretAuditEntry
		var uid, email string
		var at int64
		if err := rows.Scan(&e.ID, &e.TeamID, &e.Secret, &e.Action, &e.Version, &uid, &email, &e.NodeID, &e.DenID, &e.From, &e.Detail, &at); err != nil {
			rows.Close()
			return nil, err
		}
		e.At = fromMS(at)
		if uid != "" {
			e.User = &model.User{ID: uid, Email: email}
			ids = append(ids, uid)
			emails[uid] = email
		}
		out = append(out, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	users, err := s.usersByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].User == nil {
			continue
		}
		if u, ok := users[out[i].User.ID]; ok {
			out[i].User = &u
		}
	}
	return out, nil
}

// den attachments

// grantRow is the set of secrets attached to one den (den_secrets).
type grantRow struct {
	ID         string
	TeamID     string
	NodeID     string
	DenID      string // "" until the create answered
	Refs       []model.SecretRef
	AttachedBy string
}

func encodeRefs(refs []model.SecretRef) string {
	if refs == nil {
		refs = []model.SecretRef{}
	}
	b, _ := json.Marshal(refs)
	return string(b)
}

func (s *store) insertGrant(ctx context.Context, g grantRow) error {
	now := ms(s.now())
	_, err := s.db.ExecContext(ctx, `INSERT INTO den_secrets(grant_id, team_id, node_id, den_id, refs, attached_by, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, g.ID, g.TeamID, g.NodeID, g.DenID, encodeRefs(g.Refs), g.AttachedBy, now, now)
	return err
}

const grantCols = `grant_id, team_id, node_id, den_id, refs, attached_by`

func scanGrant(sc interface{ Scan(...any) error }) (grantRow, error) {
	var g grantRow
	var refs string
	err := sc.Scan(&g.ID, &g.TeamID, &g.NodeID, &g.DenID, &refs, &g.AttachedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return grantRow{}, errNotFound
	}
	if err != nil {
		return grantRow{}, err
	}
	if err := json.Unmarshal([]byte(refs), &g.Refs); err != nil {
		return grantRow{}, err
	}
	return g, nil
}

func (s *store) grant(ctx context.Context, id string) (grantRow, error) {
	return scanGrant(s.db.QueryRowContext(ctx, `SELECT `+grantCols+` FROM den_secrets WHERE grant_id = ?`, id))
}

func (s *store) grantOfDen(ctx context.Context, teamID, nodeID, denID string) (grantRow, error) {
	return scanGrant(s.db.QueryRowContext(ctx, `SELECT `+grantCols+` FROM den_secrets
		WHERE team_id = ? AND node_id = ? AND den_id = ? ORDER BY updated_at DESC LIMIT 1`, teamID, nodeID, denID))
}

func (s *store) bindGrant(ctx context.Context, id, denID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE den_secrets SET den_id = ?, updated_at = ? WHERE grant_id = ?`, denID, ms(s.now()), id)
	return err
}

func (s *store) setGrantRefs(ctx context.Context, id string, refs []model.SecretRef, by string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE den_secrets SET refs = ?, attached_by = ?, updated_at = ? WHERE grant_id = ?`,
		encodeRefs(refs), by, ms(s.now()), id)
	return err
}

func (s *store) deleteGrant(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM den_secrets WHERE grant_id = ?`, id)
	return err
}

func msOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return ms(t)
}

// rule loads one rule of the team.
func (s *store) rule(ctx context.Context, teamID, id string) (model.Rule, error) {
	rules, err := s.rules(ctx, teamID)
	if err != nil {
		return model.Rule{}, err
	}
	for _, r := range rules {
		if r.ID == id {
			return r, nil
		}
	}
	return model.Rule{}, errNotFound
}
