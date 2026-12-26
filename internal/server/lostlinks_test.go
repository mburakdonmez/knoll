package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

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
	s.waitForCleanup()
	return s
}

// waitForCleanup waits until the start deleted the dens of removed links.
func (s *Server) waitForCleanup() { <-s.cleaned }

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
		if err := RemoveLink(context.Background(), d.home, false, d.l.ID, nil); err != nil {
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
			_ = s.DeleteLink(context.Background(), "", nil)
			s.Close()
			for _, id := range []string{"", HostLinkID, d.l.ID} {
				_ = RemoveLink(context.Background(), d.home, false, id, nil)
			}
			for _, id := range []string{"local0000000", "host00000000", d.den} {
				if !d.has(id) {
					t.Errorf("den %s is gone", id)
				}
			}
		})
	}
}

// A damaged link entry stops the start with an error that tells the way out. The dens stay.
func TestStartWithDamagedLinkEntries(t *testing.T) {
	for name, links := range map[string]string{
		"null entry":    `[null]`,
		"host id":       `[{"id":"host","relay_url":"http://127.0.0.1:1"}]`,
		"duplicate ids": `[{"id":"LINK","relay_url":"http://127.0.0.1:1"},{"id":"LINK","relay_url":"http://127.0.0.1:2"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			d := newLinkedDen(t)
			if err := configfile.Update(d.home, func(raw map[string]json.RawMessage) error {
				raw["links"] = json.RawMessage(strings.ReplaceAll(links, "LINK", d.l.ID))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			cfg := Defaults(d.home)
			cfg.Listen = anyPort
			s, err := Start(context.Background(), cfg)
			if err == nil {
				s.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "Correct the file, or restore a copy of it") {
				t.Fatalf("start = %v", err)
			}
			if !d.has(d.den) {
				t.Fatal("the den is gone")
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
	saveFirst := func(t *testing.T, home string) {
		t.Helper()
		if err := configfile.Update(home, func(raw map[string]json.RawMessage) error {
			raw["links"] = json.RawMessage(`[{"id":"first","relay_url":"http://127.0.0.1:1","node_id":"abcdef0123456789","node_token":"old-node-token"}]`)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("stopped after the link", func(t *testing.T) {
		home, den := phase1Home(t)
		saveFirst(t, home)
		if err := Migrate(ctx, home); err != nil {
			t.Fatal(err)
		}
		checkMigrated(t, home, den)
	})
	// The column link_id is the proof of the first migration: it must not stay when the dens did not change.
	t.Run("the dens cannot change", func(t *testing.T) {
		home, den := phase1Home(t)
		execDB(t, home, `CREATE TRIGGER stop BEFORE UPDATE ON dens BEGIN SELECT RAISE(ABORT, 'stop'); END`)
		if err := Migrate(ctx, home); err == nil {
			t.Fatal("the migration changed no den and gave no error")
		}
		execDB(t, home, `DROP TRIGGER stop`)
		if err := Migrate(ctx, home); err != nil {
			t.Fatal(err)
		}
		checkMigrated(t, home, den)
	})
	// These commands work on a home that no server migrated. They must not add the column before the migration.
	t.Run("link ls and link rm before the first start", func(t *testing.T) {
		home, den := phase1Home(t)
		saveFirst(t, home)
		if lost, err := LostLinks(ctx, home); err != nil || len(lost) != 0 {
			t.Fatalf("lost links %+v, %v", lost, err)
		}
		if err := RemoveLink(ctx, home, false, "nope", nil); err == nil {
			t.Fatal("removed an unknown link")
		}
		checkMigrated(t, home, den)

		home, den = phase1Home(t)
		saveFirst(t, home)
		if err := RemoveLink(ctx, home, false, "first", nil); err != nil {
			t.Fatal(err)
		}
		if got := denLink(t, home, den); got != "first" {
			t.Fatalf("the den of the removed link has link %q", got)
		}
	})
	t.Run("stopped before the last write", func(t *testing.T) {
		home, den := phase1Home(t)
		saveFirst(t, home)
		if err := assignDens(ctx, home, "first"); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(ctx, home); err != nil {
			t.Fatal(err)
		}
		checkMigrated(t, home, den)
	})
}

// removals are the dens that have the proof of a removal.
func (d linkedDen) removals(t *testing.T) []string {
	t.Helper()
	uses, err := store.LinkUses(context.Background(), dbPath(d.home))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, u := range uses {
		ids = append(ids, u.Removed...)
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

const (
	noNewProof = `CREATE TRIGGER stop BEFORE UPDATE OF link_removed ON dens WHEN NEW.link_removed<>0 BEGIN SELECT RAISE(ABORT, 'stop'); END`
	noProofGo  = `CREATE TRIGGER stop BEFORE UPDATE OF link_removed ON dens WHEN NEW.link_removed=0 BEGIN SELECT RAISE(ABORT, 'stop'); END`
)

// config.json comes first, the proof second. A removal that fails or stops leaves no proof for a link that is
// still in config.json, so a later loss of the file deletes no den.
func TestRemovalStopsBetweenWrites(t *testing.T) {
	ctx := context.Background()
	for name, block := range map[string]func(t *testing.T, home string) (undo func()){
		"config.json cannot be locked": func(t *testing.T, home string) func() {
			lock := configfile.Path(home) + ".lock"
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(lock, 0o700); err != nil {
				t.Fatal(err)
			}
			return func() { os.Remove(lock) }
		},
		"config.json cannot be written": func(t *testing.T, home string) func() {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				t.Skip("needs a folder that this user cannot write to")
			}
			if err := os.Chmod(home, 0o500); err != nil {
				t.Fatal(err)
			}
			return func() { os.Chmod(home, 0o700) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newLinkedDen(t)
			execDB(t, d.home, noProofGo) // knoll.db can fail too, so nothing can take a proof back
			undo := block(t, d.home)
			err := RemoveLink(ctx, d.home, false, d.l.ID, nil)
			undo()
			if err == nil || !d.hasLink(t) || len(d.removals(t)) != 0 {
				t.Fatalf("remove = %v, link there: %v, proofs %v", err, d.hasLink(t), d.removals(t))
			}
			d.loseLink(t)
			startAt(t, d.home)
			if !d.has(d.den) {
				t.Fatal("the removal failed, and the loss of the link deleted the den")
			}
		})
	}
	// The delete can have removed a container and not its record, so the error must not say that the dens stay.
	again := func(id string) string {
		return "Dens that are still there stay as a lost link. To delete them, run `knoll link rm " + id + "` again"
	}
	t.Run("no proof, without a server", func(t *testing.T) {
		d := newLinkedDen(t)
		execDB(t, d.home, noNewProof)
		if err := RemoveLink(ctx, d.home, false, d.l.ID, nil); err == nil || !strings.Contains(err.Error(), again(d.l.ID)) {
			t.Fatalf("remove = %v", err)
		}
		startAt(t, d.home).Close()
		if d.hasLink(t) || !d.has(d.den) {
			t.Fatalf("link there: %v, den there: %v", d.hasLink(t), d.has(d.den))
		}
		execDB(t, d.home, `DROP TRIGGER stop`)
		if err := RemoveLink(ctx, d.home, false, d.l.ID, nil); err != nil {
			t.Fatal(err)
		}
		startAt(t, d.home)
		if d.has(d.den) {
			t.Fatal("the second removal kept the den")
		}
	})
	t.Run("no proof, with a server", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		execDB(t, d.home, noNewProof)
		if err := s.DeleteLink(ctx, d.l.ID, nil); err != nil {
			t.Fatalf("all dens are gone, but the removal gave %v", err)
		}
		if d.hasLink(t) || d.has(d.den) {
			t.Fatalf("link there: %v, den there: %v", d.hasLink(t), d.has(d.den))
		}
	})
	t.Run("no proof, with a server, and a den stays", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		execDB(t, d.home, noNewProof)
		d.nodes.last().down = true
		if err := s.DeleteLink(ctx, d.l.ID, nil); err == nil || !strings.Contains(err.Error(), again(d.l.ID)) {
			t.Fatalf("remove = %v", err)
		}
		if d.hasLink(t) || !d.has(d.den) || len(d.removals(t)) != 0 {
			t.Fatalf("link there: %v, den there: %v, rows %v", d.hasLink(t), d.has(d.den), d.removals(t))
		}
	})
	t.Run("a restored file has the link of a proof", func(t *testing.T) {
		d := newLinkedDen(t)
		if err := markRemoved(ctx, d.home, d.l.ID, []string{d.den}); err != nil {
			t.Fatal(err)
		}
		startAt(t, d.home)
		if !d.has(d.den) || !d.hasLink(t) || len(d.removals(t)) != 0 {
			t.Fatalf("den there: %v, link there: %v, rows %v", d.has(d.den), d.hasLink(t), d.removals(t))
		}
	})
}

// The delete of the dens stops when config.json has the link again, or when nobody can read the file.
func TestRestoreDuringTheCleanup(t *testing.T) {
	for name, back := range map[string]func(saved []byte) []byte{
		"the link is back":    func(saved []byte) []byte { return saved },
		"a file with no JSON": func([]byte) []byte { return []byte("{") },
	} {
		t.Run(name, func(t *testing.T) {
			d := newLinkedDen(t)
			saved, err := os.ReadFile(configfile.Path(d.home))
			if err != nil {
				t.Fatal(err)
			}
			n := d.nodes.last()
			const second = "bbbbbbbbbbbb"
			n.dens[second] = d.l.ID
			if err := withStore(d.home, func(st *store.Store) error {
				return st.Insert(context.Background(), store.Record{Den: model.Den{ID: second, Name: second, Kind: model.KindShell}, LinkID: d.l.ID})
			}); err != nil {
				t.Fatal(err)
			}
			if err := RemoveLink(context.Background(), d.home, false, d.l.ID, nil); err != nil {
				t.Fatal(err)
			}
			n.onDelete = func() { os.WriteFile(configfile.Path(d.home), back(saved), 0o600) }
			startAt(t, d.home)
			if d.has(d.den) == d.has(second) {
				t.Fatalf("dens there: %v %v, want one", d.has(d.den), d.has(second))
			}
			if rows := d.removals(t); name == "the link is back" && len(rows) != 0 {
				t.Fatalf("rows %v", rows)
			}
		})
	}
}

// A den that cannot be deleted at the removal keeps the proof, and the next start deletes it.
func TestRemovalWaitsForTheRuntime(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, d linkedDen) {
		t.Helper()
		lost, err := LostLinks(ctx, d.home)
		if err != nil || len(lost) != 1 || !reflect.DeepEqual(lost[0], model.LostLink{ID: d.l.ID, Dens: 1, DenIDs: []string{d.den}, RemovedDens: 1}) || !d.has(d.den) {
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
		if err := s.DeleteLink(ctx, d.l.ID, nil); err != nil {
			t.Fatal(err)
		}
		s.Close()
		check(t, d)
	})
	t.Run("another engine", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		d.nodes.last().other = true
		if err := s.DeleteLink(ctx, d.l.ID, nil); err != nil {
			t.Fatal(err)
		}
		s.Close()
		check(t, d)
	})
	t.Run("the engine answers again", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		n := d.nodes.last()
		n.mu.Lock()
		n.down = true
		n.mu.Unlock()
		if err := s.DeleteLink(ctx, d.l.ID, nil); err != nil || !d.has(d.den) {
			t.Fatalf("delete of the link: %v, den there: %v", err, d.has(d.den))
		}
		n.back() // another engine, not the one of the den
		n.mu.Lock()
		n.down = false
		n.mu.Unlock()
		n.back()
		for end := time.Now().Add(10 * time.Second); d.has(d.den); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the den stays until the next start")
			}
		}
	})
	t.Run("runner off", func(t *testing.T) {
		d := newLinkedDen(t)
		cfg := Defaults(d.home)
		cfg.Listen, cfg.NoRunner = anyPort, true
		s := start(t, cfg)
		if err := s.DeleteLink(ctx, d.l.ID, nil); err != nil {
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
		if err := s.DeleteLink(ctx, d.l.ID, nil); err != nil {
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
		if err := RemoveLink(ctx, d.home, false, "nope", nil); err == nil || !strings.Contains(err.Error(), "no link") {
			t.Fatalf("remove of an unknown link = %v", err)
		}
		if lost, err := LostLinks(ctx, d.home); err != nil || len(lost) != 1 || !reflect.DeepEqual(lost[0], model.LostLink{ID: d.l.ID, Dens: 1, DenIDs: []string{d.den}}) {
			t.Fatalf("lost links %+v, %v", lost, err)
		}
		if err := RemoveLink(ctx, d.home, false, d.l.ID, nil); err != nil {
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
		if _, err := s.beginKnownRemoval(d.l.ID); err == nil || !d.has(d.den) {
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
	if err := s.DeleteLink(context.Background(), d.l.ID, nil); err != nil { // a removal that waits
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
	// A move that fails changes nothing: the removal still waits.
	n := d.nodes.last()
	n.moveErr = &runner.Error{Code: model.ErrConflict, Message: "a den runs"}
	if code, _ := move(d.l.ID, model.MoveDensRequest{To: d.other.ID}); code != 409 || !slices.Equal(d.removals(t), []string{d.den}) {
		t.Fatalf("a refused move = %d, rows %v", code, d.removals(t))
	}
	n.moveErr = nil
	if code, n := move(d.l.ID, model.MoveDensRequest{To: d.other.ID}); code != 200 || n != 1 {
		t.Fatalf("move = %d, %d dens", code, n)
	}
	s.Close()
	startAt(t, d.home)
	if lost, err := LostLinks(context.Background(), d.home); err != nil || len(lost) != 0 || !d.has(d.den) || len(d.removals(t)) != 0 {
		t.Fatalf("lost links %+v, %v, den there: %v, rows %v", lost, err, d.has(d.den), d.removals(t))
	}
}

// config.json lost the link while the server runs: a move first closes the tunnel of the link, with its streams.
func TestMoveClosesTheTunnel(t *testing.T) {
	ctx := context.Background()
	d := newLinkedDen(t)
	s := startAt(t, d.home)
	sess := d.relay.next()
	d.loseLink(t)
	if n, err := s.MoveLinkDens(ctx, d.l.ID, model.MoveDensRequest{Local: true}); err != nil || n != 1 {
		t.Fatalf("move = %d, %v", n, err)
	}
	if _, ok := s.tunnels.Status(d.l.ID); ok {
		t.Fatal("the tunnel of the lost link still runs")
	}
	waitFor(t, "the end of the tunnel", sess.IsClosed)

	if err := os.WriteFile(configfile.Path(d.home), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveLinkDens(ctx, d.other.ID, model.MoveDensRequest{Local: true}); err == nil {
		t.Fatal("a move with a config.json that nobody can read")
	}
}
