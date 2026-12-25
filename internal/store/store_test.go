package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "knoll.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func sample(id, name string) Record {
	return Record{
		Den: model.Den{
			ID: id, Name: name, NodeID: "node", Kind: model.KindDesktop, Isolation: "runsc", Image: "knoll/desktop:x",
			State: model.StateCreating, Resources: model.Resources{CPUs: 1.5, MemoryMB: 2048},
			Display: &model.Display{Width: 1280, Height: 800}, VNCPassword: "pw", CreatedAt: time.Now().UTC().Round(0),
			Labels: map[string]string{"a": "b"},
		},
		Env:     map[string]string{"K": "V"},
		Managed: true,
	}
}

func TestRoundTripAndPersistence(t *testing.T) {
	s, path := openTemp(t)
	ctx := context.Background()
	want := sample("aaaaaaaaaaaa", "one")
	if err := s.Insert(ctx, want); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(ctx, want.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != want.Name || got.Kind != want.Kind || got.Isolation != want.Isolation || got.Image != want.Image ||
		got.State != want.State || got.Resources != want.Resources || *got.Display != *want.Display ||
		got.VNCPassword != want.VNCPassword || !got.CreatedAt.Equal(want.CreatedAt) || got.Labels["a"] != "b" ||
		got.Env["K"] != "V" || !got.Managed {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, want)
	}
}

func TestNamesAreUnique(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	if err := s.Insert(ctx, sample("aaaaaaaaaaaa", "one")); err != nil {
		t.Fatal(err)
	}
	if err := s.Insert(ctx, sample("bbbbbbbbbbbb", "one")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate name: want ErrNameTaken, got %v", err)
	}
	if err := s.Insert(ctx, sample("bbbbbbbbbbbb", "two")); err != nil {
		t.Fatal(err)
	}
	two, _ := s.Get(ctx, "bbbbbbbbbbbb")
	two.Name = "one"
	if err := s.Update(ctx, two); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("rename to taken name: want ErrNameTaken, got %v", err)
	}
	if ok, _ := s.NameExists(ctx, "two"); !ok {
		t.Fatal("two should exist")
	}
}

func TestLinkDens(t *testing.T) {
	s, path := openTemp(t)
	ctx := context.Background()
	for id, link := range map[string]string{"aaaaaaaaaaaa": "l1", "bbbbbbbbbbbb": "l1", "cccccccccccc": "l2", "dddddddddddd": ""} {
		r := sample(id, id)
		r.LinkID = link
		if err := s.Insert(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	count := func(link string, want int) {
		t.Helper()
		if ids, err := LinkDens(ctx, path, link); err != nil || ids == nil || len(ids) != want {
			t.Fatalf("dens of %s = %#v, %v; want %d", link, ids, err, want)
		}
	}
	count("l1", 2) // while a runner has the database open
	s.Close()
	count("l1", 2)
	count("l2", 1)
	count("l3", 0)

	missing := filepath.Join(filepath.Dir(path), "missing.db")
	if _, err := LinkDens(ctx, missing, "l1"); err == nil {
		t.Fatal("a missing database gives a list")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("the count created the database: %v", err)
	}
}

func TestStateUpdateListDelete(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	first := sample("aaaaaaaaaaaa", "one")
	second := sample("bbbbbbbbbbbb", "two")
	second.CreatedAt = first.CreatedAt.Add(time.Second)
	second.Display, second.Labels, second.Kind = nil, nil, model.KindShell
	for _, r := range []Record{second, first} {
		if err := s.Insert(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetState(ctx, first.ID, model.StateError, "boom"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, "cccccccccccc", model.StateError, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("set state of unknown den: %v", err)
	}
	list, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID {
		t.Fatalf("list must be oldest first: %+v", list)
	}
	if list[0].State != model.StateError || list[0].Error != "boom" {
		t.Fatalf("state not stored: %+v", list[0])
	}
	if list[1].Display != nil || list[1].Labels != nil {
		t.Fatalf("empty display and labels must stay empty: %+v", list[1])
	}
	if err := s.Delete(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := s.Get(ctx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: %v", err)
	}
	if err := s.Update(ctx, first); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update after delete: %v", err)
	}
}

func TestSetRunningError(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	if err := s.Insert(ctx, sample("aaaaaaaaaaaa", "one")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		state model.DenState
		want  string
	}{{model.StateRunning, "new"}, {model.StateStopped, "old"}, {model.StateError, "old"}} {
		if err := s.SetState(ctx, "aaaaaaaaaaaa", c.state, "old"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetRunningError(ctx, "aaaaaaaaaaaa", "new"); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Get(ctx, "aaaaaaaaaaaa"); err != nil || got.State != c.state || got.Error != c.want {
			t.Errorf("%s: %s %q %v, want the error %q", c.state, got.State, got.Error, err, c.want)
		}
	}
}

func TestMigratesOldDatabase(t *testing.T) {
	dir, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "knoll.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	oldSchema := strings.Replace(schema, ",\n\tengine       TEXT NOT NULL DEFAULT 'docker',\n\tlink_id      TEXT NOT NULL DEFAULT '',\n\tlast_active_at TEXT NOT NULL DEFAULT ''", "", 1)
	if oldSchema == schema {
		t.Fatal("test cannot build the old schema")
	}
	if _, err := old.Exec(oldSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO dens (id, name, kind, runtime, image, state, created_at) VALUES
		('aaaaaaaaaaaa', 'old', 'shell', 'runc', 'x', 'running', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	if uses, err := LinkUses(context.Background(), path); err != nil || len(uses) != 0 {
		t.Fatalf("links of an old database: %+v, %v", uses, err)
	}
	if n, local, err := AssignFirstLink(context.Background(), path, "l1"); err != nil || n != 1 || local != 0 {
		t.Fatalf("assign link: %d %d %v", n, local, err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.Get(context.Background(), "aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if r.Engine != model.EngineDocker {
		t.Fatalf("old rows must be on the docker engine, got %q", r.Engine)
	}
	if r.LastActiveAt != nil {
		t.Fatalf("old rows have no last use, got %v", r.LastActiveAt)
	}
	r.Engine = model.EngineBuiltin
	if err := s.Update(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.Get(context.Background(), r.ID); r.Engine != model.EngineBuiltin {
		t.Fatalf("engine not stored: %q", r.Engine)
	}
	if r.LinkID != "l1" || r.Labels["knoll.link"] != "l1" {
		t.Fatalf("link not stored: %q %v", r.LinkID, r.Labels)
	}
	if n, local, err := AssignFirstLink(context.Background(), path, "l2"); err != nil || n != 0 || local != 0 {
		t.Fatalf("a second assign link: %d %d %v", n, local, err)
	}
}

func TestTouchSetsLastActiveAtAndUpdateKeepsIt(t *testing.T) {
	s, path := openTemp(t)
	ctx := context.Background()
	rec := sample("aaaaaaaaaaaa", "one")
	if err := s.Insert(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, rec.ID); got.LastActiveAt != nil {
		t.Fatalf("new den has last_active_at %v", got.LastActiveAt)
	}
	at := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	if err := s.Touch(ctx, rec.ID, at); err != nil {
		t.Fatal(err)
	}
	// An Update with the copy read before the Touch must not move it back.
	rec.State = model.StateRunning
	if err := s.Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastActiveAt == nil || !got.LastActiveAt.Equal(at) || got.State != model.StateRunning {
		t.Fatalf("after touch, update and reopen: last_active_at %v state %s", got.LastActiveAt, got.State)
	}
	if err := s.Touch(ctx, "bbbbbbbbbbbb", at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("touch of a missing den: %v", err)
	}
}

// LinkUses reads the links of the dens without a runner, also from a file of an older Knoll without link_removed.
// Only a den that was named in the removal of its link has the proof.
func TestLinkUses(t *testing.T) {
	ctx := context.Background()
	s, path := openTemp(t)
	defer s.Close()
	for id, link := range map[string]string{"aaaaaaaaaaaa": "l1", "bbbbbbbbbbbb": "l1", "cccccccccccc": "l2", "dddddddddddd": ""} {
		r := sample(id, id)
		r.LinkID = link
		if err := s.Insert(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	l1, l2 := []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}, []string{"cccccccccccc"}
	want := func(when string, uses ...LinkUse) {
		t.Helper()
		if got, err := LinkUses(ctx, path); err != nil || !reflect.DeepEqual(got, uses) {
			t.Fatalf("%s: uses %+v, %v; want %+v", when, got, err, uses)
		}
	}
	// A den of another link, and one that is gone, get no proof.
	if err := s.MarkRemoved(ctx, "l1", []string{"aaaaaaaaaaaa", "cccccccccccc", "dddddddddddd", "eeeeeeeeeeee"}); err != nil {
		t.Fatal(err)
	}
	want("removed with one den", LinkUse{"l1", l1, l1[:1]}, LinkUse{"l2", l2, nil})
	r, err := s.Get(ctx, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRemoved(ctx, "l1", l1[1:]); err != nil {
		t.Fatal(err)
	}
	want("removed again with the other den", LinkUse{"l1", l1, l1}, LinkUse{"l2", l2, nil})
	if err := s.MoveLink(ctx, "l1", "l2", l1[:1]); err != nil {
		t.Fatal(err)
	}
	want("one den moved", LinkUse{"l1", l1[1:], l1[1:]}, LinkUse{"l2", []string{"aaaaaaaaaaaa", "cccccccccccc"}, nil})
	if err := s.ClearRemoved(ctx, "l1"); err != nil {
		t.Fatal(err)
	}
	want("the link is back", LinkUse{"l1", l1[1:], nil}, LinkUse{"l2", []string{"aaaaaaaaaaaa", "cccccccccccc"}, nil})
	if _, err := s.db.Exec(`ALTER TABLE dens DROP COLUMN link_removed`); err != nil {
		t.Fatal(err)
	}
	want("an old file", LinkUse{"l1", l1[1:], nil}, LinkUse{"l2", []string{"aaaaaaaaaaaa", "cccccccccccc"}, nil})
	if uses, err := LinkUses(ctx, path+".none"); err != nil || uses != nil {
		t.Fatalf("uses of a missing file %+v, %v", uses, err)
	}
}
