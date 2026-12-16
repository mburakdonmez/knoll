package tunnel

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

// fakeRelay accepts tunnels with one node token and hands out the yamux
// client sessions, so a test can send requests to the node.
type fakeRelay struct {
	srv      *httptest.Server
	token    string
	sessions chan *yamux.Session
}

func newFakeRelay(t *testing.T, token string) *fakeRelay {
	t.Helper()
	fr := &fakeRelay{token: token, sessions: make(chan *yamux.Session, 8)}
	fr.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tunnel" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+fr.token {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		nc := websocket.NetConn(context.Background(), c, websocket.MessageBinary)
		sess, err := yamux.Client(nc, YamuxConfig(slog.New(slog.NewTextHandler(io.Discard, nil))))
		if err != nil {
			nc.Close()
			return
		}
		fr.sessions <- sess
		<-sess.CloseChan()
	}))
	fr.srv.Listener.Close()
	fr.srv.Listener = listenTest(t)
	fr.srv.Start()
	t.Cleanup(fr.srv.Close)
	return fr
}

func (fr *fakeRelay) next(t *testing.T) *yamux.Session {
	t.Helper()
	select {
	case s := <-fr.sessions:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("node did not connect")
		return nil
	}
}

// get sends GET path through a tunnel session, with a spoofed scope header.
func get(t *testing.T, sess *yamux.Session, path string) string {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return sess.Open() },
	}, Timeout: 5 * time.Second}
	req, _ := http.NewRequest(http.MethodGet, "http://node"+path, nil)
	req.Header.Set("X-Knoll-Link", "spoofed")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

type scopeKey struct{}

func TestManagerRunsOneScopedTunnelPerLink(t *testing.T) {
	r1 := newFakeRelay(t, "token-1")
	r2 := newFakeRelay(t, "token-2")
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		link, _ := r.Context().Value(scopeKey{}).(string)
		io.WriteString(w, link)
	})
	m := NewManager(ManagerConfig{
		Handler: node,
		Scope:   func(ctx context.Context, id string) context.Context { return context.WithValue(ctx, scopeKey{}, id) },
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		// Fast reconnects for the test.
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
	})
	defer m.Close()
	m.Set([]Link{
		{ID: "a", RelayURL: r1.srv.URL, NodeToken: "token-1"},
		{ID: "b", RelayURL: r2.srv.URL, NodeToken: "token-2"},
	})
	s1, s2 := r1.next(t), r2.next(t)
	if got := get(t, s1, "/api/v1/node"); got != "a" {
		t.Fatalf("relay 1 reached scope %q, want a", got)
	}
	if got := get(t, s2, "/api/v1/node"); got != "b" {
		t.Fatalf("relay 2 reached scope %q, want b", got)
	}
	waitConnected(t, m, "a", true)
	waitConnected(t, m, "b", true)

	// A dropped connection comes back on its own, with the same scope.
	s1.Close()
	s1 = r1.next(t)
	if got := get(t, s1, "/api/v1/node"); got != "a" {
		t.Fatalf("after reconnect: scope %q", got)
	}

	// Removing a link closes only that tunnel.
	m.Set([]Link{{ID: "b", RelayURL: r2.srv.URL, NodeToken: "token-2"}})
	select {
	case <-s1.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel of a removed link stays open")
	}
	if _, ok := m.Status("a"); ok {
		t.Fatal("removed link still has a status")
	}
	if got := get(t, s2, "/api/v1/node"); got != "b" {
		t.Fatalf("other link broke: %q", got)
	}
}

func TestManagerStopsOnRejectedToken(t *testing.T) {
	r1 := newFakeRelay(t, "right")
	m := NewManager(ManagerConfig{Handler: http.NotFoundHandler(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	defer m.Close()
	m.Set([]Link{{ID: "a", RelayURL: r1.srv.URL, NodeToken: "wrong"}})
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, _ := m.Status("a")
		if st.LastError == ErrTokenRejected.Error() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitConnected(t *testing.T, m *Manager, id string, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if st, _ := m.Status(id); st.Connected == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("link %s: connected != %v", id, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
