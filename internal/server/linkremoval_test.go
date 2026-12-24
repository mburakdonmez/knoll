package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// holdRelay makes the relay of link l wait in the removal of the node, until release or the end of the call.
// called gets a value for each call.
func (d linkedDen) holdRelay(t *testing.T) (called chan struct{}, release func()) {
	t.Helper()
	called = make(chan struct{}, 8)
	free, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	hold := func(r *http.Request) bool {
		called <- struct{}{}
		select {
		case <-free.Done():
			return true
		case <-r.Context().Done():
			return false
		}
	}
	d.relay.onDelete.Store(&hold)
	return called, stop
}

func wait[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// remove sends a DELETE to the local hub and gives its status, 0 without an answer.
func remove(ctx context.Context, s *Server, path string) <-chan int {
	status := make(chan int, 1)
	req, err := http.NewRequestWithContext(ctx, "DELETE", s.LocalURL()+"/api/v1/"+path, nil)
	if err != nil {
		panic(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.LocalToken())
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			status <- 0
			return
		}
		resp.Body.Close()
		status <- resp.StatusCode
	}()
	return status
}

// post calls the Node API as a tunnel of link does ("": as the local hub), also after the tunnel closed.
func post(s *Server, link, path string) (int, string) {
	h := http.Handler(http.HandlerFunc(s.serveNode))
	if link != "" {
		h = s.scoped(link)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", path, bytes.NewReader([]byte("{}"))))
	return w.Code, w.Body.String()
}

func (d linkedDen) count() int {
	n := d.nodes.last()
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.dens)
}

// refused checks that no new den can get link l, on each way in.
func (d linkedDen) refused(t *testing.T, s *Server, when string) {
	t.Helper()
	before := d.count()
	for name, c := range map[string][2]string{
		"create":                  {d.l.ID, "/api/v1/dens"},
		"import":                  {d.l.ID, "/api/v1/imports"},
		"clone from another node": {d.l.ID, "/api/v1/clones"},
		"clone through the link":  {d.l.ID, "/api/v1/dens/" + d.den + "/clone"},
		"clone by the local hub":  {"", "/api/v1/dens/" + d.den + "/clone"},
	} {
		if strings.Contains(c[1], d.den) && !d.has(d.den) {
			continue // no source
		}
		if code, body := post(s, c[0], c[1]); code != 409 || !strings.Contains(body, "this link is being removed") {
			t.Errorf("%s: %s = %d %s", when, name, code, body)
		}
	}
	if n := d.count(); n != before {
		t.Errorf("%s: %d new dens", when, n-before)
	}
}

// While the relay takes its time, no new den comes through the link, and nothing opens its tunnel again.
func TestNoNewDenDuringARemoval(t *testing.T) {
	for _, path := range []string{"links/", "profiles/p1"} {
		t.Run(path, func(t *testing.T) {
			d := newLinkedDen(t)
			s := startAt(t, d.home)
			sess := d.relay.next()
			called, release := d.holdRelay(t)
			if path == "links/" {
				path += d.l.ID
			}
			status := remove(context.Background(), s, path)
			wait(t, "the call to the relay", called)
			d.refused(t, s, "during the call")
			if !d.hasLink(t) || len(d.removals(t)) != 0 {
				t.Errorf("a kill now must change nothing: link there: %v, rows %v", d.hasLink(t), d.removals(t))
			}
			waitFor(t, "the end of the tunnel", sess.IsClosed)

			s.Links()
			s.mu.Lock()
			cfg := s.cfg
			s.mu.Unlock()
			cfg.NodeName = "renamed"
			if err := s.apply(cfg); err != nil { // starts the runner again
				t.Fatal(err)
			}
			if _, ok := s.tunnels.Status(d.l.ID); ok || d.nodes.count() < 3 {
				t.Errorf("the tunnel runs again: %v, runners %d", ok, d.nodes.count())
			}
			d.refused(t, s, "after a restart of the runner")
			if code, _ := post(s, d.other.ID, "/api/v1/dens"); code != 201 {
				t.Errorf("create through another link = %d", code)
			}
			release()
			if code := wait(t, "the removal", status); code != 204 {
				t.Fatalf("remove = %d", code)
			}
			if d.has(d.den) || d.count() != 1 || d.hasLink(t) || len(d.removals(t)) != 0 {
				t.Fatalf("den there: %v, dens %d, link there: %v, rows %v", d.has(d.den), d.count(), d.hasLink(t), d.removals(t))
			}
			d.refused(t, s, "after the removal")
		})
	}
}

// A create that started before the removal is refused at the gate, or the removal sees its den.
func TestCreateBeforeARemoval(t *testing.T) {
	hook := func(d linkedDen, set func(*fakeNode, func())) (entered chan struct{}, release func()) {
		entered = make(chan struct{}, 1)
		free, stop := context.WithCancel(context.Background())
		n := d.nodes.last()
		n.mu.Lock()
		defer n.mu.Unlock()
		set(n, func() { entered <- struct{}{}; <-free.Done() })
		return entered, stop
	}
	create := func(d linkedDen, s *Server) <-chan int {
		status := make(chan int, 1)
		go func() { code, _ := post(s, d.l.ID, "/api/v1/dens"); status <- code }()
		return status
	}
	t.Run("before its record is stored", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		entered, goOn := hook(d, func(n *fakeNode, f func()) { n.onCreate = f })
		defer goOn()
		created := create(d, s)
		wait(t, "the create", entered)
		called, release := d.holdRelay(t)
		status := remove(context.Background(), s, "links/"+d.l.ID+"?dens="+d.den)
		wait(t, "the call to the relay", called)
		goOn()
		if code := wait(t, "the create", created); code != 409 {
			t.Errorf("create = %d", code)
		}
		release()
		if code := wait(t, "the removal", status); code != 204 || d.count() != 0 {
			t.Fatalf("remove = %d, dens %d", code, d.count())
		}
	})
	t.Run("while its record is stored", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		entered, goOn := hook(d, func(n *fakeNode, f func()) { n.onInsert = f })
		defer goOn()
		created := create(d, s)
		wait(t, "the create", entered)
		status := remove(context.Background(), s, "links/"+d.l.ID+"?dens="+d.den)
		goOn()
		if code := wait(t, "the create", created); code != 201 {
			t.Errorf("create = %d", code)
		}
		if code := wait(t, "the removal", status); code != 409 || d.count() != 2 || !d.hasLink(t) {
			t.Fatalf("remove = %d, dens %d, link there: %v", code, d.count(), d.hasLink(t))
		}
	})
}

// A relay that does not answer delays the removal only up to the limit.
func TestRemovalWithoutAnAnswerOfTheRelay(t *testing.T) {
	old := unregisterTimeout
	unregisterTimeout = time.Second
	t.Cleanup(func() { unregisterTimeout = old })
	d := newLinkedDen(t)
	s := startAt(t, d.home)
	called, _ := d.holdRelay(t)
	status := remove(context.Background(), s, "links/"+d.l.ID)
	wait(t, "the call to the relay", called)
	d.refused(t, s, "during the call")
	if code := wait(t, "the removal", status); code != 204 || d.hasLink(t) || d.count() != 0 {
		t.Fatalf("remove = %d, link there: %v, dens %d", code, d.hasLink(t), d.count())
	}
}

func TestTwoRemovalsAtTheSameTime(t *testing.T) {
	both := func(t *testing.T, a, b <-chan int) []int {
		t.Helper()
		got := []int{wait(t, "a removal", a), wait(t, "the other removal", b)}
		slices.Sort(got)
		return got
	}
	t.Run("one does the work", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		called, release := d.holdRelay(t)
		a := remove(context.Background(), s, "links/"+d.l.ID)
		b := remove(context.Background(), s, "links/"+d.l.ID)
		wait(t, "the call to the relay", called)
		d.refused(t, s, "during the call")
		release()
		// 204: the second one came while the dens still went, and waited for them. 404: it came later.
		if got := both(t, a, b); got[0] != 204 || got[1] != 204 && got[1] != 404 {
			t.Fatalf("removals = %v", got)
		}
		if n := len(d.relay.deletedNodes()); n != 1 || d.count() != 0 {
			t.Fatalf("%d calls to the relay, dens %d", n, d.count())
		}
		d.refused(t, s, "after both")
	})
	t.Run("the first one fails", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		lock := configfile.Path(d.home) + ".lock"
		var calls atomic.Int32
		f := func(*http.Request) bool { // the removals call one after the other
			if calls.Add(1) == 1 {
				os.Remove(lock)
				os.Mkdir(lock, 0o700)
			} else {
				os.Remove(lock)
			}
			return false
		}
		d.relay.onDelete.Store(&f)
		a := remove(context.Background(), s, "links/"+d.l.ID)
		b := remove(context.Background(), s, "links/"+d.l.ID)
		if got := both(t, a, b); !slices.Equal(got, []int{204, 500}) || d.count() != 0 || d.hasLink(t) {
			t.Fatalf("removals = %v, dens %d, link there: %v", got, d.count(), d.hasLink(t))
		}
	})
}

// A stop of Knoll during the call to the relay is not an answer of the relay: the link and its dens stay.
func TestStopDuringARemoval(t *testing.T) {
	d := newLinkedDen(t)
	s := startAt(t, d.home)
	called, _ := d.holdRelay(t)
	status := remove(context.Background(), s, "links/"+d.l.ID)
	wait(t, "the call to the relay", called)
	s.Close()
	if code := wait(t, "the removal", status); code != 503 {
		t.Errorf("remove = %d: Close did not end the call to the relay", code)
	}
	if !d.hasLink(t) || len(d.removals(t)) != 0 || !d.has(d.den) {
		t.Fatalf("link there: %v, rows %v, den there: %v", d.hasLink(t), d.removals(t), d.has(d.den))
	}
	s = startAt(t, d.home)
	if !d.has(d.den) {
		t.Fatal("the next start deleted the den")
	}
	if code, _ := post(s, d.l.ID, "/api/v1/dens"); code != 201 {
		t.Fatalf("create after the next start = %d", code)
	}
	d.relay.onDelete.Store(nil)
	if code := wait(t, "the second removal", remove(context.Background(), s, "links/"+d.l.ID)); code != 204 || d.count() != 0 {
		t.Fatalf("remove again = %d, dens %d", code, d.count())
	}
}

// A client that leaves does not stop the removal in the middle.
func TestRemovalGoesOnWithoutItsCaller(t *testing.T) {
	d := newLinkedDen(t)
	s := startAt(t, d.home)
	called, release := d.holdRelay(t)
	ctx, leave := context.WithCancel(context.Background())
	status := remove(ctx, s, "profiles/p1")
	wait(t, "the call to the relay", called)
	leave()
	wait(t, "the end of the client", status)
	d.refused(t, s, "after the client left")
	release()
	logouts := func() int { d.relay.mu.Lock(); defer d.relay.mu.Unlock(); return d.relay.logouts }
	waitFor(t, "the end of the session", func() bool { return logouts() == 1 })
	if len(d.relay.deletedNodes()) != 1 || d.hasLink(t) || d.has(d.den) {
		t.Fatalf("calls to the relay %v, link there: %v, den there: %v", d.relay.deletedNodes(), d.hasLink(t), d.has(d.den))
	}
}

// A den that the caller did not count stops the removal before it changes anything.
func TestRemovalWithDensThatNobodyCounted(t *testing.T) {
	for _, path := range []string{"links/", "profiles/p1"} {
		t.Run(path, func(t *testing.T) {
			d := newLinkedDen(t)
			s := startAt(t, d.home)
			sess := d.relay.next()
			if path == "links/" {
				path += d.l.ID
			}
			for _, c := range []struct {
				err  error
				want string
			}{
				{s.DeleteLink(context.Background(), d.l.ID, []string{}), "`knoll link rm " + d.l.ID + " --yes`"},
				{s.DeleteProfileLinks(context.Background(), "p1", []string{}), "`knoll profile rm p1 --yes`"},
			} {
				if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
					t.Errorf("the refusal has no way out %s: %v", c.want, c.err)
				}
			}
			for _, counted := range []string{"", "aaaaaaaaaaaa"} {
				if code := wait(t, "the removal", remove(context.Background(), s, path+"?dens="+counted)); code != 409 {
					t.Fatalf("remove with dens=%s = %d", counted, code)
				}
			}
			if !d.hasLink(t) || len(d.removals(t)) != 0 || len(d.relay.deletedNodes()) != 0 || d.relay.logouts != 0 || sess.IsClosed() {
				t.Fatalf("link there: %v, rows %v, calls to the relay %v, logouts %d, tunnel closed: %v",
					d.hasLink(t), d.removals(t), d.relay.deletedNodes(), d.relay.logouts, sess.IsClosed())
			}
			var b model.Den
			if code := call(t, sess, "POST", "/api/v1/dens", &b); code != 201 {
				t.Fatalf("create through the tunnel = %d", code)
			}
			// A counted den that is gone is no error.
			if code := wait(t, "the removal", remove(context.Background(), s, path+"?dens="+d.den+",aaaaaaaaaaaa,"+b.ID)); code != 204 || d.count() != 0 {
				t.Fatalf("remove = %d, dens %d", code, d.count())
			}
		})
	}
	t.Run("a lost link", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		d.loseLink(t)
		s.Links()
		clone := "/api/v1/dens/" + d.den + "/clone"
		if code, _ := post(s, "", clone); code != 201 {
			t.Fatalf("local clone of a den of a lost link = %d", code)
		}
		if code := wait(t, "the removal", remove(context.Background(), s, "links/"+d.l.ID+"?dens="+d.den)); code != 409 || d.count() != 2 {
			t.Fatalf("remove = %d, dens %d", code, d.count())
		}
		if code, _ := post(s, "", clone); code != 201 {
			t.Fatalf("local clone after a refused removal = %d", code)
		}
	})
}

// A removal that cannot save config.json opens the gate and the tunnel again.
func TestFailedRemovalOpensTheLink(t *testing.T) {
	d := newLinkedDen(t)
	s := startAt(t, d.home)
	d.relay.next()
	f := func(*http.Request) bool { return false }
	d.relay.onDelete.Store(&f)
	lock := configfile.Path(d.home) + ".lock"
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	code := wait(t, "the removal", remove(context.Background(), s, "links/"+d.l.ID))
	os.Remove(lock)
	if code != 500 || !d.has(d.den) || !d.hasLink(t) {
		t.Fatalf("remove = %d, den there: %v, link there: %v", code, d.has(d.den), d.hasLink(t))
	}
	if code := call(t, d.relay.next(), "POST", "/api/v1/dens", nil); code != 201 {
		t.Fatalf("create through the new tunnel = %d", code)
	}
}

// The dens of a removed link can wait for the next start. No new den joins them in this process, and the start
// deletes no other den. A link that comes back takes dens again.
func TestGateOfARemovalThatWaits(t *testing.T) {
	waiting := func(t *testing.T) (linkedDen, *Server, []byte) {
		t.Helper()
		d := newLinkedDen(t)
		saved, err := os.ReadFile(configfile.Path(d.home))
		if err != nil {
			t.Fatal(err)
		}
		s := startAt(t, d.home)
		d.nodes.last().down = true
		if code := wait(t, "the removal", remove(context.Background(), s, "links/"+d.l.ID)); code != 204 || !d.has(d.den) {
			t.Fatalf("remove = %d, den there: %v", code, d.has(d.den))
		}
		d.refused(t, s, "after the removal")
		return d, s, saved
	}
	t.Run("a clone after the next start", func(t *testing.T) {
		d, s, _ := waiting(t)
		s.Close()
		start := startNode
		startNode = func(ctx context.Context, cfg NodeConfig) (http.Handler, io.Closer, error) {
			h, c, err := start(ctx, cfg)
			h.(*fakeNode).down = true // the runtime still does not run
			return h, c, err
		}
		s = startAt(t, d.home)
		startNode = start
		if !d.has(d.den) || len(d.removals(t)) != 1 {
			t.Fatalf("den there: %v, proofs %v", d.has(d.den), d.removals(t))
		}
		if code, body := post(s, "", "/api/v1/dens/"+d.den+"/clone"); code != 201 {
			t.Fatalf("clone = %d %s", code, body)
		}
		s.Close()
		startAt(t, d.home)
		d.lost(t, 1)
	})
	t.Run("a refused second removal", func(t *testing.T) {
		d, s, _ := waiting(t)
		if code := wait(t, "the removal", remove(context.Background(), s, "links/"+d.l.ID+"?dens=")); code != 409 {
			t.Fatalf("remove = %d", code)
		}
		d.refused(t, s, "after the refusal")
	})
	t.Run("the link is back", func(t *testing.T) {
		d, s, saved := waiting(t)
		if err := os.WriteFile(configfile.Path(d.home), saved, 0o600); err != nil {
			t.Fatal(err)
		}
		s.Links()
		if code, _ := post(s, d.l.ID, "/api/v1/dens"); code != 201 {
			t.Fatalf("create = %d", code)
		}
	})
	t.Run("the dens moved", func(t *testing.T) {
		d, s, _ := waiting(t)
		if _, err := s.MoveLinkDens(context.Background(), d.l.ID, model.MoveDensRequest{To: d.other.ID}); err != nil {
			t.Fatal(err)
		}
		if code, _ := post(s, d.l.ID, "/api/v1/dens"); code != 409 {
			t.Errorf("create through the removed link = %d", code)
		}
		if code, _ := post(s, "", "/api/v1/dens/"+d.den+"/clone"); code != 201 {
			t.Errorf("clone of a moved den = %d", code)
		}
	})
}

// lost checks that the removed den is gone, and that the other dens of link l stay as a lost link.
func (d linkedDen) lost(t *testing.T, dens int) {
	t.Helper()
	lost, err := LostLinks(context.Background(), d.home)
	if err != nil || len(lost) != 1 || lost[0].Dens != dens || lost[0].RemovedDens != 0 || d.has(d.den) || d.count() != dens {
		t.Fatalf("lost links %+v, %v, removed den there: %v, %d dens; want a lost link with %d", lost, err, d.has(d.den), d.count(), dens)
	}
}

// Without a server, the removal names its dens before the call to the relay. A den that comes later stays.
func TestRemovalWithoutAServer(t *testing.T) {
	ctx := context.Background()
	t.Run("a server starts during it", func(t *testing.T) {
		d := newLinkedDen(t)
		called, release := d.holdRelay(t)
		done := make(chan error, 1)
		go func() { done <- RemoveLink(ctx, d.home, false, d.l.ID, []string{d.den}) }()
		wait(t, "the call to the relay", called)
		s := startAt(t, d.home)
		if code, _ := post(s, d.l.ID, "/api/v1/dens"); code != 201 {
			t.Fatalf("create during the removal = %d", code)
		}
		release()
		if err := wait(t, "the removal", done); err != nil {
			t.Fatal(err)
		}
		if code, _ := post(s, d.l.ID, "/api/v1/dens"); code != 201 {
			t.Fatalf("create before the server reads the links = %d", code)
		}
		s.Links()
		if code, _ := post(s, "", "/api/v1/dens/"+d.den+"/clone"); code != 201 {
			t.Fatalf("clone of the removed den = %d", code)
		}
		s.Close()
		startAt(t, d.home)
		d.lost(t, 3)
	})
	t.Run("a den that nobody counted", func(t *testing.T) {
		d := newLinkedDen(t)
		if err := RemoveLink(ctx, d.home, false, d.l.ID, []string{}); err == nil || !strings.Contains(err.Error(), "`knoll link rm "+d.l.ID+" --yes`") {
			t.Fatalf("remove = %v", err)
		}
		if !d.hasLink(t) || len(d.removals(t)) != 0 || len(d.relay.deletedNodes()) != 0 {
			t.Fatalf("link there: %v, proofs %v, calls to the relay %v", d.hasLink(t), d.removals(t), d.relay.deletedNodes())
		}
	})
	t.Run("a second removal", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		d.nodes.last().down = true
		if err := s.DeleteLink(ctx, d.l.ID, nil); err != nil {
			t.Fatal(err)
		}
		s.Close()
		if err := RemoveLink(ctx, d.home, false, d.l.ID, nil); err == nil || !strings.Contains(err.Error(), "already removed") {
			t.Fatalf("remove again = %v", err)
		}
		const second = "bbbbbbbbbbbb"
		d.nodes.last().dens[second] = d.l.ID
		if err := withStore(d.home, func(st *store.Store) error {
			return st.Insert(ctx, store.Record{Den: model.Den{ID: second, Name: second, Kind: model.KindShell}, LinkID: d.l.ID})
		}); err != nil {
			t.Fatal(err)
		}
		if err := RemoveLink(ctx, d.home, false, d.l.ID, nil); err != nil || len(d.removals(t)) != 2 {
			t.Fatalf("remove with a new den = %v, proofs %v", err, d.removals(t))
		}
		startAt(t, d.home)
		if d.count() != 0 {
			t.Fatalf("%d dens stay", d.count())
		}
	})
	// A build before the release wrote a row that named no den.
	t.Run("a row without dens", func(t *testing.T) {
		d := newLinkedDen(t)
		d.loseLink(t)
		const table = `CREATE TABLE removed_links (link_id TEXT PRIMARY KEY, removed_at TEXT NOT NULL);`
		execDB(t, d.home, `ALTER TABLE dens DROP COLUMN link_removed;`+table+`INSERT INTO removed_links VALUES ('`+d.l.ID+`', '2026-01-01T00:00:00Z')`)
		if err := withStore(d.home, func(*store.Store) error { return nil }); err != nil { // as the runner does at its start
			t.Fatal(err)
		}
		startAt(t, d.home)
		if lost, err := LostLinks(ctx, d.home); err != nil || len(lost) != 1 || lost[0].RemovedDens != 0 || !d.has(d.den) {
			t.Fatalf("lost links %+v, %v, den there: %v", lost, err, d.has(d.den))
		}
		execDB(t, d.home, table) // fails when the old table is still there
	})
}

// A link change of a relay caller does not queue. A removal by the user goes on after the change that runs, also
// when its client left in the meantime.
func TestRemovalAfterALinkChangeThroughTheRelay(t *testing.T) {
	d := newLinkedDen(t)
	s := startAt(t, d.home)
	called := make(chan struct{}, 8)
	free, release := context.WithCancel(context.Background())
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called <- struct{}{}; <-free.Done() }))
	t.Cleanup(func() { release(); slow.Close() })
	through := func(method, path string) <-chan int {
		status := make(chan int, 1)
		body, _ := json.Marshal(model.LinkRequest{RelayURL: slow.URL, Code: "CODE"})
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("X-Knoll-User", "u-s1")
		go func() { w := httptest.NewRecorder(); s.scoped(d.l.ID).ServeHTTP(w, r); status <- w.Code }()
		return status
	}
	first := through("POST", "/api/v1/links")
	wait(t, "the call to the other relay", called)
	for _, c := range [][2]string{{"POST", "/api/v1/links"}, {"DELETE", "/api/v1/links/" + d.l.ID}} {
		if code := wait(t, "a second change", through(c[0], c[1])); code != 409 {
			t.Fatalf("%s %s during another change = %d", c[0], c[1], code)
		}
	}
	ctx, leave := context.WithCancel(context.Background())
	leave()
	removed := make(chan error, 1)
	go func() { removed <- s.DeleteLink(ctx, d.l.ID, []string{d.den}) }()
	release()
	if err := wait(t, "the removal", removed); err != nil || d.hasLink(t) || d.count() != 0 {
		t.Fatalf("remove = %v, link there: %v, dens %d", err, d.hasLink(t), d.count())
	}
	wait(t, "the first change", first)
}

// The removal of a profile compares all its links and closes all their gates before the first call to a relay.
func TestRemovalOfAProfileWithTwoLinks(t *testing.T) {
	d := newLinkedDen(t)
	if err := UpdateFileConfig(d.home, func(fc *FileConfig) error {
		for i := range fc.Links {
			fc.Links[i].Profile = "p1"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s := startAt(t, d.home)
	if code, _ := post(s, d.other.ID, "/api/v1/dens"); code != 201 {
		t.Fatalf("create = %d", code)
	}
	if code := wait(t, "the removal", remove(context.Background(), s, "profiles/p1?dens="+d.den)); code != 409 || len(d.relay.deletedNodes()) != 0 || d.count() != 2 {
		t.Fatalf("remove = %d, calls %v, dens %d", code, d.relay.deletedNodes(), d.count())
	}
	called, release := d.holdRelay(t)
	status := remove(context.Background(), s, "profiles/p1")
	wait(t, "the call to the relay", called)
	for _, l := range []model.NodeLink{d.l, d.other} {
		if code, _ := post(s, l.ID, "/api/v1/dens"); code != 409 {
			t.Errorf("create through %s = %d", l.ID, code)
		}
	}
	release()
	if code := wait(t, "the removal", status); code != 204 || d.count() != 0 {
		t.Fatalf("remove = %d, dens %d", code, d.count())
	}
}

func TestRemovalCommandNamesOnlyPlainProfiles(t *testing.T) {
	for name, want := range map[string]string{"ann@relay.example.com": "ann@relay.example.com", "a$(b)": "<profile>", "-a": "<profile>", "a;b": "<profile>"} {
		if got := rmProfileYes(name); got != "knoll profile rm "+want+" --yes" {
			t.Errorf("%q: %s", name, got)
		}
	}
}

// A user of the relay who stops sharing gets the answer before the tunnel closes, and the same gate.
func TestRemovalThroughTheLink(t *testing.T) {
	d := newLinkedDen(t)
	s := startAt(t, d.home)
	sess := d.relay.next()
	called, release := d.holdRelay(t)
	if code := callAs(t, sess, "DELETE", "/api/v1/links/"+d.l.ID, map[string]string{"X-Knoll-User": "u-s1"}, nil, nil); code != 204 {
		t.Fatalf("remove = %d", code)
	}
	wait(t, "the call to the relay", called)
	d.refused(t, s, "during the call")
	release()
	waitFor(t, "the end of the removal", func() bool { return !d.has(d.den) })
}

// The answer to a removal of the link of the request does not go out: the relay takes no more bytes of the stream,
// or it does not send the body that it announced. The removal goes on, and the links can change again.
func TestRemovalThroughTheLinkWithoutAnAnswer(t *testing.T) {
	old := answerTimeout
	answerTimeout = time.Second
	t.Cleanup(func() { answerTimeout = old })
	const headers = " HTTP/1.1\r\nHost: node\r\nX-Knoll-User: u-s1\r\n"
	for _, c := range []struct {
		name string
		raw  func(*testing.T, *yamux.Session, string) string
	}{
		{"the window of the stream is full", func(t *testing.T, sess *yamux.Session, del string) string {
			return fillWindow(t, sess, headers) + del + "\r\n"
		}},
		{"the body does not come", func(_ *testing.T, _ *yamux.Session, del string) string {
			return del + "Content-Length: 1\r\n\r\n"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newLinkedDen(t)
			s := startAt(t, d.home)
			sess := d.relay.next()
			raw := c.raw(t, sess, "DELETE /api/v1/links/"+d.l.ID+headers)
			stream, err := sess.Open()
			if err != nil {
				t.Fatal(err)
			}
			begin := time.Now()
			go io.WriteString(stream, raw)
			waitFor(t, "the removal through the link", func() bool { return !d.hasLink(t) && !d.has(d.den) })
			if took := time.Since(begin); took < answerTimeout {
				t.Fatalf("the removal ended after %s, so the answer went out", took)
			}
			if !sess.IsClosed() {
				t.Error("the tunnel is open")
			}
			if code := wait(t, "the removal of another link by the user", remove(context.Background(), s, "links/"+d.other.ID)); code != 204 {
				t.Fatalf("remove of another link = %d", code)
			}
		})
	}
}

// fillWindow gives requests whose answers leave no room for one more answer in the send window of a stream.
func fillWindow(t *testing.T, sess *yamux.Session, headers string) string {
	t.Helper()
	size := func(req string) int {
		stream, err := sess.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		if _, err := io.WriteString(stream, req); err != nil {
			t.Fatal(err)
		}
		method, _, _ := strings.Cut(req, " ")
		counted := &countingReader{r: stream}
		resp, err := http.ReadResponse(bufio.NewReader(counted), &http.Request{Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		return counted.n
	}
	get, head := "GET /api/v1/links/x"+headers+"\r\n", "HEAD /api/v1/links/x"+headers+"\r\n"
	getSize, headSize := size(get), size(head)
	window := int(tunnel.YamuxConfig(slog.New(slog.DiscardHandler)).MaxStreamWindowSize)
	for heads := range getSize {
		if left := window - heads*headSize; left%getSize < len("HTTP/1.1 204 No Content\r\n") {
			return strings.Repeat(get, left/getSize) + strings.Repeat(head, heads)
		}
	}
	t.Fatalf("answers of %d and %d bytes do not fill the window", getSize, headSize)
	return ""
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// The answer to a removal of another link of the owner goes out after the lock of link changes is free.
func TestAnswerAfterTheLock(t *testing.T) {
	d := newLinkedDen(t)
	if err := UpdateFileConfig(d.home, func(fc *FileConfig) error {
		for _, l := range fc.Links {
			if l.ID == d.l.ID {
				l.ID = "sibling"
				fc.Links = append(fc.Links, l)
				break
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s := startAt(t, d.home)
	r := httptest.NewRequest("DELETE", "/api/v1/links/sibling", nil)
	r.Header.Set("X-Knoll-User", "u-s1")
	locked := false
	w := &answerHook{httptest.NewRecorder(), func() {
		if locked = !s.linkMu.TryLock(); !locked {
			s.linkMu.Unlock()
		}
	}}
	s.scoped(d.l.ID).ServeHTTP(w, r)
	if w.Code != 204 || locked {
		t.Fatalf("remove = %d %s, lock held during the answer: %v", w.Code, w.Body, locked)
	}
}

// answerHook runs hook when the answer starts.
type answerHook struct {
	*httptest.ResponseRecorder
	hook func()
}

func (w *answerHook) WriteHeader(code int) {
	w.hook()
	w.ResponseRecorder.WriteHeader(code)
}

// The removal of the link of the request starts before its answer: no den can come while the answer goes out. A
// removal that then fails or stops gives the link back.
func TestNoNewDenDuringTheAnswer(t *testing.T) {
	for _, c := range []struct {
		name   string
		during func(*testing.T, linkedDen, *Server)
		stays  bool
	}{
		{"the removal goes on", func(*testing.T, linkedDen, *Server) {}, false},
		{"config.json cannot be written", func(t *testing.T, d linkedDen, _ *Server) {
			lock := configfile.Path(d.home) + ".lock"
			if err := errors.Join(os.Remove(lock), os.Mkdir(lock, 0o700)); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"Knoll stops", func(_ *testing.T, _ linkedDen, s *Server) { s.Close() }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newLinkedDen(t)
			s := startAt(t, d.home)
			r := httptest.NewRequest("DELETE", "/api/v1/links/"+d.l.ID, nil)
			r.Header.Set("X-Knoll-User", "u-s1")
			w := &answerHook{httptest.NewRecorder(), func() {
				d.refused(t, s, "while the answer goes out")
				c.during(t, d, s)
			}}
			s.scoped(d.l.ID).ServeHTTP(w, r)
			if w.Code != 204 {
				t.Fatalf("remove = %d %s", w.Code, w.Body)
			}
			if !c.stays {
				waitFor(t, "the end of the removal", func() bool { return !d.hasLink(t) && !d.has(d.den) })
				d.refused(t, s, "after the removal")
				return
			}
			func() { s.linkMu.Lock(); defer s.linkMu.Unlock() }() // the removal has it until its end
			if !d.hasLink(t) || !d.has(d.den) || len(d.removals(t)) != 0 {
				t.Fatalf("link there: %v, den there: %v, marks %v", d.hasLink(t), d.has(d.den), d.removals(t))
			}
			os.Remove(configfile.Path(d.home) + ".lock")
			if s.isClosed() {
				s = startAt(t, d.home)
			}
			if code, body := post(s, d.l.ID, "/api/v1/dens"); code != 201 {
				t.Fatalf("create after it = %d %s", code, body)
			}
		})
	}
}

func (s *Server) isClosed() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.closed }

// hangDeletes makes the engine hang in each delete of a den, until release. entered gets a value for each delete.
func (d linkedDen) hangDeletes(t *testing.T) (entered chan struct{}, release func()) {
	t.Helper()
	entered = make(chan struct{}, 8)
	free, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	n := d.nodes.last()
	n.mu.Lock()
	n.onDelete = func() { entered <- struct{}{}; <-free.Done() }
	n.mu.Unlock()
	return entered, stop
}

// An engine that hangs in the delete of a den stops no other change of the links.
func TestLinkChangesDuringTheDeletes(t *testing.T) {
	ctx := context.Background()
	t.Run("of a link", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		entered, release := d.hangDeletes(t)
		first := remove(ctx, s, "links/"+d.l.ID)
		wait(t, "the first delete", entered)
		if code := wait(t, "the removal of another link", remove(ctx, s, "links/"+d.other.ID)); code != 204 {
			t.Fatalf("remove of another link = %d", code)
		}
		d.refused(t, s, "during the delete")
		if _, err := s.MoveLinkDens(ctx, d.l.ID, model.MoveDensRequest{Local: true}); err == nil || !strings.Contains(err.Error(), "is busy") {
			t.Fatalf("move during the delete = %v", err)
		}
		l, err := s.CreateLink(ctx, model.LinkRequest{Profile: "p1"})
		if err != nil || l.ID == d.l.ID {
			t.Fatalf("new link to the same team = %+v, %v", l, err)
		}
		if code, body := post(s, l.ID, "/api/v1/dens"); code != 201 {
			t.Fatalf("create through the new link = %d %s", code, body)
		}
		again := make(chan struct{}, 8)
		n := d.nodes.last()
		n.mu.Lock()
		n.beforeDelete = func() { again <- struct{}{} }
		n.mu.Unlock()
		second := remove(ctx, s, "links/"+d.l.ID)
		wait(t, "the delete of the second removal", again)
		release()
		if a, b := wait(t, "the first removal", first), wait(t, "the second removal", second); a != 204 || b != 204 {
			t.Fatalf("removals = %d, %d", a, b)
		}
		if lost, err := LostLinks(ctx, d.home); err != nil || len(lost) != 0 || d.has(d.den) || d.count() != 1 {
			t.Fatalf("lost links %+v, %v, dens %d", lost, err, d.count())
		}
	})
	t.Run("of a profile", func(t *testing.T) {
		d := newLinkedDen(t)
		if err := UpdateFileConfig(d.home, func(fc *FileConfig) error {
			for i := range fc.Links {
				fc.Links[i].Profile = "p1"
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		s := startAt(t, d.home)
		entered, release := d.hangDeletes(t)
		status := remove(ctx, s, "profiles/p1")
		wait(t, "the first delete", entered)
		if fc, err := ReadFileConfig(d.home); err != nil || len(fc.Links) != 0 {
			t.Errorf("links during the delete: %+v, %v", fc.Links, err)
		}
		release()
		if code := wait(t, "the removal", status); code != 204 || d.count() != 0 {
			t.Fatalf("remove = %d, dens %d", code, d.count())
		}
	})
	t.Run("at the start", func(t *testing.T) {
		d := newLinkedDen(t)
		if err := RemoveLink(ctx, d.home, false, d.l.ID, nil); err != nil {
			t.Fatal(err)
		}
		entered, release := d.hangDeletes(t)
		cfg := Defaults(d.home)
		cfg.Listen = anyPort
		s := start(t, cfg)
		wait(t, "the first delete", entered)
		if code := wait(t, "the removal of another link", remove(ctx, s, "links/"+d.other.ID)); code != 204 {
			t.Fatalf("remove of another link = %d", code)
		}
		release()
		s.waitForCleanup()
		if d.has(d.den) {
			t.Fatal("the start kept the den of a removed link")
		}
	})
	t.Run("a stop of Knoll", func(t *testing.T) {
		d := newLinkedDen(t)
		s := startAt(t, d.home)
		entered, release := d.hangDeletes(t)
		removed := make(chan error, 1)
		go func() { removed <- s.DeleteLink(ctx, d.l.ID, nil) }()
		wait(t, "the first delete", entered)
		closed := make(chan error, 1)
		go func() { closed <- s.Close() }()
		wait(t, "the stop", closed)
		release()
		if err := wait(t, "the removal", removed); err == nil || !d.has(d.den) || len(d.removals(t)) != 1 {
			t.Fatalf("remove = %v, den there: %v, marks %v", err, d.has(d.den), d.removals(t))
		}
		startAt(t, d.home)
		if d.has(d.den) {
			t.Fatal("the next start kept the den")
		}
	})
}

// A den that moved before its delete stays, also when the removal has no proof in knoll.db.
func TestMoveBeforeTheDelete(t *testing.T) {
	ctx := context.Background()
	for _, proof := range []bool{true, false} {
		t.Run(fmt.Sprintf("proof %v", proof), func(t *testing.T) {
			d := newLinkedDen(t)
			s := startAt(t, d.home)
			if !proof {
				execDB(t, d.home, noNewProof)
			}
			entered := make(chan struct{}, 8)
			free, release := context.WithCancel(ctx)
			t.Cleanup(release)
			n := d.nodes.last()
			n.mu.Lock()
			n.beforeDelete = func() { entered <- struct{}{}; <-free.Done() }
			n.mu.Unlock()
			removed, moved := make(chan error, 1), make(chan error, 1)
			go func() { removed <- s.DeleteLink(ctx, d.l.ID, nil) }()
			wait(t, "the delete", entered)
			go func() {
				_, err := s.MoveLinkDens(ctx, d.l.ID, model.MoveDensRequest{Local: true})
				moved <- err
			}()
			if err := wait(t, "the move", moved); err != nil {
				t.Fatal(err)
			}
			release()
			if err := wait(t, "the removal", removed); err != nil {
				t.Fatal(err)
			}
			if !d.has(d.den) || denLink(t, d.home, d.den) != "" || len(d.removals(t)) != 0 {
				t.Fatalf("den there: %v, link %q, marks %v", d.has(d.den), denLink(t, d.home, d.den), d.removals(t))
			}
		})
	}
}
