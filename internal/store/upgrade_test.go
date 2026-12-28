package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// densV031 is the table of Knoll 0.3.1. Do not change it: it is the file that users have.
const densV031 = `
CREATE TABLE IF NOT EXISTS dens (
	id           TEXT PRIMARY KEY,
	name         TEXT NOT NULL UNIQUE,
	kind         TEXT NOT NULL,
	runtime      TEXT NOT NULL,
	image        TEXT NOT NULL,
	managed      INTEGER NOT NULL DEFAULT 0,
	state        TEXT NOT NULL,
	error        TEXT NOT NULL DEFAULT '',
	cpus         REAL NOT NULL DEFAULT 0,
	memory_mb    INTEGER NOT NULL DEFAULT 0,
	display_w    INTEGER NOT NULL DEFAULT 0,
	display_h    INTEGER NOT NULL DEFAULT 0,
	vnc_password TEXT NOT NULL DEFAULT '',
	created_at   TEXT NOT NULL,
	labels       TEXT NOT NULL DEFAULT '{}',
	env          TEXT NOT NULL DEFAULT '{}',
	container_id TEXT NOT NULL DEFAULT '',
	engine       TEXT NOT NULL DEFAULT 'docker',
	link_id      TEXT NOT NULL DEFAULT '',
	last_active_at TEXT NOT NULL DEFAULT '',
	secrets      TEXT NOT NULL DEFAULT '[]',
	secrets_grant TEXT NOT NULL DEFAULT '',
	secrets_by   TEXT NOT NULL DEFAULT '',
	container_image TEXT NOT NULL DEFAULT '',
	delete_on_stop INTEGER NOT NULL DEFAULT 0
);`

func TestUpgradeFromV031(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "knoll.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{densV031, `INSERT INTO dens (id, name, kind, runtime, image, state, created_at, container_id, link_id, env, delete_on_stop)
		VALUES ('aaaaaaaaaaaa', 'dev', 'shell', 'runc', 'x', 'running', '2026-12-01T00:00:00Z', 'c1', 'team', '{"KEY":"value"}', 1)`} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	for range 2 { // the second open finds the new column
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.Get(ctx, "aaaaaaaaaaaa")
		if err != nil {
			t.Fatal(err)
		}
		if r.HomeEngine != "" || r.State != model.StateRunning || r.ContainerID != "c1" || r.LinkID != "team" || r.Env["KEY"] != "value" || !r.DeleteOnStop {
			t.Fatalf("record %+v", r)
		}
		if err := s.SetHomeEngine(ctx, r.ID, "e1"); err != nil {
			t.Fatal(err)
		}
		if r, err = s.Get(ctx, r.ID); err != nil || r.HomeEngine != "e1" {
			t.Fatalf("home engine %q, %v", r.HomeEngine, err)
		}
		if err := s.SetHomeEngine(ctx, r.ID, ""); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}

	// Knoll 0.3.1 names its columns, so it can still write to the new table.
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO dens (id, name, kind, runtime, image, state, created_at) VALUES ('bbbbbbbbbbbb', 'b', 'shell', 'runc', 'x', 'running', '2026-12-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
}

// The columns home_engine and link_removed came one after the other, and builds between 0.3.1 and the next release
// have only one of them. Each file gets both, and no den gets a proof of a removal from the old table.
func TestUpgradeAddsBothColumns(t *testing.T) {
	ctx := context.Background()
	const id = "aaaaaaaaaaaa"
	const oldTable = `CREATE TABLE removed_links (link_id TEXT PRIMARY KEY, removed_at TEXT NOT NULL); INSERT INTO removed_links VALUES ('team', '2026-12-01T00:00:00Z');`
	const homeEngine = `ALTER TABLE dens ADD COLUMN home_engine TEXT NOT NULL DEFAULT ''; UPDATE dens SET home_engine='e1';`
	for name, c := range map[string]struct{ build, home string }{
		"0.3.1":                         {"", ""},
		"a build without a home engine": {oldTable, ""},
		"a build with a home engine":    {oldTable + homeEngine + engineEndpointSchema + forgottenSchema, "e1"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "knoll.db")
			db, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(densV031 + `INSERT INTO dens (id, name, kind, runtime, image, state, created_at, container_id, link_id)
				VALUES ('` + id + `', 'dev', 'shell', 'runc', 'x', 'running', '2026-12-01T00:00:00Z', 'c1', 'team');` + c.build); err != nil {
				t.Fatal(err)
			}
			for _, removed := range [][]string{nil, {id}} { // the second open finds the new columns
				s, err := Open(path)
				if err != nil {
					t.Fatal(err)
				}
				rec, err := s.Get(ctx, id)
				if err != nil || rec.HomeEngine != c.home || rec.LinkID != "team" || rec.ContainerID != "c1" {
					t.Fatalf("record %+v, %v", rec, err)
				}
				if uses, err := LinkUses(ctx, path); err != nil || !reflect.DeepEqual(uses, []LinkUse{{"team", []string{id}, removed}}) {
					t.Fatalf("links %+v, %v", uses, err)
				}
				if err := s.MarkRemoved(ctx, "team", []string{id}); err != nil {
					t.Fatal(err)
				}
				s.Close()
			}
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='removed_links'`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("the old table is there: %d, %v", n, err)
			}
		})
	}
}

// A knoll.db of Knoll 0.3.2 opens, and 0.3.2 can still write to it after that. Its rows do not say which call made them: they
// count as a forget, which deletes no files.
func TestForgottenDensOfV032(t *testing.T) {
	ctx := context.Background()
	const row = `INSERT OR REPLACE INTO forgotten_dens (id, forgotten_at) VALUES (?, '2026-12-26T00:00:00Z')` // of 0.3.2
	path := filepath.Join(t.TempDir(), "knoll.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(densV031 + `ALTER TABLE dens ADD COLUMN home_engine TEXT NOT NULL DEFAULT '';
		ALTER TABLE dens ADD COLUMN link_removed INTEGER NOT NULL DEFAULT 0;
		CREATE TABLE forgotten_dens (id TEXT PRIMARY KEY, forgotten_at TEXT NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(row, "aaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	want := func(when, id string, keeps bool) {
		t.Helper()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if got, err := s.KeepsFiles(ctx, id); err != nil || got != keeps {
			t.Errorf("%s: keeps the files %v, %v", when, got, err)
		}
		if got, err := s.Forgotten(ctx, id); err != nil || !got {
			t.Errorf("%s: forgotten %v, %v", when, got, err)
		}
	}
	want("a row of 0.3.2", "aaaaaaaaaaaa", true)

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const id = "bbbbbbbbbbbb"
	if err := errors.Join(s.Insert(ctx, sample(id, "two")), s.DeleteAway(ctx, id), s.Close()); err != nil {
		t.Fatal(err)
	}
	want("a delete", id, false)
	if _, err := db.Exec(row, id); err != nil {
		t.Fatal(err)
	}
	want("a later row of 0.3.2", id, true)
}

// A forgotten den leaves a row until it comes back.
func TestForgetAndAdopt(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	defer s.Close()
	rec := sample("aaaaaaaaaaaa", "one")
	rec.LinkID = "team"
	if err := s.Insert(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRemoved(ctx, "team", []string{rec.ID}); err != nil {
		t.Fatal(err)
	}
	want := func(when string, forgotten bool) {
		t.Helper()
		if got, err := s.Forgotten(ctx, rec.ID); err != nil || got != forgotten {
			t.Fatalf("%s: forgotten %v, %v", when, got, err)
		}
	}
	want("before", false)
	if err := s.Forget(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	want("after forget", true)
	if err := s.Adopt(ctx, rec); err != nil {
		t.Fatal(err)
	}
	want("after the return", false)
	if uses, err := linkUses(ctx, s.db); err != nil || len(uses) != 1 || len(uses[0].Removed) != 0 {
		t.Fatalf("an adopted den has the mark of a removal: %+v, %v", uses, err)
	}
	if err := s.Delete(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	want("after a delete", false)
}
