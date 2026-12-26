package store

import (
	"context"
	"path/filepath"
	"testing"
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
	defer s.Close()
	want := func(when string, late int, forgotten bool) {
		t.Helper()
		rows, err := s.LateContainers(ctx)
		if err != nil || len(rows) != late || late == 1 && rows[0] != (LateContainer{two.ID, "builtin"}) {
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
	// An older version adopted the container. The den has a record: its container is not late.
	if err := s.Insert(ctx, two); err != nil {
		t.Fatal(err)
	}
	want("with a record", 0, true)
	if err := s.Forget(ctx, two.ID); err != nil {
		t.Fatal(err)
	}
	want("after a removal from Knoll only", 0, true)
	if err := s.Adopt(ctx, two); err != nil {
		t.Fatal(err)
	}
	want("after the return", 0, false)
	if err := s.DeleteLate(ctx, two.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DropLate(ctx, two.ID); err != nil {
		t.Fatal(err)
	}
	want("after the removal of the container", 0, false)
}
