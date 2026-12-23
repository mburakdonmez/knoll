package tunnel

import (
	"context"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// listenTest listens on a free loopback port in 17000-17999 (the test port range).
func listenTest(t *testing.T) net.Listener {
	t.Helper()
	start := rand.IntN(1000)
	for i := range 1000 {
		if ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(17000+(start+i)%1000)); err == nil {
			return ln
		}
	}
	t.Fatal("no free port in 17000-17999")
	return nil
}

func TestCheckRelayURL(t *testing.T) {
	cases := []struct {
		raw      string
		insecure bool
		want     string
		ok       bool
	}{
		{"https://relay.example.com/", false, "https://relay.example.com", true},
		{"https://relay.example.com/base/?x=1#y", false, "https://relay.example.com/base", true},
		{"http://127.0.0.1:7780", false, "http://127.0.0.1:7780", true},
		{"http://localhost:7780", false, "http://localhost:7780", true},
		{"http://[::1]:7780", false, "http://[::1]:7780", true},
		{"http://relay.example.com", false, "", false},
		{"http://relay.example.com", true, "http://relay.example.com", true},
		{"ftp://relay.example.com", true, "", false},
		{"relay.example.com", false, "", false},
		{"", false, "", false},
	}
	for _, c := range cases {
		u, err := CheckRelayURL(c.raw, c.insecure)
		if (err == nil) != c.ok {
			t.Errorf("%q insecure=%v: err = %v", c.raw, c.insecure, err)
			continue
		}
		if c.ok && u.String() != c.want {
			t.Errorf("%q = %q, want %q", c.raw, u.String(), c.want)
		}
	}
}

func TestRunBacksOffWhileRelayIsDown(t *testing.T) {
	var attempts atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "down", http.StatusBadGateway)
	}))
	srv.Listener.Close()
	srv.Listener = listenTest(t)
	srv.Start()
	defer srv.Close()

	var changes []Status
	c, err := New(Config{
		RelayURL: srv.URL, NodeToken: "t", Handler: http.NotFoundHandler(),
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		MinBackoff: 20 * time.Millisecond, MaxBackoff: 80 * time.Millisecond,
		OnChange: func(s Status) { changes = append(changes, s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatalf("Run = %v", err)
	}
	// 20+40+80+80... ms waits (halved by jitter at most) fit 3..20 attempts in 400 ms.
	if n := attempts.Load(); n < 3 || n > 20 {
		t.Fatalf("attempts = %d", n)
	}
	if c.Status().Connected || len(changes) == 0 || changes[0].LastError == "" {
		t.Fatalf("status = %+v changes = %+v", c.Status(), changes)
	}
}

func TestNewValidates(t *testing.T) {
	if _, err := New(Config{RelayURL: "https://r.example", Handler: http.NotFoundHandler()}); err == nil {
		t.Fatal("empty token accepted")
	}
	if _, err := New(Config{RelayURL: "https://r.example", NodeToken: "t"}); err == nil {
		t.Fatal("nil handler accepted")
	}
	for relayURL, want := range map[string]string{
		"https://r.example/base":     "wss://r.example/base/api/v1/tunnel",
		"https://r.example/a%2Fb/":   "wss://r.example/a%2Fb/api/v1/tunnel",
		"http://127.0.0.1:7780/?x=1": "ws://127.0.0.1:7780/api/v1/tunnel",
	} {
		c, err := New(Config{RelayURL: relayURL, NodeToken: "t", Handler: http.NotFoundHandler()})
		if err != nil || c.wsURL != want {
			t.Fatalf("wsURL of %s = %v %v", relayURL, c, err)
		}
	}
}
