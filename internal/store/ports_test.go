package store

import (
	"context"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// TestOldPortStatementOnNewDB runs the port upsert of 0.2.20 on a database
// of this version: a node rolled back to 0.2.20 must still enable ports.
func TestOldPortStatementOnNewDB(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	if err := s.Insert(ctx, sample("aaaaaaaaaaaa", "one")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPort(ctx, "aaaaaaaaaaaa", model.Port{Port: 53, Protocol: model.PortProtocolUDP, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	const old = `INSERT INTO den_ports (den_id, port, name, http, enabled, created_by, created_at) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (den_id, port) DO UPDATE SET name=excluded.name, http=excluded.http, enabled=excluded.enabled`
	for range 2 {
		if _, err := s.db.ExecContext(ctx, old, "aaaaaaaaaaaa", 53, "dns", false, true, "local", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatalf("0.2.20 upsert: %v", err)
		}
	}
	ps, err := s.Ports(ctx, "aaaaaaaaaaaa")
	if err != nil || len(ps) != 2 || ps[0].Protocol != model.PortProtocolTCP || ps[0].Name != "dns" || ps[1].Protocol != model.PortProtocolUDP {
		t.Fatalf("ports %+v %v", ps, err)
	}
}

func TestPortsByProtocol(t *testing.T) {
	s, _ := openTemp(t)
	defer s.Close()
	ctx := context.Background()
	id := "aaaaaaaaaaaa"
	if err := s.Insert(ctx, sample(id, "one")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []model.Port{
		{Port: 53, Protocol: model.PortProtocolUDP, Enabled: true},
		{Port: 8000, Protocol: model.PortProtocolTCP, Enabled: true, HTTP: true},
		{Port: 53, Protocol: model.PortProtocolTCP, Enabled: false},
		{Port: 5, Protocol: model.PortProtocolUDP, Enabled: true},
	} {
		if err := s.PutPort(ctx, id, p); err != nil {
			t.Fatal(err)
		}
	}
	ps, _ := s.Ports(ctx, id)
	order := ""
	for _, p := range ps {
		order += p.Protocol + ":" + map[bool]string{true: "on", false: "off"}[p.Enabled] + " "
	}
	if len(ps) != 4 || ps[0].Port != 53 || ps[1].Port != 8000 || ps[2].Port != 5 || ps[3].Port != 53 || order != "tcp:off tcp:on udp:on udp:on " {
		t.Fatalf("ports %+v", ps)
	}
	en, err := s.EnabledPorts(ctx)
	if err != nil || len(en[id].TCP) != 1 || en[id].TCP[0] != 8000 || len(en[id].UDP) != 2 || en[id].UDP[0] != 5 || en[id].UDP[1] != 53 {
		t.Fatalf("enabled %+v %v", en, err)
	}
	if err := s.DeletePort(ctx, id, 53, model.PortProtocolUDP); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Port(ctx, id, 53, model.PortProtocolTCP); err != nil {
		t.Fatalf("tcp 53 after udp delete: %v", err)
	}
	if _, err := s.Port(ctx, id, 53, model.PortProtocolUDP); err == nil {
		t.Fatal("udp 53 is still there")
	}
	// The UDP ports go with the den.
	if err := s.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM den_udp_ports`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("udp rows after delete: %d %v", n, err)
	}
}
