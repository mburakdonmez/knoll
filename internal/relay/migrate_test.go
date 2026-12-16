package relay

import (
	"context"
	"database/sql"
	_ "embed"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/mburakdonmez/knoll/internal/model"
)

// v1Schema is the relay.db schema of phase 1 (commit f7c5f6d).
//
//go:embed testdata/v1_schema.sql
var v1Schema string

// writeV1 creates a phase-1 relay.db in home with the given statements.
func writeV1(t *testing.T, home string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db")+"?_pragma=foreign_keys(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(v1Schema); err != nil {
		t.Fatal(err)
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func TestMigrateFromV1(t *testing.T) {
	home := t.TempDir()
	pw, _ := bcrypt.GenerateFromPassword([]byte("password123"), 4)
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	future, past := ms(day.Add(24*time.Hour)), ms(day.Add(-time.Hour))
	db, _ := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
	db.Exec(v1Schema)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO accounts VALUES('acc1','alice@example.com',?,1000)`, []any{pw}},
		{`INSERT INTO accounts VALUES('acc2','bob.b@example.com',?,2000)`, []any{pw}},
		{`INSERT INTO sessions VALUES(?, 'acc1', 1000, ?)`, []any{hashToken("oldsession"), future}},
		{`INSERT INTO sessions VALUES(?, 'acc1', 1000, ?)`, []any{hashToken("expired"), past}},
		{`INSERT INTO pairings VALUES(?, 'acc1', ?)`, []any{hashToken("ABCD-EFGH"), future}},
		{`INSERT INTO nodes VALUES('acc1','n1','box','linux','amd64',?,1000,5000)`, []any{hashToken("nodetoken1")}},
		{`INSERT INTO nodes VALUES('acc2','n1','other','linux','arm64',?,1000,6000)`, []any{hashToken("nodetoken2")}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	tr := newTestRelay(t, Config{Home: home})
	var version int
	tr.rl.store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	var v1Tables int
	tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('accounts','v1_sessions','v1_nodes')`).Scan(&v1Tables)
	if version != schemaVersion || v1Tables != 0 {
		t.Fatalf("version %d, leftover tables %d", version, v1Tables)
	}

	// The old session still works and sees the migrated team and node.
	me := tr.me("oldsession")
	if me.User.ID != "acc1" || !me.User.EmailVerified || me.Team == nil || me.Team.Name != "alice's team" || me.Team.Slug != "alice" || me.Team.Role != model.RoleOwner {
		t.Fatalf("me = %+v %+v", me.User, me.Team)
	}
	nodes := tr.nodes("oldsession", "")
	if len(nodes) != 1 || nodes[0].ID != "n1" || nodes[0].Name != "box" || nodes[0].TeamID != me.Team.ID {
		t.Fatalf("nodes = %+v", nodes)
	}
	tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: "expired"})
	// Passwords still work; bob got his own team with his own n1.
	var s model.Session
	if code := tr.call("POST", "/api/v1/auth/login", "", model.Credentials{Email: "bob.b@example.com", Password: "password123"}, &s); code != 200 {
		t.Fatalf("login = %d", code)
	}
	bobTeam := tr.firstTeam(s.Token)
	if bobTeam.Name != "bob.b's team" || bobTeam.Slug != "bob-b" || bobTeam.Usage.Nodes != 1 {
		t.Fatalf("bob team = %+v", bobTeam)
	}
	// Pairing codes are dropped.
	tr.want(401, "", req{method: "POST", path: "/api/v1/nodes/register", in: model.RegisterNodeRequest{Code: "ABCD-EFGH", NodeID: "n9"}})

	// The phase-1 node token still opens a tunnel to the same registration.
	fn := newFakeNode("n1")
	connectNode(t, tr.srv.URL, "nodetoken1", fn.handler())
	tr.waitOnline("oldsession", "", "n1", true)
	if ns := tr.nodes(s.Token, ""); len(ns) != 1 || ns[0].Online {
		t.Fatalf("bob's n1 = %+v", ns)
	}

	// Opening again is a no-op.
	tr.rl.Close()
	rl, err := New(Config{Home: home, SecretsStore: "file:plain", Logger: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	rl.Close()
}

func TestMigrateFromV1IsAtomic(t *testing.T) {
	home := t.TempDir()
	// A session of an account that does not exist breaks the copy (FK).
	writeV1(t, home,
		`INSERT INTO accounts VALUES('acc1','alice@example.com',x'00',1000)`,
		`INSERT INTO sessions VALUES('h1','ghost',1000,`+strconv.FormatInt(ms(time.Now().Add(time.Hour)), 10)+`)`,
		`INSERT INTO nodes VALUES('acc1','n1','box','linux','amd64','t1',1000,5000)`,
	)
	if _, err := New(Config{Home: home, SecretsStore: "file:plain", Logger: quietLogger()}); err == nil {
		t.Fatal("migration with a broken row succeeded")
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, accounts, users int
	ctx := context.Background()
	db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version)
	db.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&accounts)
	db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'users'`).Scan(&users)
	if version != 0 || accounts != 1 || users != 0 {
		t.Fatalf("after failed migration: version %d, accounts %d, users table %d", version, accounts, users)
	}
}

// TestMigrateSchema7 opens a schema 6 relay.db: the step adds the entrances
// table, and a route with a stored name keeps working after a restart.
func TestMigrateSchema7(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home})
	a := tr.signup("alice@example.com")
	tr.rl.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP INDEX entrances_relay_port`, `DROP TABLE entrances`, `PRAGMA user_version = 6`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	tr = newTestRelay(t, Config{Home: home})
	var version, tables int
	tr.rl.store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('entrances', 'entrances_relay_port')`).Scan(&tables)
	if version != schemaVersion || tables != 2 {
		t.Fatalf("version %d, entrance tables %d", version, tables)
	}
	if tr.me(a.Token).User.ID != a.User.ID {
		t.Fatal("session lost")
	}
}

// TestMigrateSchema8 opens a schema 7 relay.db: the step adds the grants of
// den entrances, and running it again is safe.
// TestMigrateSchema8 starts from 7, and from 9 without the grants table (a
// development database that got schema 9 before step 8 existed).
func TestMigrateSchema8(t *testing.T) {
	for _, from := range []int{7, 9} {
		t.Run(strconv.Itoa(from), func(t *testing.T) {
			home := t.TempDir()
			tr := newTestRelay(t, Config{Home: home})
			a := tr.signup("alice@example.com")
			tr.rl.Close()
			db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{`DROP TABLE den_entrance_grants`, `PRAGMA user_version = ` + strconv.Itoa(from)} {
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			db.Close()
			tr = newTestRelay(t, Config{Home: home})
			var version, tables int
			tr.rl.store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
			tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'den_entrance_grants%'`).Scan(&tables)
			if version != schemaVersion || tables != 3 {
				t.Fatalf("version %d, grant tables and indexes %d", version, tables)
			}
			if tr.me(a.Token).User.ID != a.User.ID {
				t.Fatal("session lost")
			}
			if _, err := tr.rl.store.db.Exec(schemaV8); err != nil {
				t.Fatal(err)
			}
		})
	}
}
