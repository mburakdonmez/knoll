package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/store"
)

func writePhase1(t *testing.T, home string, cfg map[string]any) {
	t.Helper()
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(home, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func addOldDen(t *testing.T, home, id string) {
	t.Helper()
	st, err := store.Open(filepath.Join(home, "knoll.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.Insert(context.Background(), store.Record{Den: model.Den{ID: id, Name: "old-" + id, Kind: model.KindShell,
		Isolation: "runc", Image: "x", State: model.StateRunning, CreatedAt: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
}

// A phase-1 connected node keeps working after the upgrade: its relay
// session becomes a profile, its node token a link, and its dens stay
// visible through that relay.
func TestMigratePhase1ConnectedNode(t *testing.T) {
	fakeNodes(t)
	fr := newLinkRelay(t, "s1", "t1", "")
	home := tempHome(t)
	if err := os.WriteFile(filepath.Join(home, "node-id"), []byte("abcdef0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fr.tokens["old-node-token"] = "abcdef0123456789"
	writePhase1(t, home, map[string]any{
		"listen": "127.0.0.1:17999", "relay_mode": "connect", "relay_url": fr.srv.URL + "/",
		"relay_session": "s1", "relay_account": "s1@example.com", "relay_account_id": "u-s1",
		"relay_session_expires_at": "2026-12-01T00:00:00Z", "node_token": "old-node-token",
		"max_dens_per_account": 7, "onboarded": true, "engine": "docker",
	})
	addOldDen(t, home, "aaaaaaaaaaaa")

	cfg, err := configFromHome(home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RelayHost {
		t.Fatal("connect mode became relay host")
	}
	raw := map[string]any{}
	b, _ := os.ReadFile(filepath.Join(home, "config.json"))
	json.Unmarshal(b, &raw)
	for _, k := range phase1Keys {
		if _, ok := raw[k]; ok {
			t.Fatalf("old key %s kept: %s", k, b)
		}
	}
	if raw["engine"] != "docker" || raw["onboarded"] != true {
		t.Fatalf("other keys lost: %s", b)
	}
	fc, _ := ReadFileConfig(home)
	if len(fc.Links) != 1 {
		t.Fatalf("links %+v", fc.Links)
	}
	l := fc.Links[0]
	ps, _ := profiles.Open(home)
	p, err := ps.Get(profiles.DefaultName("s1@example.com", fr.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if l.NodeToken != "old-node-token" || l.NodeID != "abcdef0123456789" || l.RelayURL != fr.srv.URL || l.TeamID != "t1" ||
		l.TeamName != "Team t1" || l.Profile != p.Name {
		t.Fatalf("link %+v", l)
	}
	if p.Session != "s1" || p.Team != "t1" || p.User.Email != "s1@example.com" || !p.Current {
		t.Fatalf("profile %+v", p)
	}
	st, _ := store.Open(filepath.Join(home, "knoll.db"))
	rec, err := st.Get(context.Background(), "aaaaaaaaaaaa")
	st.Close()
	if err != nil || rec.LinkID != l.ID {
		t.Fatalf("old den link %q, want %q (%v)", rec.LinkID, l.ID, err)
	}

	// Running it again changes nothing.
	if err := Migrate(context.Background(), home); err != nil {
		t.Fatal(err)
	}
	if fc2, _ := ReadFileConfig(home); len(fc2.Links) != 1 {
		t.Fatalf("second migration added links: %+v", fc2.Links)
	}

	// The node connects with the old token.
	cfg.Listen = anyPort
	s := start(t, cfg)
	fr.next()
	waitFor(t, "migrated link connected", func() bool {
		ls := s.Links()
		return len(ls) == 1 && ls[0].Connected
	})
}

// The relay may be down while the node upgrades: the link connects with
// its old token, and its team is filled in once the relay answers.
func TestMigrateWhileRelayIsDownFillsTeamLater(t *testing.T) {
	fakeNodes(t)
	fr := newLinkRelay(t, "s1", "t1", "")
	fr.meDown.Store(true)
	home := tempHome(t)
	os.WriteFile(filepath.Join(home, "node-id"), []byte("abcdef0123456789\n"), 0o600)
	fr.tokens["old-node-token"] = "abcdef0123456789"
	writePhase1(t, home, map[string]any{
		"relay_mode": "connect", "relay_url": fr.srv.URL, "relay_session": "s1",
		"relay_account": "s1@example.com", "node_token": "old-node-token",
	})
	cfg := Defaults(home)
	cfg.Listen = anyPort
	s := start(t, cfg)
	fr.next()
	if ls := s.Links(); len(ls) != 1 || ls[0].TeamID != "" {
		t.Fatalf("links %+v", ls)
	}
	if s.fillTeamsOnce(context.Background()) {
		t.Fatal("team filled while the relay is down")
	}
	fr.meDown.Store(false)
	if !s.fillTeamsOnce(context.Background()) {
		t.Fatal("team not filled")
	}
	if ls := s.Links(); ls[0].TeamID != "t1" || ls[0].TeamName != "Team t1" {
		t.Fatalf("links %+v", ls)
	}
	ps, _ := profiles.Open(home)
	if p, _ := ps.Get(ls0Profile(s)); p.Team != "t1" {
		t.Fatalf("profile team %q", p.Team)
	}
}

func ls0Profile(s *Server) string { return s.Links()[0].Profile }

func TestMigratePhase1HostAndOff(t *testing.T) {
	home := tempHome(t)
	writePhase1(t, home, map[string]any{"relay_mode": "host", "relay_listen": "127.0.0.1:17998", "max_nodes_per_account": 3})
	addOldDen(t, home, "bbbbbbbbbbbb")
	cfg, err := configFromHome(home)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.RelayHost || cfg.RelayListen != "127.0.0.1:17998" {
		t.Fatalf("cfg %+v", cfg)
	}
	st, _ := store.Open(filepath.Join(home, "knoll.db"))
	rec, _ := st.Get(context.Background(), "bbbbbbbbbbbb")
	st.Close()
	if rec.LinkID != HostLinkID {
		t.Fatalf("host den link %q", rec.LinkID)
	}

	home2 := tempHome(t)
	writePhase1(t, home2, map[string]any{"relay_mode": "off", "node_name": "n"})
	cfg, err = configFromHome(home2)
	if err != nil || cfg.RelayHost || cfg.NodeName != "n" {
		t.Fatalf("cfg %+v %v", cfg, err)
	}
	if fc, _ := ReadFileConfig(home2); len(fc.Links) != 0 {
		t.Fatalf("links %+v", fc.Links)
	}
}
