package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestContainerImageColumnAndMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "knoll.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	oldSchema := strings.Replace(schema, ",\n\tcontainer_image TEXT NOT NULL DEFAULT ''", "", 1)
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

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	r, err := s.Get(ctx, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if r.ContainerImage != "" {
		t.Fatalf("old rows run their image, got container image %q", r.ContainerImage)
	}
	r.ContainerImage = "knoll-clone/aaaaaaaaaaaa:0123456789ab"
	if err := s.SetCreated(ctx, r); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.Get(ctx, r.ID); r.ContainerImage != "knoll-clone/aaaaaaaaaaaa:0123456789ab" {
		t.Fatalf("container image not stored: %q", r.ContainerImage)
	}
	n := sample("bbbbbbbbbbbb", "new")
	n.ContainerImage = "knoll-clone/bbbbbbbbbbbb:1"
	if err := s.Insert(ctx, n); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, n.ID); got.ContainerImage != n.ContainerImage {
		t.Fatalf("insert lost the container image: %q", got.ContainerImage)
	}
}

func TestInsertCloneIsOneTransaction(t *testing.T) {
	s, path := openTemp(t)
	ctx := context.Background()
	if err := s.Insert(ctx, sample("aaaaaaaaaaaa", "src")); err != nil {
		t.Fatal(err)
	}
	ports := []model.Port{
		{Port: 8080, Protocol: model.PortProtocolTCP, Name: "web", HTTP: true, Enabled: true, CreatedBy: "u", CreatedAt: time.Now()},
		{Port: 53, Protocol: model.PortProtocolUDP, Enabled: false, CreatedBy: "u", CreatedAt: time.Now()},
	}
	row := Clone{ID: "bbbbbbbbbbbb", SourceID: "aaaaaaaaaaaa", Direction: CloneLocal, Phase: "started", Data: json.RawMessage(`{"mode":"stop"}`)}

	// A taken name leaves nothing: no record, no ports, no journal row.
	taken := sample("bbbbbbbbbbbb", "src")
	if err := s.InsertClone(ctx, taken, ports, row); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("taken name: want ErrNameTaken, got %v", err)
	}
	if _, err := s.Clone(ctx, row.ID); !errors.Is(err, ErrCloneNotFound) {
		t.Fatalf("journal row after a failed insert: %v", err)
	}
	if ps, _ := s.Ports(ctx, row.ID); len(ps) != 0 {
		t.Fatalf("ports after a failed insert: %v", ps)
	}

	if err := s.InsertClone(ctx, sample("bbbbbbbbbbbb", "src-copy"), ports, row); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Get(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	ps, err := s.Ports(ctx, row.ID)
	if err != nil || len(ps) != 2 || ps[0].Port != 8080 || !ps[0].HTTP || ps[0].Name != "web" || ps[1].Port != 53 || ps[1].Enabled {
		t.Fatalf("clone ports: %+v %v", ps, err)
	}
	got, err := s.Clone(ctx, row.ID)
	if err != nil || got.SourceID != row.SourceID || got.Direction != CloneLocal || got.Phase != "started" || string(got.Data) != `{"mode":"stop"}` {
		t.Fatalf("journal row: %+v %v", got, err)
	}

	got.Phase = "copied"
	if err := s.PutClone(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := s.PutClone(ctx, Clone{ID: "cccccccccccc", SourceID: "x", Direction: CloneIn, Phase: "prepared"}); err != nil {
		t.Fatal(err)
	}
	all, err := s.Clones(ctx)
	if err != nil || len(all) != 2 || all[0].Phase != "copied" || all[1].Direction != CloneIn || string(all[1].Data) != `{}` {
		t.Fatalf("clones: %+v %v", all, err)
	}
	// The journal row outlives the record: recovery reads it after a delete.
	if err := s.Delete(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Clone(ctx, row.ID); err != nil {
		t.Fatalf("journal row went with the record: %v", err)
	}
	if err := s.DeleteClone(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteClone(ctx, row.ID); err != nil {
		t.Fatalf("delete of a missing row: %v", err)
	}
	if all, _ = s.Clones(ctx); len(all) != 1 {
		t.Fatalf("clones after delete: %+v", all)
	}
}
