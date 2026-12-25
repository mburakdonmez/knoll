package forward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

const denPort = 8000 // the port of the tests

// has reports whether the node has the den port.
func (n *fakeNode) has() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	_, ok := n.ports[denPort]
	return ok
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no: " + what)
		}
	}
}

func wantGone(t *testing.T, n *fakeNode) {
	t.Helper()
	eventually(t, "the port goes", func() bool { return !n.has() })
}

func wantPort(t *testing.T, n *fakeNode, why string) {
	t.Helper()
	if !n.has() {
		t.Fatal("the port is gone: " + why)
	}
}

// looked waits until the poll loop looked some times at the added ports.
func (n *fakeNode) looked(t *testing.T) {
	t.Helper()
	count := func() int { n.mu.Lock(); defer n.mu.Unlock(); return n.looks }
	from := count()
	eventually(t, "the loop looks at the port", func() bool { return count() >= from+3 })
}

func create(t *testing.T, m *Manager, req model.ForwardRequest) model.Forward {
	t.Helper()
	if req.Node == "" {
		req.Node = "n1"
	}
	req.Den, req.RemotePort = "b1", denPort
	if req.LocalPort == 0 {
		req.LocalPort = freePort(t)
	}
	f, err := m.Create(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func remove(t *testing.T, m *Manager, f model.Forward) {
	t.Helper()
	if err := m.Remove(t.Context(), f.ID); err != nil {
		t.Fatal(err)
	}
}

// savedPorts reads the added den ports in the forwards.json of home.
func savedPorts(t *testing.T, home string) []addedPort {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, FileName))
	if err != nil {
		t.Fatal(err)
	}
	var sf struct {
		Ports []addedPort `json:"ports"`
	}
	if err := json.Unmarshal(data, &sf); err != nil {
		t.Fatal(err)
	}
	return sf.Ports
}

func TestAddedPortGoesAfterHubRestart(t *testing.T) {
	const pid = 4242
	for name, tc := range map[string]struct {
		owner   int
		killHub bool
		then    func(t *testing.T, m *Manager, n *fakeNode, a *alivePIDs)
	}{
		"the command makes its forward again and ends": {pid, false, func(t *testing.T, m *Manager, n *fakeNode, a *alivePIDs) {
			f := create(t, m, model.ForwardRequest{OwnerPID: pid})
			wantPort(t, n, "the command uses it again")
			remove(t, m, f)
			if n.has() {
				t.Fatal("the end of the command must remove the port at once")
			}
		}},
		"the command was killed": {pid, true, func(t *testing.T, _ *Manager, n *fakeNode, a *alivePIDs) {
			a.set(pid, false)
			wantGone(t, n)
		}},
		"the command still tries, then it ends": {pid, false, func(t *testing.T, m *Manager, n *fakeNode, a *alivePIDs) {
			asked := func() int { a.mu.Lock(); defer a.mu.Unlock(); return a.asked }
			from := asked()
			eventually(t, "the loop asks for the command", func() bool { return asked() >= from+5 })
			wantPort(t, n, "the command can come back")
			a.set(pid, false)
			wantGone(t, n)
		}},
		"no process": {0, false, func(t *testing.T, _ *Manager, n *fakeNode, _ *alivePIDs) { wantGone(t, n) }},
	} {
		t.Run(name, func(t *testing.T) {
			home, n, a := t.TempDir(), newFakeNode(t), &alivePIDs{pids: map[int]bool{pid: true}}
			m := newManager(t, home, n, a)
			create(t, m, model.ForwardRequest{OwnerPID: tc.owner})
			if tc.killHub { // the next hub finds the file as it is before a Close
				data, err := os.ReadFile(filepath.Join(home, FileName))
				if err != nil {
					t.Fatal(err)
				}
				home = t.TempDir()
				if err := os.WriteFile(filepath.Join(home, FileName), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			m.Close()
			wantPort(t, n, "a hub that stops removes no port")
			m = newManager(t, home, n, a)
			tc.then(t, m, n, a)
			eventually(t, "the record goes", func() bool { return len(savedPorts(t, home)) == 0 })
		})
	}
}

// A command that does not make its forward again keeps the port only for a time.
func TestAddedPortWaitEnds(t *testing.T) {
	home, n, a := t.TempDir(), newFakeNode(t), &alivePIDs{pids: map[int]bool{7: true}}
	m := newManager(t, home, n, a)
	create(t, m, model.ForwardRequest{OwnerPID: 7})
	m.Close()
	m = New(Config{Home: home, Node: n, Poll: 5 * time.Millisecond, PortRetry: time.Hour, PortWait: 50 * time.Millisecond, Alive: a.alive})
	t.Cleanup(m.Close)
	wantGone(t, n)
}

func TestAddedPortWithTwoUsers(t *testing.T) {
	persistent := model.ForwardRequest{Mode: model.ForwardPersistent}
	t.Run("two machine forwards", func(t *testing.T) {
		for _, first := range []int{0, 1} {
			n := newFakeNode(t)
			m := newManager(t, t.TempDir(), n, nil)
			fs := []model.Forward{create(t, m, model.ForwardRequest{}), create(t, m, persistent)}
			// A stopped persistent forward still uses the port.
			if _, err := m.Update(t.Context(), fs[1].ID, model.ForwardPatch{Running: new(false)}); err != nil {
				t.Fatal(err)
			}
			remove(t, m, fs[first])
			wantPort(t, n, "the other forward uses it")
			remove(t, m, fs[1-first])
			if n.has() {
				t.Fatal("the end of the last forward must remove the port at once")
			}
		}
	})
	t.Run("one den with two node refs", func(t *testing.T) {
		n := newFakeNode(t)
		m := newManager(t, "", n, nil)
		direct, relay := create(t, m, model.ForwardRequest{}), create(t, m, model.ForwardRequest{Node: "p:t:n1"})
		remove(t, m, direct)
		wantPort(t, n, "the forward through the relay uses it")
		remove(t, m, relay)
		wantGone(t, n)
	})
	t.Run("the entrance ends last", func(t *testing.T) {
		n := newFakeNode(t)
		m := newManager(t, "", n, nil)
		f := create(t, m, model.ForwardRequest{})
		n.set(func(n *fakeNode) { n.entrance[denPort] = true })
		remove(t, m, f)
		n.looked(t)
		wantPort(t, n, "the entrance uses it")
		n.set(func(n *fakeNode) { n.entrance[denPort] = false })
		wantGone(t, n)
	})
	t.Run("the entrance ends first", func(t *testing.T) {
		n := newFakeNode(t)
		m := newManager(t, "", n, nil)
		f := create(t, m, model.ForwardRequest{})
		m.PortReleased()
		remove(t, m, f)
		if n.has() {
			t.Fatal("the end of the forward must remove the port at once")
		}
	})
}

// The end of an ephemeral forward by a stop, and by the end of its process, removes the port too.
func TestAddedPortGoesWithoutRemove(t *testing.T) {
	n, a := newFakeNode(t), &alivePIDs{pids: map[int]bool{7: true}}
	m := newManager(t, "", n, a)
	f := create(t, m, model.ForwardRequest{})
	if _, err := m.Update(t.Context(), f.ID, model.ForwardPatch{Running: new(false)}); err != nil {
		t.Fatal(err)
	}
	if n.has() {
		t.Fatal("the stop of an ephemeral forward must remove the port at once")
	}
	create(t, m, model.ForwardRequest{OwnerPID: 7})
	a.set(7, false)
	wantGone(t, n)
}

func TestUserPortStays(t *testing.T) {
	for name, tc := range map[string]struct {
		before, during func(t *testing.T, m *Manager, n *fakeNode)
	}{
		"enabled before the forward": {before: func(_ *testing.T, _ *Manager, n *fakeNode) { n.set(func(n *fakeNode) { n.ports[denPort] = true }) }},
		"a change through this hub": {during: func(t *testing.T, m *Manager, _ *fakeNode) {
			done, err := m.TakePort(t.Context(), "b1", denPort, model.PortProtocolTCP)
			if err != nil {
				t.Fatal(err)
			}
			done()
		}},
		"a name": {during: func(_ *testing.T, _ *Manager, n *fakeNode) {
			n.set(func(n *fakeNode) { n.taken[denPort] = model.Port{Name: "web"} })
		}},
		"HTTP mark": {during: func(_ *testing.T, _ *Manager, n *fakeNode) {
			n.set(func(n *fakeNode) { n.taken[denPort] = model.Port{HTTP: true} })
		}},
		"removed and enabled again": {during: func(_ *testing.T, _ *Manager, n *fakeNode) {
			n.set(func(n *fakeNode) {
				n.created[DenPort{Den: "b1", Port: denPort, Protocol: model.PortProtocolTCP}] = time.Now().Add(time.Minute)
			})
		}},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", with a restart"}[restart], func(t *testing.T) {
				home, n := t.TempDir(), newFakeNode(t)
				m := newManager(t, home, n, nil)
				if tc.before != nil {
					tc.before(t, m, n)
				}
				f := create(t, m, model.ForwardRequest{Mode: model.ForwardPersistent})
				if tc.during != nil {
					tc.during(t, m, n)
				}
				if restart {
					m.Close()
					m = newManager(t, home, n, nil)
				}
				remove(t, m, f)
				wantPort(t, n, "it belongs to the user")
				if ps := savedPorts(t, home); len(ps) != 0 {
					t.Fatalf("the hub must forget the port: %+v", ps)
				}
			})
		}
	}
}

func TestUnknownUsersKeepPort(t *testing.T) {
	for name, set := range map[string]func(n *fakeNode, away bool){
		"the list of entrances has an error": func(n *fakeNode, away bool) { n.unsure = away },
		"the node does not answer":           func(n *fakeNode, away bool) { n.offline = away },
	} {
		t.Run(name, func(t *testing.T) {
			home, n := t.TempDir(), newFakeNode(t)
			m := newManager(t, home, n, nil)
			f := create(t, m, model.ForwardRequest{})
			n.set(func(n *fakeNode) { set(n, true) })
			remove(t, m, f)
			n.looked(t)
			wantPort(t, n, "its users are not known")
			if ps := savedPorts(t, home); len(ps) != 1 {
				t.Fatalf("the hub must remember the port: %+v", ps)
			}
			n.set(func(n *fakeNode) { set(n, false) })
			wantGone(t, n)
		})
	}
	t.Run("the den is gone", func(t *testing.T) {
		home, n := t.TempDir(), newFakeNode(t)
		m := newManager(t, home, n, nil)
		f := create(t, m, model.ForwardRequest{})
		n.set(func(n *fakeNode) { n.den.ID = "b2" })
		remove(t, m, f)
		if ps := savedPorts(t, home); len(ps) != 0 {
			t.Fatalf("the hub must forget the port: %+v", ps)
		}
	})
}

// wantWait checks that the port waits for a command.
func wantWait(t *testing.T, m *Manager, n *fakeNode) {
	t.Helper()
	eventually(t, "the wait starts", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.added) == 1 && !m.added[0].until.IsZero()
	})
	wantPort(t, n, "the command can come back")
}

// A command that holds a den entrance makes it again after a cut or a restart of the hub, and it
// refuses a port that is not enabled.
func TestAddedPortWaitsForHeldEntrance(t *testing.T) {
	home, n, a := t.TempDir(), newFakeNode(t), &alivePIDs{pids: map[int]bool{7: true}}
	m := newManager(t, home, n, a)
	f := create(t, m, model.ForwardRequest{})
	m.HoldPort("b1", denPort, model.PortProtocolTCP, "c1 127.0.0.1:1", 7)
	n.set(func(n *fakeNode) { n.entrance[denPort] = true })
	remove(t, m, f)
	n.set(func(n *fakeNode) { n.entrance[denPort] = false }) // a cut
	wantWait(t, m, n)
	m.Close()
	m = newManager(t, home, n, a)
	wantWait(t, m, n)
	a.set(7, false)
	wantGone(t, n)
}

func TestForwardsFileOf032(t *testing.T) {
	home, n := t.TempDir(), newFakeNode(t)
	n.ports[denPort], n.ports[9000] = true, true
	file := filepath.Join(home, FileName)
	old := `{"forwards": [
		{"id": "a", "node": "n1", "den": "b1", "remote_port": 8000, "bind": "127.0.0.1", "local_port": 1, "running": false, "added_port": true, "created_by": "cli", "created_at": "2026-01-01T00:00:00Z"},
		{"id": "b", "node": "n1", "den": "b1", "remote_port": 9000, "bind": "127.0.0.1", "local_port": 2, "running": false, "created_by": "cli", "created_at": "2026-01-01T00:00:00Z"}]}`
	if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newManager(t, home, n, nil)
	if _, err := m.Update(t.Context(), "a", model.ForwardPatch{Mode: new(model.ForwardPersistent)}); err != nil {
		t.Fatal(err)
	}
	// A hub of 0.3.2 reads the new file.
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var sf struct {
		Forwards []struct {
			ID        string `json:"id"`
			AddedPort bool   `json:"added_port"`
		} `json:"forwards"`
	}
	if err := json.Unmarshal(data, &sf); err != nil || len(sf.Forwards) != 2 || !sf.Forwards[0].AddedPort || sf.Forwards[1].AddedPort {
		t.Fatalf("%v: %s", err, data)
	}
	m.Close()
	m = newManager(t, home, n, nil)
	for _, id := range []string{"a", "b"} {
		if err := m.Remove(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if n.has() || !n.ports[9000] {
		t.Fatalf("only the added port must go: %v", n.ports)
	}
}

func TestCreateDuringRemoval(t *testing.T) {
	// A create that ends after the look for users wins, although the look did not see it.
	t.Run("after the look", func(t *testing.T) {
		n := newFakeNode(t)
		m := newManager(t, "", n, nil)
		f := create(t, m, model.ForwardRequest{})
		var once sync.Once
		n.set(func(n *fakeNode) {
			n.onUnused = func() {
				once.Do(func() {
					// As a den entrance: the manager does not list it.
					done, err := m.UsePort(t.Context(), "b1", denPort, model.PortProtocolTCP)
					if err != nil {
						t.Error(err)
						return
					}
					n.set(func(n *fakeNode) { n.entrance[denPort] = true })
					done()
				})
			}
		})
		remove(t, m, f)
		wantPort(t, n, "an entrance uses it since the look")
		n.looked(t)
		wantPort(t, n, "an entrance uses it")
	})
	// A create that comes during the removal waits, then enables the port again.
	t.Run("before the delete", func(t *testing.T) {
		n := newFakeNode(t)
		m := newManager(t, "", n, nil)
		f := create(t, m, model.ForwardRequest{})
		next, made := freePort(t), make(chan error, 1)
		n.set(func(n *fakeNode) {
			n.onDelete = func() {
				n.set(func(n *fakeNode) { n.onDelete = nil })
				go func() {
					_, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: denPort, LocalPort: next})
					made <- err
				}()
				select {
				case err := <-made:
					t.Errorf("the create must wait for the removal: %v", err)
					made <- err
				case <-time.After(50 * time.Millisecond):
				}
			}
		})
		remove(t, m, f)
		if err := <-made; err != nil {
			t.Fatal(err)
		}
		wantPort(t, n, "the new forward uses it")
		echo(t, next)
	})
	t.Run("many", func(t *testing.T) {
		n := newFakeNode(t)
		m := newManager(t, t.TempDir(), n, nil)
		f := create(t, m, model.ForwardRequest{})
		for range 30 {
			next := freePort(t)
			var made model.Forward
			var err error
			var wg sync.WaitGroup
			wg.Go(func() {
				made, err = m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: denPort, LocalPort: next})
			})
			remove(t, m, f)
			wg.Wait()
			if err != nil {
				t.Fatal(err)
			}
			wantPort(t, n, "the new forward uses it")
			f = made
		}
		remove(t, m, f)
		wantGone(t, n)
	})
}

// A user change that comes while a forward enables the port wins.
func TestTakePortDuringCreate(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	n.onSet = func() {
		done, err := m.TakePort(t.Context(), "b1", denPort, model.PortProtocolTCP)
		if err != nil {
			t.Error(err)
			return
		}
		done()
	}
	remove(t, m, create(t, m, model.ForwardRequest{}))
	wantPort(t, n, "it belongs to the user")
}

// A hub that stops while a create enables the port keeps the record and the persistent forwards.
func TestCloseDuringCreate(t *testing.T) {
	home, n := t.TempDir(), newFakeNode(t)
	m := newManager(t, home, n, nil)
	keep, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 9000, LocalPort: freePort(t), Mode: model.ForwardPersistent})
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	n.set(func(n *fakeNode) {
		n.onSet = func() {
			go func() { m.Close(); close(closed) }()
			eventually(t, "the hub stops", func() bool {
				_, err := m.Get("x")
				var e *Error
				return errors.As(err, &e) && e.Status == http.StatusServiceUnavailable
			})
		}
	})
	if _, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: denPort, LocalPort: freePort(t)}); statusOf(err) != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %v", err)
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close waits for the listener of the create")
	}
	n.set(func(n *fakeNode) { n.onSet = nil })
	m = newManager(t, home, n, nil)
	wantGone(t, n)
	waitState(t, m, keep.ID, model.ForwardListening)
}

// slowRetry is a manager whose poll loop does not look again at a port by itself.
func slowRetry(t *testing.T, home string, n *fakeNode, a *alivePIDs, log *slog.Logger) *Manager {
	t.Helper()
	if a == nil {
		a = &alivePIDs{pids: map[int]bool{}}
	}
	m := New(Config{Home: home, Node: n, Logger: log, Poll: 5 * time.Millisecond, PortRetry: time.Hour, PortWait: time.Hour, Alive: a.alive})
	t.Cleanup(m.Close)
	return m
}

// The end of a forward does not wait for a place that hangs, or for its client, but the removal goes on.
func TestRemovalGoesOnAfterEnd(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, m *Manager, id string){
		"the entrances hang": func(t *testing.T, m *Manager, id string) {
			done := make(chan error, 1)
			go func() { done <- m.Remove(t.Context(), id) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2500 * time.Millisecond):
				t.Fatal("the end of a forward waits too long")
			}
		},
		"the client goes away": func(t *testing.T, m *Manager, id string) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := m.Update(ctx, id, model.ForwardPatch{Running: new(false)}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			n, hang := newFakeNode(t), make(chan struct{})
			m := slowRetry(t, "", n, nil, nil)
			f := create(t, m, model.ForwardRequest{})
			n.set(func(n *fakeNode) { n.hang = hang })
			end(t, m, f.ID)
			wantPort(t, n, "its users are not known yet")
			close(hang)
			wantGone(t, n)
		})
	}
	t.Run("the hub stops", func(t *testing.T) {
		home, n := t.TempDir(), newFakeNode(t)
		m := slowRetry(t, home, n, nil, nil)
		f := create(t, m, model.ForwardRequest{})
		n.set(func(n *fakeNode) { n.hang = make(chan struct{}) })
		remove(t, m, f)
		m.Close() // it ends the look
		wantPort(t, n, "its users are not known")
		if ps := savedPorts(t, home); len(ps) != 1 {
			t.Fatalf("the next hub must find the port: %+v", ps)
		}
	})
}

// No created_at of a node stops the saves of the file.
func TestPortTimeThatCannotBeSaved(t *testing.T) {
	for at, added := range map[string]bool{
		"2026-01-01T00:00:00+24:00": true,  // JSON holds it in UTC only
		"9999-12-31T23:59:59-23:00": false, // the year 10000 in UTC
		"0000-01-01T00:00:00+23:00": false, // the year -1 in UTC
	} {
		t.Run(at, func(t *testing.T) {
			created, err := time.Parse(time.RFC3339, at)
			if err != nil {
				t.Fatal(err)
			}
			home, n := t.TempDir(), newFakeNode(t)
			n.newPortAt = &created
			m := newManager(t, home, n, nil)
			f := create(t, m, model.ForwardRequest{})
			if _, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 9000, LocalPort: freePort(t), Mode: model.ForwardPersistent}); err != nil {
				t.Fatal(err)
			}
			want := 1
			if added {
				want = 2
			}
			if ps := savedPorts(t, home); len(ps) != want {
				t.Fatalf("saved ports %+v, want %d", ps, want)
			}
			remove(t, m, f)
			if n.has() == added {
				t.Fatalf("the port is there: %v, want %v", n.has(), !added)
			}
		})
	}
}

// lockedBuffer is the log of a manager.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// A removal that fails again and again writes one short line.
func TestRemovalErrorInLog(t *testing.T) {
	n, log := newFakeNode(t), &lockedBuffer{}
	m := New(Config{Node: n, Logger: slog.New(slog.NewTextHandler(log, nil)), Poll: 5 * time.Millisecond, PortRetry: time.Millisecond})
	t.Cleanup(m.Close)
	f := create(t, m, model.ForwardRequest{})
	n.set(func(n *fakeNode) { n.deleteErr = errors.New(strings.Repeat("\u00e9", 1<<20)) })
	remove(t, m, f)
	n.looked(t)
	if s := log.String(); strings.Count(s, "level=WARN") != 1 || len(s) > 1000 {
		t.Fatalf("%d bytes, %d warnings: %.500s", len(s), strings.Count(s, "level=WARN"), s)
	}
	n.set(func(n *fakeNode) { n.deleteErr = nil })
	wantGone(t, n)
}

// A port with open connections stays, but not for the connections of the forward that ends.
func TestAddedPortWithConnections(t *testing.T) {
	connections := func(n *fakeNode, count int) {
		n.set(func(n *fakeNode) { n.taken[denPort] = model.Port{Connections: count} })
	}
	t.Run("after a restart", func(t *testing.T) {
		home, n := t.TempDir(), newFakeNode(t)
		m := newManager(t, home, n, nil)
		create(t, m, model.ForwardRequest{})
		connections(n, 1)
		m.Close()
		newManager(t, home, n, nil)
		n.looked(t)
		wantPort(t, n, "it has an open connection")
		connections(n, 0)
		wantGone(t, n)
	})
	t.Run("the forward ends", func(t *testing.T) {
		n := newFakeNode(t)
		m := slowRetry(t, "", n, nil, nil)
		f := create(t, m, model.ForwardRequest{})
		connections(n, 1)
		remove(t, m, f)
		if n.has() {
			t.Fatal("the end of the forward must remove the port at once")
		}
	})
	t.Run("the process of the forward ends", func(t *testing.T) {
		n, a := newFakeNode(t), &alivePIDs{pids: map[int]bool{7: true}}
		m := slowRetry(t, "", n, a, nil)
		create(t, m, model.ForwardRequest{OwnerPID: 7})
		connections(n, 1)
		a.set(7, false)
		wantGone(t, n)
	})
}

// The end of an entrance makes the poll loop look at once, and again while the node still closes it.
func TestPortReleased(t *testing.T) {
	n := newFakeNode(t)
	m := slowRetry(t, "", n, nil, nil)
	f := create(t, m, model.ForwardRequest{})
	n.set(func(n *fakeNode) { n.entrance[denPort] = true })
	remove(t, m, f)
	m.PortReleased()
	n.looked(t)
	wantPort(t, n, "the node still has the entrance")
	n.set(func(n *fakeNode) { n.entrance[denPort] = false })
	wantGone(t, n)
}

// A user removes one of two den entrances of a command: the port still waits for the command.
func TestUnholdPort(t *testing.T) {
	n, a := newFakeNode(t), &alivePIDs{pids: map[int]bool{7: true}}
	m := newManager(t, "", n, a)
	f := create(t, m, model.ForwardRequest{})
	m.HoldPort("b1", denPort, model.PortProtocolTCP, "c1 127.0.0.1:1", 7)
	m.HoldPort("b1", denPort, model.PortProtocolTCP, "c1 127.0.0.1:2", 7)
	remove(t, m, f)
	m.UnholdPort("b1", denPort, model.PortProtocolTCP, "c1 127.0.0.1:1")
	wantWait(t, m, n)
	m.UnholdPort("b1", denPort, model.PortProtocolTCP, "c1 127.0.0.1:2")
	wantGone(t, n)
}

func TestForwardsFileWithNull(t *testing.T) {
	home, n := t.TempDir(), newFakeNode(t)
	n.ports[denPort] = true
	data := `{"forwards": [], "ports": [null, {"node": "n1", "den": "b1", "port": 8000, "protocol": "tcp"}]}`
	if err := os.WriteFile(filepath.Join(home, FileName), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	newManager(t, home, n, nil)
	wantGone(t, n)
}
