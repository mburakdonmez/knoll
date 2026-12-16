package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestSecretsColumns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "knoll.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	oldSchema := strings.Replace(schema, ",\n\tsecrets      TEXT NOT NULL DEFAULT '[]',\n\tsecrets_grant TEXT NOT NULL DEFAULT '',\n\tsecrets_by   TEXT NOT NULL DEFAULT ''", "", 1)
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
	if r.Secrets != nil || r.SecretsGrant != "" || r.SecretsBy != "" {
		t.Fatalf("old row has secrets: %+v", r)
	}
	refs := []model.SecretRef{{Secret: "db", Env: "DB"}, {Secret: "tls", Version: 2, File: "tls.key"}}
	r.Secrets, r.SecretsGrant, r.SecretsBy = refs, "g1", "u1"
	if err := s.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	n := sample("bbbbbbbbbbbb", "new")
	n.Secrets, n.SecretsGrant, n.SecretsBy = refs[:1], "g2", "u2"
	if err := s.Insert(ctx, n); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v %v", list, err)
	}
	got := map[string]Record{list[0].ID: list[0], list[1].ID: list[1]}
	if a := got["aaaaaaaaaaaa"]; len(a.Secrets) != 2 || a.Secrets[1] != refs[1] || a.SecretsGrant != "g1" || a.SecretsBy != "u1" {
		t.Fatalf("updated row: %+v", a)
	}
	if b := got["bbbbbbbbbbbb"]; len(b.Secrets) != 1 || b.SecretsGrant != "g2" || b.SecretsBy != "u2" {
		t.Fatalf("inserted row: %+v", b)
	}
	r.Secrets, r.SecretsGrant, r.SecretsBy = nil, "", ""
	if err := s.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.Get(ctx, r.ID); r.Secrets != nil || r.SecretsGrant != "" {
		t.Fatalf("detach not stored: %+v", r)
	}
}
