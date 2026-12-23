package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/store"
)

// linkedDen is a stopped node with two links, l and other, and one den of link l.
type linkedDen struct {
	nodes    *fakeNodeList
	relay    *linkRelay
	home     string
	l, other model.NodeLink
	den      string
}

func newLinkedDen(t *testing.T) linkedDen {
	t.Helper()
	d := linkedDen{nodes: fakeNodes(t), relay: newLinkRelay(t, "s1", "t1", "CODE")}
	second := newLinkRelay(t, "s2", "t2", "CODE2")
	cfg := testConfig(t)
	d.home = cfg.Home
	putProfile(t, d.home, "p1", d.relay)
	s := start(t, cfg)
	var err error
	if d.l, err = s.CreateLink(context.Background(), model.LinkRequest{Profile: "p1"}); err != nil {
		t.Fatal(err)
	}
	if d.other, err = s.CreateLink(context.Background(), model.LinkRequest{RelayURL: second.srv.URL, Code: "CODE2"}); err != nil {
		t.Fatal(err)
	}
	var b model.Den
	call(t, d.relay.next(), "POST", "/api/v1/dens", &b)
	d.den = b.ID
	s.Close()
	return d
}

// startAt starts a server in home and waits for its cleanup of dens.
func startAt(t *testing.T, home string) *Server {
	t.Helper()
	cfg := Defaults(home)
	cfg.Listen = anyPort
	cfg.Relay.SecretsStore = "file:plain"
	s := start(t, cfg)
	s.deleteOrphans(context.Background())
	return s
}

func (d linkedDen) has(id string) bool {
	n := d.nodes.last()
	n.mu.Lock()
	defer n.mu.Unlock()
	_, ok := n.dens[id]
	return ok
}

// A config.json that lost a link is no proof that the user removed the link: the start keeps its dens.
func TestStartKeepsDensOfALostLink(t *testing.T) {
	write := func(content string) func(*testing.T, linkedDen) string {
		return func(t *testing.T, d linkedDen) string {
			if err := os.WriteFile(configfile.Path(d.home), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			return d.home
		}
	}
	for name, lose := range map[string]func(*testing.T, linkedDen) string{
		"deleted file": func(t *testing.T, d linkedDen) string {
			if err := os.Remove(configfile.Path(d.home)); err != nil {
				t.Fatal(err)
			}
			return d.home
		},
		"empty file":                write(""),
		"file with null":            write("null"),
		"file with null links":      write(`{"links": null}`),
		"backup from before a link": write(`{"node_name": "studio", "onboarded": true}`),
		"hand edit with one link less, or an update from v0.3.1 with a waiting removal": func(t *testing.T, d linkedDen) string {
			if err := UpdateFileConfig(d.home, func(fc *FileConfig) error {
				if fc.Links[0].ID != d.l.ID {
					t.Fatalf("links %+v", fc.Links)
				}
				fc.Links = fc.Links[1:]
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return d.home
		},
		"another home with the same engine": func(t *testing.T, d linkedDen) string {
			home := tempHome(t)
			id, err := os.ReadFile(filepath.Join(d.home, "node-id"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "node-id"), id, 0o600); err != nil {
				t.Fatal(err)
			}
			return home
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newLinkedDen(t)
			startAt(t, lose(t, d))
			if !d.has(d.den) {
				t.Fatal("the start deleted the den of a link that the user did not remove")
			}
		})
	}
}

// A removal that the user made deletes the dens, with and without a running server.
func TestRemovalDeletesDens(t *testing.T) {
	t.Run("without a server", func(t *testing.T) {
		d := newLinkedDen(t)
		if err := RemoveLink(context.Background(), d.home, false, d.l.ID); err != nil {
			t.Fatal(err)
		}
		if !d.has(d.den) {
			t.Fatal("no server ran, but the den is gone")
		}
		startAt(t, d.home)
		if d.has(d.den) {
			t.Fatal("the start kept the den of a removed link")
		}
	})
	t.Run("with a server", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		if code := do(t, "DELETE", s.LocalURL()+"/api/v1/links/"+d.l.ID, s.LocalToken(), nil, nil); code != 204 {
			t.Fatalf("delete link = %d", code)
		}
		if d.has(d.den) {
			t.Fatal("link rm kept the den")
		}
	})
	t.Run("of a profile", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		if code := do(t, "DELETE", s.LocalURL()+"/api/v1/profiles/p1", s.LocalToken(), nil, nil); code != 204 {
			t.Fatalf("delete profile = %d", code)
		}
		if ls := s.Links(); len(ls) != 1 || ls[0].ID != d.other.ID || d.has(d.den) {
			t.Fatalf("links %+v, den there: %v", ls, d.has(d.den))
		}
	})
}

// Damaged link entries: a removal gives an error or deletes no den. It never deletes local dens, dens
// of the host relay, or the dens of an entry that stays.
func TestDamagedLinkEntriesDeleteNoDen(t *testing.T) {
	for name, links := range map[string]string{
		"no id":         `[{"relay_url":"http://127.0.0.1:1","profile":"p1"}]`,
		"null entry":    `[null]`,
		"empty id":      `[{"id":"","relay_url":"http://127.0.0.1:1","profile":"p1"}]`,
		"host id":       `[{"id":"host","relay_url":"http://127.0.0.1:1","profile":"p1"}]`,
		"number as id":  `[{"id":7,"relay_url":"http://127.0.0.1:1","profile":"p1"}]`,
		"object":        `{"id":"LINK"}`,
		"duplicate ids": `[{"id":"LINK","relay_url":"http://127.0.0.1:1","profile":"p1"},{"id":"LINK","relay_url":"http://127.0.0.1:2","team_id":"t9"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			d := newLinkedDen(t)
			s := startAt(t, d.home)
			n := d.nodes.last()
			n.mu.Lock()
			n.dens["local0000000"], n.dens["host00000000"] = "", HostLinkID
			n.mu.Unlock()
			if err := configfile.Update(d.home, func(raw map[string]json.RawMessage) error {
				raw["links"] = json.RawMessage(strings.ReplaceAll(links, "LINK", d.l.ID))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			u, tok := s.LocalURL(), s.LocalToken()
			for _, path := range []string{"/api/v1/profiles/p1", "/api/v1/links/host", "/api/v1/links/" + d.l.ID} {
				do(t, "DELETE", u+path, tok, nil, nil)
			}
			_ = s.DeleteLink(context.Background(), "")
			s.Close()
			for _, id := range []string{"", HostLinkID, d.l.ID} {
				_ = RemoveLink(context.Background(), d.home, false, id)
			}
			for _, id := range []string{"local0000000", "host00000000", d.den} {
				if !d.has(id) {
					t.Errorf("den %s is gone", id)
				}
			}
		})
	}
}

// phase1Home is a home of a build before node links, with one den.
func phase1Home(t *testing.T) (home, den string) {
	t.Helper()
	home, den = tempHome(t), "aaaaaaaaaaaa"
	if err := os.WriteFile(filepath.Join(home, "node-id"), []byte("abcdef0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePhase1(t, home, map[string]any{"relay_mode": "connect", "relay_url": "http://127.0.0.1:1", "node_token": "old-node-token"})
	addOldDen(t, home, den)
	return home, den
}

// checkMigrated checks that the home has one link, and that the den belongs to it.
func checkMigrated(t *testing.T, home, den string) {
	t.Helper()
	fc, err := ReadFileConfig(home)
	if err != nil || len(fc.Links) != 1 || fc.Links[0].NodeToken != "old-node-token" {
		t.Fatalf("links %+v, %v", fc.Links, err)
	}
	st, err := store.Open(filepath.Join(home, "knoll.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rec, err := st.Get(context.Background(), den)
	if err != nil || rec.LinkID != fc.Links[0].ID {
		t.Fatalf("the den has link %q, config.json has %q (%v)", rec.LinkID, fc.Links[0].ID, err)
	}
}

// A migration that stops between its writes gives the dens no link id that config.json does not have.
func TestMigrateStopsBetweenWrites(t *testing.T) {
	ctx := context.Background()
	t.Run("config.json cannot be written", func(t *testing.T) {
		home, den := phase1Home(t)
		lock := configfile.Path(home) + ".lock"
		if err := os.Mkdir(lock, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(ctx, home); err == nil {
			t.Fatal("the migration wrote no config.json and gave no error")
		}
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(ctx, home); err != nil {
			t.Fatal(err)
		}
		checkMigrated(t, home, den)
	})
	t.Run("knoll.db cannot be written", func(t *testing.T) {
		home, den := phase1Home(t)
		db := filepath.Join(home, "knoll.db")
		if err := os.Rename(db, db+".away"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(db, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(ctx, home); err == nil {
			t.Fatal("the migration wrote no den and gave no error")
		}
		if err := os.Remove(db); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(db+".away", db); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(ctx, home); err != nil {
			t.Fatal(err)
		}
		checkMigrated(t, home, den)
	})
	t.Run("stopped before the last write", func(t *testing.T) {
		home, den := phase1Home(t)
		if err := configfile.Update(home, func(raw map[string]json.RawMessage) error {
			raw["links"] = json.RawMessage(`[{"id":"first","relay_url":"http://127.0.0.1:1","node_id":"abcdef0123456789","node_token":"old-node-token"}]`)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := assignDens(ctx, home, "first"); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(ctx, home); err != nil {
			t.Fatal(err)
		}
		checkMigrated(t, home, den)
	})
}

// removals are the rows of removed_links.
func (d linkedDen) removals(t *testing.T) []string {
	t.Helper()
	var ids []string
	if err := withStore(d.home, func(st *store.Store) (err error) {
		ids, err = st.RemovedLinks(context.Background())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func (d linkedDen) hasLink(t *testing.T) bool {
	t.Helper()
	fc, err := ReadFileConfig(d.home)
	if err != nil {
		t.Fatal(err)
	}
	return hasLink(fc.Links, d.l.ID)
}

func (d linkedDen) loseLink(t *testing.T) {
	t.Helper()
	if err := UpdateFileConfig(d.home, func(fc *FileConfig) error {
		fc.Links = slices.DeleteFunc(fc.Links, func(l StoredLink) bool { return l.ID == d.l.ID })
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Every stop between the writes of a removal keeps the link with its dens, or ends the removal later.
func TestRemovalStopsBetweenWrites(t *testing.T) {
	ctx := context.Background()
	t.Run("after the proof", func(t *testing.T) {
		d := newLinkedDen(t)
		if err := addRemovedLink(ctx, d.home, d.l.ID); err != nil {
			t.Fatal(err)
		}
		startAt(t, d.home)
		if !d.has(d.den) || !d.hasLink(t) || len(d.removals(t)) != 0 {
			t.Fatalf("den there: %v, link there: %v, rows %v", d.has(d.den), d.hasLink(t), d.removals(t))
		}
	})
	t.Run("knoll.db cannot be written", func(t *testing.T) {
		d := newLinkedDen(t)
		db := dbPath(d.home)
		for _, f := range []string{db, db + "-wal", db + "-shm"} {
			os.Rename(f, f+".away")
		}
		if err := os.Mkdir(db, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := RemoveLink(ctx, d.home, false, d.l.ID); err == nil || !strings.Contains(err.Error(), "the link and its dens stay") {
			t.Fatalf("remove = %v", err)
		}
		if !d.hasLink(t) || len(d.relay.deletedNodes()) != 0 {
			t.Fatal("the removal without a proof changed the link")
		}
	})
	t.Run("config.json cannot be written", func(t *testing.T) {
		d := newLinkedDen(t)
		lock := configfile.Path(d.home) + ".lock"
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(lock, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := RemoveLink(ctx, d.home, false, d.l.ID); err == nil {
			t.Fatal("remove gave no error")
		}
		if !d.hasLink(t) || len(d.removals(t)) != 0 {
			t.Fatalf("link there: %v, rows %v", d.hasLink(t), d.removals(t))
		}
	})
	t.Run("a server starts between the writes", func(t *testing.T) {
		d := newLinkedDen(t)
		if err := addRemovedLink(ctx, d.home, d.l.ID); err != nil {
			t.Fatal(err)
		}
		if ids, err := endedRemovals(ctx, d.home); err != nil || len(ids) != 0 {
			t.Fatalf("removals %v, %v", ids, err)
		}
		if err := dropLink(ctx, d.home, d.l.ID); err != nil {
			t.Fatal(err)
		}
		if ids := d.removals(t); !slices.Equal(ids, []string{d.l.ID}) {
			t.Fatalf("rows %v", ids)
		}
	})
}

// A den that cannot be deleted at the removal keeps the proof, and the next start deletes it.
func TestRemovalWaitsForTheRuntime(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, d linkedDen) {
		t.Helper()
		lost, err := LostLinks(ctx, d.home)
		if err != nil || len(lost) != 1 || lost[0] != (model.LostLink{ID: d.l.ID, Dens: 1, Removed: true}) || !d.has(d.den) {
			t.Fatalf("lost links %+v, %v, den there: %v", lost, err, d.has(d.den))
		}
		startAt(t, d.home)
		if d.has(d.den) || len(d.removals(t)) != 0 {
			t.Fatalf("after the next start: den there: %v, rows %v", d.has(d.den), d.removals(t))
		}
	}
	t.Run("engine down", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		d.nodes.last().down = true
		if err := s.DeleteLink(ctx, d.l.ID); err != nil {
			t.Fatal(err)
		}
		s.Close()
		check(t, d)
	})
	t.Run("runner off", func(t *testing.T) {
		d := newLinkedDen(t)
		cfg := Defaults(d.home)
		cfg.Listen, cfg.NoRunner = anyPort, true
		s := start(t, cfg)
		if err := s.DeleteLink(ctx, d.l.ID); err != nil {
			t.Fatal(err)
		}
		s.Close()
		check(t, d)
	})
	t.Run("the link comes back while the server runs", func(t *testing.T) {
		d := newLinkedDen(t)
		saved, err := os.ReadFile(configfile.Path(d.home))
		if err != nil {
			t.Fatal(err)
		}
		s := startAt(t, d.home)
		d.nodes.last().down = true
		if err := s.DeleteLink(ctx, d.l.ID); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configfile.Path(d.home), saved, 0o600); err != nil {
			t.Fatal(err)
		}
		if ls := s.Links(); len(ls) != 2 || len(d.removals(t)) != 0 {
			t.Fatalf("links %+v, rows %v", ls, d.removals(t))
		}
	})
}

// The operator sees a lost link and deletes its dens, with and without a server. A relay cannot.
func TestDeleteLostLink(t *testing.T) {
	ctx := context.Background()
	t.Run("without a server", func(t *testing.T) {
		d := newLinkedDen(t)
		d.loseLink(t)
		if err := RemoveLink(ctx, d.home, false, "nope"); err == nil || !strings.Contains(err.Error(), "no link") {
			t.Fatalf("remove of an unknown link = %v", err)
		}
		if lost, err := LostLinks(ctx, d.home); err != nil || len(lost) != 1 || lost[0] != (model.LostLink{ID: d.l.ID, Dens: 1}) {
			t.Fatalf("lost links %+v, %v", lost, err)
		}
		if err := RemoveLink(ctx, d.home, false, d.l.ID); err != nil {
			t.Fatal(err)
		}
		startAt(t, d.home)
		if d.has(d.den) || len(d.removals(t)) != 0 {
			t.Fatalf("den there: %v, rows %v", d.has(d.den), d.removals(t))
		}
	})
	t.Run("with a server", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		sess := d.relay.next()
		d.loseLink(t)
		u, tok := s.LocalURL(), s.LocalToken()
		var lost []model.LostLink
		if code := do(t, "GET", u+"/api/v1/lost-links", tok, nil, &lost); code != 200 || len(lost) != 1 || lost[0].ID != d.l.ID {
			t.Fatalf("lost links = %d %+v", code, lost)
		}
		if code := callAs(t, sess, "GET", "/api/v1/lost-links", map[string]string{"X-Knoll-User": "u-s1", "X-Knoll-Link-Owner": "u-s1"}, nil, nil); code != 404 {
			t.Fatalf("lost links through the relay = %d", code)
		}
		if err := s.deleteKnownLink(ctx, d.l.ID); err == nil || !d.has(d.den) {
			t.Fatalf("a caller of the relay deletes a lost link = %v, den there: %v", err, d.has(d.den))
		}
		// A start with secrets needs the relay of the link: the error tells the way out.
		s.Links()
		_, err := secretResolver{s}.ResolveSecrets(ctx, d.l.ID, model.SecretResolveRequest{DenID: d.den})
		if runner.Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "knoll link move-dens") {
			t.Fatalf("secrets of a lost link = %v", err)
		}
		for _, id := range []string{HostLinkID, "nope"} {
			if code := do(t, "DELETE", u+"/api/v1/links/"+id, tok, nil, nil); code != 404 {
				t.Fatalf("delete %s = %d", id, code)
			}
		}
		if code := do(t, "DELETE", u+"/api/v1/links/"+d.l.ID, tok, nil, nil); code != 204 || d.has(d.den) || len(d.removals(t)) != 0 {
			t.Fatalf("delete = %d, den there: %v, rows %v", code, d.has(d.den), d.removals(t))
		}
	})
}

// Only the dens of a lost link move, and only to a link of this node or to no link.
func TestMoveLostLink(t *testing.T) {
	d := newLinkedDen(t)
	s := startAt(t, d.home)
	u, tok := s.LocalURL(), s.LocalToken()
	move := func(id string, req model.MoveDensRequest) (int, int) {
		var r model.MoveDensResult
		code := do(t, "POST", u+"/api/v1/lost-links/"+id+"/move", tok, req, &r)
		return code, r.Dens
	}
	if code, _ := move(d.l.ID, model.MoveDensRequest{To: d.other.ID}); code != 409 {
		t.Fatalf("move of a link in config.json = %d", code)
	}
	d.nodes.last().down = true
	if err := s.DeleteLink(context.Background(), d.l.ID); err != nil { // a removal that waits
		t.Fatal(err)
	}
	for _, c := range []struct {
		id   string
		req  model.MoveDensRequest
		want int
	}{
		{d.l.ID, model.MoveDensRequest{}, 400},
		{d.l.ID, model.MoveDensRequest{To: d.other.ID, Local: true}, 400},
		{d.l.ID, model.MoveDensRequest{To: "nope"}, 404},
		{d.l.ID, model.MoveDensRequest{To: HostLinkID}, 404},
		{"nope", model.MoveDensRequest{Local: true}, 404},
		{HostLinkID, model.MoveDensRequest{Local: true}, 404},
	} {
		if code, _ := move(c.id, c.req); code != c.want {
			t.Errorf("move %s %+v = %d, want %d", c.id, c.req, code, c.want)
		}
	}
	if code, n := move(d.l.ID, model.MoveDensRequest{To: d.other.ID}); code != 200 || n != 1 {
		t.Fatalf("move = %d, %d dens", code, n)
	}
	s.Close()
	startAt(t, d.home)
	if lost, err := LostLinks(context.Background(), d.home); err != nil || len(lost) != 0 || !d.has(d.den) || len(d.removals(t)) != 0 {
		t.Fatalf("lost links %+v, %v, den there: %v, rows %v", lost, err, d.has(d.den), d.removals(t))
	}
}
