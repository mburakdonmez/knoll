package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Entrances round-trip, keep one port per listen den and protocol, and
// go with their listen den.
func TestEntrancesRoundTripAndCascade(t *testing.T) {
	s, path := openTemp(t)
	ctx := context.Background()
	if err := s.Insert(ctx, sample("aaaaaaaaaaaa", "app")); err != nil {
		t.Fatal(err)
	}
	if err := s.Insert(ctx, sample("bbbbbbbbbbbb", "db")); err != nil {
		t.Fatal(err)
	}
	want := Entrance{
		ID: "be_0123456789ab", ListenDen: "aaaaaaaaaaaa", Bind: "127.0.0.1", Port: 5432, Protocol: "tcp",
		TargetDen: "bbbbbbbbbbbb", TargetPort: 5432, Running: true, IdleSec: 3600, LinkID: "link-1",
		CreatedBy: "u1", Client: "cli", CreatedAt: time.Now().UTC().Round(0),
	}
	if err := s.PutEntrance(ctx, want); err != nil {
		t.Fatal(err)
	}
	// The same port with UDP is another entrance.
	udp := want
	udp.ID, udp.Protocol, udp.TargetNode = "be_0123456789ac", "udp", "node-2"
	if err := s.PutEntrance(ctx, udp); err != nil {
		t.Fatal(err)
	}
	dup := want
	dup.ID = "be_0123456789ad"
	if err := s.PutEntrance(ctx, dup); !errors.Is(err, ErrEntrancePortTaken) {
		t.Fatalf("same port and protocol: %v", err)
	}
	orphan := want
	orphan.ID, orphan.ListenDen = "be_0123456789ae", "cccccccccccc"
	if err := s.PutEntrance(ctx, orphan); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown listen den: %v", err)
	}
	// An update changes the address, the running flag and the idle time.
	want.Port, want.Running, want.IdleSec = 5433, false, 60
	if err := s.PutEntrance(ctx, want); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Entrances(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("entrances %+v %v", got, err)
	}
	if got[0] != want && got[1] != want {
		t.Fatalf("entrances %+v, want %+v", got, want)
	}
	if err := s.DeleteEntrance(ctx, udp.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteEntrance(ctx, udp.ID); !errors.Is(err, ErrEntranceNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if err := s.Delete(ctx, "aaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Entrances(ctx); err != nil || len(got) != 0 {
		t.Fatalf("entrances after the den delete %+v %v", got, err)
	}
}
