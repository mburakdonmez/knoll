package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestLateContainers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "knoll.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	one, two := sample("aaaaaaaaaaaa", "one"), sample("bbbbbbbbbbbb", "two")
	two.Engine = "builtin"
	for _, r := range []Record{one, two} {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	// The file of the version before this table.
	if _, err := s.db.Exec(`DROP TABLE late_containers`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	want := func(when string, late int, forgotten bool) {
		t.Helper()
		rows, err := s.LateContainers(ctx)
		if err != nil || len(rows) != late || late == 1 && (rows[0].ID != two.ID || rows[0].Engine != "builtin" || time.Since(rows[0].DeletedAt) > time.Minute) {
			t.Fatalf("%s: %+v, %v", when, rows, err)
		}
		if got, err := s.Forgotten(ctx, two.ID); err != nil || got != forgotten {
			t.Fatalf("%s: forgotten %v, %v", when, got, err)
		}
	}
	want("at the start", 0, false)
	if err := s.DeleteLate(ctx, two.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, two.ID); err == nil {
		t.Fatal("the record stays")
	}
	if _, err := s.Get(ctx, one.ID); err != nil {
		t.Fatal(err)
	}
	want("after the delete", 1, true)
	if err := s.DeleteLate(ctx, two.ID); err == nil { // no record: nothing changes
		t.Fatal("a second delete works")
	}
	want("after a second delete", 1, true)
	reopen := func() {
		t.Helper()
		s.Close()
		if s, err = Open(path); err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	want("after a restart", 1, true)
	// An older version adopted the container. The den has a record: its container is not late, and the row goes.
	if err := s.Insert(ctx, two); err != nil {
		t.Fatal(err)
	}
	want("with a record", 0, true)
	reopen()
	want("with a record, after a restart", 0, false)
	// The older version then removed the den from Knoll only, and left the row.
	if err := errors.Join(s.Forget(ctx, two.ID), s.Insert(ctx, two), s.DeleteLate(ctx, two.ID)); err != nil {
		t.Fatal(err)
	}
	want("after a removal from Knoll only", 0, true)
	reopen()
	if _, err := s.db.Exec(`DELETE FROM forgotten_dens`); err != nil {
		t.Fatal(err)
	}
	want("after a removal from Knoll only and a restart", 0, false)
	if err := errors.Join(s.Insert(ctx, two), s.DeleteLate(ctx, two.ID)); err != nil {
		t.Fatal(err)
	}
	if err := s.DropLate(ctx, two.ID); err != nil {
		t.Fatal(err)
	}
	want("after the removal of the container", 0, false)
}
