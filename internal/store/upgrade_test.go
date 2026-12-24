package store

import (
	"context"
	"database/sql"
	"path/filepath"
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

// A forgotten den leaves a row until it comes back.
func TestForgetAndAdopt(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	defer s.Close()
	rec := sample("aaaaaaaaaaaa", "one")
	if err := s.Insert(ctx, rec); err != nil {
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
	if err := s.Delete(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	want("after a delete", false)
}
