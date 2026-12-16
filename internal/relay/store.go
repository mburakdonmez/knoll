package relay

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // database/sql driver "sqlite"
)

// Lifetimes of the credentials the relay hands out.
const (
	SessionTTL      = 30 * 24 * time.Hour
	PairingTTL      = 15 * time.Minute
	DeviceTTL       = 10 * time.Minute
	LoginTokenTTL   = 10 * time.Minute
	EmailLinkTTL    = 15 * time.Minute
	VerifyTTL       = 24 * time.Hour
	InviteTTL       = 7 * 24 * time.Hour
	AdminLinkTTL    = InviteTTL // login links that the operator makes
	PastDueGrace    = 7 * 24 * time.Hour
	devicePollEvery = 5 * time.Second
)

// Errors of the store. The HTTP layer maps them to model error codes.
var (
	errNotFound      = errors.New("not found")
	errEmailTaken    = errors.New("an account with this email already exists")
	errSlugTaken     = errors.New("this team slug is taken")
	errInvalidCreds  = errors.New("wrong email or password")
	errQuota         = errors.New("quota exceeded")
	errEntranceTaken = errors.New("an entrance with this name exists in the team")
)

// schemaVersion 1 is the phase-1 layout (accounts); 2 adds users, teams and
// permissions; 3 adds the owner of a node registration (nodes.registered_by);
// 4 adds team secrets (schemaV4).
// 5 adds relay_settings (settings that the operator changes at run time).
// 6 adds the kind of secret versions (schemaV6: plain or totp).
// 7 adds relay entrances (schemaV7: routes).
// 8 adds the grants of den entrances (schemaV8). A development database
// can reach 9 before 8: step 8 runs whenever its table is missing.
// 9 adds the entrance limits override of a team (teams.entrance_limits).
// 10 marks the routes that a quick request made (entrances.quick).
const schemaVersion = 10

// schemaV5 holds relay settings as key and value. IF NOT EXISTS keeps the
// step safe to run again.
const schemaV5 = `CREATE TABLE IF NOT EXISTS relay_settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
)`

// store is relay.db. Tokens and codes are stored as SHA-256 hashes only.
type store struct {
	db  *sql.DB
	now func() time.Time
}

type dbtx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const schemaV2 = `
CREATE TABLE users (
	id             TEXT PRIMARY KEY,
	email          TEXT NOT NULL UNIQUE,
	name           TEXT NOT NULL DEFAULT '',
	password_hash  BLOB NOT NULL,
	email_verified INTEGER NOT NULL DEFAULT 0,
	disabled       INTEGER NOT NULL DEFAULT 0,
	created_at     INTEGER NOT NULL,
	last_seen      INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE teams (
	id                  TEXT PRIMARY KEY,
	slug                TEXT NOT NULL UNIQUE,
	name                TEXT NOT NULL,
	settings            TEXT NOT NULL DEFAULT '',
	paid_seats          INTEGER NOT NULL DEFAULT 0,
	billing_status      TEXT NOT NULL DEFAULT 'none',
	billing_since       INTEGER NOT NULL DEFAULT 0,
	stripe_customer     TEXT NOT NULL DEFAULT '',
	stripe_subscription TEXT NOT NULL DEFAULT '',
	created_at          INTEGER NOT NULL
);
CREATE TABLE members (
	team_id   TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	user_id   TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	role      TEXT NOT NULL,
	joined_at INTEGER NOT NULL,
	PRIMARY KEY (team_id, user_id)
);
CREATE INDEX members_user ON members(user_id);
CREATE TABLE team_groups (
	id      TEXT PRIMARY KEY,
	team_id TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	name    TEXT NOT NULL,
	UNIQUE (team_id, name)
);
CREATE TABLE group_members (
	group_id TEXT NOT NULL REFERENCES team_groups(id) ON DELETE CASCADE,
	user_id  TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	PRIMARY KEY (group_id, user_id)
);
CREATE TABLE rules (
	id         TEXT PRIMARY KEY,
	team_id    TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	subject    TEXT NOT NULL,
	resource   TEXT NOT NULL,
	actions    TEXT NOT NULL,
	effect     TEXT NOT NULL,
	note       TEXT NOT NULL DEFAULT '',
	created_by TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX rules_team ON rules(team_id);
CREATE TABLE invites (
	id          TEXT PRIMARY KEY,
	team_id     TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	email       TEXT NOT NULL,
	role        TEXT NOT NULL,
	token_hash  TEXT NOT NULL UNIQUE,
	link_token  TEXT NOT NULL DEFAULT '',
	emailed     INTEGER NOT NULL DEFAULT 0,
	created_by  TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL,
	accepted_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX invites_team ON invites(team_id);
CREATE TABLE sessions (
	id           TEXT PRIMARY KEY,
	token_hash   TEXT NOT NULL UNIQUE,
	user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	client       TEXT NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	last_used_at INTEGER NOT NULL,
	expires_at   INTEGER NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);
CREATE INDEX sessions_expires ON sessions(expires_at);
CREATE TABLE api_tokens (
	id           TEXT PRIMARY KEY,
	token_hash   TEXT NOT NULL UNIQUE,
	user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	team_id      TEXT REFERENCES teams(id) ON DELETE CASCADE,
	name         TEXT NOT NULL,
	prefix       TEXT NOT NULL,
	created_at   INTEGER NOT NULL,
	expires_at   INTEGER NOT NULL DEFAULT 0,
	last_used_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE login_tokens (
	token_hash TEXT PRIMARY KEY,
	kind       TEXT NOT NULL,
	user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE device_codes (
	device_hash TEXT PRIMARY KEY,
	user_code   TEXT NOT NULL UNIQUE,
	client      TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL DEFAULT 'pending',
	user_id     TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL,
	last_poll   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE pairings (
	code_hash  TEXT PRIMARY KEY,
	team_id    TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	created_by TEXT NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE nodes (
	team_id      TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	node_id      TEXT NOT NULL,
	name         TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	os           TEXT NOT NULL,
	arch         TEXT NOT NULL,
	tags         TEXT NOT NULL DEFAULT '[]',
	token_hash   TEXT NOT NULL UNIQUE,
	created_at   INTEGER NOT NULL,
	last_seen    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (team_id, node_id)
);
CREATE TABLE den_meta (
	team_id    TEXT NOT NULL,
	node_id    TEXT NOT NULL,
	den_id  TEXT NOT NULL,
	creator_id TEXT NOT NULL DEFAULT '',
	tags       TEXT NOT NULL DEFAULT '[]',
	created_at INTEGER NOT NULL,
	PRIMARY KEY (team_id, node_id, den_id),
	FOREIGN KEY (team_id, node_id) REFERENCES nodes(team_id, node_id) ON DELETE CASCADE
);
`

func openStore(home string, now func() time.Time) (*store, error) {
	path := filepath.Join(home, "relay.db")
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open relay database: %w", err)
	}
	// One connection serializes writers; the relay's write rate is low and
	// this makes read-modify-write sequences (quotas, one-use codes) atomic.
	db.SetMaxOpenConns(1)
	s := &store{db: db, now: now}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("relay database %s: %w", path, err)
	}
	return s, nil
}

func (s *store) close() error { return s.db.Close() }

// migrate creates the schema, or upgrades a phase-1 database in one
// transaction: every account becomes a user with a team of its own that
// keeps its nodes (and node tokens) and sessions. Pairing codes are dropped.
func (s *store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version == schemaVersion {
		// A database that went 7 -> 9 before step 8 existed has no grants table.
		_, err := s.db.ExecContext(ctx, schemaV8)
		return err
	}
	if version > schemaVersion {
		return fmt.Errorf("schema version %d is newer than this knoll (%d)", version, schemaVersion)
	}
	var v1 int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'accounts'`).Scan(&v1); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if version < 2 {
			if v1 > 0 {
				if err := migrateV1(ctx, tx, s.now()); err != nil {
					return fmt.Errorf("migrate from schema 1: %w", err)
				}
			} else if _, err := tx.ExecContext(ctx, schemaV2); err != nil {
				return fmt.Errorf("create schema: %w", err)
			}
		}
		if version < 3 {
			// Registrations made before schema 3 have no owner.
			if _, err := tx.ExecContext(ctx, `ALTER TABLE nodes ADD COLUMN registered_by TEXT NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("migrate to schema 3: %w", err)
			}
		}
		if version < 4 {
			if _, err := tx.ExecContext(ctx, schemaV4); err != nil {
				return fmt.Errorf("migrate to schema 4: %w", err)
			}
		}
		if version < 5 {
			if _, err := tx.ExecContext(ctx, schemaV5); err != nil {
				return fmt.Errorf("migrate to schema 5: %w", err)
			}
		}
		if version < 6 {
			if err := migrateV6(ctx, tx); err != nil {
				return fmt.Errorf("migrate to schema 6: %w", err)
			}
		}
		if version < 7 {
			if _, err := tx.ExecContext(ctx, schemaV7); err != nil {
				return fmt.Errorf("migrate to schema 7: %w", err)
			}
		}
		// IF NOT EXISTS: safe for a database at 7 or 8, and for one at 9 that
		// got schema 9 before step 8 existed.
		if _, err := tx.ExecContext(ctx, schemaV8); err != nil {
			return fmt.Errorf("migrate to schema 8: %w", err)
		}
		if version < 9 {
			if err := migrateV9(ctx, tx); err != nil {
				return fmt.Errorf("migrate to schema 9: %w", err)
			}
		}
		if version < 10 {
			if err := migrateV10(ctx, tx); err != nil {
				return fmt.Errorf("migrate to schema 10: %w", err)
			}
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version = `+strconv.Itoa(schemaVersion))
		return err
	})
}

func migrateV1(ctx context.Context, tx *sql.Tx, now time.Time) error {
	steps := []string{
		`DROP TABLE pairings`,
		`ALTER TABLE sessions RENAME TO v1_sessions`,
		`ALTER TABLE nodes RENAME TO v1_nodes`,
		`DROP INDEX IF EXISTS sessions_expires`,
		schemaV2,
		// Phase-1 users never had email verification; they keep working.
		`INSERT INTO users(id, email, password_hash, email_verified, created_at)
		 SELECT id, email, password_hash, 1, created_at FROM accounts`,
	}
	for _, q := range steps {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	type acc struct {
		id, email string
		created   int64
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, email, created_at FROM accounts ORDER BY created_at, rowid`)
	if err != nil {
		return err
	}
	var accs []acc
	for rows.Next() {
		var a acc
		if err := rows.Scan(&a.id, &a.email, &a.created); err != nil {
			rows.Close()
			return err
		}
		accs = append(accs, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, a := range accs {
		local, _, _ := strings.Cut(a.email, "@")
		t := teamRow{ID: randomHex(8), Name: local + "'s team", CreatedAt: fromMS(a.created)}
		if t.Slug, err = freeSlug(ctx, tx, slugify(local)); err != nil {
			return err
		}
		if err := insertTeam(ctx, tx, t); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO members(team_id, user_id, role, joined_at) VALUES(?,?,?,?)`,
			t.ID, a.id, "owner", a.created); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO nodes(team_id, node_id, name, os, arch, token_hash, created_at, last_seen)
			SELECT ?, node_id, name, os, arch, token_hash, created_at, last_seen FROM v1_nodes WHERE account_id = ?`,
			t.ID, a.id); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`INSERT INTO sessions(id, token_hash, user_id, client, created_at, last_used_at, expires_at)
		 SELECT lower(hex(randomblob(8))), token_hash, account_id, '', created_at, created_at, expires_at
		 FROM v1_sessions WHERE expires_at > ` + strconv.FormatInt(ms(now), 10),
		`DROP TABLE v1_sessions`,
		`DROP TABLE v1_nodes`,
		`DROP TABLE accounts`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}

func msPtr(v int64) *time.Time {
	if v == 0 {
		return nil
	}
	t := fromMS(v)
	return &t
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return hex.EncodeToString(b)
}

// Token prefixes tell the kinds apart in logs and in the auth middleware.
const (
	prefixSession = "ws_"
	prefixAPI     = "wt_"
	prefixLogin   = "wl_"
	prefixEmail   = "we_"
	prefixVerify  = "wv_"
	prefixInvite  = "wi_"
	prefixDevice  = "wd_"
)

func newToken(prefix string) string { return prefix + randomHex(32) }

// codeAlphabet has no 0/O, 1/I/L, so codes survive being read aloud.
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// newCode returns a code like "ABCD-EFGH" (about 39 bits).
func newCode() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	var sb strings.Builder
	for i, v := range b {
		if i == 4 {
			sb.WriteByte('-')
		}
		// 256 % 31 != 0 gives a tiny bias; irrelevant for short-lived, one-use codes.
		sb.WriteByte(codeAlphabet[int(v)%len(codeAlphabet)])
	}
	return sb.String()
}

// normalizeCode accepts lower case, spaces and missing dashes.
func normalizeCode(code string) string {
	var sb strings.Builder
	for _, r := range strings.ToUpper(code) {
		if r == '-' || r == ' ' {
			continue
		}
		sb.WriteRune(r)
	}
	c := sb.String()
	if len(c) == 8 {
		return c[:4] + "-" + c[4:]
	}
	return c
}

func isUnique(err error) bool { return err != nil && strings.Contains(err.Error(), "UNIQUE") }

func encodeList(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func decodeList(s string) []string {
	var v []string
	if s != "" {
		_ = json.Unmarshal([]byte(s), &v)
	}
	if v == nil {
		v = []string{}
	}
	return v
}

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func slugify(s string) string {
	var sb strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			sb.WriteRune(r)
			dash = false
		case sb.Len() > 0 && !dash:
			sb.WriteByte('-')
			dash = true
		}
		if sb.Len() >= 32 {
			break
		}
	}
	out := strings.Trim(sb.String(), "-")
	if out == "" {
		out = "team"
	}
	return out
}

// freeSlug returns base, or base-2, base-3 … when taken.
func freeSlug(ctx context.Context, q dbtx, base string) (string, error) {
	for i := 1; i < 1000; i++ {
		slug := base
		if i > 1 {
			slug = base + "-" + strconv.Itoa(i)
		}
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM teams WHERE slug = ?`, slug).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return slug, nil
		}
	}
	return base + "-" + randomHex(3), nil
}
